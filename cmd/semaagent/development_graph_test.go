package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestGraphBudgetAndDuplicates(t *testing.T) {
	a := fragment{File: "путь/а.go", Name: "Пуск", Line: 17, Text: "func Пуск() { Читать() }\n" + strings.Repeat("данные", 300)}
	b := a
	b.File = "путь/б.go"
	hits := []codeHit{{a, 3}, {a, 2}, {b, 1}}
	names := map[string]string{"Читать": "путь/в.go:9"}
	for limit := 0; limit < 460; limit++ {
		got := packCodeContext(nil, hits, names, limit)
		if len(got) > limit || !utf8.ValidString(got) {
			t.Fatalf("%d: %q", limit, got)
		}
		if limit >= 150 && (strings.Count(got, codeAddress(a)) != 1 || strings.Count(got, codeAddress(b)) != 1) {
			t.Fatalf("нет адреса при %d: %s", limit, got)
		}
		if strings.Contains(got, "≈") && !strings.Contains(got, "≈ Читать → путь/в.go:9\n") {
			t.Fatal(got)
		}
	}
	got := packCodeContext(nil, hits, names, 12000)
	if strings.Count(got, a.Text) != 1 || !strings.Contains(got, codeAddress(b)) {
		t.Fatal("неверный повтор")
	}
	t.Logf("Два одинаковых фрагмента: %d байт исходного текста, %d байт с адресами и связями после отбора", 2*len(a.Text), len(got))
}

func TestGraphRoleBoundary(t *testing.T) {
	c := defaults()
	c.Root = t.TempDir()
	c.Embedding = ""
	if err := exec.Command("git", "init", "-q", c.Root).Run(); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"app/main.go":  "func Save() { Read(); Hidden(); Shared() }\nfunc Read() {}\nfunc Caller() { Save() }\nfunc Shared() {}\nfunc Unrelated() { SaveAs() }",
		"app/other.go": "func Shared() {}",
		"app2/out.go":  "func Hidden() { Save() }\nfunc Read() {}",
	}
	for path, body := range files {
		f := filepath.Join(c.Root, path)
		if e := os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(f, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	d := newStudio(t.TempDir(), nil)
	find := func() string {
		s, err := d.find(t.Context(), c, "Save", "app/", 500)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := find()
	if !strings.Contains(s, "≈ Read → app/main.go:2") || !strings.Contains(s, "≈ Save ← app/main.go:3 Caller") || strings.Contains(s, "app2/") || strings.Contains(s, "≈ Shared") || strings.Contains(s, "≈ Save ← app/main.go:5") || s != find() {
		t.Fatal(s)
	}
}
