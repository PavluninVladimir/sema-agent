package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutorCatalog(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"pi", "Pi"}, {"@mariozechner/pi-coding-agent", "Pi"}, {"claude-code", "Claude Code"}, {"qwen-code", "Qwen Code"}, {"QWEN", "Qwen Code"}, {"codex_cli_rs", "Codex"}, {"codex-mcp-client", "Codex"}, {"cursor", "Cursor"}, {"not-claude", "Другой клиент MCP"}, {"api", "Другой клиент MCP"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			sess := &session{}
			srv := &server{tools: []tool{executorCatalog(func(s string) (string, error) {
				if s == "qwen" {
					return "", os.ErrNotExist
				}
				return "/private/home/" + s, nil
			})}}
			srv.handle(request{Method: "initialize", Params: json.RawMessage(fmt.Sprintf(`{"clientInfo":{"name":%q}}`, tc.raw))}, sess)
			ls := srv.handle(request{Method: "tools/list"}, sess)
			if !strings.Contains(fmt.Sprint(ls.Result), "executor_capabilities") {
				t.Fatal("нет каталога")
			}
			raw := call(t, srvWith(srv, sess), "executor_capabilities", map[string]any{"client": "Codex"})
			var r struct {
				Version  int
				Adapters []executorInfo
			}
			if json.Unmarshal([]byte(raw), &r) != nil || r.Version != 1 || strings.Contains(raw, "/private/") {
				t.Fatal(raw)
			}
			n := 0
			for _, a := range r.Adapters {
				if a.Current {
					n++
					if a.Name != tc.want {
						t.Fatal(raw)
					}
				}
				if a.ManagedStart || a.ManagedAttach || a.AutoContinue || a.Name == "Qwen Code" && a.Detected {
					t.Fatal(raw)
				}
			}
			if n != 1 {
				t.Fatal(raw)
			}
		})
	}
}

func TestExecutorHookIsolation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "transcript")
	if err := os.WriteFile(p, []byte("{\"type\":\"assistant\",\"message\":{\"content\":\"private\"}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Pi", "Qwen Code", "Other"} {
		if strings.Contains(sessionStartText(name, ""), "ToolSearch") {
			t.Fatal(name)
		}
		for _, kind := range []string{"note", "subagent-note"} {
			if got := noteText(kind, name, hookEvent{TranscriptPath: p, AgentTranscript: p}); got != "" {
				t.Fatal(got)
			}
		}
		if got := noteText("note", name, hookEvent{LastAssistant: "готово"}); got != "Agent: готово" {
			t.Fatal(got)
		}
	}
}
