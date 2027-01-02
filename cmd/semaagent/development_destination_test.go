package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestStudioShowsDestinationAndAppliesLocalFirst(t *testing.T) {
	home := t.TempDir()
	root := codeTestRepo(t, filepath.Join(t.TempDir(), "project"))
	d := newStudio(home, nil)
	station := semas.Sema{Key: "work.example", ID: semalink.Identity{
		Name: "dev-agent", Root: "fixture-root", Cert: "fixture-cert", Key: "fixture-key",
	}}
	dir := filepath.Join(home, "semas", station.Key)
	if err := semalink.Save(dir, station.ID); err != nil {
		t.Fatal(err)
	}
	if err := semas.SaveConf(dir, semas.Conf{Link: "work.example:8766"}); err != nil {
		t.Fatal(err)
	}
	if err := semas.SetFolder(home, root, profileID(station)); err != nil {
		t.Fatal(err)
	}
	const read = "Чтение памяти · memory_recall"
	const code = "Чтение кода проекта · context"
	for _, tt := range []struct{ action, destination string }{
		{read, "Память: work.example"},
		{code, "На этом Mac — без передачи в память"},
	} {
		s, err := d.permissionScope("Codex", root, tt.action)
		if err != nil || s.Destination != tt.destination || s.Profile != profileID(station) {
			t.Fatalf("scope %q = %+v, %v", tt.action, s, err)
		}
	}
	prompts, actions := 0, 0
	d.ask = func(string) bool { prompts++; return false }
	tools := []tool{
		{Name: "context", Run: func(map[string]any) (string, error) { actions++; return "код", nil }},
		{Name: "memory_recall", Run: func(map[string]any) (string, error) { actions++; return "память", nil }},
	}
	d.guard(tools)
	args := map[string]any{"path": root}
	if _, err := tools[1].Run(args); err != nil || actions != 1 || prompts != 0 {
		t.Fatalf("default policy: %v, %d operations, %d prompts", err, actions, prompts)
	}
	if err := os.WriteFile(filepath.Join(home, "local-first"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := tools[0].Run(args); err != nil || actions != 2 || prompts != 0 {
		t.Fatalf("local code: %v, %d operations, %d prompts", err, actions, prompts)
	}
	if _, err := tools[1].Run(args); err == nil || actions != 2 || prompts != 1 {
		t.Fatalf("remote memory: %v, %d operations, %d prompts", err, actions, prompts)
	}
	if err := semas.SetFolder(home, root, noCodeMemory); err != nil {
		t.Fatal(err)
	}
	cfg := defaults()
	cfg.Ask = true
	if err := d.save("settings.json", cfg); err != nil {
		t.Fatal(err)
	}
	if d.needsPermission(true, root, read) {
		t.Fatal("disabled memory would generate a menu request")
	}
	scope, err := d.permissionScope("Codex", root, read)
	if err != nil || !strings.Contains(scope.Destination, "память отключена") {
		t.Fatalf("disabled memory destination: %+v, %v", scope, err)
	}
}
