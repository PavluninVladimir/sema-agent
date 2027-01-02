package desk

// Приложение — готовый выпуск репозитория sema-desk, а не сборка
// на месте. Агент сам берёт последний выпуск, сверяет SHA256SUMS,
// кладёт бандл в <дом>/tools/SemaDesk.app и раз в шесть часов проверяет,
// не вышел ли новый: приложение только рисует, поэтому ставится без
// кнопки. Выпуска не достать — уведомления идут запасным путём (osascript),
// а значка нет, и об этом сказано в журнале.

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/update"
)

const (
	// AppRepo — откуда приходит приложение.
	AppRepo  = "PavluninVladimir/sema-desk"
	appAsset = "sema-desk.zip"
	// имя бандла на диске — латиницей; человек видит подпись «Сёма» из
	// Info.plist, а не имя файла
	appName    = "SemaDesk.app"
	appVersion = "sema-desk.version"
	appExec    = "SemaDesk"
	// appCheckEvery — как часто спрашивать о новом выпуске.
	appCheckEvery = 6 * time.Hour
	// appRetry — не чаще этого после неудачи, пока приложения нет вовсе:
	// помощник перезапускается каждую минуту, а GitHub без ключа даёт
	// шестьдесят запросов в час на адрес
	appRetry = 30 * time.Minute
	// пределы распаковки: приложение весит сотни килобайт
	maxAppFiles = 200
	maxAppBytes = 64 << 20
)

// legacyApps — прежние бандлы приложения: собранный агентом на месте через
// swiftc (до выноса в свой репозиторий) и выпуск под прежним именем
// SemaMac.app (до 6 декабря 2026). Убираются после установки выпуска.
var legacyApps = []string{"Сёма у часов.app", "SemaMac.app"}

// legacyFiles — их спутники: исходник местной сборки и номер прежнего выпуска.
var legacyFiles = []string{"desk.swift", "sema-mac.version"}

// lsregister — им система узнаёт о приложении, положенном на место.
const lsregister = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

// apps — установка и обновление приложения.
type apps struct {
	home   string
	client *update.Client
	// verify и register подменяют тесты: подпись проверяет codesign, а
	// LaunchServices есть только на маке
	verify   func(app string) error
	register func(app string)

	mu      sync.Mutex
	failed  time.Time // последняя неудача установки, когда приложения нет
	failErr error
}

func newApps(home string) *apps {
	return &apps{home: home, client: update.NewClient(AppRepo), verify: codesignVerify, register: lsRegister}
}

func (a *apps) tools() string       { return filepath.Join(a.home, "tools") }
func (a *apps) appPath() string     { return filepath.Join(a.tools(), appName) }
func (a *apps) versionPath() string { return filepath.Join(a.tools(), appVersion) }
func appBinary(app string) string   { return filepath.Join(app, "Contents", "MacOS", appExec) }
func (a *apps) installed() string {
	raw, err := os.ReadFile(a.versionPath())
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(raw))
	if _, err := os.Stat(appBinary(a.appPath())); err != nil {
		return ""
	}
	return v
}

// Binary — путь к бинарнику приложения; приложения нет — ставит
// последний выпуск. SEMA_DESK_APP (путь к .app) — сборка для разработки,
// её агент не трогает и не обновляет.
func (a *apps) Binary(ctx context.Context) (string, error) {
	if dev := os.Getenv("SEMA_DESK_APP"); dev != "" {
		bin := appBinary(dev)
		if _, err := os.Stat(bin); err != nil {
			return "", fmt.Errorf("SEMA_DESK_APP: %w", err)
		}
		return bin, nil
	}
	if a.installed() != "" {
		return appBinary(a.appPath()), nil
	}
	a.mu.Lock()
	if !a.failed.IsZero() && time.Since(a.failed) < appRetry {
		err := a.failErr
		a.mu.Unlock()
		return a.legacyOr(err)
	}
	a.mu.Unlock()
	if _, _, err := a.Refresh(ctx); err != nil {
		a.mu.Lock()
		a.failed, a.failErr = time.Now(), err
		a.mu.Unlock()
		return a.legacyOr(err)
	}
	return appBinary(a.appPath()), nil
}

// legacyOr — меню агента не установилось (выпуска ещё нет, сети нет), а
// прежнее приложение SemaMac.app лежит на месте: пусть работает оно, чем
// никакого значка. Уберётся само после установки меню агента.
func (a *apps) legacyOr(err error) (string, error) {
	old := filepath.Join(a.tools(), "SemaMac.app", "Contents", "MacOS", "semadesk")
	if _, serr := os.Stat(old); serr == nil {
		return old, nil
	}
	return "", err
}

// Refresh — спросить последний выпуск и поставить, если он новее
// поставленного. Возвращает номер и true, если поставлен новый.
func (a *apps) Refresh(ctx context.Context) (string, bool, error) {
	if os.Getenv("SEMA_DESK_APP") != "" {
		return "", false, nil
	}
	rel, err := a.client.Latest(ctx)
	if err != nil {
		return "", false, fmt.Errorf("приложение: %w", err)
	}
	have := a.installed()
	if have != "" && !update.Newer(rel.Version, have) {
		return have, false, nil
	}
	if err := a.install(ctx, rel); err != nil {
		return have, false, fmt.Errorf("приложение %s: %w", rel.Version, err)
	}
	a.mu.Lock()
	a.failed, a.failErr = time.Time{}, nil
	a.mu.Unlock()
	if have == "" {
		log.Printf("приложение: поставлено %s", rel.Version)
	} else {
		log.Printf("приложение: %s → %s", have, rel.Version)
	}
	return rel.Version, true, nil
}

// Check — последний выпуск и новее ли он поставленного, без установки:
// так работает «Обновлять само», когда его сняли.
func (a *apps) Check(ctx context.Context) (string, bool, error) {
	if os.Getenv("SEMA_DESK_APP") != "" {
		return "", false, nil
	}
	rel, err := a.client.Latest(ctx)
	if err != nil {
		return "", false, fmt.Errorf("приложение: %w", err)
	}
	have := a.installed()
	return rel.Version, have == "" || update.Newer(rel.Version, have), nil
}

// install — скачать, сверить, распаковать рядом и заменить одним
// переименованием: работающий помощник держит старый файл открытым и
// доживает до перезапуска, а наполовину разложенного бандла никто не
// видит.
func (a *apps) install(ctx context.Context, rel update.Release) error {
	if err := os.MkdirAll(a.tools(), 0o755); err != nil {
		return err
	}
	archive, err := a.client.Fetch(ctx, rel, appAsset, a.tools())
	if err != nil {
		return err
	}
	defer os.Remove(archive)
	stage, err := os.MkdirTemp(a.tools(), ".sema-desk-new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	app := filepath.Join(stage, appName)
	if err := unpackApp(archive, app); err != nil {
		return err
	}
	if _, err := os.Stat(appBinary(app)); err != nil {
		return fmt.Errorf("в выпуске нет Contents/MacOS/%s", appExec)
	}
	if a.verify != nil {
		if err := a.verify(app); err != nil {
			return err
		}
	}
	old := ""
	if _, err := os.Stat(a.appPath()); err == nil {
		old = filepath.Join(stage, "old.app")
		if err := os.Rename(a.appPath(), old); err != nil {
			return err
		}
	}
	if err := os.Rename(app, a.appPath()); err != nil {
		if old != "" {
			_ = os.Rename(old, a.appPath())
		}
		return err
	}
	if err := writeFileAtomic(a.versionPath(), []byte(rel.Version+"\n")); err != nil {
		return err
	}
	if a.register != nil {
		a.register(a.appPath())
	}
	a.dropLegacy()
	return nil
}

// dropLegacy — убрать прежние бандлы и их спутников: иначе в настройках
// уведомлений висели бы два «Сёмы». Работающий из прежнего бандла
// процесс доживает до перезапуска помощника: файлы ему уже не нужны.
func (a *apps) dropLegacy() {
	for _, name := range legacyApps {
		legacy := filepath.Join(a.tools(), name)
		if _, err := os.Stat(legacy); err != nil {
			continue
		}
		if runtime.GOOS == "darwin" {
			_ = exec.Command(lsregister, "-u", legacy).Run()
		}
		_ = os.RemoveAll(legacy)
	}
	for _, name := range legacyFiles {
		_ = os.Remove(filepath.Join(a.tools(), name))
	}
}

// unpackApp — распаковать архив выпуска в каталог dst. В архиве один
// бандл: первый уровень — каталог «*.app», его содержимое ложится в dst.
// Ссылки, пути наружу и чужие верхние каталоги — отказ: архив пришёл из
// сети, и сумма доказывает только то, что он тот же, что в выпуске.
func unpackApp(archive, dst string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return fmt.Errorf("архив не открылся: %w", err)
	}
	defer zr.Close()
	if len(zr.File) > maxAppFiles {
		return fmt.Errorf("в архиве %d файлов — больше %d", len(zr.File), maxAppFiles)
	}
	top := ""
	var total int64
	for _, f := range zr.File {
		name := f.Name
		if strings.Contains(name, `\`) || path.IsAbs(name) {
			return fmt.Errorf("в архиве путь %q", name)
		}
		clean := path.Clean(name)
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("в архиве путь наружу %q", name)
		}
		first, rest, _ := strings.Cut(clean, "/")
		if !strings.HasSuffix(first, ".app") {
			return fmt.Errorf("в архиве не бандл: %q", name)
		}
		if top == "" {
			top = first
		} else if first != top {
			return fmt.Errorf("в архиве два бандла: %q и %q", top, first)
		}
		mode := f.Mode()
		target := dst
		if rest != "" {
			target = filepath.Join(dst, filepath.FromSlash(rest))
		}
		switch {
		case mode.IsDir():
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case mode.IsRegular():
			total += int64(f.UncompressedSize64)
			if total > maxAppBytes {
				return fmt.Errorf("архив больше %d МБ в распакованном виде", maxAppBytes>>20)
			}
			if err := unpackFile(f, target, mode.Perm()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("в архиве не файл и не каталог: %q (%s)", name, mode.Type())
		}
	}
	if top == "" {
		return errors.New("архив пустой")
	}
	return nil
}

func unpackFile(f *zip.File, target string, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	// права — только чтение и исполнение владельцем и прочими: бит
	// установки владельца из архива не переносится
	perm = perm & 0o755
	if perm == 0 {
		perm = 0o644
	}
	w, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm|0o200)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, io.LimitReader(r, maxAppBytes+1))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxAppBytes {
		err = fmt.Errorf("%s больше предела", f.Name)
	}
	return err
}

func writeFileAtomic(name string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+"-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

// codesignVerify — подпись бандла цела: ad-hoc подпись из выпуска
// покрывает каждый файл, и без неё arm64 не запустит бинарник вовсе.
func codesignVerify(app string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	codesign, err := exec.LookPath("codesign")
	if err != nil {
		return nil
	}
	if out, err := exec.Command(codesign, "--verify", "--strict", app).CombinedOutput(); err != nil {
		return fmt.Errorf("подпись бандла не сошлась: %v: %s", err, clip(string(out), 300))
	}
	return nil
}

// lsRegister — LaunchServices должен знать бандл, иначе Центр уведомлений
// отвечает «Notifications are not allowed for this application».
func lsRegister(app string) {
	if runtime.GOOS != "darwin" {
		return
	}
	if out, err := exec.Command(lsregister, "-f", app).CombinedOutput(); err != nil {
		log.Printf("приложение: бандл не зарегистрирован (%v: %s) — уведомления может не пустить Центр уведомлений",
			err, clip(string(out), 200))
	}
}
