package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

const canManaged = "запуск исполнителей"

type managedConfig struct {
	Version    int
	RootSHA256 string
	Profiles   []managedProfile
}

type managedProfile struct {
	Label, Client, Adapter, Model, Folder, Executable, SHA256 string
	MaxTurns, TimeoutSeconds                                  int
	ForwardProviderKey                                        bool
	key, home, config                                         string
	folderInfo, exeInfo                                       os.FileInfo
	fileHash                                                  [32]byte
}

func strictJSON(raw []byte, v any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}
func privateRead(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 64<<10 || runtime.GOOS != "windows" && fi.Mode().Perm()&0077 != 0 {
		return nil, errors.New("проверьте права файла")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if here, err := f.Stat(); err != nil || !os.SameFile(here, fi) {
		return nil, errors.New("файл заменён")
	}
	return io.ReadAll(io.LimitReader(f, 65537))
}
func managedProfiles(s semas.Sema) []managedProfile {
	if roleFromIdentity(s.ID.Role, true) != RoleResident || s.ID.Root == "" {
		return nil
	}
	path := filepath.Join(s.Dir, "executors.json")
	raw, err := privateRead(path)
	var cfg managedConfig
	if err != nil || !strictJSON(raw, &cfg) || cfg.Version != 1 || cfg.RootSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(s.ID.Root))) || len(cfg.Profiles) > 32 {
		return nil
	}
	seen := map[string]bool{}
	for i := range cfg.Profiles {
		p := &cfg.Profiles[i]
		for _, v := range []string{p.Label, p.Model} {
			if strings.TrimSpace(v) == "" || len(v) > 120 || strings.IndexFunc(v, unicode.IsControl) >= 0 || strings.HasPrefix(v, "-") {
				return nil
			}
		}
		if seen[p.Label] || !knownExecutor(p.Client) || p.MaxTurns < 1 || p.MaxTurns > 1000 || p.TimeoutSeconds < 1 || p.TimeoutSeconds > 86400 || !filepath.IsAbs(p.Folder) || !filepath.IsAbs(p.Executable) {
			return nil
		}
		seen[p.Label] = true
		if p.Adapter != "stdio-v1" && (map[string]string{"pi": "Pi", "claude": "Claude Code", "codex": "Codex", "qwen": "Qwen Code"})[p.Adapter] != p.Client {
			return nil
		}
		folder, e1 := filepath.EvalSymlinks(p.Folder)
		exe, e2 := filepath.EvalSymlinks(p.Executable)
		home, e3 := filepath.EvalSymlinks(s.Dir)
		if e1 != nil || e2 != nil || e3 != nil || containsPath(folder, exe) || containsPath(folder, home) || containsPath(home, folder) {
			return nil
		}
		p.Folder, p.Executable = folder, exe
		p.folderInfo, e1 = os.Stat(folder)
		p.exeInfo, e2 = os.Stat(exe)
		if e1 != nil || e2 != nil || !p.folderInfo.IsDir() || !p.exeInfo.Mode().IsRegular() || runtime.GOOS != "windows" && (p.exeInfo.Mode().Perm()&0111 == 0 || p.exeInfo.Mode().Perm()&0022 != 0) {
			return nil
		}
		p.fileHash = sha256.Sum256(raw)
		p.config = path
		data, _ := json.Marshal(p)
		p.key = fmt.Sprintf("%x", sha256.Sum256(append(data, []byte(cfg.RootSHA256)...)))
		p.home = filepath.Join(home, "managed", p.key)
		if !p.allowed(true) {
			return nil
		}
	}
	return cfg.Profiles
}
func containsPath(dir, path string) bool {
	relative, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(relative)
}

func (p managedProfile) allowed(digest bool) bool {
	raw, err := privateRead(p.config)
	if err != nil || p.fileHash != sha256.Sum256(raw) {
		return false
	}
	folder, err := os.Lstat(p.Folder)
	if err != nil || !os.SameFile(folder, p.folderInfo) {
		return false
	}
	exe, err := os.Lstat(p.Executable)
	if err != nil || !os.SameFile(exe, p.exeInfo) || !exe.ModTime().Equal(p.exeInfo.ModTime()) || exe.Mode() != p.exeInfo.Mode() {
		return false
	}
	if !digest {
		return true
	}
	f, err := os.Open(p.Executable)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return err == nil && p.SHA256 == fmt.Sprintf("%x", h.Sum(nil))
}

type managedJob struct {
	ID, Revision             int64
	Turns                    int
	State, Goal, Next, Brief string
	Run                      bool
}
type managedResult struct {
	Outcome  string `json:"outcome"`
	Result   string `json:"result"`
	Evidence string `json:"evidence,omitempty"`
}
type managedWorker struct {
	gate    chan struct{}
	profile managedProfile
	conn    memoryCaller
	session string
}

func runManaged(ctx context.Context, s semas.Sema, c *semalink.Conn) {
	gate := make(chan struct{}, 1)
	for _, p := range managedProfiles(s) {
		w := managedWorker{gate, p, c, rand.Text()}
		go w.loop(ctx)
	}
}

func (w *managedWorker) request(ctx context.Context, j managedJob, r managedResult) (managedJob, error) {
	p := w.profile
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	// One control request at a time leaves the shared connection free for MCP.
	select {
	case w.gate <- struct{}{}:
		defer func() { <-w.gate }()
	case <-ctx.Done():
		return managedJob{}, ctx.Err()
	}
	raw, err := w.conn.Call(ctx, canExecutor+".managed.v1", map[string]any{
		"binding": p.key, "client": p.Client, "label": p.Label, "model": p.Model, "limit": p.MaxTurns, "session": w.session,
		"operation": r.Outcome, "id": j.ID, "revision": j.Revision, "result": r.Result, "evidence": r.Evidence,
	})
	var next managedJob
	if err == nil {
		err = json.Unmarshal(raw, &next)
	}
	return next, err
}

func (w *managedWorker) loop(ctx context.Context) {
	delay := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if !w.profile.allowed(false) {
			return
		}
		delay = 3 * time.Second
		j, err := w.request(ctx, managedJob{}, managedResult{Outcome: "poll"})
		if err != nil {
			w.session = rand.Text()
			continue
		}
		if !j.Run {
			continue
		}
		if j.ID < 1 || j.Revision <= 0 || j.State != "executor_busy" || j.Turns < 1 || j.Turns > w.profile.MaxTurns || j.Next == "" {
			w.session = rand.Text()
			continue
		}
		// A lost acknowledgement must expire the old lease before the next poll.
		if !w.run(ctx, j) {
			w.session = rand.Text()
			continue
		}
		delay = 0
	}
}

func (w *managedWorker) run(ctx context.Context, j managedJob) bool {
	interrupted := false
	active := func() bool {
		if !w.profile.allowed(false) {
			return false
		}
		s, err := w.request(ctx, j, managedResult{Outcome: "watch"})
		interrupted = err == nil && s.ID == j.ID && (s.Revision != j.Revision || s.State != "executor_busy")
		return err == nil && s.ID == j.ID && !interrupted
	}
	if !w.profile.allowed(true) || !active() {
		return interrupted
	}
	turn, stop := context.WithTimeout(ctx, time.Duration(w.profile.TimeoutSeconds)*time.Second)
	defer stop()
	result := make(chan managedResult, 1)
	go func() { result <- w.profile.execute(turn, j) }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			stop()
			<-result
			return interrupted
		case <-tick.C:
			if !active() {
				stop()
				<-result
				return interrupted
			}
		case r := <-result:
			if !active() {
				return interrupted
			}
			_, err := w.request(ctx, j, r)
			return err == nil
		}
	}
}
