package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
)

const memoryRequestTTL = 24 * time.Hour
const memoryDenialsFile = "memory-request-denials.json"
const memoryRequestLogPrefix = "запрос папки памяти: "

var legacyMemoryRequest = regexp.MustCompile(`^память: (memory_session_start|memory_session_end|memory_recall|memory_remember|code_knowledge) от «([^»]+)» в (.+) — отказ: память Сёмы не ответила: папке ещё не назначена локальная память$`)

type pendingMemoryRequest struct {
	desk.MemoryRequest
	seen time.Time
}

// memoryRequests stores only the metadata needed to display the folder
// request locally. User decisions apply to the canonical folder and client.
type memoryRequests struct {
	fleet   *fleet
	desk    *desk.Desk
	mu      sync.Mutex
	items   map[string]pendingMemoryRequest
	denied  map[string]bool
	visible []desk.MemoryRequest
}

func newMemoryRequests(f *fleet, d *desk.Desk) *memoryRequests {
	r := &memoryRequests{fleet: f, desk: d, items: make(map[string]pendingMemoryRequest)}
	r.loadDenials()
	r.restore(time.Now())
	r.refresh()
	return r
}

func (r *memoryRequests) loadDenials() {
	data, err := os.ReadFile(filepath.Join(r.fleet.home, memoryDenialsFile))
	if os.IsNotExist(err) {
		r.denied = make(map[string]bool)
		return
	}
	if err != nil || json.Unmarshal(data, &r.denied) != nil || r.denied == nil {
		r.denied = nil
		log.Print("память: не удалось прочитать решения по запросам папок")
	}
}

func (r *memoryRequests) restore(now time.Time) {
	f, err := os.Open(filepath.Join(r.fleet.home, "agent.log"))
	if err != nil {
		return
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 16<<10)
	for {
		line, tooLong, err := reader.ReadLine()
		if err != nil {
			break
		}
		if tooLong {
			for tooLong && err == nil {
				_, tooLong, err = reader.ReadLine()
			}
			continue
		}
		path, client, seen := parseMemoryRequestLog(string(line), now)
		if path != "" {
			r.remember(path, client, seen)
		}
	}
}

func parseMemoryRequestLog(line string, now time.Time) (path, client string, seen time.Time) {
	const layout = "2006/01/02 15:04:05"
	if len(line) <= len(layout) || line[len(layout)] != ' ' {
		return "", "", time.Time{}
	}
	message := line[len(layout)+1:]
	var record desk.MemoryRequest
	if raw, found := strings.CutPrefix(message, memoryRequestLogPrefix); found {
		if json.Unmarshal([]byte(raw), &record) != nil {
			return "", "", time.Time{}
		}
	} else if parts := legacyMemoryRequest.FindStringSubmatch(message); parts != nil {
		record.Path, record.Client = parts[3], parts[2]
	} else {
		return "", "", time.Time{}
	}
	seen, err := time.ParseInLocation(layout, line[:len(layout)], now.Location())
	if err != nil || seen.After(now) || !seen.After(now.Add(-memoryRequestTTL)) {
		return "", "", time.Time{}
	}
	return record.Path, record.Client, seen
}

func memoryRequestPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path &&
		path != filepath.Dir(path) && strings.TrimSpace(path) == path &&
		utf8.ValidString(path) && strings.IndexFunc(path, unicode.IsControl) == -1
}

func (r *memoryRequests) remember(path, client string, seen time.Time) (desk.MemoryRequest, bool) {
	if r.denied == nil || !memoryRequestPath(path) || !defaultMemoryClient(client) {
		return desk.MemoryRequest{}, false
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return desk.MemoryRequest{}, false
	}
	_, canonical, err := r.fleet.memoryRoute(path, client)
	if !errors.Is(err, errDefaultMemoryNeedsFolder) || !memoryRequestPath(canonical) {
		return desk.MemoryRequest{}, false
	}
	client = defaultMemoryConsumer(strings.TrimPrefix(client, "Хук · "))
	sum := sha256.Sum256([]byte(canonical + "\x00" + client))
	id := hex.EncodeToString(sum[:])
	if r.denied[id] {
		return desk.MemoryRequest{}, false
	}
	request := desk.MemoryRequest{ID: id, Path: canonical, Client: client}
	if seen.After(r.items[id].seen) {
		r.items[id] = pendingMemoryRequest{MemoryRequest: request, seen: seen}
	}
	return request, true
}

func (r *memoryRequests) record(path, client string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if request, ok := r.remember(path, client, now); ok {
		body, _ := json.Marshal(request)
		log.Printf("%s%s", memoryRequestLogPrefix, body)
		r.refreshLocked(now)
	}
}

func (r *memoryRequests) refresh() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshLocked(time.Now())
}

func (r *memoryRequests) refreshLocked(now time.Time) {
	requests := make([]desk.MemoryRequest, 0, len(r.items))
	for id, item := range r.items {
		info, statErr := os.Stat(item.Path)
		_, canonical, routeErr := r.fleet.memoryRoute(item.Path, item.Client)
		if !item.seen.After(now.Add(-memoryRequestTTL)) || statErr != nil || !info.IsDir() ||
			!errors.Is(routeErr, errDefaultMemoryNeedsFolder) || canonical != item.Path {
			delete(r.items, id)
			continue
		}
		requests = append(requests, item.MemoryRequest)
	}
	sort.Slice(requests, func(i, j int) bool {
		if requests[i].Path != requests[j].Path {
			return requests[i].Path < requests[j].Path
		}
		return requests[i].Client < requests[j].Client
	})
	if !slices.Equal(requests, r.visible) {
		r.visible = requests
		r.desk.SetMemoryRequests(requests)
	}
}

func (r *memoryRequests) decide(id, decision string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.refreshLocked(now)
	if _, ok := r.items[id]; !ok {
		return errors.New("запрос папки уже не действует")
	}
	switch decision {
	case "assign":
		// The tray opens folder settings for the owner to make a choice.
		return nil
	case "deny":
		r.denied[id] = true
		if err := r.saveDenials(); err != nil {
			delete(r.denied, id)
			return fmt.Errorf("не удалось сохранить отказ: %w", err)
		}
		delete(r.items, id)
		r.refreshLocked(now)
		return nil
	default:
		return errors.New("неизвестное решение по запросу папки")
	}
}

func (r *memoryRequests) saveDenials() error {
	body, err := json.Marshal(r.denied)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(r.fleet.home, ".memory-request-denials-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(r.fleet.home, memoryDenialsFile))
}
