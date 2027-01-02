package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/lsp"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func defaultMemoryTestFleet(t *testing.T) (*fleet, semas.Sema) {
	t.Helper()
	f := newFleet(t.TempDir(), "")
	local := semas.Sema{Key: "desk", Conf: semas.Conf{Link: "127.0.0.1:8766", Addr: "http://127.0.0.1:8766"},
		ID: semalink.Identity{Name: "Mac-Desktop", Root: "local-root", Cert: "local-cert", Key: "local-key"}}
	local.Dir = filepath.Join(f.home, "semas", local.Key)
	if err := semalink.Save(local.Dir, local.ID); err != nil {
		t.Fatal(err)
	}
	if err := semas.SaveConf(local.Dir, local.Conf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.home, "local-first"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := setDefaultMemory(f.home, profileID(local)); err != nil {
		t.Fatal(err)
	}
	return f, local
}

func TestDefaultMemoryRequiresExplicitCanonicalProject(t *testing.T) {
	f, local := defaultMemoryTestFleet(t)
	root := codeTestRepo(t, filepath.Join(t.TempDir(), "parent"))
	key := profileID(local)
	if _, err := assignDefaultMemoryFolder(f.home, root); err != nil {
		t.Fatal(err)
	}
	child := codeTestRepo(t, filepath.Join(root, "nested"))
	alias := filepath.Join(filepath.Dir(root), "link")
	if err := os.Symlink(child, alias); err != nil {
		t.Fatal(err)
	}
	for _, client := range []string{"Codex", "pi-mcp-adapter"} {
		repo := memoryCallRoot(f, alias, client)
		got, canonical, err := f.memoryRoute(repo, client)
		if got != key || canonical != child || !errors.Is(err, errDefaultMemoryNeedsFolder) {
			t.Fatalf("вложенный репозиторий не должен наследовать: %q %q %v", got, canonical, err)
		}
	}
	if _, err := assignDefaultMemoryFolder(f.home, alias); err != nil {
		t.Fatal(err)
	}
	if got, path, err := f.memoryRoute(alias, "Pi"); got != key || path != child || err != nil {
		t.Fatalf("не применилось назначение канонической папки: %q %q %v", got, path, err)
	}
	if err := semas.SetFolder(f.home, child, "remote"); err != nil {
		t.Fatal(err)
	}
	if got, path, err := f.memoryRoute(child, "Codex"); got != "remote" || path != "" || err != nil {
		t.Fatalf("не сохранён явный маршрут: %q %q %v", got, path, err)
	}
	if _, err := assignDefaultMemoryFolder(f.home, child); err == nil {
		t.Fatal("назначение по умолчанию затёрло явный маршрут")
	}
	if err := semas.SetFolder(f.home, child, noCodeMemory); err != nil {
		t.Fatal(err)
	}
	if got, _, err := f.memoryRoute(alias, "Pi"); got != noCodeMemory || err != nil {
		t.Fatalf("выключение не применилось через ссылку: %q %v", got, err)
	}
}

func TestDefaultMemoryToolsAndNotesWaitForOwner(t *testing.T) {
	f, _ := defaultMemoryTestFleet(t)
	root := codeTestRepo(t, filepath.Join(t.TempDir(), "project"))
	srv := &server{sema: f, tools: memoryTools(f)}
	for _, client := range []string{"Codex", "pi-mcp-adapter"} {
		out := call(t, srvWith(srv, &session{client: client}), "memory_session_start", map[string]any{"path": root})
		if !strings.Contains(out, root) || !strings.Contains(out, "-code-memory-folder") {
			t.Fatalf("нет запроса владельцу для %s: %q", client, out)
		}
		params, _ := json.Marshal(map[string]string{"path": root, "client": client, "text": "заметка"})
		reply := srv.handle(request{Method: "memory/note", Params: params}, nil)
		if result, ok := reply.Result.(map[string]any); !ok || result["skipped"] == nil {
			t.Fatalf("заметка не пропущена: %+v", reply)
		}
		c := lsp.Card{Text: "Карточка"}
		srv.attachKnowledge(&c, filepath.Join(root, "main.go"), client)
		if c.WithKnowledge || !strings.Contains(c.Text, "ещё не назначена") {
			t.Fatalf("карточка получила память проекта без назначения: %q", c.Text)
		}
	}
	if _, err := f.Call(context.Background(), "память.memory_session_start", map[string]any{"path": root, "client": "Claude Code"}); !errors.Is(err, errMemoryOff) {
		t.Fatalf("изменился режим другого клиента: %v", err)
	}
}

func TestDefaultMemoryRejectsRepointedWireAndReportsMissingAreas(t *testing.T) {
	f, local := defaultMemoryTestFleet(t)
	root, err := assignDefaultMemoryFolder(f.home, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	remote := local
	remote.Conf = semas.Conf{Link: "example.test:8766", Addr: "https://example.test"}
	f.wires[remote.Key] = &wire{s: remote, conn: semalink.New(remote.ID, "", nil, "resident", "test", nil)}
	if _, err := f.Call(context.Background(), "память.memory_recall", map[string]any{"path": root, "client": "Pi"}); err == nil || !strings.Contains(err.Error(), "локальным") {
		t.Fatalf("удалённый провод не был отклонён: %v", err)
	}
	srv := &server{sema: f}
	for _, reply := range []string{"Контекст проекта", noMemoryAreas + " — выдать можно на экране «Память»."} {
		text, err, handled := srv.reportDefaultMemoryStart(root, "Codex", reply, nil, true)
		if err != nil || !handled || (reply == "Контекст проекта" && text != reply) ||
			(reply != "Контекст проекта" && (!strings.Contains(text, root) || !strings.Contains(text, "Области и доступ"))) {
			t.Fatalf("неожиданный старт сессии: %q %v %v", text, err, handled)
		}
	}
	text, _, _ := srv.reportDefaultMemoryStart(root, "Codex", noMemoryAreas+" — повтор", nil, true)
	if text != "" {
		t.Fatalf("повторное уведомление не подавлено: %q", text)
	}
}
