package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestOpenSpecLocalQueue(t *testing.T) {
	repo, err := openSpecRepo(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	member := filepath.Join(repo, "server")
	change := filepath.Join(repo, "openspec", "changes", "sample")
	for _, dir := range []string{member, change} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(change, "tasks.md")
	const original = "- [ ] 1.1 Первый\n- [ ] 1.2 Второй\n"
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(file, original)
	req := openSpecRequest{Repo: member, Profile: "local", Project: "tasks:personal@3", Task: "52"}
	call := func(req openSpecRequest, operation, session string) openSpecResponse {
		t.Helper()
		req.Operation = operation
		var res openSpecResponse
		if session == "" {
			var output bytes.Buffer
			data, _ := json.Marshal(req)
			if err := openSpecCLI(home, bytes.NewReader(data), &output); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(output.Bytes(), &res); err != nil {
				t.Fatal(err)
			}
			if res.Error != "" {
				t.Fatal(res.Error)
			}
		} else {
			var err error
			res, err = runOpenSpec(home, req, session)
			if err != nil {
				t.Fatal(err)
			}
		}
		return res
	}
	reject := func(request openSpecRequest, operation, session string) {
		t.Helper()
		request.Operation = operation
		if res, err := runOpenSpec(home, request, session); err == nil {
			t.Fatalf("операция %q разрешена: %+v", operation, res)
		}
	}
	items := call(req, "list", "").Items
	if len(items) != 2 || items[0].Status != "open" {
		t.Fatalf("список: %+v", items)
	}
	req.ID, req.Revision = items[0].ID, items[0].Revision
	reject(req, "approve", "codex")
	if res := call(req, "check", ""); res.Items[0].Status != "open" {
		t.Fatalf("проверка дала разрешение: %+v", res)
	}
	if res := call(req, "approve", ""); res.Items[0].Status != "queued" || res.Items[0].Task != req.Task {
		t.Fatalf("утверждение: %+v", res)
	}
	if res := call(req, "approve", ""); res.Items[0].Status != "queued" {
		t.Fatalf("повтор утверждения: %+v", res)
	}
	wrong := req
	wrong.Profile = "other"
	reject(wrong, "approve", "")
	reject(wrong, "claim", "codex")
	umbrella := req
	umbrella.Repo = repo
	if other := call(umbrella, "list", "").Items[0]; other.Status != "queued" {
		t.Fatalf("общий корень: %+v", other)
	}
	anonymous := openSpecRequest{Repo: repo}
	if res := call(anonymous, "status", "codex"); res.Profile != req.Profile || res.Project != req.Project {
		t.Fatalf("область поручения: %+v", res)
	}

	// The guarded cancellation must reject the opposite status even
	// when the revision still matches and the payload could stop a run.
	staleStop := req
	staleStop.ExpectedStatus, staleStop.Result = "running", "stopped"
	reject(staleStop, "cancel", "")
	if current := call(req, "list", "").Items[0]; current.Status != "queued" {
		t.Fatalf("guarded cancel changed queued item: %s", current.Status)
	}

	type claim struct {
		session string
		res     openSpecResponse
	}
	results := make(chan claim, 2)
	var group sync.WaitGroup
	for _, session := range []string{"codex", "other-codex"} {
		group.Go(func() {
			next := umbrella
			next.Operation, next.ID, next.Revision = "claim", "", ""
			res, err := runOpenSpec(home, next, session)
			if err != nil {
				t.Error(err)
			}
			results <- claim{session, res}
		})
	}
	group.Wait()
	close(results)
	var winner, loser claim
	for entry := range results {
		if entry.res.Run {
			winner = entry
		} else {
			loser = entry
		}
	}
	if winner.session == "" || loser.session == "" {
		t.Fatalf("выдача: победитель %+v, второй запрос %+v", winner, loser)
	}
	staleCancel := umbrella
	staleCancel.ExpectedStatus, staleCancel.Result = "queued", "stopped"
	reject(staleCancel, "cancel", "")
	if current := call(req, "list", "").Items[0]; current.Status != "running" {
		t.Fatalf("guarded cancel changed running item: %s", current.Status)
	}
	umbrella.Result, umbrella.Evidence, umbrella.Attempt = "Готово", "go test прошёл", winner.res.Items[0].Attempt
	reject(umbrella, "pass", loser.session)
	reject(umbrella, "cancel", "")
	if res := call(umbrella, "fail", winner.session); res.Items[0].CanAccept {
		t.Fatalf("приёмка неуспешного результата: %+v", res)
	}
	reject(umbrella, "accept", "")
	rework := umbrella
	rework.Result = "  Уточнить результаты проверки  "
	call(rework, "rework", "")
	if res := call(umbrella, "status", winner.session); res.Items[0].Feedback != "Уточнить результаты проверки" {
		t.Fatalf("замечание в выдаче списка: %+v", res)
	}
	second := call(umbrella, "claim", winner.session)
	if !second.Run || second.Items[0].Attempt == umbrella.Attempt || second.Items[0].Feedback != "Уточнить результаты проверки" {
		t.Fatalf("новая попытка: %+v", second)
	}
	reject(umbrella, "pass", winner.session)
	umbrella.Attempt = second.Items[0].Attempt
	if res := call(umbrella, "pass", winner.session); !res.Items[0].CanAccept {
		t.Fatalf("успешный отчёт: %+v", res)
	}
	write(filepath.Join(change, "proposal.md"), "## Why\nИная цель.\n")
	reject(umbrella, "accept", "")
	if !call(umbrella, "list", "").Items[0].Stale {
		t.Fatal("редакция не помечена устаревшей")
	}
	if err := os.Remove(filepath.Join(change, "proposal.md")); err != nil {
		t.Fatal(err)
	}
	if res := call(umbrella, "accept", ""); !res.Items[0].Done {
		t.Fatalf("приёмка: %+v", res)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "- [x] 1.1 Первый\n- [ ] 1.2 Второй\n" {
		t.Fatalf("отмеченный план: %q, %v", data, err)
	}
	call(umbrella, "accept", "")

	// Владельцу сначала нужно подтвердить остановку старого исполнителя.
	secondItem := call(req, "list", "").Items[1]
	reset := req
	reset.ID, reset.Revision, reset.Task = secondItem.ID, secondItem.Revision, "53"
	call(reset, "approve", "")
	first := call(reset, "claim", "lost")
	reject(reset, "cancel", "")
	reset.Result = "stopped"
	if res := call(reset, "cancel", ""); res.Items[0].Status != "open" || res.Items[0].Task != reset.Task {
		t.Fatalf("остановка: %+v", res)
	}
	call(reset, "approve", "")
	restarted := call(reset, "claim", "new")
	if !restarted.Run || restarted.Items[0].Attempt == first.Items[0].Attempt {
		t.Fatalf("повторная выдача: %+v", restarted)
	}
	reset.Attempt, reset.Evidence = first.Items[0].Attempt, "go test прошёл"
	reject(reset, "pass", "lost")
}

func TestOpenSpecMCPRejectsRemoteAndSpoofedScope(t *testing.T) {
	s := server{dev: newStudio(t.TempDir(), nil), tools: []tool{openSpecTool()}}
	req := request{Method: "tools/call", Params: json.RawMessage(`{"name":"openspec_task","arguments":{"operation":"status","repo":"/другой-проект"}}`)}
	for _, sess := range []*session{
		{executor: "Codex", turn: "raw-socket"},
		{executor: "Codex", turn: "stdio", openSpecRepo: t.TempDir()},
		{executor: "other", turn: "stdio", openSpecRepo: t.TempDir()},
	} {
		got := s.handle(req, sess)
		if got.Result.(map[string]any)["isError"] != true {
			t.Fatalf("внешний или подменивший папку клиент получил доступ: %+v", got)
		}
	}
	if _, found := agentHandlers(&s)["код."+openSpecToolName]; found {
		t.Fatal("локальные поручения доступны через провод")
	}
}

func TestZamyselCLIAndMCPWithoutOpenSpec(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	repo, err := openSpecRepo(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	req := openSpecRequest{
		Repo: repo, Profile: "local", Project: "tasks:personal@3", Operation: "create",
		Title: "Новый замысел", Goal: "Цель", Decision: "Сделать локально", Files: []string{"src/main.go"}, Executor: "claude", Criteria: []string{"Проверка"}, Tasks: []string{"Первый", "Второй"},
	}
	cli := func(req openSpecRequest) openSpecResponse {
		t.Helper()
		var output bytes.Buffer
		data, _ := json.Marshal(req)
		if err := openSpecCLI(home, bytes.NewReader(data), &output); err != nil {
			t.Fatal(err)
		}
		var res openSpecResponse
		if err := json.Unmarshal(output.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	list := cli(req)
	if list.Error != "" || len(list.Items) != 2 || list.Items[0].Source != "zamysel" ||
		list.Items[0].PlanTitle != req.Title || len(list.Items[0].Criteria) != 1 || list.Items[0].Status != "open" {
		t.Fatalf("создание: %+v", list)
	}
	if res := cli(req); res.Error == "" {
		t.Fatal("перезапись существующего замысла")
	}
	req.Operation, req.ID, req.Revision = "approve", list.Items[0].ID, list.Items[0].Revision
	if res := cli(req); res.Error != "" || res.Items[0].Status != "queued" {
		t.Fatalf("согласование: %+v", res)
	}
	server := server{dev: newStudio(home, nil), tools: []tool{openSpecTool(), zamyselTool()}}
	sess := &session{openSpecRepo: repo}
	server.handle(request{Method: "initialize", Params: json.RawMessage(`{"clientInfo":{"name":"codex-cli"}}`)}, sess)
	mcp := func(op, name string, args map[string]any) openSpecResponse {
		t.Helper()
		args["operation"], args["profile"], args["project"] = op, req.Profile, req.Project
		raw, _ := json.Marshal(map[string]any{"name": name, "arguments": args})
		result := server.handle(request{Method: "tools/call", Params: raw}, sess)
		response := result.Result.(map[string]any)
		body := response["content"].([]map[string]string)[0]["text"]
		var res openSpecResponse
		if response["isError"] == true || json.Unmarshal([]byte(body), &res) != nil {
			t.Fatalf("MCP %s: %s", op, body)
		}
		return res
	}
	if wrong := mcp("claim", zamyselToolName, map[string]any{}); wrong.Run || len(wrong.Items) != 0 {
		t.Fatalf("пункт выдан неподходящему клиенту: %+v", wrong)
	}
	for _, req := range []json.RawMessage{
		[]byte(`{"name":"zamysel_task","arguments":{"operation":"claim","executor":"claude","profile":"local","project":"tasks:personal@3"}}`),
		json.RawMessage(fmt.Sprintf(`{"name":"zamysel_task","arguments":{"operation":"claim","id":%q,"revision":%q,"profile":"local","project":"tasks:personal@3"}}`, req.ID, req.Revision)),
	} {
		result := server.handle(request{Method: "tools/call", Params: req}, sess)
		if result.Result.(map[string]any)["isError"] != true {
			t.Fatalf("не отклонена попытка подмены исполнителя: %+v", result)
		}
	}
	server.handle(request{Method: "initialize", Params: json.RawMessage(`{"clientInfo":{"name":"claude-code"}}`)}, sess)
	work := mcp("claim", zamyselToolName, map[string]any{})
	if !work.Run || work.Items[0].ID != req.ID || work.Items[0].Criteria[0] != "Проверка" ||
		work.Items[0].Decision != req.Decision || work.Items[0].Executor != req.Executor || work.Items[0].Files[0] != "src/main.go" {
		t.Fatalf("выдача: %+v", work)
	}
	report := mcp("pass", openSpecToolName, map[string]any{
		"id": req.ID, "revision": req.Revision, "attempt": work.Items[0].Attempt, "result": "Готово", "evidence": "Проверено",
	})
	if !report.Items[0].CanAccept {
		t.Fatalf("отчёт: %+v", report)
	}
	req.Operation = "accept"
	if res := cli(req); res.Error != "" || !res.Items[0].Done || len(res.Items[0].History) != 4 {
		t.Fatalf("приёмка: %+v", res)
	}
	path := filepath.Join(repo, ".sema", "plans", list.Items[0].Change+".md")
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("- [x] 1. Первый\n- [ ] 2. Второй")) {
		t.Fatalf("план: %q, %v", data, err)
	}
}
