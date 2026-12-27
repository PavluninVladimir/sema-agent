package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestDevelopmentPeer(t *testing.T) {
	home := os.Getenv("SEMA_WIRE_FIXTURE")
	if home == "" {
		t.Skip("стенд запускается из TestDevelopmentAgentWire")
	}
	phase := os.Getenv("SEMA_WIRE_PHASE")
	project := filepath.Join(home, "project")
	f := newFleet(home, "")
	f.build = func(s semas.Sema) *semalink.Conn {
		return semalink.New(s.ID, s.Link, []string{"память"}, "житель", "test", nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	links := map[string]string{}
	for _, s := range f.list() {
		links[s.Key] = fmt.Sprintf("%x", sha256.Sum256([]byte(s.ID.Root)))
		c := f.build(s)
		f.wires[s.Key] = &wire{s: s, conn: c}
		if phase == "desk" && s.Key == "" || (phase == "server" || phase == "pinned") && s.Key == "desk.test" {
			continue
		}
		go c.Run(ctx)
		for !c.Live() {
			if ctx.Err() != nil {
				t.Fatal("нет связи", s.Key)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := configureDevelopment(home, "", false, project, links["desk.test"], links[""]); err != nil {
		t.Fatal(err)
	}
	name := developmentFile(home, project, "Codex")
	if phase == "open" || phase == "end" {
		method, want := "memory_session_start", links["desk.test"]
		if phase == "end" {
			method, want = "memory_session_end", ""
		}
		if _, err := memoryCall(f, method, map[string]any{"client": "Codex", "path": project, "resume": true}); err != nil {
			t.Fatal(err)
		}
		s, err := f.development.read(name)
		if err != nil || s.Assigned != want || len(s.Pending) > 0 {
			t.Fatal("назначение сессии", err)
		}
		return
	}
	if phase == "pinned" {
		if err := memoryNote(f, project, "Codex", "session-note", time.Second); err != nil {
			t.Fatal(err)
		}
		s, err := f.development.read(name)
		if err != nil || len(s.Pending) != 1 || s.Pending[0].Source != links["desk.test"] {
			t.Fatal("сменился получатель", err)
		}
		return
	}
	if phase == "desk" || phase == "server" {
		text := "first-note"
		if phase == "server" {
			text = "second-note"
		}
		if err := memoryNote(f, project, "Codex", text, time.Second); err != nil {
			t.Fatal(err)
		}
	} else {
		s, err := f.development.read(name)
		if err != nil || len(s.Pending) != 1 {
			t.Fatal("нет очереди", err)
		}
		// Воспроизводим потерю квитанции источника после фиксации.
		if phase == "retry" {
			// Отзыв маршрута до повтора запрещает обе доставки.
			if err := f.setFolder(project, "other.test"); err != nil {
				t.Fatal(err)
			}
			f.drainDevelopment(ctx, name, &s)
			if s.Cursor != 0 || len(s.Pending) != 1 {
				t.Fatal("отозванное назначение")
			}
			if err := f.setFolder(project, s.Route); err != nil {
				t.Fatal(err)
			}
		}
		s.Pending[0].Processed = false
		f.drainDevelopment(ctx, name, &s)
		want := uint64(1)
		if phase == "catchup" {
			want = 2
		}
		if len(s.Pending) != 0 || s.Cursor != want {
			t.Fatal("нет подтверждения", s.Cursor)
		}

	}
}

func TestDevelopmentJournal(t *testing.T) {
	var j developmentJournal
	home := t.TempDir()
	name := developmentFile(home, "/project", "codex")
	s := developmentState{Path: "/project", Pending: []pendingNote{newPending("private-note", "desk")}}
	defer j.lock(name)()
	if err := j.save(name, &s); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(name)
	if err != nil || bytes.Contains(raw, []byte("private-note")) {
		t.Fatal("открытая запись", err)
	}
	var fresh developmentJournal
	got, err := fresh.read(name)
	if err != nil || got.Pending[0] != s.Pending[0] {
		t.Fatal("рестарт", err)
	}
	raw[len(raw)-1] ^= 1
	if err = os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = fresh.read(name); err == nil {
		t.Fatal("принята испорченная запись")
	}
}

func TestDevelopmentMalformedFolders(t *testing.T) {
	f := newFleet(t.TempDir(), "")
	if err := os.WriteFile(semas.FoldersPath(f.home), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Call(context.Background(), "память.note", map[string]any{"path": "/private"}); err == nil || err == errNoSema {
		t.Fatal("не остановились до маршрутизации", err)
	}
	if err := f.setFolder("/other", "desk.test"); err == nil {
		t.Fatal("повреждённые назначения перезаписаны")
	}
}
