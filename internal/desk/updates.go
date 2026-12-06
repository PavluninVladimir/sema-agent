package desk

// Обновления в окне приложения. Приложение агент ставит сам, пока человек
// не снял «Обновлять само» в его настройках: тогда агент только проверяет
// выпуски, а окно показывает «есть новая» и кнопку «Обновить». Как
// обновляется сам агент («по кнопке» или «сам»), решает Сёма — режим
// меняется на экране агента, а в окне видна новая версия и кнопка.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/update"
)

// AgentUpdater — выпуски самого агента (update.Checker).
type AgentUpdater interface {
	Info() update.Info
	Check(ctx context.Context) update.Info
	Install(ctx context.Context, version string) (update.Info, error)
}

// prefs — что человек выбрал в настройках приложения; живёт у агента,
// потому что ставит приложение агент.
type prefs struct {
	AppAuto bool `json:"приложение_само"`
}

func prefsPath(home string) string { return filepath.Join(home, "desk.json") }

// loadPrefs — по умолчанию приложение обновляется само: работы у него
// нет, только рисунок.
func loadPrefs(home string) prefs {
	p := prefs{AppAuto: true}
	if raw, err := os.ReadFile(prefsPath(home)); err == nil {
		_ = json.Unmarshal(raw, &p)
	}
	return p
}

func savePrefs(home string, p prefs) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(prefsPath(home), append(body, '\n'))
}

// SetAgentUpdater — выпуски агента и его экран в Сёме, где выбирают, как
// он обновляется.
func (d *Desk) SetAgentUpdater(u AgentUpdater, page string) {
	d.mu.Lock()
	d.updater = u
	d.state.AgentPage = page
	d.mu.Unlock()
	d.refreshAgentNewer()
}

// refreshAgentNewer — есть ли выпуск агента новее: без сети, по тому, что
// узнала последняя проверка.
func (d *Desk) refreshAgentNewer() {
	d.mu.Lock()
	u := d.updater
	d.mu.Unlock()
	newer := ""
	if u != nil {
		if in := u.Info(); in.Newer && !in.Dev {
			newer = in.Latest
		}
	}
	d.mu.Lock()
	changed := d.state.AgentNewer != newer
	d.state.AgentNewer = newer
	d.mu.Unlock()
	if changed {
		d.push()
	}
}

func (d *Desk) appAuto() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.prefs.AppAuto
}

// setAppAuto — человек переключил «Обновлять само». Включили — новая
// версия, если она уже известна, ставится сразу.
func (d *Desk) setAppAuto(on bool) {
	d.mu.Lock()
	d.prefs.AppAuto = on
	d.state.AppAuto = on
	p := d.prefs
	d.mu.Unlock()
	if err := savePrefs(d.home, p); err != nil {
		log.Printf("приложение: настройку обновления не сохранить: %v", err)
	}
	if on {
		log.Printf("приложение: обновляется само")
	} else {
		log.Printf("приложение: обновляется по кнопке")
	}
	d.push()
	if on {
		go d.checkApp(true)
	}
}

func (d *Desk) setAppNewer(v string) {
	d.mu.Lock()
	changed := d.state.AppNewer != v
	d.state.AppNewer = v
	d.mu.Unlock()
	if changed {
		d.push()
	}
}

// setUpdateErr — чем кончилась последняя попытка обновить по кнопке или
// проверить; nil — стереть.
func (d *Desk) setUpdateErr(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	d.mu.Lock()
	changed := d.state.UpdateErr != msg
	d.state.UpdateErr = msg
	d.mu.Unlock()
	if changed {
		d.push()
	}
}

// checkApp — проход по выпускам приложения: install — поставить новее
// (само или по кнопке), иначе только узнать, есть ли новее.
func (d *Desk) checkApp(install bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if install {
		_, fresh, err := d.apps.Refresh(ctx)
		if err != nil {
			log.Printf("%v", err)
			d.setUpdateErr(err)
			return
		}
		d.setUpdateErr(nil)
		d.setAppNewer("")
		if fresh {
			d.restartHelper()
		}
		return
	}
	latest, newer, err := d.apps.Check(ctx)
	if err != nil {
		log.Printf("%v", err)
		d.setUpdateErr(err)
		return
	}
	d.setUpdateErr(nil)
	if newer {
		log.Printf("приложение: вышла %s, ставится по кнопке", latest)
		d.setAppNewer(latest)
	} else {
		d.setAppNewer("")
	}
}

// updateAgent — «Обновить» у агента: поставить последний выпуск тем же
// путём, каким ставит Сёма. Агент перезапустится сам, приложение
// переподключится.
func (d *Desk) updateAgent() {
	d.mu.Lock()
	u := d.updater
	d.mu.Unlock()
	if u == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	in := u.Check(ctx)
	if !in.Newer || in.Latest == "" {
		if in.Error != "" {
			d.setUpdateErr(fmt.Errorf("агент: выпуски не узнать: %s", in.Error))
		} else {
			d.setUpdateErr(nil)
		}
		d.refreshAgentNewer()
		return
	}
	if _, err := u.Install(ctx, in.Latest); err != nil {
		log.Printf("обновление: %s не поставить: %v", in.Latest, err)
		d.setUpdateErr(fmt.Errorf("агент %s: %w", in.Latest, err))
		return
	}
	d.setUpdateErr(nil)
}

// checkAll — «Проверить сейчас»: оба выпуска; приложение при «Обновлять
// само» ставится сразу.
func (d *Desk) checkAll() {
	d.checkApp(d.appAuto())
	d.mu.Lock()
	u := d.updater
	d.mu.Unlock()
	if u != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		in := u.Check(ctx)
		cancel()
		if in.Error != "" {
			d.setUpdateErr(fmt.Errorf("агент: выпуски не узнать: %s", in.Error))
		}
	}
	d.refreshAgentNewer()
}
