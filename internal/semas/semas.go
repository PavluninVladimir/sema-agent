// Package semas — Сёмы, к которым подключён агент.
//
// Главная Сёма живёт там же, где жила до появления нескольких: её
// удостоверение лежит в доме агента (cert.pem, key.pem, root.pem, name,
// role), адрес провода — флагом -link в файле службы или в sema.json рядом.
// Так старая служба, хуки и MCP работают без переезда.
//
// Остальные — <дом>/semas/<ключ>/ с тем же удостоверением и своим
// sema.json. Ключ — хост адреса Сёмы латиницей: по нему папке назначается
// Сёма, им же она подписана в приложении.
//
// Убранная Сёма не стирается, а уезжает в <дом>/semas-removed/: отзыв
// сертификата — на стороне Сёмы, а ошибочное «Убрать» возвращается
// переносом папки обратно.
package semas

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/link"
)

const (
	extraDir   = "semas"
	removedDir = "semas-removed"
	confName   = "sema.json"
	// DefaultLinkPort — порт провода у Сёмы по умолчанию (agents.listen).
	// Своего публичного адреса провода Сёма не знает: слушает 0.0.0.0,
	// поэтому агент выводит адрес из адреса Сёмы сам.
	DefaultLinkPort = "8766"
)

// Conf — где Сёма: адрес в браузере (с него входят по коду и на нём
// открываются экраны) и адрес провода.
type Conf struct {
	Addr string `json:"адрес,omitempty"`
	Link string `json:"провод,omitempty"`
}

// Sema — одна подключённая Сёма.
type Sema struct {
	Key string // "" — главная
	Dir string
	Conf
	ID link.Identity
}

// Main — главная ли это Сёма.
func (s Sema) Main() bool { return s.Key == "" }

// Name — как Сёму назвать человеку: ключ, хост адреса, иначе «главная».
func (s Sema) Name() string {
	if s.Key != "" {
		return s.Key
	}
	if u, err := url.Parse(s.Addr); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	if h, _, err := net.SplitHostPort(s.Link); err == nil && h != "" {
		return h
	}
	return "главная"
}

// LoadConf — sema.json папки; нет файла — пусто.
func LoadConf(dir string) Conf {
	var c Conf
	if raw, err := os.ReadFile(filepath.Join(dir, confName)); err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	return c
}

// SaveConf — записать sema.json; доступен только хозяину, как и
// удостоверение рядом.
func SaveConf(dir string, c Conf) error {
	body, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, confName), append(body, '\n'))
}

// Main — главная Сёма; false — удостоверения в доме нет.
func Main(home string) (Sema, bool) {
	id, has := link.Load(home)
	return Sema{Dir: home, Conf: LoadConf(home), ID: id}, has
}

// Extras — подключённые кроме главной, по ключу. Папка без
// удостоверения (вход оборвался) Сёмой не считается.
func Extras(home string) []Sema {
	entries, err := os.ReadDir(filepath.Join(home, extraDir))
	if err != nil {
		return nil
	}
	var out []Sema
	for _, e := range entries {
		if !e.IsDir() || !validKey(e.Name()) {
			continue
		}
		dir := filepath.Join(home, extraDir, e.Name())
		id, has := link.Load(dir)
		if !has {
			continue
		}
		out = append(out, Sema{Key: e.Name(), Dir: dir, Conf: LoadConf(dir), ID: id})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// List — все подключённые: главная первой.
func List(home string) []Sema {
	var out []Sema
	if m, ok := Main(home); ok {
		out = append(out, m)
	}
	return append(out, Extras(home)...)
}

// NormalizeAddr — адрес Сёмы так, как его можно открыть. Без схемы:
// машина в своей сети (.local, адрес, явный порт) — http, иначе https.
func NormalizeAddr(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", errors.New("адрес Сёмы пуст")
	}
	if !strings.Contains(addr, "://") {
		host := addr
		if i := strings.IndexAny(host, "/?#"); i >= 0 {
			host = host[:i]
		}
		scheme := "https://"
		h, _, err := net.SplitHostPort(host)
		if err == nil {
			scheme = "http://"
			host = h
		}
		if strings.HasSuffix(host, ".local") || host == "localhost" || net.ParseIP(strings.Trim(host, "[]")) != nil {
			scheme = "http://"
		}
		addr = scheme + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("адрес Сёмы не понят: %q — нужен вид https://sema.example.org", addr)
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"), nil
}

// KeyFor — ключ Сёмы по адресу: хост латиницей, порт через дефис, если
// он не стандартный. Хост не латиницей (сёма.рф) — «sema-» и отпечаток:
// имена папок у агента латиницей.
func KeyFor(addr string) (string, error) {
	norm, err := NormalizeAddr(addr)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(norm)
	host := strings.ToLower(u.Hostname())
	key := host
	if !validKey(host) {
		sum := sha256.Sum256([]byte(host))
		key = "sema-" + hex.EncodeToString(sum[:4])
	}
	if p := u.Port(); p != "" && p != "80" && p != "443" {
		key += "-" + p
	}
	return key, nil
}

// LinkFor — адрес провода по адресу Сёмы: тот же хост, порт провода.
func LinkFor(addr string) string {
	norm, err := NormalizeAddr(addr)
	if err != nil {
		return ""
	}
	u, _ := url.Parse(norm)
	return net.JoinHostPort(u.Hostname(), DefaultLinkPort)
}

func validKey(k string) bool {
	if k == "" || k == "." || k == ".." || strings.HasPrefix(k, ".") {
		return false
	}
	for _, r := range k {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// EnrollFunc — вход по коду (link.Enroll); подменяется в тестах.
type EnrollFunc func(semaURL, code, role string, can []string) (link.Identity, error)

// AddInput — что человек дал для подключения.
type AddInput struct {
	Addr string // адрес Сёмы в браузере
	Code string // одноразовый код приглашения
	Link string // адрес провода; пусто — хост адреса и порт 8766
	Role string
	Can  []string
	// Extra — подключить ещё одной, даже если главной нет (из терминала
	// «-add»): по умолчанию первая подключённая становится главной
	Extra bool
}

// Add — подключить Сёму по коду. Первая становится главной и ложится в
// дом агента, остальные — в semas/<ключ>.
func Add(home string, in AddInput, enroll EnrollFunc) (Sema, error) {
	addr, err := NormalizeAddr(in.Addr)
	if err != nil {
		return Sema{}, err
	}
	code := strings.TrimSpace(in.Code)
	if code == "" {
		return Sema{}, errors.New("код приглашения пуст: его выдаёт Сёма на экране «Агенты» → «Пригласить»")
	}
	linkAddr := strings.TrimSpace(in.Link)
	if linkAddr == "" {
		linkAddr = LinkFor(addr)
	}
	if _, _, err := net.SplitHostPort(linkAddr); err != nil {
		return Sema{}, fmt.Errorf("адрес провода не понят: %q — нужен вид хост:порт", linkAddr)
	}
	main, hasMain := Main(home)
	s := Sema{Dir: home, Conf: Conf{Addr: addr, Link: linkAddr}}
	if hasMain || in.Extra {
		if hasMain && sameHost(main.Addr, addr) {
			return Sema{}, fmt.Errorf("Сёма %s уже подключена — главной", addr)
		}
		key, err := KeyFor(addr)
		if err != nil {
			return Sema{}, err
		}
		s.Key = key
		s.Dir = filepath.Join(home, extraDir, key)
		if _, has := link.Load(s.Dir); has {
			return Sema{}, fmt.Errorf("Сёма %s уже подключена", key)
		}
	}
	id, err := enroll(addr, code, in.Role, in.Can)
	if err != nil {
		return Sema{}, err
	}
	if err := os.MkdirAll(filepath.Dir(s.Dir), 0o700); err != nil {
		return Sema{}, err
	}
	if err := link.Save(s.Dir, id); err != nil {
		return Sema{}, fmt.Errorf("удостоверение не сохранилось: %w", err)
	}
	if err := SaveConf(s.Dir, s.Conf); err != nil {
		return Sema{}, fmt.Errorf("адрес Сёмы не сохранился: %w", err)
	}
	s.ID = id
	return s, nil
}

func sameHost(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	return err1 == nil && err2 == nil && ua.Host != "" && strings.EqualFold(ua.Host, ub.Host)
}

// Remove — убрать Сёму: папка уезжает в semas-removed/<ключ>-<время>.
// Главную отсюда не убрать: без неё памяти некуда идти по умолчанию.
func Remove(home, key string) (string, error) {
	if key == "" {
		return "", errors.New("главную Сёму не убрать: отзовите агента на её экране «Агенты» и подключите заново")
	}
	if !validKey(key) {
		return "", fmt.Errorf("ключ Сёмы не понят: %q", key)
	}
	src := filepath.Join(home, extraDir, key)
	if _, err := os.Stat(src); err != nil {
		return "", fmt.Errorf("Сёма %s не подключена", key)
	}
	if err := os.MkdirAll(filepath.Join(home, removedDir), 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(home, removedDir, key+"-"+time.Now().Format("20060102-150405"))
	if err := os.Rename(src, dst); err != nil {
		return "", err
	}
	return dst, nil
}

func writeAtomic(name string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+"-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}
