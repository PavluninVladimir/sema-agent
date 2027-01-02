package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestMemoryRequestsRestoreAndDecide(t *testing.T) {
	f, local := defaultMemoryTestFleet(t)
	root := t.TempDir()
	path, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	stale := t.TempDir()
	assigned := t.TempDir()
	if err := semas.SetFolder(f.home, assigned, profileID(local)); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "missing")
	file := filepath.Join(root, "file.go")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	refusal := func(at time.Time, client, path string) string {
		return fmt.Sprintf("%s память: memory_recall от «%s» в %s — отказ: память Сёмы не ответила: папке ещё не назначена локальная память\n",
			at.Format("2006/01/02 15:04:05"), client, path)
	}
	body := refusal(now, "Codex", root) + refusal(now.Add(-time.Hour), "Codex", root) +
		refusal(now.Add(-25*time.Hour), "Codex", stale) + refusal(now, "Pi", assigned) +
		refusal(now, "Codex", missing) + refusal(now, "Codex", file) + refusal(now, "Claude Code", root)
	if err := os.WriteFile(filepath.Join(f.home, "agent.log"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	tray := desk.New(f.home, nil, nil)
	r := newMemoryRequests(f, tray)
	if len(r.visible) != 1 || r.visible[0].Path != path || r.visible[0].Client != "Codex" {
		t.Fatalf("восстановленные запросы = %+v", r.visible)
	}
	id := r.visible[0].ID
	if err := r.decide(id, "assign"); err != nil {
		t.Fatal(err)
	}
	if len(r.visible) != 1 || semas.Route(semas.LoadFolders(f.home), path) != "" {
		t.Fatal("назначение должно дождаться выбора владельца")
	}
	if err := r.decide(id, "deny"); err != nil {
		t.Fatal(err)
	}
	r = newMemoryRequests(f, tray)
	if len(r.visible) != 0 {
		t.Fatalf("отклонённый запрос вернулся: %+v", r.visible)
	}

	f.memoryRequests = r
	for range 2 {
		_, err := f.Call(context.Background(), "память.memory_recall", map[string]any{"path": root, "client": "Pi"})
		if !errors.Is(err, errDefaultMemoryNeedsFolder) {
			t.Fatalf("ошибка чтения = %v", err)
		}
	}
	if len(r.visible) != 1 || r.visible[0].Path != path || r.visible[0].Client != "pi" {
		t.Fatalf("новый запрос = %+v", r.visible)
	}
	if err := semas.SetFolder(f.home, path, profileID(local)); err != nil {
		t.Fatal(err)
	}
	if err := r.decide(r.visible[0].ID, "assign"); err == nil || len(r.visible) != 0 {
		t.Fatalf("выполненный запрос остался виден: %+v, %v", r.visible, err)
	}
}
