package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type blockedMemory struct{ t *testing.T }

func (b blockedMemory) Call(context.Context, string, any) (json.RawMessage, error) {
	b.t.Fatal("обращение к запрещённой памяти")
	return nil, nil
}

func TestDevelopmentConsent(t *testing.T) {
	d := newStudio(t.TempDir(), blockedMemory{t})
	if e := d.save("settings.json", defaults()); e != nil {
		t.Fatal(e)
	}
	calls := 0
	tools := append(memoryTools(d.memory), tool{Name: "context", Run: func(a map[string]any) (string, error) {
		calls++
		if str(a, "client") != "" {
			t.Fatal("не отключена память")
		}
		return "код", nil
	}})
	d.guard(tools)
	d.ask = func(string) bool { return false }
	args := map[string]any{"client": "test", "path": t.TempDir()}
	for _, v := range tools {
		if _, e := v.Run(args); e == nil {
			t.Fatal(v.Name)
		}
	}
	if calls != 0 {
		t.Fatal(calls)
	}
	d.ask = func(s string) bool { return strings.Contains(s, "Чтение кода") }
	got, e := tools[len(tools)-1].Run(args)
	if e != nil || !strings.HasPrefix(got, "код") || !strings.Contains(got, "Память не разрешена") || calls != 1 {
		t.Fatal(got, e)
	}
}
func TestDevelopmentIndex(t *testing.T) {
	d := newStudio(t.TempDir(), nil)
	c := defaults()
	c.Root = t.TempDir()
	c.Embedding = "local"
	if e := exec.Command("git", "init", "-q", c.Root).Run(); e != nil {
		t.Fatal(e)
	}
	put := func(path, s string) {
		if e := os.WriteFile(filepath.Join(c.Root, path), []byte(s), 0600); e != nil {
			t.Fatal(e)
		}
	}
	put("code.go", "func Save() { Read() }\nfunc Read() {}")
	put("secrets.go", "func Leak() {}")
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&a)
		var data []any
		for i, s := range a.Input {
			v := []int{1, 0}
			if strings.Contains(s, "func Read") {
				v = []int{0, 1}
			}
			data = append(data, map[string]any{"index": i, "embedding": v})
			count.Add(1)
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	c.Port = srv.Listener.Addr().(*net.TCPAddr).Port
	q := func() string {
		s, e := d.find(t.Context(), c, "сохранение", "", 80)
		if e != nil || len(s) > 240 {
			t.Fatal(s, e)
		}
		return s
	}
	s := q()
	if !strings.Contains(s, "Save") || !strings.Contains(s, "≈ Read") || strings.Contains(s, "Leak") || count.Load() != 3 {
		t.Fatal(s, count.Load())
	}
	put("code.go", "func Write() { Read() }\nfunc Read() {}")
	s = q()
	if strings.Contains(s, "Save") || !strings.Contains(s, "Write") || count.Load() != 5 {
		t.Fatal(s, count.Load())
	}
	if s, e := d.find(t.Context(), c, "Write", "other", 80); e != nil || strings.Contains(s, "Write") {
		t.Fatal(s, e)
	}
}
func TestDevelopmentRun(t *testing.T) {
	d := newStudio(t.TempDir(), nil)
	d.ask = func(string) bool { return true }
	c := defaults()
	c.Root = t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a struct {
			Model    string
			Messages []struct{ Content string }
		}
		json.NewDecoder(r.Body).Decode(&a)
		if a.Model == "bad" {
			http.Error(w, "bad", 500)
			return
		}
		if !strings.Contains(a.Messages[0].Content, "Приводи путь") {
			t.Error("нет навыка")
		}
		if a.Model == "review" && !strings.Contains(a.Messages[1].Content, "готово") {
			t.Error("нет отчёта")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"готово"}}],"usage":{"prompt_tokens":88,"completion_tokens":12}}`)
	}))
	defer srv.Close()
	c.Port = srv.Listener.Addr().(*net.TCPAddr).Port
	for i := range c.Roles {
		r := &c.Roles[i]
		r.Code = false
		r.Model = "bad"
		r.Fallback = "local"
		if r.Name == "Ревьюер" {
			r.Model = "review"
		}
	}
	if e := c.validate(); e != nil {
		t.Fatal(e)
	}
	j, e := d.run(t.Context(), c, c.Teams[1], "анализ")
	if e != nil || len(j.Results) != 3 || j.Results[0].Model != "local" || j.Results[2].Input != 88 {
		t.Fatal(j, e)
	}
	var h []job
	if d.read("history.json", &h) != nil || len(h) != 1 {
		t.Fatal(h)
	}
}
func TestDevelopmentHTTP(t *testing.T) {
	d := newStudio(t.TempDir(), nil)
	host := "127.0.0.1:8123"
	h := d.handler(host, "key")
	for _, key := range []string{"", "key"} {
		req := httptest.NewRequest("POST", "http://"+host+"/settings", strings.NewReader("{}"))
		req.Header.Set("Origin", "http://"+host)
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if key == "" && w.Code != 403 || key != "" && (w.Code != 200 || !strings.Contains(w.Body.String(), "Ревьюер")) {
			t.Fatal(w.Code)
		}
	}
}

func TestDevelopmentRetryVersionsAndDiff(t *testing.T) {
	d := newStudio(t.TempDir(), nil)
	c := defaults()
	c.Root = t.TempDir()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			http.Error(w, "retry", 500)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"готово"}}]}`)
	}))
	defer srv.Close()
	c.Port = srv.Listener.Addr().(*net.TCPAddr).Port
	for i := range c.Roles {
		c.Roles[i].Code = false
		c.Roles[i].Previous = false
		c.Roles[i].Model = "model"
	}
	if e := d.configure(c); e != nil {
		t.Fatal(e)
	}
	old, e := d.run(t.Context(), c, c.Teams[0], "test")
	if e != nil || !old.Retry || old.Completed != 1 {
		t.Fatal(old, e)
	}
	j, e := d.resume(t.Context(), c, c.Teams[0], "test", &old)
	if e != nil || j.Retry || j.Completed != 2 || calls.Load() != 3 {
		t.Fatal(j, e)
	}
	c.Budget++
	if e = d.configure(c); e != nil {
		t.Fatal(e)
	}
	if _, e = d.resume(t.Context(), c, c.Teams[0], "test", &old); e == nil {
		t.Fatal("не проверена версия")
	}
	if v, e := d.versions(); e != nil || len(v) != 2 {
		t.Fatal(e)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = c.Root
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(out))
		}
	}
	git("init", "-q")
	put := func(path, s string) {
		if e := os.WriteFile(filepath.Join(c.Root, path), []byte(s), 0600); e != nil {
			t.Fatal(e)
		}
	}
	put("code.go", "func Save() {}")
	put("code_test.go", "func TestSave() {}")
	git("add", ".")
	git("-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
	put("code.go", "func SaveMore() {}")
	s, e := d.changes(t.Context(), c)
	if e != nil || !strings.Contains(s, "code_test.go") || !strings.Contains(s, "+func SaveMore") {
		t.Fatal(s, e)
	}
}

func TestDevelopmentReadTools(t *testing.T) {
	c := defaults()
	c.Root = t.TempDir()
	d := newStudio(t.TempDir(), nil)
	if e := exec.Command("git", "init", "-q", c.Root).Run(); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(c.Root, "code.go"), []byte("func Save() { Read() }\nfunc Read() {}"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := d.configure(c); e != nil {
		t.Fatal(e)
	}
	ts := append(d.readTools(), d.contextTool())
	d.guard(ts)
	d.ask = func(string) bool { return false }
	for _, v := range ts {
		if _, e := v.Run(map[string]any{"path": c.Root}); e == nil {
			t.Fatal(v.Name)
		}
	}
	d.ask = func(string) bool { return true }
	for _, v := range ts {
		if _, e := v.Run(map[string]any{"path": "/"}); e == nil {
			t.Fatal(v.Name)
		}
		if v.Name == "change_diff" || v.Name == "change_verify" {
			continue
		}
		s, e := v.Run(map[string]any{"path": c.Root, "file": "code.go", "symbol": "Save", "task": "Save"})
		if e != nil || !strings.Contains(s, "Save") {
			t.Fatal(v.Name, s, e)
		}
		if v.Name == "code_slice" && strings.Contains(s, "func Read") {
			t.Fatal(s)
		}
	}
}

func TestDevelopmentKeyHeader(t *testing.T) {
	if keyHeader.MatchString("check PRIVATE KEY-----") || !keyHeader.MatchString("-----BEGIN "+"OPENSSH PRIVATE KEY-----") {
		t.Fatal("неверное распознавание заголовка")
	}
}
