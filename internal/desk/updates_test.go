package desk

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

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
	fail      error
}

func (f *fakeAgent) Info() update.Info                 { return f.info }
func (f *fakeAgent) Check(context.Context) update.Info { return f.info }
func (f *fakeAgent) Install(_ context.Context, v string) (update.Info, error) {
	if f.fail != nil {
		return f.info, f.fail
	}
	f.installed = v
	return f.info, nil
}

// Новый выпуск агента виден в окне, «Обновить» ставит именно его, а
// отказ установки показывается словами.
func TestAgentNewerAndButton(t *testing.T) {
	d, _ := testDesk(t)
	ag := &fakeAgent{info: update.Info{Version: "1.0.5", Latest: "1.0.6", Newer: true}}
	d.SetAgentUpdater(ag, "settings:agents@мак")
	if d.state.AgentNewer != "1.0.6" || d.state.AgentPage != "settings:agents@мак" {
		t.Fatalf("%+v", d.state)
	}
	d.updateAgent()
	if ag.installed != "1.0.6" || d.state.UpdateErr != "" {
		t.Fatalf("поставлено %q, ошибка %q", ag.installed, d.state.UpdateErr)
	}
	ag.fail = errors.New("обновление на этой машине не настроено")
	d.updateAgent()
	if d.state.UpdateErr == "" {
		t.Fatal("отказ установки не показан")
	}
	ag.info = update.Info{Version: "1.0.6", Latest: "1.0.6"}
	d.refreshAgentNewer()
	if d.state.AgentNewer != "" {
		t.Fatalf("новой версии нет, а показана %q", d.state.AgentNewer)
	}
}
