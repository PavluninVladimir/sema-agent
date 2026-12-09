package desk

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// Поля верхнего уровня — о главной (старое приложение рисует её одну),
// «ждут» — сумма: точка у значка про всё, что ждёт человека.
func TestSemasTopIsMainWaitIsTotal(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	d.SetSemas([]SemaInfo{{Key: "work.example.org", Name: "work.example.org"}, {Key: "", Name: "sema.local", Agent: "мак"}})
	d.SemaLink("", true, time.Date(2026, 12, 6, 16, 0, 0, 0, time.Local), "")
	d.SemaLink("work.example.org", false, time.Time{}, "EOF")
	d.SemaCount("", 9)
	d.SemaCount("work.example.org", 3)
	d.SemaAddress("", "https://sema.example")
	d.SemaVersion("", "1.0.21")
	d.SemaVersion("work.example.org", "1.0.19")
	d.SemaVersion("", "") // старая Сёма версию не называет — прежняя остаётся
	st := d.state
	if !st.Link || st.Since != "16:00" || st.Wait != 12 || st.Addr != "https://sema.example" || st.Sema != "1.0.21" {
		t.Fatalf("верх состояния: %+v", st)
	}
	if st.Semas[1].Version != "1.0.19" {
		t.Fatalf("версия второй Сёмы: %+v", st.Semas[1])
	}
	if len(st.Semas) != 2 || !st.Semas[0].Main || st.Semas[1].Err != "EOF" || st.Semas[1].Wait != 3 {
		t.Fatalf("список: %+v", st.Semas)
	}
	// состав изменился — связь оставшихся не теряется
	d.SetSemas([]SemaInfo{{Key: "", Name: "sema.local"}})
	if len(d.state.Semas) != 1 || !d.state.Semas[0].Link || d.state.Wait != 9 {
		t.Fatalf("после «Убрать»: %+v", d.state)
	}
	if d.SemaAddr("") != "https://sema.example" {
		t.Fatal("адрес главной потерян")
	}
	raw, _ := json.Marshal(New(t.TempDir(), nil, nil).state)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["сёмы"].([]any); !ok {
		t.Fatalf("пустой список Сём не отдаётся списком — окно не поймёт «ни одной»: %s", raw)
	}
}

// «Подключить» из окна: ход и итог видны, ошибка Сёмы — словами.
func TestAddSemaFromWindow(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	got := make(chan [3]string, 2)
	d.SetActions(Actions{Add: func(addr, code, link string) (string, error) {
		got <- [3]string{addr, code, link}
		if code == "истёк" {
			return "", errors.New("Сёма не принял: код истёк")
		}
		return "work.example.org", nil
	}})
	d.fromHelper([]byte(`{"вид":"добавить сёму","адрес":"work.example.org","код":"42","провод":""}`))
	if a := <-got; a[0] != "work.example.org" || a[1] != "42" {
		t.Fatalf("окно передало не то: %v", a)
	}
	waitFor(t, func() bool { return d.adding() != nil && d.adding().Done == "work.example.org" })
	d.fromHelper([]byte(`{"вид":"добавить сёму","адрес":"x","код":"истёк"}`))
	<-got
	waitFor(t, func() bool { return d.adding() != nil && d.adding().Err != "" })
}

// Нажатие на уведомление второй Сёмы открывает экран у неё.
func TestClickOpensAtItsSema(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	opened := make(chan [2]string, 1)
	d.SetActions(Actions{Open: func(key, screen string) { opened <- [2]string{key, screen} }})
	d.fromHelper([]byte(`{"вид":"нажали","экран":"notifications","сёма":"work.example.org"}`))
	if o := <-opened; o[0] != "work.example.org" || o[1] != "notifications" {
		t.Fatalf("открыто не там: %v", o)
	}
}

func (d *Desk) adding() *AddView {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state.Adding
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("не дождались")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
