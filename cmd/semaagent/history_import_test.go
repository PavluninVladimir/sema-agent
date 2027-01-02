package main

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestHistoryImportFiltersRolesAndCredentials(t *testing.T) {
	codex, ok := decodeHistorySession([]byte(`{"type":"session_meta","payload":{"id":"codex-fixture","cwd":"/repo"}}`), "Codex")
	if !ok || codex.Model != "unknown" {
		t.Fatalf("неизвестная модель = %+v", codex)
	}
	pi, ok := decodeHistorySession([]byte(`{"type":"session","id":"pi-fixture","cwd":"/repo"}`), "Pi")
	if !ok || pi.Agent != "Pi" {
		t.Fatalf("сессия Pi = %+v", pi)
	}
	for _, test := range []struct {
		session         historySession
		raw, role, text string
	}{
		{codex, `{"type":"event_msg","payload":{"type":"user_message","message":"Проверь тесты"}}`, "user", "Проверь тесты"},
		{codex, `{"type":"event_msg","payload":{"type":"agent_message","phase":"final_answer","message":"Тесты прошли"}}`, "assistant", "Тесты прошли"},
		{codex, `{"type":"event_msg","payload":{"type":"agent_message","phase":"commentary","message":"Внутреннее"}}`, "", ""},
		{codex, `{"type":"event_msg","payload":{"type":"user_message","message":"<environment_context>Путь</environment_context>"}}`, "", ""},
		{codex, `{"type":"event_msg","payload":{"type":"user_message","message":"password=SyntheticCredential"}}`, "", ""},
		{codex, `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"private"}}`, "action", "exec_command · запрошено"},
		{codex, `{"type":"event_msg","payload":{"type":"exec_command_end","exit_code":1,"aggregated_output":"private"}}`, "action", "exec_command · ошибка"},
		{pi, `{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","text":"private"},{"type":"text","text":"Готово"}]}}`, "assistant", "Готово"},
		{pi, `{"type":"message","message":{"role":"toolResult","toolName":"bash","isError":false,"content":[{"type":"text","text":"private result"}]}}`, "action", "bash · выполнено"},
		{pi, `{"type":"message","message":{"role":"system","content":"private"}}`, "", ""},
		{pi, `{"type":"message","message":{"role":"user","content":"-----BEGIN OPENSSH PRIVATE KEY-----\nfixture"}}`, "", ""},
	} {
		message, ok := decodeHistoryMessage([]byte(test.raw), test.session, 123)
		if ok != (test.role != "") || message.Role != test.role || message.Text != test.text {
			t.Fatalf("неправильно разобрана тестовая запись: %+v %v", message, ok)
		}
		if ok {
			replay, _ := decodeHistoryMessage([]byte(test.raw), test.session, 123)
			if replay.ID == "" || replay.ID != message.ID {
				t.Fatal("идентификатор изменился при повторном импорте")
			}
		}
	}
}

func TestHistoryConsentRespectsNarrowerFolderAndRouteChange(t *testing.T) {
	f, local := defaultMemoryTestFleet(t)
	parent := codeTestRepo(t, t.TempDir())
	child := filepath.Join(parent, "narrow")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	enabled := true
	primary := profileID(local)
	if err := semas.SetFolderHistory(f.home, parent, primary, &enabled); err != nil {
		t.Fatal(err)
	}
	settings, err := semas.ReadFolderSettings(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if path, _, profile, ok := configuredHistoryTarget(settings, child); !ok || path != parent || profile != primary {
		t.Fatal("импорт из подпапки не нашёл явное согласие репозитория")
	}
	if err := semas.SetFolder(f.home, child, noCodeMemory); err != nil {
		t.Fatal(err)
	}
	settings, err = semas.ReadFolderSettings(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := configuredHistoryTarget(settings, child); ok {
		t.Fatal("импорт обошёл назначение подпапки")
	}
	if err := semas.SetFolder(f.home, parent, noCodeMemory); err != nil {
		t.Fatal(err)
	}
	if err := semas.SetFolder(f.home, parent, primary); err != nil {
		t.Fatal(err)
	}
	settings, err = semas.ReadFolderSettings(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := configuredHistoryTarget(settings, parent); ok {
		t.Fatal("прежнее согласие вернулось вместе с прежним назначением")
	}
}

func TestHistoryReaderLeavesIncompleteRecordAtItsOriginalOffset(t *testing.T) {
	input := "first\n" + strings.Repeat("x", historyLineLimit+1) + "\npartial"
	reader := historyReader{Reader: bufio.NewReader(strings.NewReader(input))}
	line, offset, err := reader.next()
	if err != nil || string(line) != "first\n" || offset != 0 {
		t.Fatal("не прочитана первая запись")
	}
	line, offset, err = reader.next()
	if err != nil || line != nil || offset != int64(len("first\n")) {
		t.Fatal("длинная запись не пропущена целиком")
	}
	line, offset, err = reader.next()
	if !errors.Is(err, io.EOF) || line != nil || offset != reader.offset || offset != int64(len(input)-len("partial")) {
		t.Fatal("незаконченная запись ошибочно обработана")
	}
}
