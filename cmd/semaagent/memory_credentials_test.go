package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureCredential = "fixture-value-only"

func TestMemoryCredentialRecognizesCredentialForms(t *testing.T) {
	for name, input := range map[string]string{
		"dotenv":       "DATABASE_PASSWORD=" + fixtureCredential,
		"json":         `{"client_secret":"` + fixtureCredential + `"}`,
		"shell flag":   "program --password " + fixtureCredential,
		"russian":      "Пароль от проекта — " + fixtureCredential,
		"marked block": "Пароль:\n```\n" + fixtureCredential + "\n```",
		"uri":          "postgresql://fixture:" + fixtureCredential + "@example.test/db",
		"bearer":       "Authorization: Bearer " + fixtureCredential,
		"private key":  "-----BEGIN OPENSSH PRIVATE KEY-----\n" + fixtureCredential,
		"wireguard":    strings.Repeat("A", 43) + "=",
		"hotspots ru":  "Пароли для хотспотов:\n- тестовая сеть: " + fixtureCredential,
		"hotspots en":  "Passwords:\n- test hotspot: " + fixtureCredential,
		"markdown":     "**Пароль**: " + fixtureCredential,
		"heading":      "## Список паролей Wi-Fi\n\n- test hotspot: " + fixtureCredential,
		"private-key":  "private-key: " + fixtureCredential,
		"token":        "examine " + "ghp_" + strings.Repeat("X", 35),
	} {
		t.Run(name, func(t *testing.T) {
			if !containsMemoryCredential(input) {
				t.Fatal("synthetic credential was not detected")
			}
		})
	}
	for _, input := range []string{
		"Секреты проекта хранятся на Mac.",
		"Используйте ключ SSH из хранилища проекта.",
		"Сменили пароль в тестовой среде.",
		"Имя переменной DATABASE_PASSWORD задокументировано.",
		"go test ./...",
	} {
		if containsMemoryCredential(input) {
			t.Fatal("ordinary note was denied")
		}
	}
}

func TestCodexAndPiCannotSubmitCredentialsToMemory(t *testing.T) {
	for _, client := range []string{"Codex", "Pi"} {
		t.Run(client, func(t *testing.T) {
			wire := &echoCaller{}
			srv := &server{sema: wire, tools: memoryTools(wire)}
			sess := &session{client: client}
			for method, args := range map[string]map[string]any{
				"memory_remember":      {"text": "Пароль от формы: " + fixtureCredential},
				"memory_session_end":   {"summary": "Проверка формы", "observations": []string{"API_TOKEN=" + fixtureCredential}},
				"memory_session_start": {"hint": "password: " + fixtureCredential},
			} {
				got := call(t, srvWith(srv, sess), method, args)
				if got != projectVaultNotice || wire.args != nil {
					t.Fatalf("%s was not blocked before reaching the wire", method)
				}
			}
			raw, _ := json.Marshal(map[string]string{"text": "API_TOKEN=" + fixtureCredential})
			reply := srv.handle(request{Method: "memory/note", Params: raw}, sess)
			if reply.Error == nil || reply.Error.Message != projectVaultNotice || wire.args != nil {
				t.Fatal("local note escaped the guard")
			}

			got := call(t, srvWith(srv, sess), "memory_remember", map[string]any{"text": "Проверили форму и сохранили пароль в хранилище проекта."})
			if got != "ладно" || wire.args == nil || wire.args["client"] != client {
				t.Fatal("ordinary memory write did not retain the client and route")
			}
		})
	}
}

func TestCredentialGuardCoversDirectMemoryCallsAndUnclippedNotes(t *testing.T) {
	wire := &echoCaller{}
	err := memoryNote(wire, t.TempDir(), "Pi", "password="+fixtureCredential, hookWait)
	if !errors.Is(err, errMemoryCredential) || wire.args != nil {
		t.Fatal("direct memory writer did not enforce the guard")
	}
	sensitive := strings.Repeat("x", 1600) + "\nПароль: " + fixtureCredential
	for _, event := range []hookEvent{
		{Prompt: sensitive},
		{LastAssistant: sensitive},
	} {
		if noteText("note", "Codex", event) != "" {
			t.Fatal("Codex note reached memory preparation")
		}
	}
	if noteText("note", "pi", hookEvent{LastAssistant: sensitive}) != "" {
		t.Fatal("Pi note reached memory preparation")
	}
	transcript := filepath.Join(t.TempDir(), "synthetic-transcript.jsonl")
	record, err := json.Marshal(map[string]any{
		"type": "assistant", "message": map[string]string{"content": sensitive},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, record, 0600); err != nil {
		t.Fatal(err)
	}
	if noteText("note", "Claude Code", hookEvent{TranscriptPath: transcript}) != "" ||
		noteText("subagent-note", "Claude Code", hookEvent{AgentTranscript: transcript}) != "" {
		t.Fatal("transcript note reached memory preparation")
	}
	if noteText("subagent-note", "Codex", hookEvent{LastAssistant: sensitive}) != "" {
		t.Fatal("subagent note reached memory preparation")
	}
}
