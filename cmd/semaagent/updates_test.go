package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/update"
)

// Каждая служба говорит, как на ней ставится обновление: без -update-via
// агент выпуски видит, но ставить не берётся — и узнаётся это только в
// день, когда кнопка «Обновить» в Сёме окажется серой.
func TestEveryServiceSaysHowToUpdate(t *testing.T) {
	files := map[string]*regexp.Regexp{"semaagent-gate.service": regexp.MustCompile(`(?s)ExecStart=(.*?)\n\n`)}
	for name, re := range serviceFiles {
		files[name] = re
	}
	via := regexp.MustCompile(`-update-via(?:\s+|</string>\s*<string>)([^\s<\\]+)`)
	want := map[string]string{
		"semaagent-gate.service": "request", "semaagent.service": "request",
		"semaagent.user.service": "systemd-user:semaagent", "semaagent.plist": "launchd:@LABEL@",
	}
	for name, re := range files {
		raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", name))
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindSubmatch(raw)
		if m == nil {
			t.Fatalf("%s: строка запуска не найдена", name)
		}
		v := via.FindStringSubmatch(string(m[1]))
		if v == nil {
			t.Errorf("%s: нет -update-via", name)
			continue
		}
		if v[1] != want[name] {
			t.Errorf("%s: -update-via %s, ждали %s", name, v[1], want[name])
		}
		if !update.ValidVia(strings.ReplaceAll(v[1], "@LABEL@", "org.example.semaagent")) {
			t.Errorf("%s: способ %s агент не поймёт", name, v[1])
		}
	}
}

// Установщик системной службы будится просьбой в её каталоге состояния,
// знает свои флаги и перезапускает именно свою службу.
func TestInstallerUnitsMatchTheirService(t *testing.T) {
	fs := flag.NewFlagSet("проверка", flag.ContinueOnError)
	newFlags(fs)
	for _, c := range []struct{ service, state string }{{"semaagent-gate", "semagate"}, {"semaagent", "semaagent"}} {
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join("..", "..", "deploy", name))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		svc, path, inst := read(c.service+".service"), read(c.service+"-update.path"), read(c.service+"-update.service")
		if !strings.Contains(svc, "StateDirectory="+c.state+"\n") {
			t.Fatalf("%s.service: каталог состояния не %s", c.service, c.state)
		}
		if !strings.Contains(path, "PathExists=/var/lib/"+c.state+"/update/request\n") {
			t.Errorf("%s-update.path следит не за просьбой своей службы", c.service)
		}
		exec := regexp.MustCompile(`(?m)^ExecStart=(.*)$`).FindStringSubmatch(inst)
		if exec == nil {
			t.Fatalf("%s-update.service: нет ExecStart", c.service)
		}
		for _, f := range oneFlag.FindAllStringSubmatch(exec[1], -1) {
			if fs.Lookup(f[2]) == nil {
				t.Errorf("%s-update.service передаёт -%s, которого агент не знает", c.service, f[2])
			}
		}
		for _, need := range []string{"-update-apply", "-update-restart systemd:" + c.service + " ", "-home /var/lib/" + c.state} {
			if !strings.Contains(exec[1]+" ", need) {
				t.Errorf("%s-update.service: в строке запуска нет «%s»", c.service, need)
			}
		}
		if strings.Contains(inst, "\nUser=") {
			t.Errorf("%s-update.service не от root: бинарник в /usr/local/bin ему не заменить", c.service)
		}
	}
}

// Методы провода: без способа установки агент отказывает понятно, с
// request — только кладёт просьбу, чужой номер не ставит.
func TestUpdateHandlers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "1.0.5", "html_url": "https://github.com/o/r/releases/1.0.5"})
	}))
	defer srv.Close()
	host, _ := url.Parse(srv.URL)
	home := t.TempDir()
	c := &update.Checker{
		Client:  &update.Client{Repo: "o/r", API: srv.URL, Allowed: func(u *url.URL) bool { return u.Host == host.Host }},
		Home:    home,
		Version: "1.0.3",
		Start:   startInstall(home, "request", ""),
	}
	h := updateHandlers(c)
	ctx := context.Background()
	if _, err := h["обновление.поставить"](ctx, json.RawMessage(`{"version":"1.0.5"}`)); !errors.Is(err, update.ErrNotSetUp) {
		t.Fatalf("без -update-via: %v", err)
	}
	c.Via = "request"
	out, err := h["обновление.проверить"](ctx, nil)
	if err != nil || !out.(update.Info).Newer {
		t.Fatalf("проверка: %+v, %v", out, err)
	}
	if _, err := h["обновление.поставить"](ctx, json.RawMessage(`{"version":"1.0.4"}`)); err == nil {
		t.Fatal("чужой номер принят")
	}
	if _, err := h["обновление.поставить"](ctx, json.RawMessage(`{"version":"1.0.5"}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(update.Dir(home), "request")); strings.TrimSpace(string(b)) != "1.0.5" {
		t.Fatalf("просьба: %q", b)
	}
	info, _ := h["обновление.сведения"](ctx, nil)
	if in := info.(update.Info); in.Via != "request" || in.Latest != "1.0.5" || in.Version != "1.0.3" {
		t.Fatalf("сведения: %+v", in)
	}
}

// Хук во время обновления дожидается демона, а без обновления не ждёт:
// его зовут на каждую реплику.
func TestHookWaitsForDaemonOnlyDuringUpdate(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "ha")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	start := time.Now()
	if _, err := dialLocalPatient(home, 3*time.Second); err == nil {
		t.Fatal("демона нет, а дверь открылась")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("без обновления хук ждал %s", time.Since(start))
	}
	// установщик держит замок, демон поднимается через полсекунды
	if err := os.MkdirAll(update.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	lockf, err := os.OpenFile(filepath.Join(update.Dir(home), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lockf.Close()
	if err := syscall.Flock(int(lockf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		if l, err := listenLocal(socketPath(home)); err == nil {
			t.Cleanup(func() { l.Close() })
		}
	}()
	c, err := dialLocalPatient(home, 3*time.Second)
	if err != nil {
		t.Fatalf("во время обновления хук не дождался демона: %v", err)
	}
	c.Close()
}
