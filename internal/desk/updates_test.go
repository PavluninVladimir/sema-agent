package desk

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/update"
)

// testDesk — рабочий стол с подставным GitHub: приложение 1.0.1 уже
// поставлено, вышла 1.0.2.
func testDesk(t *testing.T) (*Desk, *fakeReleases) {
	rel := &fakeReleases{}
	rel.set("1.0.1", appZip(t, "1.0.1"))
	_, client := rel.serve(t)
	a := testApps(t, client)
	if _, _, err := a.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	rel.set("1.0.2", appZip(t, "1.0.2"))
	d := New(a.home, nil, nil)
	d.apps = a
	return d, rel
}

// «Обновлять само» снято: выпуск только замечен, ставит его кнопка.
func TestAppAutoOffWaitsForButton(t *testing.T) {
	d, _ := testDesk(t)
	d.setAppAuto(false)
	d.checkApp(d.appAuto())
	if v := d.apps.installed(); v != "1.0.1" {
		t.Fatalf("поставлено %s без кнопки", v)
	}
	if d.state.AppNewer != "1.0.2" {
		t.Fatalf("новая версия не показана: %+v", d.state)
	}
	d.checkApp(true) // «Обновить»
	if v := d.apps.installed(); v != "1.0.2" || d.state.AppNewer != "" {
		t.Fatalf("после кнопки: %s, %+v", v, d.state)
	}
}

// Выбор переживает перезапуск и уходит приложению даже выключенным.
func TestAppAutoRemembered(t *testing.T) {
	d, _ := testDesk(t)
	if !d.state.AppAuto {
		t.Fatal("по умолчанию приложение обновляется само")
	}
	d.setAppAuto(false)
	again := New(d.home, nil, nil)
	if again.appAuto() || again.state.AppAuto {
		t.Fatal("выбор не запомнился")
	}
	raw, _ := json.Marshal(again.state)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if v, ok := m["приложение_само"]; !ok || v != false {
		t.Fatalf("приложение не узнает, что обновление снято: %s", raw)
	}
}

type fakeAgent struct {
	info      update.Info
	installed string
	calls     int
	fail      error
	// что «установщик» положит в <дом>/update после запуска
	home     string
	progress *update.Progress
	result   *update.Result
}

func (f *fakeAgent) Info() update.Info                 { return f.info }
func (f *fakeAgent) Check(context.Context) update.Info { return f.info }
func (f *fakeAgent) Install(_ context.Context, v string) (update.Info, error) {
	f.calls++
	if f.fail != nil {
		return f.info, f.fail
	}
	f.installed = v
	if f.progress != nil {
		writeUpdateFile(f.home, "progress.json", f.progress)
	}
	if f.result != nil {
		writeUpdateFile(f.home, "result.json", f.result)
	}
	return f.info, nil
}

func writeUpdateFile(home, name string, v any) {
	_ = os.MkdirAll(update.Dir(home), 0o700)
	b, _ := json.Marshal(v)
	_ = os.WriteFile(filepath.Join(update.Dir(home), name), b, 0o644)
}

func fastWatch(t *testing.T) {
	tick, grace := watchTick, restartGrace
	watchTick, restartGrace = 5*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { watchTick, restartGrace = tick, grace })
}

func (d *Desk) snapshot() state {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state
}

// Новый выпуск агента виден в окне, «Обновить» ставит именно его и ждёт
// итога установщика; отказ установки показывается словами.
func TestAgentNewerAndButton(t *testing.T) {
	fastWatch(t)
	d, _ := testDesk(t)
	ag := &fakeAgent{info: update.Info{Version: "1.0.5", Latest: "1.0.6", Newer: true}, home: d.home}
	ag.result = &update.Result{Version: "1.0.6", From: "1.0.5", OK: true, At: time.Now().UTC()}
	d.SetAgentUpdater(ag, "settings:agents@мак")
	if d.state.AgentNewer != "1.0.6" || d.state.AgentPage != "settings:agents@мак" {
		t.Fatalf("%+v", d.state)
	}
	d.updateAgent()
	if st := d.snapshot(); ag.installed != "1.0.6" || st.UpdateErr != "" || st.Updating != "" ||
		!strings.HasPrefix(st.UpdateNote, "Агент 1.0.6 поставлен") {
		t.Fatalf("поставлено %q, состояние %+v", ag.installed, st)
	}
	ag.fail = errors.New("обновление на этой машине не настроено")
	d.updateAgent()
	if d.snapshot().UpdateErr == "" {
		t.Fatal("отказ установки не показан")
	}
	ag.info = update.Info{Version: "1.0.6", Latest: "1.0.6"}
	d.refreshAgentNewer()
	if d.state.AgentNewer != "" {
		t.Fatalf("новой версии нет, а показана %q", d.state.AgentNewer)
	}
}

// Установщик качает медленно — окно видит, сколько скачано; установщик
// не справился — причина в окне, а не тишина.
func TestAgentInstallShowsProgressAndFailure(t *testing.T) {
	fastWatch(t)
	d, _ := testDesk(t)
	ag := &fakeAgent{info: update.Info{Version: "1.0.8", Latest: "1.0.10", Newer: true}, home: d.home}
	ag.progress = &update.Progress{Version: "1.0.10", Done: 3 << 20, Total: 12 << 20, At: time.Now().UTC()}
	d.SetAgentUpdater(ag, "")
	done := make(chan struct{})
	go func() { d.updateAgent(); close(done) }()
	waitFor(t, func() bool { return strings.Contains(d.snapshot().Updating, "3,0 из 12,0 МБ") })

	// второе нажатие, пока идёт первое, второй установки не запускает
	d.updateAgent()
	if ag.calls != 1 {
		t.Fatalf("установщиков запущено %d", ag.calls)
	}

	writeUpdateFile(d.home, "result.json", update.Result{Version: "1.0.10", From: "1.0.8",
		Why: "semaagent-darwin-arm64: github.com молчит дольше 1m0s", At: time.Now().UTC()})
	<-done
	st := d.snapshot()
	if st.Updating != "" || !strings.Contains(st.UpdateErr, "агент 1.0.10 не поставлен: semaagent-darwin-arm64: github.com молчит") {
		t.Fatalf("неудача не показана: %+v", st)
	}
}

// «Проверить сейчас» говорит и тогда, когда обновлений нет.
func TestCheckNowSaysNothingNew(t *testing.T) {
	t.Setenv("SEMA_DESK_APP", "/своя/сборка")
	d := New(t.TempDir(), nil, nil)
	d.SetAgentUpdater(&fakeAgent{info: update.Info{Version: "1.0.10", Latest: "1.0.10"}}, "")
	d.checkAll()
	st := d.snapshot()
	if st.Updating != "" || st.UpdateErr != "" || !strings.HasPrefix(st.UpdateNote, "Обновлений нет: агент 1.0.10 · ") {
		t.Fatalf("%+v", st)
	}
}
