package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Installer — один проход установки. Поля, кроме Home, Binary и Client,
// подменяют тесты; пустые получают рабочие значения.
// InstallLimit — сколько самое большее идёт одна установка: загрузка на
// медленной сети плюс проверка и перезапуск. Окно приложения ждёт итога
// столько же.
const InstallLimit = 40 * time.Minute

type Installer struct {
	Home   string  // каталог состояния агента: там running.json и итог
	Binary string  // заменяемый бинарник (обычно свой же путь)
	Want   string  // номер; пусто — взять из просьбы <дом>/update/request
	Client *Client // выпуски
	Asset  string  // имя бинарника выпуска; пусто — для этой машины

	Restart func(ctx context.Context) error                        // перезапустить службу
	Probe   func(ctx context.Context, path string) (string, error) // номер, который называет бинарник
	Wait    time.Duration                                          // сколько ждать отметки новой версии
	Tick    time.Duration                                          // как часто смотреть отметку
}

// RestartCommand — перезапуск службы по слову способа:
// systemd:<служба>, systemd-user:<служба>, launchd:<метка>.
func RestartCommand(how string) (func(ctx context.Context) error, error) {
	kind, name, ok := strings.Cut(how, ":")
	if !ok || name == "" || strings.ContainsAny(name, " \t\n/") {
		return nil, fmt.Errorf("способ перезапуска «%s» не понят: systemd:<служба>, systemd-user:<служба> или launchd:<метка>", how)
	}
	var args []string
	switch kind {
	case "systemd":
		args = []string{"systemctl", "restart", name}
	case "systemd-user":
		args = []string{"systemctl", "--user", "restart", name}
	case "launchd":
		args = []string{"launchctl", "kickstart", "-k", "gui/" + strconv.Itoa(os.Getuid()) + "/" + name}
	default:
		return nil, fmt.Errorf("способ перезапуска «%s» не понят", kind)
	}
	return func(ctx context.Context) error {
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}, nil
}

// ProbeVersion — запустить бинарник с -version и прочитать номер.
func ProbeVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-version").Output()
	if err != nil {
		return "", fmt.Errorf("новый бинарник не запустился: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Run — поставить выпуск и вернуть итог. Итог пишется и в
// <дом>/update/result.json: его читает демон и показывает Сёма.
func (in *Installer) Run(ctx context.Context) Result {
	res := in.run(ctx)
	res.At = time.Now().UTC()
	_ = writeResult(in.Home, res)
	return res
}

func (in *Installer) run(ctx context.Context) Result {
	if err := os.MkdirAll(Dir(in.Home), 0o700); err != nil {
		return Result{Version: in.Want, Why: err.Error()}
	}
	// два установщика разом (кнопка и «сам» почти одновременно) делили бы
	// один .prev — второй ждёт первого
	unlock, err := lock(lockPath(in.Home))
	if err != nil {
		return Result{Version: in.Want, Why: "замок установки: " + err.Error()}
	}
	defer unlock()

	want := in.Want
	if want == "" {
		if want, err = takeRequest(in.Home); err != nil {
			return Result{Why: err.Error()}
		}
	}
	from := ""
	if r, ok := ReadRunning(in.Home); ok {
		from = r.Version
	}
	res := Result{Version: want, From: from}
	fail := func(format string, a ...any) Result { res.Why = fmt.Sprintf(format, a...); return res }

	if from == want {
		res.OK = true
		res.Why = "уже стоит"
		return res
	}
	bin, err := filepath.EvalSymlinks(in.Binary)
	if err != nil {
		return fail("свой бинарник не найден: %v", err)
	}
	c := in.Client
	if c == nil {
		c = NewClient("")
	}
	rel, err := c.Latest(ctx)
	if err != nil {
		return fail("%v", err)
	}
	// ставится только последний выпуск и только тот, о котором просили:
	// между вопросом и установкой мог выйти ещё один, и молча поставить
	// не то, на что нажал человек, нельзя
	if rel.Version != want {
		return fail("последний выпуск — %s, а просили %s: проверьте обновление ещё раз", rel.Version, want)
	}
	asset := in.Asset
	if asset == "" {
		asset = AssetName()
	}
	// ход загрузки — в файл: окно приложения показывает «3,1 из 12 МБ», и
	// на медленной сети видно, что установка идёт, а не висит
	cc := *c
	cc.OnProgress = func(done, total int64) {
		_ = WriteProgress(in.Home, Progress{Version: want, Done: done, Total: total, At: time.Now().UTC()})
	}
	fresh, err := cc.Fetch(ctx, rel, asset, filepath.Dir(bin))
	if err != nil {
		return fail("%v", err)
	}
	defer os.Remove(fresh) // после переименования его уже нет — не страшно
	probe := in.Probe
	if probe == nil {
		probe = ProbeVersion
	}
	got, err := probe(ctx, fresh)
	if err != nil {
		return fail("%v", err)
	}
	if got != want {
		return fail("новый бинарник называет себя «%s», а ждали %s", got, want)
	}
	prev := bin + ".prev"
	if err := copyFile(bin, prev); err != nil {
		return fail("копия прежнего бинарника: %v", err)
	}
	if err := os.Rename(fresh, bin); err != nil {
		return fail("замена бинарника: %v", err)
	}
	if in.Restart == nil {
		return fail("не задан способ перезапуска службы")
	}
	started := time.Now().UTC()
	restartErr := in.Restart(ctx)
	if restartErr == nil && in.waitRunning(ctx, want, started) {
		res.OK = true
		return res
	}
	// новая версия не поднялась: прежний бинарник обратно и ещё один
	// перезапуск — машина не должна остаться без агента
	why := "не отметилась за " + in.wait().String()
	if restartErr != nil {
		why = restartErr.Error()
	}
	if err := copyFile(prev, bin); err != nil {
		return fail("новая версия не поднялась (%s), и прежний бинарник не вернулся: %v", why, err)
	}
	_ = in.Restart(ctx)
	back := from
	if back == "" {
		back = "прежнюю версию"
	}
	return fail("новая версия не поднялась (%s), вернул %s", why, back)
}

func (in *Installer) wait() time.Duration {
	if in.Wait > 0 {
		return in.Wait
	}
	return time.Minute
}

// waitRunning — дождаться отметки нужной версии, сделанной после перезапуска.
func (in *Installer) waitRunning(ctx context.Context, want string, after time.Time) bool {
	tick := in.Tick
	if tick <= 0 {
		tick = 500 * time.Millisecond
	}
	deadline := time.Now().Add(in.wait())
	for time.Now().Before(deadline) {
		if r, ok := ReadRunning(in.Home); ok && r.Version == want && !r.At.Before(after.Add(-time.Second)) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(tick):
		}
	}
	return false
}

// copyFile — копия с правами исходного, записанная целиком или никак.
func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(to), "."+filepath.Base(to)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(st.Mode().Perm()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), to)
}

// Installing — идёт ли сейчас установка: замок установщика взят. Пока он
// взят, демон может на секунды пропасть — перезапуск, а при неудаче откат,
// — и хуки агентов разработки по этому признаку ждут его, а не теряют
// событие. Без установки признак ложный, и ожидания нет.
func Installing(home string) bool {
	f, err := os.OpenFile(lockPath(home), os.O_RDWR, 0)
	if err != nil {
		return false // замка нет — установка не начиналась
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// lock — исключительный замок на файле; ждёт, пока другой установщик не
// закончит.
func lock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
