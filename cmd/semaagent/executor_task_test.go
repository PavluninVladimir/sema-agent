package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

type taskWire struct {
	method string
	args   map[string]any
}

func (w *taskWire) Call(_ context.Context, m string, v any) (json.RawMessage, error) {
	w.method = m
	w.args = v.(map[string]any)
	return json.RawMessage(`{"id":1,"revision":1,"state":"executor_ready","run":false}`), nil
}
func TestExecutorSession(t *testing.T) {
	for _, client := range []string{"Pi", "Claude Code", "Qwen Code", "Codex", "Cursor", "Gemini CLI", "OpenCode"} {
		t.Run(client, func(t *testing.T) {
			w := &taskWire{}
			srv := &server{tools: []tool{executorTool(w)}}
			sess := &session{}
			srv.handle(request{Method: "initialize", Params: json.RawMessage(fmt.Sprintf(`{"clientInfo":{"name":%q}}`, client))}, sess)
			if w.method != "" {
				t.Fatal("автозапуск")
			}
			raw := withWorkRoot([]byte(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"executor_task","arguments":{"operation":"status","path":"/other/project","client":"wrong","id":1}}}`))
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Fatal(err)
			}
			res := srv.handle(req, sess)
			dir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if res.Error != nil || w.method != "поручения.v1" || w.args["client"] != client || w.args["path"] != dir || !strings.Contains(fmt.Sprint(res.Result), "executor_ready") {
				t.Fatalf("%v %v", w, res)
			}
		})
	}
	for _, role := range []Role{RoleGateway, "unexpected"} {
		allow, _ := allowedForRole(role, []string{canExecutor})
		if len(allow) > 0 {
			t.Fatal(role)
		}
	}
	if !hasCap(capabilitiesFor(RoleResident), canExecutor) {
		t.Fatal("станция не объявила возможность")
	}
}

func TestExecutorExistingMemoryIdentity(t *testing.T) {
	for _, who := range []string{"pi", "qwen-code", "some-other"} {
		c := &echoCaller{}
		srv := &server{tools: memoryTools(c)}
		sess := &session{}
		srv.handle(request{Method: "initialize", Params: json.RawMessage(fmt.Sprintf(`{"clientInfo":{"name":%q}}`, who))}, sess)
		call(t, srvWith(srv, sess), "memory_recall", map[string]any{"client": "Codex", "path": t.TempDir(), "query": "test"})
		if c.args["client"] != who {
			t.Fatal("изменилось имя потребителя памяти", c.args)
		}
	}
}

func TestExecutorUnknownDenied(t *testing.T) {
	wire := &taskWire{}
	srv := &server{tools: []tool{executorTool(wire)}}
	for _, name := range []string{"not-claude", "not-codex", "api", "other"} {
		sess := &session{}
		srv.handle(request{Method: "initialize", Params: json.RawMessage(fmt.Sprintf(`{"clientInfo":{"name":%q}}`, name))}, sess)
		call(t, srvWith(srv, sess), "executor_task", map[string]any{"client": "Pi", "path": t.TempDir(), "operation": "status", "id": 1})
		if wire.method != "" || sess.client != name {
			t.Fatalf("незнакомый клиент получил доступ %q", name)
		}
	}
}
