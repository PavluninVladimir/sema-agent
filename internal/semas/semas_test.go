package semas

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PavluninVladimir/sema-agent/internal/link"
)

func fakeEnroll(name string) EnrollFunc {
	return func(semaURL, code, role string, can []string) (link.Identity, error) {
		if code == "плохой" {
			return link.Identity{}, errors.New("Сёма не принял: код истёк")
		}
		return link.Identity{Name: name, Role: role, Cert: "cert " + semaURL, Key: "key", Root: "root"}, nil
	}
}

func TestNormalizeAndKey(t *testing.T) {
	cases := []struct{ in, addr, key, link string }{
		{"sema.example.org", "https://sema.example.org", "sema.example.org", "sema.example.org:8766"},
		{"https://Sema.Example.org/", "https://Sema.Example.org", "sema.example.org", "Sema.Example.org:8766"},
		{"sema.local:8765", "http://sema.local:8765", "sema.local-8765", "sema.local:8766"},
		{"192.0.2.5", "http://192.0.2.5", "192.0.2.5", "192.0.2.5:8766"},
		{"http://сёма.рф", "http://сёма.рф", "", "сёма.рф:8766"},
	}
	for _, c := range cases {
		addr, err := NormalizeAddr(c.in)
		if err != nil || addr != c.addr {
			t.Errorf("%q: адрес %q (%v), ждали %q", c.in, addr, err, c.addr)
		}
		key, _ := KeyFor(c.in)
		if c.key != "" && key != c.key {
			t.Errorf("%q: ключ %q, ждали %q", c.in, key, c.key)
		}
		if !validKey(key) {
			t.Errorf("%q: ключ %q не латиницей", c.in, key)
		}
		if l := LinkFor(c.in); l != c.link {
			t.Errorf("%q: провод %q, ждали %q", c.in, l, c.link)
		}
	}
	if _, err := NormalizeAddr("ftp://x"); err == nil {
		t.Error("ftp принят за адрес Сёмы")
	}
}

// Первая подключённая — главная в доме агента, вторая — в semas/<ключ>.
func TestAddFirstBecomesMain(t *testing.T) {
	home := t.TempDir()
	s, err := Add(home, AddInput{Addr: "sema.local:8765", Code: "1", Role: "житель"}, fakeEnroll("мак"))
	if err != nil || !s.Main() || s.Dir != home {
		t.Fatalf("первая: %+v, %v", s, err)
	}
	if m, ok := Main(home); !ok || m.Link != "sema.local:8766" || m.Addr != "http://sema.local:8765" {
		t.Fatalf("главная не сохранилась: %+v", m)
	}
	s2, err := Add(home, AddInput{Addr: "https://work.example.org", Code: "2", Link: "10.0.0.5:9766"}, fakeEnroll("мак"))
	if err != nil || s2.Key != "work.example.org" {
		t.Fatalf("вторая: %+v, %v", s2, err)
	}
	all := List(home)
	if len(all) != 2 || !all[0].Main() || all[1].Link != "10.0.0.5:9766" {
		t.Fatalf("список: %+v", all)
	}
	if _, err := Add(home, AddInput{Addr: "https://work.example.org", Code: "3"}, fakeEnroll("мак")); err == nil {
		t.Fatal("ту же Сёму подключили дважды")
	}
	if _, err := Add(home, AddInput{Addr: "http://sema.local:8765", Code: "3"}, fakeEnroll("мак")); err == nil {
		t.Fatal("главную подключили второй раз как дополнительную")
	}
	st, _ := os.Stat(filepath.Join(home, "semas", "work.example.org", "key.pem"))
	if st == nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("ключ доступен не только хозяину: %v", st)
	}
}

// Отказ Сёмы оставляет всё как было: ни пустой папки, ни главной.
func TestAddRefusedLeavesNothing(t *testing.T) {
	home := t.TempDir()
	_, err := Add(home, AddInput{Addr: "sema.example.org", Code: "плохой"}, fakeEnroll("мак"))
	if err == nil || !strings.Contains(err.Error(), "истёк") {
		t.Fatalf("ошибка Сёмы не дошла: %v", err)
	}
	if len(List(home)) != 0 {
		t.Fatal("после отказа появилась Сёма")
	}
}

// «Убрать» не стирает: папка уезжает в semas-removed, главную не убрать.
func TestRemoveMovesAside(t *testing.T) {
	home := t.TempDir()
	_, _ = Add(home, AddInput{Addr: "a.example.org", Code: "1"}, fakeEnroll("x"))
	_, _ = Add(home, AddInput{Addr: "b.example.org", Code: "1"}, fakeEnroll("x"))
	if _, err := Remove(home, ""); err == nil {
		t.Fatal("главную убрали")
	}
	if _, err := Remove(home, "../a"); err == nil {
		t.Fatal("ключ с путём принят")
	}
	dst, err := Remove(home, "b.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if _, has := link.Load(dst); !has {
		t.Fatalf("удостоверение не уехало целиком в %s", dst)
	}
	if len(List(home)) != 1 {
		t.Fatalf("убранная осталась в списке: %+v", List(home))
	}
}

func TestRouteLongestWholeFolder(t *testing.T) {
	home := t.TempDir()
	_ = SetFolder(home, "/repo", "a")
	_ = SetFolder(home, "/repo/work/", "b")
	m := LoadFolders(home)
	cases := map[string]string{
		"/repo":            "a",
		"/repo/x":          "a",
		"/repo/work":       "b",
		"/repo/work/inner": "b",
		"/repo2":           "",
		"/other":           "",
		"":                 "",
	}
	for p, want := range cases {
		if got := Route(m, p); got != want {
			t.Errorf("%q: %q, ждали %q", p, got, want)
		}
	}
	_ = SetFolder(home, "/repo/work", "")
	if got := Route(LoadFolders(home), "/repo/work/inner"); got != "a" {
		t.Fatalf("снятое назначение осталось: %q", got)
	}
}
