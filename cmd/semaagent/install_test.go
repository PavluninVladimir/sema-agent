package main

// Установщик deploy/install.sh в чистом доме: --from вместо сети,
// --no-start вместо launchctl/systemctl. На CI под Ubuntu sh — это dash,
// поэтому тот же тест держит и «сценарий без башизмов».

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/PavluninVladimir/sema-agent/internal/update"
)

// fakeRelease — папка выпуска: бинарник-заглушка, отвечающий на -version,
// и SHA256SUMS к нему.
func fakeRelease(t *testing.T, osName, version string) string {
	t.Helper()
	dir := t.TempDir()
	name := "semaagent-" + osName + "-amd64"
	body := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = -version ]; then echo %s; exit 0; fi\necho \"$@\" >>\"$HOME/calls\"\n", version)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	sums := hex.EncodeToString(sum[:]) + "  " + name + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runInstall — install.sh под чужим HOME; вывод и ошибка.
func runInstall(t *testing.T, home, osName string, args ...string) (string, error) {
	t.Helper()
	script, _ := filepath.Abs(filepath.Join("..", "..", "deploy", "install.sh"))
	cmd := exec.Command("sh", append([]string{script, "--no-start"}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME=", "SEMA_INSTALL_OS="+osName,
		"SEMA_INSTALL_ARCH=amd64", "SEMA_INSTALL_AS_ROOT=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var plistArgs = regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>(.*?)</array>`)
var plistString = regexp.MustCompile(`<string>([^<]*)</string>`)

// serviceArgs — аргументы агента в файле службы (без самого бинарника).
func serviceArgs(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(path, ".plist") {
		m := plistArgs.FindSubmatch(raw)
		if m == nil {
			t.Fatalf("в %s нет ProgramArguments", path)
		}
		var out []string
		for _, s := range plistString.FindAllSubmatch(m[1], -1) {
			out = append(out, string(s[1]))
		}
		return out[1:]
	}
	m := regexp.MustCompile(`(?m)^ExecStart=(.*)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("в %s нет ExecStart", path)
	}
	return strings.Fields(string(m[1]))[1:]
}

// flagValue — значение флага в аргументах службы ("" — нет флага);
// заодно каждый флаг обязан быть известен агенту.
func flagValue(t *testing.T, args []string, name string) (string, bool) {
	t.Helper()
	fs := flag.NewFlagSet("проверка", flag.ContinueOnError)
	newFlags(fs)
	val, found := "", false
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			continue
		}
		f := strings.TrimPrefix(args[i], "-")
		def := fs.Lookup(f)
		if def == nil {
			t.Fatalf("служба передаёт флаг -%s, которого агент не знает: служба не поднимется", f)
		}
		_, isBool := def.Value.(interface{ IsBoolFlag() bool })
		v := ""
		if !isBool && i+1 < len(args) {
			v = args[i+1]
			i++
		}
		if f == name {
			val, found = v, true
		}
	}
	return val, found
}

func mustDaemon(t *testing.T, args []string, how string) {
	t.Helper()
	if _, ok := flagValue(t, args, "daemon"); !ok {
		t.Fatalf("служба без -daemon — без Сёмы агент не станет демоном: %v", args)
	}
	if v, _ := flagValue(t, args, "update-via"); v != how || !update.ValidVia(v) {
		t.Fatalf("-update-via %q, ждали %q — понятный агенту способ", v, how)
	}
	if v, _ := flagValue(t, args, "home"); !strings.HasSuffix(v, ".sema-agent") {
		t.Fatalf("-home %q: каталог состояния назван не явно", v)
	}
}

// Linux: бинарник сверен и стоит, юнит человека с -daemon; повтор поверх
// сохраняет -link прежней службы и кладёт прежний бинарник в .prev.
func TestInstallLinuxFreshAndAgain(t *testing.T) {
	home := t.TempDir()
	out, err := runInstall(t, home, "linux", "--from", fakeRelease(t, "linux", "1.0.7"))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	bin := filepath.Join(home, ".local", "bin", "semaagent")
	if v, err := exec.Command(bin, "-version").Output(); err != nil || strings.TrimSpace(string(v)) != "1.0.7" {
		t.Fatalf("бинарник не стоит: %q %v", v, err)
	}
	if st, _ := os.Stat(filepath.Join(home, ".sema-agent")); st == nil || st.Mode().Perm() != 0o700 {
		t.Fatal("каталог состояния не 0700")
	}
	unit := filepath.Join(home, ".config", "systemd", "user", "semaagent.service")
	args := serviceArgs(t, unit)
	mustDaemon(t, args, "systemd-user:semaagent")
	if _, ok := flagValue(t, args, "link"); ok {
		t.Fatalf("новая установка выдумала -link: %v", args)
	}
	if !strings.Contains(out, "-enroll <код>") {
		t.Fatalf("без Сёмы не сказано, как подключить:\n%s", out)
	}

	// прежняя служба по старому шаблону
	raw, _ := os.ReadFile(unit)
	old := regexp.MustCompile(`(?m)^ExecStart=.*$`).ReplaceAllString(string(raw),
		"ExecStart=%h/.local/bin/semaagent -link 192.0.2.10:8766 -update-via systemd-user:semaagent -home %h/.sema-agent")
	_ = os.WriteFile(unit, []byte(old), 0o644)
	if out, err := runInstall(t, home, "linux", "--from", fakeRelease(t, "linux", "1.0.8")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if v, _ := flagValue(t, serviceArgs(t, unit), "link"); v != "192.0.2.10:8766" {
		t.Fatalf("адрес провода прежней службы потерян: %q", v)
	}
	if v, _ := exec.Command(bin+".prev", "-version").Output(); strings.TrimSpace(string(v)) != "1.0.7" {
		t.Fatalf("прежний бинарник не сохранён рядом: %q", v)
	}
}

// Сумма не сошлась — не тронуто ничего: ни бинарник, ни служба.
func TestInstallRefusesBadSum(t *testing.T) {
	home := t.TempDir()
	if out, err := runInstall(t, home, "linux", "--from", fakeRelease(t, "linux", "1.0.7")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	unit := filepath.Join(home, ".config", "systemd", "user", "semaagent.service")
	before, _ := os.ReadFile(unit)
	bad := fakeRelease(t, "linux", "6.6.6")
	_ = os.WriteFile(filepath.Join(bad, "semaagent-linux-amd64"), []byte("#!/bin/sh\necho 6.6.6\n"), 0o755)
	out, err := runInstall(t, home, "linux", "--from", bad)
	if err == nil || !strings.Contains(out, "не сошлась") {
		t.Fatalf("подменённый бинарник принят:\n%s", out)
	}
	v, _ := exec.Command(filepath.Join(home, ".local", "bin", "semaagent"), "-version").Output()
	if strings.TrimSpace(string(v)) != "1.0.7" {
		t.Fatalf("бинарник заменён подменой: %q", v)
	}
	if after, _ := os.ReadFile(unit); string(after) != string(before) {
		t.Fatal("служба переписана, хотя ставить было нечего")
	}
}

// Мак: служба launchd с -daemon; прежняя служба *.semaagent отдаёт свою
// метку и -link — второй службы не появляется.
func TestInstallMacKeepsOldLabelAndLink(t *testing.T) {
	home := t.TempDir()
	agents := filepath.Join(home, "Library", "LaunchAgents")
	_ = os.MkdirAll(agents, 0o755)
	old := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>com.example.semaagent</string>
  <key>ProgramArguments</key><array>
    <string>/Users/x/.local/bin/semaagent</string>
    <string>-link</string><string>sema.local:8766</string>
    <string>-home</string><string>/Users/x/.sema-agent</string>
  </array>
</dict></plist>
`
	_ = os.WriteFile(filepath.Join(agents, "com.example.semaagent.plist"), []byte(old), 0o644)
	out, err := runInstall(t, home, "darwin", "--from", fakeRelease(t, "darwin", "1.0.7"))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	entries, _ := os.ReadDir(agents)
	if len(entries) != 1 || entries[0].Name() != "com.example.semaagent.plist" {
		t.Fatalf("служб стало не одна или сменилась метка: %v", entries)
	}
	plist := filepath.Join(agents, "com.example.semaagent.plist")
	args := serviceArgs(t, plist)
	mustDaemon(t, args, "launchd:com.example.semaagent")
	if v, _ := flagValue(t, args, "link"); v != "sema.local:8766" {
		t.Fatalf("-link прежней службы потерян: %v", args)
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("plutil", "-lint", plist).CombinedOutput(); err != nil {
			t.Fatalf("plist не проходит plutil: %s", out)
		}
	}

	fresh := t.TempDir()
	if out, err := runInstall(t, fresh, "darwin", "--from", fakeRelease(t, "darwin", "1.0.7")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	} else if !strings.Contains(out, "окно подключения") {
		t.Fatalf("на маке не сказано про окно подключения:\n%s", out)
	}
	args = serviceArgs(t, filepath.Join(fresh, "Library", "LaunchAgents", "io.github.pavluninvladimir.semaagent.plist"))
	if _, ok := flagValue(t, args, "link"); ok {
		t.Fatalf("новая установка выдумала -link: %v", args)
	}
}

// --code подключает Сёму через -enroll -add; без --sema — отказ до
// установки.
func TestInstallWithCode(t *testing.T) {
	home := t.TempDir()
	out, err := runInstall(t, home, "linux", "--code", "42")
	if err == nil || !strings.Contains(out, "--sema") {
		t.Fatalf("--code без --sema принят:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "semaagent")); err == nil {
		t.Fatal("отказ, а бинарник поставлен")
	}
	if out, err := runInstall(t, home, "linux", "--from", fakeRelease(t, "linux", "1.0.7"),
		"--sema", "https://sema.example.org", "--code", "42"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(home, "calls"))
	if !strings.Contains(string(calls), "-enroll 42 -sema https://sema.example.org -add -home "+filepath.Join(home, ".sema-agent")) {
		t.Fatalf("Сёма подключена не так: %q", calls)
	}
}

// --remove снимает службу и бинарник, удостоверения остаются.
func TestInstallRemoveKeepsIdentity(t *testing.T) {
	home := t.TempDir()
	if out, err := runInstall(t, home, "darwin", "--from", fakeRelease(t, "darwin", "1.0.7")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	cert := filepath.Join(home, ".sema-agent", "cert.pem")
	_ = os.WriteFile(cert, []byte("удостоверение"), 0o600)
	if out, err := runInstall(t, home, "darwin", "--remove"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "semaagent")); err == nil {
		t.Fatal("бинарник остался")
	}
	if entries, _ := os.ReadDir(filepath.Join(home, "Library", "LaunchAgents")); len(entries) != 0 {
		t.Fatalf("служба осталась: %v", entries)
	}
	if _, err := os.Stat(cert); err != nil {
		t.Fatal("--remove стёр удостоверение")
	}
}
