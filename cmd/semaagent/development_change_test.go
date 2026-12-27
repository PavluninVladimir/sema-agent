package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevelopmentMultiProject(t *testing.T) {
	c := defaults()
	c.Root = t.TempDir()
	c.Related = []string{t.TempDir()}
	d := newStudio(t.TempDir(), nil)
	if e := d.configure(c); e != nil {
		t.Fatal(e)
	}
	for _, dir := range c.roots() {
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			if b, e := cmd.CombinedOutput(); e != nil {
				t.Fatal(e, string(b))
			}
		}
		git("init", "-q")
		if e := os.WriteFile(filepath.Join(dir, "api.go"), []byte("package api\nconst Name = \"/v1/events\"\n"), 0600); e != nil {
			t.Fatal(e)
		}
		git("add", ".")
		git("-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
	}
	a := changeRequest{Task: "Events", Contract: "/v1/events", File: "api.go", Patch: "--- a/api.go\n+++ b/api.go\n@@ -1,2 +1,2 @@\n package api\n-const Name = \"/v1/events\"\n+const Route = \"/v1/events\"\n"}
	step := func(op string) changeRecord {
		t.Helper()
		r, e := d.change(t.Context(), c, op, a)
		if e != nil {
			t.Fatal(op, e)
		}
		return r
	}
	if strings.Count(step("scan").Report, "api.go:2") != 2 {
		t.Fatal("не найдены оба контракта")
	}
	a.Revision = step("preview").Checked
	a.Patch += "\n"
	if _, e := d.change(t.Context(), c, "apply", a); e == nil {
		t.Fatal("патч изменён")
	}
	a.Patch = strings.TrimSuffix(a.Patch, "\n")
	step("apply")
	step("verify")
	a.Decision = "версия совместима"
	path := filepath.Join(c.Related[0], "api.go")
	if e := os.WriteFile(path, []byte("package api\nconst Name = \"/v1/events\"\n// updated\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := d.change(t.Context(), c, "finish", a); e == nil {
		t.Fatal("проверка устарела")
	}
	step("verify")
	step("finish")
	d = newStudio(filepath.Dir(d.dir), nil)
	for _, tool := range d.decisionTools() {
		args := map[string]any{"task": "events", "path": c.Root}
		d.ask = func(string) bool { return false }
		if _, e := tool.Run(args); e == nil {
			t.Fatal("утечка памяти")
		}
		d.ask = func(string) bool { return true }
		if s, e := tool.Run(args); e != nil || !strings.Contains(s, a.Decision) {
			t.Fatal(s, e)
		}
	}
}
