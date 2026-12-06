package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func fakeEnroll(semaURL, code, role string, can []string) (semalink.Identity, error) {
	if code == "истёк" {
		return semalink.Identity{}, errors.New("Сёма не принял: код истёк")
	}
	return semalink.Identity{Name: "мак", Role: role, Cert: "cert " + semaURL, Key: "key", Root: "root"}, nil
}

// testFleet — флот без сети: провода строятся настоящие, но не звонят;
// running — какие сейчас «держатся».
func testFleet(t *testing.T) (*fleet, func() []string) {
	home := t.TempDir()
	f := newFleet(home, "")
	f.enroll = fakeEnroll
	var mu sync.Mutex
	running := map[string]bool{}
	f.build = func(s semas.Sema) *semalink.Conn {
		c := semalink.New(s.ID, s.Link, nil, "житель", "test", nil)
		c.Name = s.Key
		return c
	}
	f.run = func(ctx context.Context, c *semalink.Conn) {
		mu.Lock()
		running[c.Name] = true
		mu.Unlock()
		<-ctx.Done()
		mu.Lock()
		delete(running, c.Name)
		mu.Unlock()
	}
	alive := func() []string {
		deadline := time.Now().Add(2 * time.Second)
		for {
			mu.Lock()
			var out []string
			for k := range running {
				out = append(out, k)
			}
			mu.Unlock()
			f.mu.Lock()
			n := len(f.wires)
			f.mu.Unlock()
			if len(out) == n || time.Now().After(deadline) {
				return out
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return f, alive
}

// Без единой Сёмы флот живёт; подключённая из окна поднимается сразу,
// убранная гаснет — без перезапуска.
func TestFleetAddAndRemoveWithoutRestart(t *testing.T) {
	f, alive := testFleet(t)
	var seen [][]semas.Sema
	f.onChange = func(l []semas.Sema) { seen = append(seen, l) }
	f.Sync()
	if len(alive()) != 0 || len(seen) != 1 || len(seen[0]) != 0 {
		t.Fatalf("без Сём: %v, %v", alive(), seen)
	}
	if _, err := f.Call(context.Background(), "память.memory_recall", map[string]any{"path": "/repo"}); !errors.Is(err, errNoSema) {
		t.Fatalf("без Сём память ответила не так: %v", err)
	}
	name, err := f.add("sema.local:8765", "1", "")
	if err != nil || name != "sema.local" {
		t.Fatalf("первая: %q, %v", name, err)
	}
	if _, err := f.add("https://work.example.org", "2", ""); err != nil {
		t.Fatal(err)
	}
	if got := alive(); len(got) != 2 {
		t.Fatalf("провода подняты не все: %v", got)
	}
	if _, err := f.add("https://other.example.org", "истёк", ""); err == nil || !strings.Contains(err.Error(), "истёк") {
		t.Fatalf("ответ Сёмы потерян: %v", err)
	}
	if err := f.remove("work.example.org"); err != nil {
		t.Fatal(err)
	}
	if got := alive(); len(got) != 1 || got[0] != "" {
		t.Fatalf("после «Убрать»: %v", got)
	}
	if err := f.remove(""); err == nil {
		t.Fatal("главную убрали")
	}
	last := seen[len(seen)-1]
	if len(last) != 1 || !last[0].Main() {
		t.Fatalf("окно не узнало состав: %+v", last)
	}
}

// Память идёт в Сёму своей папки; без назначения — в главную;
// назначенная, но не подключённая — ошибка с её именем, а не главная.
func TestFleetRoutesMemoryByFolder(t *testing.T) {
	f, _ := testFleet(t)
	_, _ = f.add("sema.local:8765", "1", "")
	_, _ = f.add("https://work.example.org", "2", "")
	var folders map[string]string
	f.onFolders = func(m map[string]string) { folders = m }
	if err := f.setFolder("/repo/work", "work.example.org"); err != nil {
		t.Fatal(err)
	}
	if err := f.setFolder("/repo/gone", "gone.example.org"); err != nil {
		t.Fatal(err)
	}
	if folders["/repo/work"] != "work.example.org" {
		t.Fatalf("окно не узнало назначения: %v", folders)
	}
	call := func(path string) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := f.Call(ctx, "память.memory_remember", map[string]any{"path": path, "text": "x"})
		return err
	}
	// провода не звонят, поэтому ответ — «нет связи», но от нужной Сёмы
	if err := call("/repo/work/sub"); !errors.Is(err, semalink.ErrNoLink) || !strings.Contains(err.Error(), "work.example.org") {
		t.Fatalf("папка work ушла не туда: %v", err)
	}
	if err := call("/repo/other"); !errors.Is(err, semalink.ErrNoLink) || strings.Contains(err.Error(), "«") {
		t.Fatalf("папка без назначения ушла не в главную: %v", err)
	}
	if err := call("/repo/gone/x"); err == nil || errors.Is(err, semalink.ErrNoLink) || !strings.Contains(err.Error(), "gone.example.org") {
		t.Fatalf("неподключённая Сёма подменена главной: %v", err)
	}
	_ = f.setFolder("/repo/work", "")
	if err := call("/repo/work/sub"); strings.Contains(err.Error(), "work.example.org") {
		t.Fatalf("снятое назначение осталось: %v", err)
	}
}

// Адрес провода главной из файла службы сильнее sema.json: старая служба
// с -link работает как раньше.
func TestFleetLinkFlagWins(t *testing.T) {
	f, _ := testFleet(t)
	_, _ = f.add("sema.local:8765", "1", "")
	f.linkFlag = "192.0.2.10:8766"
	for _, s := range f.list() {
		if s.Main() && s.Link != "192.0.2.10:8766" {
			t.Fatalf("флаг -link не главнее: %s", s.Link)
		}
	}
}
