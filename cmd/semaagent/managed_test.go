package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestManagedBinding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("проверяются права Unix")
	}
	home, work, tools := t.TempDir(), t.TempDir(), t.TempDir()
	s := semas.Sema{Dir: home, ID: semalink.Identity{Root: "test-root"}}
	file := filepath.Join(home, "executors.json")
	cli := filepath.Join(tools, "cli")
	body := []byte("#!/bin/sh\nexit 1\n")
	if err := os.WriteFile(cli, body, 0700); err != nil {
		t.Fatal(err)
	}
	p := managedProfile{Label: "Демо", Client: "Pi", Model: "demo", Adapter: "pi", Folder: work, Executable: cli, SHA256: fmt.Sprintf("%x", sha256.Sum256(body)), MaxTurns: 3, TimeoutSeconds: 30}
	configure := func(profile managedProfile) {
		raw, _ := json.Marshal(managedConfig{1, fmt.Sprintf("%x", sha256.Sum256([]byte("test-root"))), []managedProfile{profile}})
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	configure(p)
	profiles := managedProfiles(s)
	if len(profiles) != 1 {
		t.Fatal("не принят корректный профиль")
	}
	if a, _ := allowedForRole(RoleGateway, []string{canManaged}); len(a) != 0 {
		t.Fatal("шлюз получил запуск")
	}
	s.ID.Root = "another"
	if len(managedProfiles(s)) != 0 {
		t.Fatal("подмена Сёмы")
	}
	s.ID.Root = "test-root"
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if len(managedProfiles(s)) != 0 {
		t.Fatal("небезопасный доступ")
	}
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		bad := p
		switch i {
		case 0:
			bad.Folder = tools
		case 1:
			bad.Executable = "pi"
		case 2:
			bad.Client = "Qwen Code"
		case 3:
			bad.MaxTurns = 0
		case 4:
			bad.SHA256 = "unverified"
		}
		configure(bad)
		if len(managedProfiles(s)) != 0 || profiles[0].allowed(true) {
			t.Fatalf("небезопасный профиль %d", i)
		}
	}
	configure(p)
	if err := os.WriteFile(cli, []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	if profiles[0].allowed(true) {
		t.Fatal("программа заменена")
	}
}

func TestManagedResponses(t *testing.T) {
	id := newThread()
	if !threadPattern.MatchString(id) {
		t.Fatal(id)
	}
	for _, a := range []string{"pi", "codex", "claude", "qwen"} {
		p := managedProfile{Adapter: a, Model: "demo"}
		args := p.arguments(id, true)
		if !slices.Contains(args, id) || !slices.Contains(args, "demo") || slices.Contains(args, "--last") || slices.Contains(args, "--continue") {
			t.Fatal(args)
		}
	}
	for _, tc := range []struct{ a, b string }{
		{"codex", `{"type":"turn.failed"}`},
		{"claude", `{"type":"result","subtype":"success","session_id":"x","permission_denials":[{}],"result":"foo"}`},
		{"qwen", `[{"type":"result","subtype":"success","terminal_reason":"error","result":"foo"}]`},
		{"stdio-v1", `{"thread":"x","report":{},"run":"true"}`},
	} {
		if _, b := decodeManaged(tc.a, []byte(tc.b), id); b != nil {
			t.Fatal(tc.a)
		}
	}
	if runtime.GOOS != "windows" {
		home, _ := filepath.EvalSymlinks(t.TempDir())
		p := managedProfile{home: home, Folder: home, Executable: "/bin/false", Adapter: "stdio-v1"}
		if r := p.execute(context.Background(), managedJob{ID: 5, Turns: 2}); r.Outcome != "pause" {
			t.Fatal("нет истории, начат новый сеанс")
		}
	}
	var b limitedReply
	if _, e := b.Write(make([]byte, 1<<20+1)); e == nil || !b.overflow || b.Len() != 0 {
		t.Fatal("предел ответа")
	}
}
