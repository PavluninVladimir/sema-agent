package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const codeMeasurementKey = "_sema_code_measurement"
const codeStatsLimit = 256
const codeStatsFileLimit = 128 << 10

type codeReadStats struct {
	Reads, Compared, FullBytes, SentBytes, CacheHits int64
}

type codeStatsEntry struct {
	codeReadStats
	Updated int64
}

type codeMeasurement struct {
	path     string
	size     int64
	compared bool
}

func markCodeRead(args map[string]any, path string, size int64, compared bool) {
	if m, ok := args[codeMeasurementKey].(*codeMeasurement); ok {
		*m = codeMeasurement{path: path, size: size, compared: compared}
	}
}

// codeStatsRoot identifies the canonical Git working tree without listing or
// opening any source file. Resolve symlinks before deciding which tree owns it.
func codeStatsRoot(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return "", errors.New("не выбран файл или папка проекта")
		}
		path = filepath.Dir(path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", path, "rev-parse", "--show-toplevel").Output()
	root := strings.TrimSpace(string(out))
	if err != nil || root == "" {
		return "", errors.New("в этой папке нет репозитория Git")
	}
	return filepath.EvalSymlinks(root)
}

func codeStatsPath(home string) string { return filepath.Join(home, "code-stats.json") }

func loadCodeStats(path string) (map[string]codeStatsEntry, error) {
	entries := make(map[string]codeStatsEntry)
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, codeStatsFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > codeStatsFileLimit || json.Unmarshal(raw, &entries) != nil || len(entries) > codeStatsLimit || entries == nil {
		return nil, errors.New("не удалось прочитать статистику чтения кода")
	}
	return entries, nil
}

func readCodeStats(home, project string) (codeReadStats, error) {
	root, err := codeStatsRoot(project)
	if err != nil {
		return codeReadStats{}, err
	}
	entries, err := loadCodeStats(codeStatsPath(home))
	return entries[digest(root)].codeReadStats, err
}

func limitedAdd(sum, value int64) int64 {
	if value > 0 && sum > math.MaxInt64-value {
		return math.MaxInt64
	}
	return sum + value
}

func addCodeStats(path, repository string, m codeMeasurement, sent int64) error {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	entries, err := loadCodeStats(path)
	if err != nil {
		return err
	}
	key := digest(repository)
	entry, exists := entries[key]
	if !exists && len(entries) >= codeStatsLimit {
		var oldest string
		for k, v := range entries {
			if oldest == "" || v.Updated < entries[oldest].Updated {
				oldest = k
			}
		}
		delete(entries, oldest)
	}
	entry.Reads = limitedAdd(entry.Reads, 1)
	if m.compared {
		entry.Compared = limitedAdd(entry.Compared, 1)
		entry.FullBytes = limitedAdd(entry.FullBytes, m.size)
		entry.SentBytes = limitedAdd(entry.SentBytes, sent)
	}
	entry.Updated = time.Now().UnixNano()
	entries[key] = entry
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return writeCodeStats(path, data)
}

func writeCodeStats(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".code-stats-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

var codeStatsLogOnce sync.Once

// Statistics are recorded only once the transport has emitted the response.
func (s *server) writeResponse(enc *json.Encoder, resp *response) error {
	if err := enc.Encode(resp); err != nil {
		return err
	}
	s.recordCodeRead(resp.codeRead, resp.sentBytes)
	resp.codeRead = nil
	return nil
}

func (s *server) recordCodeRead(m *codeMeasurement, sent int64) {
	if s.codeStatsFile == "" || m == nil || m.path == "" || sent <= 0 {
		return
	}
	root, err := codeStatsRoot(m.path)
	if err != nil {
		return
	}
	if err := addCodeStats(s.codeStatsFile, root, *m, sent); err != nil {
		codeStatsLogOnce.Do(func() { log.Print("не удалось сохранить статистику чтения кода") })
	}
}
