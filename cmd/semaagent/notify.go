package main

// Уведомления Сёмы на этой машине: он зовёт по проводу, агент
// показывает и отвечает, показал ли. Пропущенное за время сна ноутбука
// он добирает сам при подключении — push по проводу этого не покрывает,
// а терять записи нельзя.
//
// Сём бывает несколько (agent-many-semas): у каждой своя нумерация
// записей и свой state.json в её папке, а запись помнит, откуда пришла,
// — нажатие открывает экран там.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

// notifier — показ уведомлений и значок в строке меню.
type notifier struct {
	desk  *desk.Desk
	home  string
	fleet *fleet // провода ко всем Сёмам; nil — в тестах

	mu    sync.Mutex
	last  int64             // номер последней показанной записи главной
	lasts map[string]int64  // то же у остальных, по ключу
	dirs  map[string]string // папка Сёмы: там её state.json
}

// deskState — что агент помнит между запусками. Сёма помнит
// доставку, но не то, что человек увидел на этой машине.
type deskState struct {
	Last int64 `json:"последняя"`
}

func statePath(home string) string { return filepath.Join(home, "state.json") }

func readLast(dir string) int64 {
	var st deskState
	if raw, err := os.ReadFile(statePath(dir)); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	return st.Last
}

func newNotifier(home string) *notifier {
	n := &notifier{home: home, last: readLast(home), lasts: map[string]int64{}, dirs: map[string]string{"": home}}
	n.desk = desk.New(home, func(screen string) { n.openAt("", screen) }, func() { n.reconnectAt("") })
	n.desk.AgentVersion(Version)
	return n
}

// Start — поднять рабочий стол: значок в строке меню и помощника.
func (n *notifier) Start() { n.desk.Start() }

// save — номер последней показанной записи главной.
func (n *notifier) save(id int64) { n.saveFor("", id) }

// saveFor — номер последней показанной записи. Двигается только после
// показа: перезапуск не должен показывать старое заново.
func (n *notifier) saveFor(key string, id int64) {
	n.mu.Lock()
	var last int64
	if key == "" {
		if id > n.last {
			n.last = id
		}
		last = n.last
	} else {
		if id > n.lasts[key] {
			n.lasts[key] = id
		}
		last = n.lasts[key]
	}
	dir := n.dirs[key]
	n.mu.Unlock()
	if dir == "" {
		return
	}
	raw, err := json.Marshal(deskState{Last: last})
	if err != nil {
		return
	}
	_ = os.WriteFile(statePath(dir), raw, 0o600)
}

func (n *notifier) lastOf(key string) int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	if key == "" {
		return n.last
	}
	return n.lasts[key]
}

// show — показать запись главной.
func (n *notifier) show(c desk.Card) (any, error) { return n.showFor("", c) }

// showFor — показать запись. Ответ честный: Сёма пометит доставленной
// только то, что человек мог увидеть.
func (n *notifier) showFor(key string, c desk.Card) (any, error) {
	c.Sema = key
	if err := n.desk.Show(c); err != nil {
		return map[string]any{"показал": false, "почему": err.Error()}, nil
	}
	n.saveFor(key, c.ID)
	return map[string]any{"показал": true}, nil
}

// handlersFor — способность «уведомления» с этой стороны провода к одной
// Сёме.
func (n *notifier) handlersFor(s semas.Sema) map[string]semalink.Handler {
	key := s.Key
	n.mu.Lock()
	n.dirs[key] = s.Dir
	if key != "" {
		if _, ok := n.lasts[key]; !ok {
			n.lasts[key] = readLast(s.Dir)
		}
	}
	n.mu.Unlock()
	return map[string]semalink.Handler{
		"уведомления.показать": func(ctx context.Context, params json.RawMessage) (any, error) {
			var c desk.Card
			if err := json.Unmarshal(params, &c); err != nil {
				return nil, fmt.Errorf("уведомление не разобрано: %w", err)
			}
			return n.showFor(key, c)
		},
		"уведомления.счётчик": func(ctx context.Context, params json.RawMessage) (any, error) {
			var p struct {
				Wait int    `json:"ждут"`
				Addr string `json:"адрес"`
			}
			_ = json.Unmarshal(params, &p)
			n.desk.SemaCount(key, p.Wait)
			n.desk.SemaAddress(key, p.Addr)
			return map[string]any{"принял": true}, nil
		},
	}
}

// catchUp — добрать пропущенное: связь появилась, а записи за время сна
// ноутбука ждут у Сёмы.
func (n *notifier) catchUp(key string, conn *semalink.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	raw, err := conn.Call(ctx, "уведомления.лента", map[string]any{"после": n.lastOf(key), "сколько": 20})
	if err != nil {
		log.Printf("уведомления: пропущенное не спросили%s: %v", fromSema(key), err)
		return
	}
	var res struct {
		Cards []desk.Card `json:"записи"`
		Wait  int         `json:"ждут"`
		Addr  string      `json:"адрес"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		log.Printf("уведомления: лента не разобрана%s: %v", fromSema(key), err)
		return
	}
	n.desk.SemaAddress(key, res.Addr)
	n.desk.SemaCount(key, res.Wait)
	for _, c := range res.Cards {
		if _, err := n.showFor(key, c); err != nil {
			log.Printf("уведомления: %v", err)
		}
	}
	if len(res.Cards) > 0 {
		log.Printf("уведомления: показал пропущенное%s: %d", fromSema(key), len(res.Cards))
	}
}

func fromSema(key string) string {
	if key == "" {
		return ""
	}
	return " у " + key
}

// openAt — нажали на уведомление или на пункт меню: открываем нужное в
// браузере, у той Сёмы, откуда запись. Агент сам ничего не выполняет —
// только показывает.
func (n *notifier) openAt(key, screen string) {
	if screen == "$журнал" {
		_ = exec.Command("/usr/bin/open", filepath.Join(n.home, "agent.log")).Run()
		return
	}
	addr := strings.TrimRight(n.desk.SemaAddr(key), "/")
	if addr == "" && n.fleet != nil {
		for _, s := range n.fleet.list() {
			if s.Key == key {
				addr = strings.TrimRight(s.Addr, "/")
			}
		}
	}
	if addr == "" {
		log.Printf("уведомления: адрес Сёмы%s неизвестен, открывать нечего", fromSema(key))
		return
	}
	_ = exec.Command("/usr/bin/open", screenURL(addr, screen)).Run()
}

// screenURL — адрес экрана Сёмы в браузере. Экран экранируется: в нём
// бывает кириллица («settings:agents@мак~caps»), а веб-клиент читает его
// из адреса через decodeURIComponent. Пусто — «Уведомления».
func screenURL(addr, screen string) string {
	if screen == "" {
		screen = "notifications"
	}
	return strings.TrimRight(addr, "/") + "/#screen=" + url.PathEscape(screen)
}

// reconnectAt — «Переподключиться» из меню: рвём соединение, провод
// перезвонит сам.
func (n *notifier) reconnectAt(key string) {
	if n.fleet != nil {
		n.fleet.reconnect(key)
	}
}

// stateFor — связь с Сёмой появилась или пропала: значок в строке меню
// говорит ровно об этом, а появление связи повод добрать пропущенное.
func (n *notifier) stateFor(key string, conn *semalink.Conn) func(up bool, why string) {
	return func(up bool, why string) {
		n.desk.SemaLink(key, up, time.Now(), why)
		if up {
			go func() {
				n.learnAddress(key, conn)
				n.catchUp(key, conn)
			}()
		}
	}
}

// learnAddress — спросить Сёму, как её открывать в браузере и какой она
// версии (версию Сёма называет с 9 декабря 2026, меню пишет её «Служба»). Ответ не
// зависит от способностей: адрес приходил только с уведомлениями, и новый
// агент, которому их ещё не разрешили, открывал экран «Способности» по
// адресу подключения (sema.local), где ключ входа домена не работает, —
// разрешить способности было нечем. Старая Сёма вопроса не знает: тогда
// остаётся адрес подключения, как раньше.
func (n *notifier) learnAddress(key string, conn *semalink.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, err := conn.Call(ctx, "сёма.адрес", map[string]any{})
	if err != nil {
		return
	}
	var res struct {
		Addr    string `json:"адрес"`
		Version string `json:"версия"`
	}
	addr := ""
	if json.Unmarshal(raw, &res) == nil {
		addr = strings.TrimSpace(res.Addr)
		n.desk.SemaVersion(key, strings.TrimSpace(res.Version))
	}
	if addr == "" {
		return
	}
	// строка в журнале — только когда адрес сменился: связь рвётся и
	// возвращается часто, а человеку важно, куда открывается Сёма
	if n.desk.SemaAddr(key) != addr {
		log.Printf("адрес Сёмы%s для браузера: %s", fromSema(key), addr)
	}
	n.desk.SemaAddress(key, addr)
}

// semasChanged — состав Сём для окна.
func (n *notifier) semasChanged(list []semas.Sema) {
	infos := make([]desk.SemaInfo, 0, len(list))
	for _, s := range list {
		var desktopAgentLink string
		if s.ID.Name == "Mac-Desktop" && s.Addr == "http://"+s.Conf.Link {
			desktopAgentLink = s.Conf.Link
		}
		infos = append(infos, desk.SemaInfo{DesktopAgentLink: desktopAgentLink, Desktop: desktopAgentLink != "", Profile: profileID(s), Key: s.Key, Name: s.Name(), Addr: s.Addr, Agent: s.ID.Name})
	}
	n.desk.SetSemas(infos)
}
