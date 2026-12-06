package desk

// Обновления в окне приложения. Приложение агент ставит сам, пока человек
// не снял «Обновлять само» в его настройках: тогда агент только проверяет
// выпуски, а окно показывает «есть новая» и кнопку «Обновить». Как
// обновляется сам агент («по кнопке» или «сам»), решает Сёма — режим
// меняется на экране агента, а в окне видна новая версия и кнопка.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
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

// Сколько окно следит за установщиком агента: столько же, сколько он
// самое большее работает, плюс перезапуск. Шаги — переменные ради тестов.
var (
	watchTick    = time.Second
	restartGrace = 15 * time.Second
)

// beginUpdate — занять «обновление идёт». Занято — false: второе нажатие,
// пока идёт первое, второй установки не запускает. 6 декабря 2026 десять
// нажатий за две минуты запустили десять установщиков, а окно молчало.
func (d *Desk) beginUpdate(what string) bool {
	d.mu.Lock()
	if d.state.Updating != "" {
		d.mu.Unlock()
		return false
	}
	d.state.Updating, d.state.UpdateErr, d.state.UpdateNote = what, "", ""
	d.mu.Unlock()
	d.push()
	return true
}

// setUpdating — новая строка хода.
func (d *Desk) setUpdating(what string) {
	d.mu.Lock()
	changed := d.state.Updating != what
	d.state.Updating = what
	d.mu.Unlock()
	if changed {
		d.push()
	}
}

// endUpdate — обновление кончилось: итог словами или ошибка.
func (d *Desk) endUpdate(note string, err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	d.mu.Lock()
	d.state.Updating, d.state.UpdateNote, d.state.UpdateErr = "", note, msg
	d.mu.Unlock()
	d.push()
}

// clock — «20:45»: итог проверки говорит, когда она была.
func clock() string { return time.Now().Format("15:04") }

// sizeText — «3,1 из 12 МБ»; размер неизвестен — «3,1 МБ».
func sizeText(done, total int64) string {
	mb := func(n int64) string {
		return strings.Replace(fmt.Sprintf("%.1f", float64(n)/(1<<20)), ".", ",", 1)
	}
	if total > 0 {
		return mb(done) + " из " + mb(total) + " МБ"
	}
	return mb(done) + " МБ"
}

// appPass — проход по выпускам приложения: install — поставить новее,
// иначе только узнать. Возвращает номер (поставленный или последний),
// есть ли новее поставленного и ошибку; что показать, решает тот, кто звал.
func (d *Desk) appPass(install bool) (string, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), update.InstallLimit)
	defer cancel()
	if install {
		ver, fresh, err := d.apps.Refresh(ctx)
		if err != nil {
			return "", false, err
		}
		d.setAppNewer("")
		if fresh {
			d.restartHelper()
		}
		return ver, false, nil
	}
	latest, newer, err := d.apps.Check(ctx)
	if err != nil {
		return "", false, err
	}
	if newer {
		d.setAppNewer(latest)
	} else {
		d.setAppNewer("")
	}
	return latest, newer, nil
}

// checkApp — проход по выпускам приложения без окна: раз в несколько часов
// и при включении «Обновлять само». Ошибка видна строкой в окне.
func (d *Desk) checkApp(install bool) {
	latest, newer, err := d.appPass(install)
	if err != nil {
		log.Printf("%v", err)
		d.setUpdateErr(err)
		return
	}
	d.setUpdateErr(nil)
	if newer {
		log.Printf("приложение: вышла %s, ставится по кнопке", latest)
	}
}

// updateApp — «Обновить» у приложения. Новое приложение перезапускается и
// видит итог, когда снова на связи: состояние держит агент.
func (d *Desk) updateApp() {
	if !d.beginUpdate("Ставлю приложение…") {
		return
	}
	ver, _, err := d.appPass(true)
	if err != nil {
		log.Printf("%v", err)
		d.endUpdate("", err)
		return
	}
	if ver == "" { // SEMA_DESK_APP: своя сборка
		d.endUpdate("Приложение — своя сборка, выпуски его не трогают", nil)
		return
	}
	d.endUpdate("Приложение "+ver+" — последнее · "+clock(), nil)
}

// updateAgent — «Обновить» у агента: поставить последний выпуск тем же
// путём, каким ставит Сёма, и следить за установщиком до конца. Удачная
// установка перезапускает агента, приложение переподключается.
func (d *Desk) updateAgent() {
	d.mu.Lock()
	u := d.updater
	d.mu.Unlock()
	if u == nil {
		return
	}
	if !d.beginUpdate("Проверяю выпуск агента…") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	in := u.Check(ctx)
	cancel()
	d.refreshAgentNewer()
	switch {
	case in.Error != "":
		d.endUpdate("", fmt.Errorf("агент: выпуски не узнать: %s", in.Error))
		return
	case !in.Newer || in.Latest == "":
		d.endUpdate("Агент "+in.Version+" — последний · "+clock(), nil)
		return
	}
	d.setUpdating("Ставлю агента " + in.Latest + "…")
	since := time.Now()
	ctx, cancel = context.WithTimeout(context.Background(), time.Minute)
	_, err := u.Install(ctx, in.Latest)
	cancel()
	if err != nil {
		log.Printf("обновление: %s не поставить: %v", in.Latest, err)
		d.endUpdate("", fmt.Errorf("агент %s: %w", in.Latest, err))
		return
	}
	d.watchInstall(in.Latest, since)
}

// watchInstall — установщик агента живёт отдельным процессом: ход окно
// видит по progress.json, итог — по result.json. Удачная установка
// перезапускает агента, и наблюдение кончается вместе с ним; неудачная —
// ошибка в окне и кнопка «Ещё раз».
func (d *Desk) watchInstall(version string, since time.Time) {
	since = since.Add(-time.Second)
	deadline := time.Now().Add(update.InstallLimit + time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(watchTick)
		if r, ok := update.ReadResult(d.home); ok && r.Version == version && r.At.After(since) {
			if !r.OK {
				d.endUpdate("", fmt.Errorf("агент %s не поставлен: %s", version, r.Why))
				return
			}
			d.setUpdating("Агент " + version + " поставлен, перезапускаюсь…")
			time.Sleep(restartGrace)
			// жив — значит, перезапуска не было: так бывает, когда версия
			// уже стояла
			d.endUpdate("Агент "+version+" поставлен · "+clock(), nil)
			return
		}
		if p, ok := update.ReadProgress(d.home); ok && p.Version == version && p.At.After(since) {
			d.setUpdating("Ставлю агента " + version + ": " + sizeText(p.Done, p.Total))
		}
	}
	d.endUpdate("", fmt.Errorf("агент %s: установка не кончилась за %s — подробности в update/apply.log",
		version, update.InstallLimit))
}

// checkAll — «Проверить сейчас»: оба выпуска, приложение при «Обновлять
// само» ставится сразу. Итог виден всегда — и «обновлений нет» тоже:
// молчание после нажатия выглядит как сломанная кнопка.
func (d *Desk) checkAll() {
	if !d.beginUpdate("Проверяю выпуски…") {
		return
	}
	var errs []string
	app, appNewer, err := d.appPass(d.appAuto())
	if err != nil {
		log.Printf("%v", err)
		errs = append(errs, err.Error())
	}
	agent, agentNewer := "", false
	d.mu.Lock()
	u := d.updater
	d.mu.Unlock()
	if u != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		in := u.Check(ctx)
		cancel()
		agent, agentNewer = in.Version, in.Newer && !in.Dev
		if in.Error != "" {
			errs = append(errs, "агент: выпуски не узнать: "+in.Error)
		}
	}
	d.refreshAgentNewer()
	if len(errs) > 0 {
		d.endUpdate("", errors.New(strings.Join(errs, "; ")))
		return
	}
	if appNewer || agentNewer {
		d.endUpdate("Есть новее — кнопка «Обновить» выше · "+clock(), nil)
		return
	}
	var have []string
	if app != "" {
		have = append(have, "приложение "+app)
	}
	if agent != "" {
		have = append(have, "агент "+agent)
	}
	note := "Обновлений нет"
	if len(have) > 0 {
		note += ": " + strings.Join(have, ", ")
	}
	d.endUpdate(note+" · "+clock(), nil)
}
