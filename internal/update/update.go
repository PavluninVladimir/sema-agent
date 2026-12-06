// Package update — выпуски агента: какой последний, новее ли он нынешнего и
// как его поставить, не оставив машину без агента.
//
// Ставится только последний выпуск своего репозитория на GitHub, только с
// GitHub и только со сверкой SHA256 по SHA256SUMS того же выпуска. Новый
// бинарник до замены запускается с -version и обязан назвать ожидаемый
// номер. Прежний остаётся рядом (<бинарник>.prev) и возвращается, если новая
// версия не отметилась в running.json за отведённое время.
package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultRepo — откуда агент берёт выпуски.
const DefaultRepo = "PavluninVladimir/sema-agent"

// Пределы загрузки: бинарник агента весит около 15 МБ, SHA256SUMS — строки.
const (
	maxBinary = 64 << 20
	maxSums   = 64 << 10
	maxAPI    = 1 << 20
)

// SumsName — файл сумм выпуска.
const SumsName = "SHA256SUMS"

// AssetName — бинарник для этой машины.
func AssetName() string { return "semaagent-" + runtime.GOOS + "-" + runtime.GOARCH }

var releaseNumber = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,6})$`)

// parse — номер выпуска числами. Сборка руками («dev», «1.0.3-dev»,
// отпечаток коммита) номером выпуска не считается.
func parse(v string) ([3]int, bool) {
	m := releaseNumber.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

// IsRelease — номер выпуска, а не сборка руками.
func IsRelease(v string) bool { _, ok := parse(v); return ok }

// Newer — выпуск candidate новее нынешней версии current. Сборка руками
// ни с чем не сравнивается: она может быть и старше, и новее любого
// выпуска, поэтому «новее» для неё не бывает.
func Newer(candidate, current string) bool {
	c, ok := parse(candidate)
	if !ok {
		return false
	}
	n, ok := parse(current)
	if !ok {
		return false
	}
	for i := range c {
		if c[i] != n[i] {
			return c[i] > n[i]
		}
	}
	return false
}

// Release — выпуск GitHub.
type Release struct {
	Version   string            `json:"version"`
	Page      string            `json:"page"`
	Published time.Time         `json:"published"`
	Assets    map[string]string `json:"-"` // имя файла → адрес загрузки
}

// Client — разговор с GitHub. Поля, кроме Repo, подменяют тесты.
type Client struct {
	Repo string
	API  string // https://api.github.com
	HTTP *http.Client
	// Allowed — с каких адресов можно качать. По умолчанию только https и
	// только GitHub: адреса загрузки называет ответ API, и чужой адрес в
	// нём не должен увести агента качать бинарник откуда-то ещё
	Allowed func(*url.URL) bool
}

// GitHubOnly — https на github.com, api.github.com и *.githubusercontent.com.
func GitHubOnly(u *url.URL) bool {
	if u.Scheme != "https" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "github.com" || h == "api.github.com" || strings.HasSuffix(h, ".githubusercontent.com")
}

// NewClient — клиент выпусков репозитория.
func NewClient(repo string) *Client {
	if repo == "" {
		repo = DefaultRepo
	}
	return &Client{Repo: repo, API: "https://api.github.com"}
}

func (c *Client) allowed(u *url.URL) bool {
	if c.Allowed != nil {
		return c.Allowed(u)
	}
	return GitHubOnly(u)
}

func (c *Client) client() *http.Client {
	base := c.HTTP
	if base == nil {
		base = &http.Client{Timeout: 2 * time.Minute}
	}
	cp := *base
	// переадресация GitHub на хранилище файлов — нормальный путь, но
	// только туда, куда разрешено
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("слишком много переадресаций")
		}
		if !c.allowed(req.URL) {
			return fmt.Errorf("переадресация на %s — не GitHub", req.URL.Host)
		}
		return nil
	}
	return &cp
}

func (c *Client) get(ctx context.Context, raw string, limit int64, accept string) (io.ReadCloser, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if !c.allowed(u) {
		return nil, fmt.Errorf("адрес %s — не GitHub", u.Host)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	// имени машины и номера в запросе нет: GitHub видит обычный запрос
	req.Header.Set("User-Agent", "semaagent")
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s ответил %s", u.Host, resp.Status)
	}
	if resp.ContentLength > limit {
		resp.Body.Close()
		return nil, fmt.Errorf("ответ больше предела: %d байт", resp.ContentLength)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, limit+1), resp.Body}, nil
}

// Latest — последний опубликованный выпуск репозитория.
func (c *Client) Latest(ctx context.Context) (Release, error) {
	body, err := c.get(ctx, strings.TrimRight(c.API, "/")+"/repos/"+c.Repo+"/releases/latest", maxAPI, "application/vnd.github+json")
	if err != nil {
		return Release{}, fmt.Errorf("последний выпуск: %w", err)
	}
	defer body.Close()
	var raw struct {
		Tag       string    `json:"tag_name"`
		Page      string    `json:"html_url"`
		Published time.Time `json:"published_at"`
		Draft     bool      `json:"draft"`
		Pre       bool      `json:"prerelease"`
		Assets    []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(body).Decode(&raw); err != nil {
		return Release{}, fmt.Errorf("ответ о выпуске не разобран: %w", err)
	}
	if raw.Draft || raw.Pre {
		return Release{}, errors.New("последний выпуск — черновик или предварительный")
	}
	if !IsRelease(raw.Tag) {
		return Release{}, fmt.Errorf("метка выпуска «%s» — не номер «главная.младшая.выпуск»", raw.Tag)
	}
	rel := Release{Version: raw.Tag, Page: raw.Page, Published: raw.Published, Assets: map[string]string{}}
	for _, a := range raw.Assets {
		rel.Assets[a.Name] = a.URL
	}
	return rel, nil
}

// sums — разбор SHA256SUMS: «<hex>  <имя>» или «<hex> *<имя>».
func sums(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		sum, name := strings.ToLower(f[0]), strings.TrimPrefix(f[1], "*")
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		out[name] = sum
	}
	return out, sc.Err()
}

// Fetch — скачать бинарник выпуска в каталог dir (тот же, где лежит
// заменяемый: тогда замена — переименование) и сверить сумму. Возвращает
// путь готового к запуску файла; при ошибке файла не остаётся.
func (c *Client) Fetch(ctx context.Context, rel Release, asset, dir string) (string, error) {
	sumsURL, ok := rel.Assets[SumsName]
	if !ok {
		return "", fmt.Errorf("у выпуска %s нет %s", rel.Version, SumsName)
	}
	binURL, ok := rel.Assets[asset]
	if !ok {
		return "", fmt.Errorf("у выпуска %s нет %s для этой машины", rel.Version, asset)
	}
	body, err := c.get(ctx, sumsURL, maxSums, "")
	if err != nil {
		return "", fmt.Errorf("%s: %w", SumsName, err)
	}
	table, err := sums(body)
	body.Close()
	if err != nil {
		return "", fmt.Errorf("%s не разобран: %w", SumsName, err)
	}
	want, ok := table[asset]
	if !ok {
		return "", fmt.Errorf("в %s нет строки для %s", SumsName, asset)
	}
	body, err = c.get(ctx, binURL, maxBinary, "application/octet-stream")
	if err != nil {
		return "", fmt.Errorf("%s: %w", asset, err)
	}
	defer body.Close()
	tmp, err := os.CreateTemp(dir, ".semaagent-новый-*")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", asset, err)
	}
	if n > maxBinary {
		return "", fmt.Errorf("%s больше %d МБ", asset, maxBinary>>20)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return "", fmt.Errorf("сумма не сошлась: %s по %s, а у скачанного %s", want[:12], SumsName, got[:12])
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return "", err
	}
	keep = true
	return tmp.Name(), nil
}

// Каталог состояния обновления: <дом>/update.
func Dir(home string) string { return filepath.Join(home, "update") }

func requestPath(home string) string { return filepath.Join(Dir(home), "request") }
func runningPath(home string) string { return filepath.Join(Dir(home), "running.json") }
func resultPath(home string) string  { return filepath.Join(Dir(home), "result.json") }
func lockPath(home string) string    { return filepath.Join(Dir(home), "lock") }

// writeAtomic — записать файл целиком или никак: читатель (systemd,
// установщик, демон) не должен увидеть половину.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Running — отметка демона: какая версия поднялась и когда. Установщик по
// ней понимает, что новая версия жива.
type Running struct {
	Version string    `json:"version"`
	PID     int       `json:"pid"`
	At      time.Time `json:"at"`
}

// MarkRunning — демон отмечается при старте.
func MarkRunning(home, version string) error {
	b, _ := json.Marshal(Running{Version: version, PID: os.Getpid(), At: time.Now().UTC()})
	return writeAtomic(runningPath(home), b, 0o644)
}

// ReadRunning — последняя отметка демона.
func ReadRunning(home string) (Running, bool) {
	var r Running
	b, err := os.ReadFile(runningPath(home))
	if err != nil || json.Unmarshal(b, &r) != nil {
		return Running{}, false
	}
	return r, true
}

// Result — итог последней установки.
type Result struct {
	Version string    `json:"version"`        // что ставили
	From    string    `json:"from,omitempty"` // что стояло
	OK      bool      `json:"ok"`
	Why     string    `json:"why,omitempty"` // почему не вышло
	At      time.Time `json:"at"`
}

// ReadResult — итог последней установки, если она была.
func ReadResult(home string) (Result, bool) {
	var r Result
	b, err := os.ReadFile(resultPath(home))
	if err != nil || json.Unmarshal(b, &r) != nil {
		return Result{}, false
	}
	return r, true
}

func writeResult(home string, r Result) error {
	b, _ := json.Marshal(r)
	return writeAtomic(resultPath(home), b, 0o644)
}

// Request — просьба поставить номер: её пишет демон, а забирает установщик
// от root (systemd замечает файл). Демону системной службы большего не
// нужно и нельзя: переписать свой бинарник он не может.
func Request(home, version string) error {
	if !IsRelease(version) {
		return fmt.Errorf("«%s» — не номер выпуска", version)
	}
	return writeAtomic(requestPath(home), []byte(version+"\n"), 0o644)
}

// takeRequest — забрать просьбу. Файл удаляется сразу: systemd следит за
// его существованием (PathExists) и иначе звал бы установщик по кругу.
func takeRequest(home string) (string, error) {
	b, err := os.ReadFile(requestPath(home))
	if err != nil {
		return "", fmt.Errorf("просьбы об обновлении нет: %w", err)
	}
	_ = os.Remove(requestPath(home))
	v := strings.TrimSpace(string(b))
	if !IsRelease(v) {
		return "", fmt.Errorf("в просьбе «%s» — не номер выпуска", v)
	}
	return v, nil
}
