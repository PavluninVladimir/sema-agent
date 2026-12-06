package desk

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/PavluninVladimir/sema-agent/internal/update"
)

type zipEntry struct {
	name string
	body string
	mode os.FileMode
}

func makeZip(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		h.SetMode(e.mode)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if e.body != "" {
			if _, err := f.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// appZip — архив выпуска, как его собирает sema-mac: каталог бандла
// первым уровнем, исполняемый бинарник.
func appZip(t *testing.T, version string) []byte {
	return makeZip(t,
		zipEntry{name: "SemaMac.app/", mode: os.ModeDir | 0o755},
		zipEntry{name: "SemaMac.app/Contents/Info.plist", body: "<plist>" + version + "</plist>", mode: 0o644},
		zipEntry{name: "SemaMac.app/Contents/MacOS/semadesk", body: "#!/bin/sh\necho " + version + "\n", mode: 0o755},
	)
}

// fakeReleases — GitHub с одним последним выпуском sema-mac.
type fakeReleases struct {
	mu      sync.Mutex
	version string
	archive []byte
	sum     string // подменить сумму
	fail    bool
	calls   atomic.Int32
}

func (f *fakeReleases) set(version string, archive []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version, f.archive, f.sum = version, archive, ""
}

func (f *fakeReleases) serve(t *testing.T) (*httptest.Server, *update.Client) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.fail {
			http.Error(w, "нет", http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/repos/o/sema-mac/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": f.version, "html_url": srv.URL + "/page",
				"assets": []map[string]string{
					{"name": appAsset, "browser_download_url": srv.URL + "/dl/" + appAsset},
					{"name": update.SumsName, "browser_download_url": srv.URL + "/dl/" + update.SumsName},
				},
			})
		case "/dl/" + appAsset:
			_, _ = w.Write(f.archive)
		case "/dl/" + update.SumsName:
			sum := f.sum
			if sum == "" {
				h := sha256.Sum256(f.archive)
				sum = hex.EncodeToString(h[:])
			}
			fmt.Fprintf(w, "%s  %s\n", sum, appAsset)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	host, _ := url.Parse(srv.URL)
	return srv, &update.Client{Repo: "o/sema-mac", API: srv.URL,
		Allowed: func(u *url.URL) bool { return u.Host == host.Host }}
}

func testApps(t *testing.T, c *update.Client) *apps {
	t.Setenv("SEMA_MAC_APP", "")
	return &apps{home: t.TempDir(), client: c}
}

// Первая установка и обновление: бандл на своём месте, номер записан,
// временного рядом не осталось; тот же номер второй раз не ставится.
func TestAppInstallsAndUpdatesItself(t *testing.T) {
	rel := &fakeReleases{}
	rel.set("1.0.1", appZip(t, "1.0.1"))
	_, client := rel.serve(t)
	a := testApps(t, client)
	registered := 0
	a.register = func(string) { registered++ }

	bin, err := a.Binary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if bin != filepath.Join(a.home, "tools", "SemaMac.app", "Contents", "MacOS", "semadesk") {
		t.Fatalf("бинарник не там: %s", bin)
	}
	st, err := os.Stat(bin)
	if err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("бинарник не исполняемый: %v %v", st, err)
	}
	if v := a.installed(); v != "1.0.1" {
		t.Fatalf("поставлено %q", v)
	}

	// тот же выпуск — ничего не ставится
	if _, fresh, err := a.Refresh(context.Background()); err != nil || fresh {
		t.Fatalf("тот же выпуск поставлен заново: %v %v", fresh, err)
	}

	rel.set("1.0.2", appZip(t, "1.0.2"))
	v, fresh, err := a.Refresh(context.Background())
	if err != nil || !fresh || v != "1.0.2" {
		t.Fatalf("обновление: %q %v %v", v, fresh, err)
	}
	body, _ := os.ReadFile(bin)
	if !strings.Contains(string(body), "1.0.2") {
		t.Fatalf("на месте старый бинарник: %q", body)
	}
	if registered != 2 {
		t.Fatalf("бандл зарегистрирован %d раз, ждали 2", registered)
	}
	left, _ := os.ReadDir(filepath.Join(a.home, "tools"))
	for _, e := range left {
		if e.Name() != "SemaMac.app" && e.Name() != "sema-mac.version" {
			t.Errorf("рядом осталось %s", e.Name())
		}
	}
}

// Сумма не сошлась — ничего не меняется: стоящее приложение остаётся,
// номер прежний.
func TestAppKeepsOldOnBadSum(t *testing.T) {
	rel := &fakeReleases{}
	rel.set("1.0.1", appZip(t, "1.0.1"))
	_, client := rel.serve(t)
	a := testApps(t, client)
	if _, err := a.Binary(context.Background()); err != nil {
		t.Fatal(err)
	}
	rel.set("1.0.2", appZip(t, "1.0.2"))
	rel.mu.Lock()
	rel.sum = strings.Repeat("0", 64)
	rel.mu.Unlock()
	if _, fresh, err := a.Refresh(context.Background()); err == nil || fresh {
		t.Fatalf("чужая сумма принята: %v %v", fresh, err)
	}
	if v := a.installed(); v != "1.0.1" {
		t.Fatalf("после отказа стоит %q", v)
	}
	body, _ := os.ReadFile(appBinary(a.appPath()))
	if !strings.Contains(string(body), "1.0.1") {
		t.Fatal("бинарник подменён")
	}
}

// Подпись не сошлась — бандл не ставится.
func TestAppRefusesUnsigned(t *testing.T) {
	rel := &fakeReleases{}
	rel.set("1.0.1", appZip(t, "1.0.1"))
	_, client := rel.serve(t)
	a := testApps(t, client)
	a.verify = func(string) error { return fmt.Errorf("подпись не сошлась") }
	if _, err := a.Binary(context.Background()); err == nil {
		t.Fatal("неподписанный бандл поставлен")
	}
	if _, err := os.Stat(a.appPath()); err == nil {
		t.Fatal("бандл лежит на месте")
	}
}

// Сети нет, а приложения нет вовсе: помощник перезапускается каждую
// минуту, но GitHub спрашивают не чаще appRetry.
func TestAppOfflineDoesNotHammerGitHub(t *testing.T) {
	rel := &fakeReleases{fail: true}
	_, client := rel.serve(t)
	a := testApps(t, client)
	for i := 0; i < 5; i++ {
		if _, err := a.Binary(context.Background()); err == nil {
			t.Fatal("без выпуска нашёлся бинарник")
		}
	}
	if n := rel.calls.Load(); n != 1 {
		t.Fatalf("GitHub спросили %d раз, ждали 1", n)
	}
}

// Сборка для разработки берётся из SEMA_MAC_APP, и в сеть житель не идёт.
func TestAppFromDevPath(t *testing.T) {
	rel := &fakeReleases{fail: true}
	_, client := rel.serve(t)
	a := &apps{home: t.TempDir(), client: client}
	dev := filepath.Join(t.TempDir(), "SemaMac.app")
	if err := os.MkdirAll(filepath.Dir(appBinary(dev)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appBinary(dev), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEMA_MAC_APP", dev)
	bin, err := a.Binary(context.Background())
	if err != nil || bin != appBinary(dev) {
		t.Fatalf("%s %v", bin, err)
	}
	if _, fresh, err := a.Refresh(context.Background()); err != nil || fresh {
		t.Fatalf("сборку для разработки обновляют: %v %v", fresh, err)
	}
	if n := rel.calls.Load(); n != 0 {
		t.Fatalf("в сеть ходили %d раз", n)
	}
}

// Бандл, собранный на месте до выноса приложения, убирается после первой
// установки: два «Сёмы» в настройках уведомлений ни к чему.
func TestAppDropsLegacyBuild(t *testing.T) {
	rel := &fakeReleases{}
	rel.set("1.0.1", appZip(t, "1.0.1"))
	_, client := rel.serve(t)
	a := testApps(t, client)
	legacy := filepath.Join(a.tools(), legacyApp)
	if err := os.MkdirAll(filepath.Join(legacy, "Contents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.tools(), "desk.swift"), []byte("//"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Binary(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{legacy, filepath.Join(a.tools(), "desk.swift")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("осталось %s", filepath.Base(p))
		}
	}
}

// Архив пришёл из сети: пути наружу, ссылки, чужие каталоги и второй
// бандл — отказ, и ничего не распаковано за пределами каталога.
func TestUnpackAppRefusesHostileArchives(t *testing.T) {
	cases := map[string][]zipEntry{
		"путь наружу": {
			{name: "SemaMac.app/", mode: os.ModeDir | 0o755},
			{name: "../evil", body: "x", mode: 0o644},
		},
		"наружу через бандл": {
			{name: "SemaMac.app/../../evil", body: "x", mode: 0o644},
		},
		"абсолютный путь": {
			{name: "/tmp/evil", body: "x", mode: 0o644},
		},
		"ссылка": {
			{name: "SemaMac.app/", mode: os.ModeDir | 0o755},
			{name: "SemaMac.app/Contents", body: "/etc", mode: os.ModeSymlink | 0o777},
		},
		"не бандл": {
			{name: "readme.txt", body: "x", mode: 0o644},
		},
		"два бандла": {
			{name: "SemaMac.app/x", body: "x", mode: 0o644},
			{name: "Other.app/x", body: "x", mode: 0o644},
		},
		"пустой": {},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			archive := filepath.Join(dir, "a.zip")
			if err := os.WriteFile(archive, makeZip(t, entries...), 0o644); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(dir, "out", "SemaMac.app")
			if err := unpackApp(archive, dst); err == nil {
				t.Fatal("архив принят")
			}
			if _, err := os.Stat(filepath.Join(dir, "evil")); err == nil {
				t.Fatal("файл лёг за пределы каталога")
			}
		})
	}
}

// Бит установки владельца из архива не переносится.
func TestUnpackAppDropsSetuid(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "a.zip")
	if err := os.WriteFile(archive, makeZip(t,
		zipEntry{name: "SemaMac.app/Contents/MacOS/semadesk", body: "x", mode: os.ModeSetuid | 0o4755},
	), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "SemaMac.app")
	if err := unpackApp(archive, dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(appBinary(dst))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&os.ModeSetuid != 0 {
		t.Fatal("бит установки владельца перенесён")
	}
}

// Приложение называет себя первой строкой — житель запоминает версию.
func TestHelperHelloRemembersVersion(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	d.fromHelper([]byte(`{"вид":"привет","версия":"1.0.4","протокол":1}`))
	if v := d.AppVersion(); v != "1.0.4" {
		t.Fatalf("версия %q", v)
	}
}

// Настоящий архив sema-mac (SEMA_MAC_ZIP=…/dist/sema-mac.zip): подпись
// переживает распаковку, иначе на arm64 приложение не запустится.
func TestAppRealArchiveKeepsSignature(t *testing.T) {
	zipPath := os.Getenv("SEMA_MAC_ZIP")
	if zipPath == "" {
		t.Skip("SEMA_MAC_ZIP не задан")
	}
	archive, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	rel := &fakeReleases{}
	rel.set("1.0.7", archive)
	_, client := rel.serve(t)
	a := testApps(t, client)
	a.verify = codesignVerify
	if _, err := a.Binary(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Версия жителя уходит приложению в строке состояния: её показывают меню
// и окно настроек.
func TestStateCarriesAgentVersion(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	d.AgentVersion("1.0.3")
	raw, err := json.Marshal(d.state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"житель":"1.0.3"`) || !strings.Contains(string(raw), `"вид":"состояние"`) {
		t.Fatalf("строка состояния: %s", raw)
	}
}
