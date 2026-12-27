package main

import (
	"encoding/json"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestVerifiedDevelopmentProfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix")
	}
	home := t.TempDir()
	d := newStudio(home, nil)
	c := defaults()
	c.Root = t.TempDir()
	r := specialist{Name: "review", Model: "demo", Executor: "fixture", Prompt: "проверка", Budget: 500, Output: 500}
	c.Roles = []specialist{r}
	if e := semalink.Save(home, semalink.Identity{Root: "test-root", Cert: "test", Key: "test"}); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "executor")
	body := `#!/bin/sh
read -r request
id=$(printf "%s" "$request" | sed -E 's/^.*"thread":"([^"]+)".*$/\1/')
printf '{"thread":"%s","report":{"outcome":"pass","result":"ok","evidence":"stdio"}}' "$id"
`
	if e := os.WriteFile(path, []byte(body), 0700); e != nil {
		t.Fatal(e)
	}
	cfg := managedConfig{Version: 1, RootSHA256: digest("test-root"), Profiles: []managedProfile{{Label: "fixture", Model: "demo", Adapter: "stdio-v1", Client: "Pi", Executable: path, Folder: c.Root, SHA256: digest(body), TimeoutSeconds: 10, MaxTurns: 1}}}
	b, _ := json.Marshal(cfg)
	if e := os.WriteFile(filepath.Join(home, "executors.json"), b, 0600); e != nil {
		t.Fatal(e)
	}
	n := 0
	d.ask = func(string) bool { n++; return true }
	for range 2 {
		out := d.perform(t.Context(), c, r, "task", "")
		if out.Error != "" || !strings.Contains(out.Text, "stdio") {
			t.Fatal(out)
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
	p, e := d.profile(c, r)
	if e != nil {
		t.Fatal(e)
	}
	pass, e := d.permission(c, r, p, "code")
	if e != nil || n != 2 {
		t.Fatal(n, e)
	}
	expired := pass
	expired.Expires = time.Now().Add(-time.Minute)
	if d.validPass(p, []stationPass{expired}) {
		t.Fatal("срок истёк")
	}
	if e = d.save("revocation", "changed"); e != nil || d.validPass(p, []stationPass{pass}) {
		t.Fatal("отзыв", e)
	}
	d.ask = func(string) bool { return false }
	if d.perform(t.Context(), c, r, "task", "").Error == "" {
		t.Fatal("проигнорирован отказ")
	}
	if e = os.WriteFile(path, []byte(body+"\n"), 0700); e != nil {
		t.Fatal(e)
	}
	if _, e = d.profile(c, r); e == nil {
		t.Fatal("программа заменена")
	}
}

func TestDevelopmentDeskCatalog(t *testing.T) {
	d := newStudio(t.TempDir(), nil)
	c := defaults()
	c.Root = t.TempDir()
	if e := d.configure(c); e != nil {
		t.Fatal(e)
	}
	data := `{"Roles":[{"Name":"Review","Prompt":"Check","Model":"small","Skills":[],"Budget":3000,"Output":1200}],"Skills":{},"Teams":[],"Root":"/ignored","Ask":false}`
	if e := os.WriteFile(filepath.Join(d.dir, "desk-catalog.json"), []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
	host := "127.0.0.1:8123"
	req := httptest.NewRequest("POST", "http://"+host+"/catalog", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://"+host)
	req.Header.Set("Authorization", "Bearer key")
	w := httptest.NewRecorder()
	d.handler(host, "key").ServeHTTP(w, req)
	var got settings
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Root != c.Root || !got.Ask || len(got.Roles) != 1 || got.Roles[0].Name != "Review" {
		t.Fatal(w.Code, w.Body.String())
	}
	if e := d.configure(got); e != nil {
		t.Fatal(e)
	}
}
