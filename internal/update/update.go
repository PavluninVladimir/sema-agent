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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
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
	// OnProgress — сколько скачано из скольких (total < 0 — неизвестно);
	// зовётся не чаще раза в полсекунды и в конце
	OnProgress func(done, total int64)
	// Stall — сколько терпеть тишину: медленная сеть — не беда, беда —
	// когда байты не приходят вовсе. 0 — минута
	Stall time.Duration
	// Tries — сколько раз докачивать бинарник с места обрыва; 0 — пять
	Tries int
	// retryWait — шаг паузы перед докачкой (2 с, 4 с, …); 0 — 2 с
	retryWait time.Duration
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
		// без срока на весь запрос: 6 декабря 2026 бинарник в 12 МБ шёл
		// на маке со скоростью 34 КБ/с, и две минуты на всё обрывали
		// установку, которая шла. Тишину ловит stallBody, ожидание
		// заголовков — транспорт
		base = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   30 * time.Second,
			ResponseHeaderTimeout: time.Minute,
			ForceAttemptHTTP2:     true,
		}}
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
	body, _, _, err := c.open(ctx, raw, limit, accept, 0)
	return body, err
}

func (c *Client) stall() time.Duration {
	if c.Stall > 0 {
		return c.Stall
	}
	return time.Minute
}

// open — запрос, по желанию с места from (Range). Возвращает тело, с какого
// байта оно идёт (0 — сервер отдал целиком, даже если просили с середины)
// и полный размер (-1 — неизвестен).
func (c *Client) open(ctx context.Context, raw string, limit int64, accept string, from int64) (io.ReadCloser, int64, int64, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, 0, 0, err
	}
	if !c.allowed(u) {
		return nil, 0, 0, noRetry{fmt.Sprintf("адрес %s — не GitHub", u.Host)}
	}
	rctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, raw, nil)
	if err != nil {
		cancel()
		return nil, 0, 0, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	// имени машины и номера в запросе нет: GitHub видит обычный запрос
	req.Header.Set("User-Agent", "semaagent")
	sb := &stallBody{stall: c.stall(), cancel: cancel}
	sb.timer = time.AfterFunc(sb.stall, sb.fire)
	resp, err := c.client().Do(req)
	if err != nil {
		sb.stop()
		if sb.fired.Load() && ctx.Err() == nil {
			return nil, 0, 0, fmt.Errorf("%s молчит дольше %s", u.Host, sb.stall)
		}
		return nil, 0, 0, err
	}
	start, total := int64(0), resp.ContentLength
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusPartialContent && from > 0:
		// Content-Range: bytes 100-999/1000
		cr := resp.Header.Get("Content-Range")
		var a, b, t int64
		if n, _ := fmt.Sscanf(cr, "bytes %d-%d/%d", &a, &b, &t); n != 3 || a != from {
			resp.Body.Close()
			sb.stop()
			return nil, 0, 0, fmt.Errorf("%s ответил на докачку непонятно: %q", u.Host, cr)
		}
		start, total = from, t
	default:
		resp.Body.Close()
		sb.stop()
		return nil, 0, 0, noRetry{fmt.Sprintf("%s ответил %s", u.Host, resp.Status)}
	}
	if total > limit {
		resp.Body.Close()
		sb.stop()
		return nil, 0, 0, fmt.Errorf("ответ больше предела: %d байт", total)
	}
	sb.timer.Reset(sb.stall)
	sb.r, sb.c, sb.host = io.LimitReader(resp.Body, limit+1-start), resp.Body, u.Host
	return sb, start, total, nil
}

// noRetry — отказ, который повтор не исправит, в отличие от обрыва связи:
// сервер ответил не тем или адрес не GitHub.
type noRetry struct{ text string }

func (e noRetry) Error() string { return e.text }

// stallBody — тело ответа, которое обрывается, когда байты не приходят
// дольше stall. Медленно — терпим сколько угодно, тишину — нет.
type stallBody struct {
	r      io.Reader
	c      io.Closer
	host   string
	stall  time.Duration
	timer  *time.Timer
	cancel context.CancelFunc
	fired  atomic.Bool
}

func (s *stallBody) fire() { s.fired.Store(true); s.cancel() }

func (s *stallBody) stop() { s.timer.Stop(); s.cancel() }

func (s *stallBody) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.timer.Reset(s.stall)
	}
	if err != nil && err != io.EOF && s.fired.Load() {
		err = fmt.Errorf("%s молчит дольше %s", s.host, s.stall)
	}
	return n, err
}

func (s *stallBody) Close() error {
	s.stop()
	return s.c.Close()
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
	tmp, err := os.CreateTemp(dir, ".semaagent-new-*")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmp.Name())
		}
	}()
	n, err := c.download(ctx, binURL, tmp)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", asset, err)
	}
	if n > maxBinary {
		return "", fmt.Errorf("%s больше %d МБ", asset, maxBinary>>20)
	}
	got, err := fileSum(tmp.Name())
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("сумма не сошлась: %s по %s, а у скачанного %s", want[:12], SumsName, got[:12])
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return "", err
	}
	keep = true
	return tmp.Name(), nil
}

// download — бинарник в файл с докачкой: обрыв посреди загрузки не
// начинает её заново, а продолжает с того же байта (до Tries раз).
// Сервер, не умеющий Range, отдаёт целиком — тогда файл начинается снова.
func (c *Client) download(ctx context.Context, raw string, f *os.File) (int64, error) {
	tries := c.Tries
	if tries <= 0 {
		tries = 5
	}
	step := c.retryWait
	if step <= 0 {
		step = 2 * time.Second
	}
	var done, total int64 = 0, -1
	var last time.Time
	tell := func(force bool) {
		if c.OnProgress != nil && (force || time.Since(last) >= 500*time.Millisecond) {
			last = time.Now()
			c.OnProgress(done, total)
		}
	}
	var err error
	for try := 0; try < tries; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return done, err
			case <-time.After(time.Duration(try) * step):
			}
		}
		var body io.ReadCloser
		var start, size int64
		body, start, size, err = c.open(ctx, raw, maxBinary, "application/octet-stream", done)
		if err != nil {
			var stop noRetry
			if ctx.Err() != nil || errors.As(err, &stop) {
				return done, err
			}
			continue
		}
		if start != done { // докачку сервер не понял — сначала
			if err = f.Truncate(0); err == nil {
				_, err = f.Seek(0, io.SeekStart)
			}
			if err != nil {
				body.Close()
				return 0, err
			}
			done = 0
		}
		if size >= 0 {
			total = size
		}
		buf := make([]byte, 64<<10)
		for {
			var m int
			m, err = body.Read(buf)
			if m > 0 {
				if _, werr := f.Write(buf[:m]); werr != nil {
					body.Close()
					return done, werr
				}
				done += int64(m)
				tell(false)
			}
			if err != nil {
				break
			}
		}
		body.Close()
		if err == io.EOF {
			tell(true)
			return done, nil
		}
		if ctx.Err() != nil {
			return done, err
		}
	}
	return done, err
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Progress — ход загрузки выпуска: установщик пишет его в
// <дом>/update/progress.json, окно приложения показывает «3,1 из 12 МБ».
type Progress struct {
	Version string    `json:"version"`
	Done    int64     `json:"done"`
	Total   int64     `json:"total"`
	At      time.Time `json:"at"`
}

func progressPath(home string) string { return filepath.Join(Dir(home), "progress.json") }

// WriteProgress — записать ход загрузки.
func WriteProgress(home string, p Progress) error {
	b, _ := json.Marshal(p)
	return writeAtomic(progressPath(home), b, 0o644)
}

// ReadProgress — ход последней загрузки, если она была.
func ReadProgress(home string) (Progress, bool) {
	var p Progress
	b, err := os.ReadFile(progressPath(home))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return Progress{}, false
	}
	return p, true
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
