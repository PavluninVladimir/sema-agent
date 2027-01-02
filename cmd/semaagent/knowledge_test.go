package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/lsp"
)

// fakeSema — провод к Сёме для проверок: отвечает тем, что положили, или
// медлит, или рвётся.
type fakeSema struct {
	text  string
	err   error
	delay time.Duration
	got   map[string]any
	calls int
}

func (f *fakeSema) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	f.calls++
	if m, ok := params.(map[string]any); ok {
		f.got = m
		f.got["_method"] = method
	}
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(f.delay):
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	raw, _ := json.Marshal(map[string]any{"text": f.text})
	return raw, nil
}

// Карточка приходит с приложением из памяти: раздел «Что здесь известно»,
// одним запросом со всеми местами карточки, и считается как карточка с
// приложением.
func TestCardCarriesKnowledge(t *testing.T) {
	sema := &fakeSema{text: "Что известно про inbox.go:\n- [урок] тут нельзя резать по байтам\n"}
	s := &server{sema: sema}
	// репозиторий — по метке корня: файл лежит в server/internal/api
	root := filepath.Join(t.TempDir(), "server")
	file := filepath.Join(root, "internal", "api", "inbox.go")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(root, "go.mod"), file} {
		if err := os.WriteFile(f, []byte("module x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := lsp.Card{Tier: lsp.TierLSP, Text: "inbox.go — 10 строк\n", Symbols: []string{"buildInbox", "inboxRows"}}
	s.attachKnowledge(&c, file, "Claude Code")
	if !c.WithKnowledge {
		t.Fatal("карточка с приложением не помечена")
	}
	if !strings.Contains(c.Text, knowledgeTitle) || !strings.Contains(c.Text, "нельзя резать по байтам") {
		t.Fatalf("приложения нет в карточке:\n%s", c.Text)
	}
	if sema.calls != 1 {
		t.Fatalf("запросов к памяти %d, ждали один на карточку", sema.calls)
	}
	if sema.got["_method"] != "память.code_knowledge" || sema.got["client"] != "Claude Code" {
		t.Fatalf("не тот вызов: %+v", sema.got)
	}
	places, _ := sema.got["places"].([]placeArg)
	if len(places) != 4 { // папка, файл, два символа
		t.Fatalf("мест в запросе %d: %+v", len(places), places)
	}
	if places[0].Dir != "internal/api" || places[1].File != "internal/api/inbox.go" || places[2].Symbol != "buildInbox" {
		t.Fatalf("места не те: %+v", places)
	}
	if sema.got["repo"] != "server" {
		t.Fatalf("репозиторий не от git-корня: %v", sema.got["repo"])
	}
}

// Провод оборван — карточка приходит сразу, с пометкой, а не через
// таймаут; память не отвечает — пометка по сроку, а не ожидание.
func TestCardWithoutSemaIsImmediate(t *testing.T) {
	c := lsp.Card{Tier: lsp.TierLSP, Text: "x\n"}
	s := &server{sema: &fakeSema{err: semalink.ErrNoLink}}
	start := time.Now()
	s.attachKnowledge(&c, "/tmp/x.go", "Codex")
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("карточка ждала оборванный провод")
	}
	if c.WithKnowledge || !strings.Contains(c.Text, "память недоступна") {
		t.Fatalf("пометки про связь нет:\n%s", c.Text)
	}

	slow := &server{sema: &fakeSema{text: "поздно", delay: 5 * time.Second}, knowledgeWait: 150 * time.Millisecond}
	c = lsp.Card{Tier: lsp.TierLSP, Text: "x\n"}
	start = time.Now()
	slow.attachKnowledge(&c, "/tmp/x.go", "Codex")
	if d := time.Since(start); d > time.Second {
		t.Fatalf("карточка ждала память %s при сроке 150 мс", d)
	}
	if c.WithKnowledge || !strings.Contains(c.Text, "не ответил за") {
		t.Fatalf("пометки про срок нет:\n%s", c.Text)
	}

	// без провода вовсе — тоже пометка, и Сёму никто не спрашивает
	c = lsp.Card{Tier: lsp.TierLSP, Text: "x\n"}
	(&server{}).attachKnowledge(&c, "/tmp/x.go", "Codex")
	if !strings.Contains(c.Text, "без связи с Сёмой") {
		t.Fatalf("пометки нет:\n%s", c.Text)
	}
	// области не выданы — адрес экрана, где выдать
	c = lsp.Card{Tier: lsp.TierLSP, Text: "x\n"}
	(&server{sema: &fakeSema{text: "Области памяти этому агенту в этой папке не выданы: выдать можно на экране «Память» (memory)."}}).attachKnowledge(&c, "/tmp/x.go", "Codex")
	if c.WithKnowledge || !strings.Contains(c.Text, "не выданы") || !strings.Contains(c.Text, "memory") {
		t.Fatalf("пометки про области нет:\n%s", c.Text)
	}
	// Сёма спрашивает карточку сама (клиента нет) — приложения не надо
	c = lsp.Card{Tier: lsp.TierLSP, Text: "x\n"}
	own := &fakeSema{text: "лишнее"}
	(&server{sema: own}).attachKnowledge(&c, "/tmp/x.go", "")
	if own.calls != 0 || strings.Contains(c.Text, knowledgeTitle) {
		t.Fatal("карточку для Сёмы снабдили приложением из её же памяти")
	}
	_ = errors.New
}

// Отказ «область не выдана» — решение человека: в журнал одной строкой
// (с кнопкой «Выдать области памяти» в Sema Desk), уровнем «внимание», и
// Сёма не спрашивается на каждом старте сессии.
func TestPrinciplesRefusedOnceQuietly(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"server/.git", "server/internal/api"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(root, "server", "internal", "api", "ui.go"), []byte("package api\n"), 0o644)
	text := "# CLAUDE.md\n\n**Server-driven UI.** `server/internal/api/ui.go` описывает DSL экранов.\n"
	if err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(parsePrinciples(text, umbrellaResolver(root))) == 0 {
		t.Fatal("образец не даёт принципов — тест ничего не проверил бы")
	}
	sema := &fakeSema{err: errors.New(`область памяти "код" не выдана — выдать можно на экране «Память»`)}
	s := &server{sema: sema}
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	file := filepath.Join(root, "CLAUDE.md")
	s.sendPrinciples(root, file, "Claude Code")
	s.sendPrinciples(root, file, "Claude Code")
	lines := strings.Count(buf.String(), "не отправлены")
	if lines != 1 || strings.Contains(buf.String(), "не дошли") {
		t.Fatalf("отказ записан не одной строкой:\n%s", buf.String())
	}
	line := strings.TrimSpace(buf.String())
	line = line[strings.Index(line, "принципы"):]
	if sec, lvl := desk.Classify(line); sec != desk.SectionMemory || lvl != desk.LevelWarn {
		t.Fatalf("отказ в журнале как %s/%s, ждали память/внимание", sec, lvl)
	}
	if desk.FixFor(line) == nil {
		t.Fatal("у строки нет кнопки «Выдать области памяти»")
	}
	before := sema.calls
	s.principlesMaybe(root, "Claude Code", "Claude Code")
	time.Sleep(50 * time.Millisecond)
	if sema.calls != before {
		t.Fatal("после отказа Сёма спрошена снова на следующем старте сессии")
	}
}
