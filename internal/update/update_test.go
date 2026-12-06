package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testAsset = "semaagent-test-arch"

// fakeGitHub — выпуск с бинарником и суммами. sumOf подменяет строку суммы,
// binHost — откуда отдаётся бинарник (чужой хост для проверки охраны).
type fakeGitHub struct {
	tag     string
	binary  []byte
	sumOf   string
	binHost string
	// dropAfter — первая загрузка бинарника обрывается после стольких
	// байтов; chunk и pause — бинарник идёт кусками с паузами
	dropAfter int
	chunk     int
	pause     time.Duration

	mu     sync.Mutex
	hits   int
	ranges []string
}

func (g *fakeGitHub) serve(t *testing.T) (*httptest.Server, *Client) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/latest":
			bin := srv.URL + "/dl/" + testAsset
			if g.binHost != "" {
				bin = "http://" + g.binHost + "/dl/" + testAsset
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": g.tag, "html_url": "https://github.com/o/r/releases/" + g.tag,
				"published_at": time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
				"assets": []map[string]string{
					{"name": SumsName, "browser_download_url": srv.URL + "/dl/" + SumsName},
					{"name": testAsset, "browser_download_url": bin},
				},
			})
		case "/dl/" + SumsName:
			sum := sha256.Sum256(g.binary)
			s := hex.EncodeToString(sum[:])
			if g.sumOf != "" {
				s = g.sumOf
			}
			fmt.Fprintf(w, "%s  %s\n%s  other\n", s, testAsset, strings.Repeat("0", 64))
		case "/dl/" + testAsset:
			g.mu.Lock()
			g.hits++
			first := g.hits == 1
			if rg := r.Header.Get("Range"); rg != "" {
				g.ranges = append(g.ranges, rg)
			}
			g.mu.Unlock()
			switch {
			case g.dropAfter > 0 && first:
				w.Header().Set("Content-Length", strconv.Itoa(len(g.binary)))
				_, _ = w.Write(g.binary[:g.dropAfter])
				w.(http.Flusher).Flush()
				if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
					conn.Close()
				}
			case g.chunk > 0:
				w.Header().Set("Content-Length", strconv.Itoa(len(g.binary)))
				for i := 0; i < len(g.binary); i += g.chunk {
					if _, err := w.Write(g.binary[i:min(i+g.chunk, len(g.binary))]); err != nil {
						return
					}
					w.(http.Flusher).Flush()
					time.Sleep(g.pause)
				}
			default:
				http.ServeContent(w, r, testAsset, time.Time{}, bytes.NewReader(g.binary))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	host, _ := url.Parse(srv.URL)
	c := &Client{Repo: "o/r", API: srv.URL, Allowed: func(u *url.URL) bool { return u.Host == host.Host }}
	return srv, c
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		cand, cur string
		want      bool
	}{
		{"1.0.5", "1.0.3", true}, {"1.0.10", "1.0.9", true}, {"1.1.0", "1.0.99", true}, {"2.0.0", "1.9.9", true},
		{"1.0.3", "1.0.3", false}, {"1.0.2", "1.0.3", false},
		// сборка руками ни с чем не сравнивается
		{"1.0.5", "dev", false}, {"1.0.5", "1.0.3-dev", false}, {"1.0.5", "78aee16", false},
		{"v1.0.5", "1.0.3", false},
	} {
		if got := Newer(c.cand, c.cur); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, ждали %v", c.cand, c.cur, got, c.want)
		}
	}
}

func TestGitHubOnly(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://github.com/o/r/releases/download/1.0.5/x": true,
		"https://api.github.com/repos/o/r/releases/latest": true,
		"https://objects.githubusercontent.com/x":          true,
		"https://release-assets.githubusercontent.com/x":   true,
		"http://github.com/x":                              false,
		"https://github.com.evil.example/x":                false,
		"https://evilgithubusercontent.com/x":              false,
		"https://example.org/semaagent-linux-amd64":        false,
	} {
		u, _ := url.Parse(raw)
		if GitHubOnly(u) != want {
			t.Errorf("GitHubOnly(%s) = %v", raw, !want)
		}
	}
}

func TestLatestAndFetch(t *testing.T) {
	g := &fakeGitHub{tag: "1.0.5", binary: []byte("новый бинарник")}
	_, c := g.serve(t)
	rel, err := c.Latest(context.Background())
	if err != nil || rel.Version != "1.0.5" {
		t.Fatalf("Latest: %+v, %v", rel, err)
	}
	dir := t.TempDir()
	path, err := c.Fetch(context.Background(), rel, testAsset, dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "новый бинарник" {
		t.Fatalf("скачано не то: %q", b)
	}
	if st, _ := os.Stat(path); st.Mode().Perm()&0o100 == 0 {
		t.Fatal("скачанный бинарник не исполняемый")
	}
}

func TestLatestRefusesNonNumberTag(t *testing.T) {
	g := &fakeGitHub{tag: "v1.0.5", binary: []byte("x")}
	_, c := g.serve(t)
	if _, err := c.Latest(context.Background()); err == nil || !strings.Contains(err.Error(), "не номер") {
		t.Fatalf("метка v1.0.5 принята: %v", err)
	}
}

func TestFetchSumMismatchLeavesNothing(t *testing.T) {
	g := &fakeGitHub{tag: "1.0.5", binary: []byte("подменённый"), sumOf: strings.Repeat("a", 64)}
	_, c := g.serve(t)
	rel, _ := c.Latest(context.Background())
	dir := t.TempDir()
	if _, err := c.Fetch(context.Background(), rel, testAsset, dir); err == nil || !strings.Contains(err.Error(), "сумма не сошлась") {
		t.Fatalf("сумма не сверена: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("после неудачи остались файлы: %v", left)
	}
}

func TestFetchRefusesForeignHost(t *testing.T) {
	g := &fakeGitHub{tag: "1.0.5", binary: []byte("x"), binHost: "example.org"}
	_, c := g.serve(t)
	rel, _ := c.Latest(context.Background())
	if _, err := c.Fetch(context.Background(), rel, testAsset, t.TempDir()); err == nil || !strings.Contains(err.Error(), "не GitHub") {
		t.Fatalf("бинарник с чужого хоста не отклонён: %v", err)
	}
}

// installerFixture — дом агента, «прежний» бинарник 1.0.3 и выпуск 1.0.5.
func installerFixture(t *testing.T, newDaemonComesUp bool) (*Installer, *int32) {
	t.Helper()
	g := &fakeGitHub{tag: "1.0.5", binary: []byte("бинарник 1.0.5")}
	_, c := g.serve(t)
	home, bin := t.TempDir(), filepath.Join(t.TempDir(), "semaagent")
	if err := os.WriteFile(bin, []byte("бинарник 1.0.3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := MarkRunning(home, "1.0.3"); err != nil {
		t.Fatal(err)
	}
	var restarts int32
	in := &Installer{
		Home: home, Binary: bin, Want: "1.0.5", Client: c, Asset: testAsset,
		Probe: func(_ context.Context, path string) (string, error) {
			b, _ := os.ReadFile(path)
			return strings.TrimPrefix(string(b), "бинарник "), nil
		},
		Restart: func(context.Context) error {
			atomic.AddInt32(&restarts, 1)
			// служба поднимается тем бинарником, что лежит на месте
			b, _ := os.ReadFile(bin)
			v := strings.TrimPrefix(string(b), "бинарник ")
			if v == "1.0.5" && !newDaemonComesUp {
				return nil // новая версия не поднялась и не отметилась
			}
			return MarkRunning(home, v)
		},
		Wait: 400 * time.Millisecond, Tick: 20 * time.Millisecond,
	}
	return in, &restarts
}

func TestInstallerReplacesAndKeepsPrevious(t *testing.T) {
	in, restarts := installerFixture(t, true)
	res := in.Run(context.Background())
	if !res.OK || res.From != "1.0.3" || res.Version != "1.0.5" {
		t.Fatalf("итог: %+v", res)
	}
	if b, _ := os.ReadFile(in.Binary); string(b) != "бинарник 1.0.5" {
		t.Fatalf("бинарник не заменён: %q", b)
	}
	if b, _ := os.ReadFile(in.Binary + ".prev"); string(b) != "бинарник 1.0.3" {
		t.Fatalf("прежний не сохранён: %q", b)
	}
	if *restarts != 1 {
		t.Fatalf("перезапусков %d, ждали 1", *restarts)
	}
	if r, ok := ReadResult(in.Home); !ok || !r.OK {
		t.Fatalf("итог не записан: %+v", r)
	}
}

func TestInstallerRollsBackWhenNewVersionDoesNotComeUp(t *testing.T) {
	in, restarts := installerFixture(t, false)
	res := in.Run(context.Background())
	if res.OK || !strings.Contains(res.Why, "вернул 1.0.3") {
		t.Fatalf("итог: %+v", res)
	}
	if b, _ := os.ReadFile(in.Binary); string(b) != "бинарник 1.0.3" {
		t.Fatalf("прежний бинарник не вернулся: %q", b)
	}
	if *restarts != 2 {
		t.Fatalf("перезапусков %d, ждали 2: замена и возврат", *restarts)
	}
	if r, _ := ReadRunning(in.Home); r.Version != "1.0.3" {
		t.Fatalf("после возврата работает %s", r.Version)
	}
}

func TestInstallerRefusesWrongNumbers(t *testing.T) {
	in, restarts := installerFixture(t, true)
	in.Want = "1.0.4"
	if res := in.Run(context.Background()); res.OK || !strings.Contains(res.Why, "последний выпуск — 1.0.5") {
		t.Fatalf("поставлен не тот номер: %+v", res)
	}
	in.Want = "1.0.5"
	in.Probe = func(context.Context, string) (string, error) { return "1.0.4", nil }
	if res := in.Run(context.Background()); res.OK || !strings.Contains(res.Why, "называет себя") {
		t.Fatalf("бинарник с чужим номером поставлен: %+v", res)
	}
	if b, _ := os.ReadFile(in.Binary); string(b) != "бинарник 1.0.3" || *restarts != 0 {
		t.Fatalf("бинарник тронут: %q, перезапусков %d", b, *restarts)
	}
}

func TestInstallerTakesRequest(t *testing.T) {
	in, _ := installerFixture(t, true)
	in.Want = ""
	if err := Request(in.Home, "1.0.5"); err != nil {
		t.Fatal(err)
	}
	if res := in.Run(context.Background()); !res.OK {
		t.Fatalf("по просьбе не поставилось: %+v", res)
	}
	if _, err := os.Stat(requestPath(in.Home)); !os.IsNotExist(err) {
		t.Fatal("просьба осталась: systemd звал бы установщик по кругу")
	}
	if err := Request(in.Home, "1.0.5; rm -rf /"); err == nil {
		t.Fatal("просьба с мусором вместо номера записана")
	}
}

func TestCheckerInstall(t *testing.T) {
	g := &fakeGitHub{tag: "1.0.5", binary: []byte("x")}
	_, c := g.serve(t)
	home := t.TempDir()
	var started []string
	ch := &Checker{Client: c, Home: home, Version: "1.0.3",
		Start: func(_ context.Context, v string) error { started = append(started, v); return Request(home, v) }}
	if _, err := ch.Install(context.Background(), "1.0.5"); !errors.Is(err, ErrNotSetUp) {
		t.Fatalf("без способа установка не отклонена: %v", err)
	}
	ch.Via = "request"
	if _, err := ch.Install(context.Background(), "1.0.4"); err == nil || !strings.Contains(err.Error(), "последний выпуск — 1.0.5") {
		t.Fatalf("чужой номер не отклонён: %v", err)
	}
	in, err := ch.Install(context.Background(), "1.0.5")
	if err != nil || !in.Newer || in.Latest != "1.0.5" || in.Via != "request" {
		t.Fatalf("установка: %+v, %v", in, err)
	}
	if len(started) != 1 || started[0] != "1.0.5" {
		t.Fatalf("запуски: %v", started)
	}
	if b, _ := os.ReadFile(requestPath(home)); strings.TrimSpace(string(b)) != "1.0.5" {
		t.Fatalf("просьба: %q", b)
	}
	ch.Version = "dev"
	if in := ch.Info(); in.Newer || !in.Dev {
		t.Fatalf("сборка руками названа старой: %+v", in)
	}
}

func TestValidVia(t *testing.T) {
	for via, want := range map[string]bool{
		"request": true, "launchd:org.example.semaagent": true, "systemd-user:semaagent": true,
		"": false, "systemd:semaagent": false, "launchd:": false, "launchd:a b": false, "curl:x": false,
	} {
		if ValidVia(via) != want {
			t.Errorf("ValidVia(%q) = %v", via, !want)
		}
	}
}

// Пока установщик держит замок, Installing — правда; отпустил — ложь, и
// без всякой установки тоже ложь.
func TestInstalling(t *testing.T) {
	home := t.TempDir()
	if Installing(home) {
		t.Fatal("установки не было, а признак есть")
	}
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := lock(lockPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if !Installing(home) {
		t.Fatal("замок взят, а признака нет")
	}
	unlock()
	if Installing(home) {
		t.Fatal("замок отпущен, а признак остался")
	}
}

// Обрыв посреди загрузки: продолжаем с того же байта, а не сначала, и
// окно видит, сколько скачано.
func TestFetchResumesAfterDrop(t *testing.T) {
	bin := bytes.Repeat([]byte("семаагент"), 5000)
	g := &fakeGitHub{tag: "1.0.5", binary: bin, dropAfter: 1000}
	_, c := g.serve(t)
	c.retryWait = time.Millisecond
	var last [2]int64
	c.OnProgress = func(done, total int64) { last = [2]int64{done, total} }
	rel, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	path, err := c.Fetch(context.Background(), rel, testAsset, t.TempDir())
	if err != nil {
		t.Fatalf("обрыв не докачан: %v", err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, bin) {
		t.Fatalf("скачано %d байт, не то", len(got))
	}
	g.mu.Lock()
	ranges := g.ranges
	g.mu.Unlock()
	if len(ranges) != 1 || ranges[0] != "bytes=1000-" {
		t.Fatalf("докачка не с места обрыва: %v", ranges)
	}
	if n := int64(len(bin)); last != [2]int64{n, n} {
		t.Fatalf("последний ход загрузки: %v", last)
	}
}

// Медленная загрузка идёт до конца, тишина дольше терпения — ошибка.
func TestFetchStallIsAnErrorSlowIsNot(t *testing.T) {
	bin := bytes.Repeat([]byte("x"), 4000)
	slow := &fakeGitHub{tag: "1.0.5", binary: bin, chunk: 500, pause: 50 * time.Millisecond}
	_, c := slow.serve(t)
	c.Stall, c.Tries = 300*time.Millisecond, 1
	rel, _ := c.Latest(context.Background())
	if _, err := c.Fetch(context.Background(), rel, testAsset, t.TempDir()); err != nil {
		t.Fatalf("медленную загрузку оборвали: %v", err)
	}

	silent := &fakeGitHub{tag: "1.0.5", binary: bin, chunk: 2000, pause: 600 * time.Millisecond}
	_, c = silent.serve(t)
	c.Stall, c.Tries = 200*time.Millisecond, 1
	rel, _ = c.Latest(context.Background())
	if _, err := c.Fetch(context.Background(), rel, testAsset, t.TempDir()); err == nil || !strings.Contains(err.Error(), "молчит") {
		t.Fatalf("тишина не оборвала загрузку: %v", err)
	}
}
