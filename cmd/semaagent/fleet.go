package main

// fleet — провода ко всем подключённым Сёмам (agent-many-semas).
//
// Главная живёт в доме агента, остальные — в <дом>/semas/<ключ>.
// Демон сверяет каталог с поднятыми проводами раз в полминуты и сразу
// после «Добавить»/«Убрать»: новые поднимает, убранные гасит. Так и
// «-enroll -add» в терминале (Linux, где окна нет) работает без
// перезапуска службы.
//
// fleet же решает, в какую Сёму идёт вызов памяти: каждый несёт корень
// работы (path), папке человек назначает Сёму, без назначения — главная.
// Назначенная, но не подключённая Сёма — ошибка с её именем, а не тихий
// уход в главную: память рабочей Сёмы не должна оказаться в личной.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

// errNoSema — ни одной Сёмы: ждать провода бесполезно, его нет вовсе.
var errNoSema = errors.New("ни одна Сёма не подключена: подключите её в приложении Sema Desk " +
	"или командой semaagent -enroll <код> -sema <адрес>")

type wire struct {
	s      semas.Sema
	conn   *semalink.Conn
	cancel context.CancelFunc
}

type fleet struct {
	home     string
	linkFlag string // -link из файла службы: адрес провода главной
	// build — провод к Сёме со всеми обработчиками; run — держать его
	// (подменяется в тестах)
	build   func(s semas.Sema) *semalink.Conn
	run     func(ctx context.Context, c *semalink.Conn)
	managed func(context.Context, semas.Sema, *semalink.Conn)
	// enroll — вход по коду (подменяется в тестах)
	enroll semas.EnrollFunc
	role   Role
	can    []string
	// onChange — состав Сём изменился: окну приложения
	onChange func([]semas.Sema)
	// onFolders — назначения папок изменились
	onFolders func(map[string]string)

	mu     sync.Mutex
	wires  map[string]*wire
	synced bool
	silent map[string]bool // про Сёму без адреса провода уже сказали

	foldersMu  sync.Mutex
	folders    map[string]string
	foldersMod time.Time
}

func newFleet(home, linkFlag string) *fleet {
	return &fleet{home: home, linkFlag: linkFlag, wires: map[string]*wire{}, silent: map[string]bool{},
		run: func(ctx context.Context, c *semalink.Conn) { c.Run(ctx) }, enroll: semalink.Enroll,
		role: RoleResident}
}

// list — Сёмы каталога; адрес провода главной из флага сильнее файла.
func (f *fleet) list() []semas.Sema {
	all := semas.List(f.home)
	for i := range all {
		if all[i].Main() && f.linkFlag != "" {
			all[i].Link = f.linkFlag
		}
	}
	return all
}

// Sync — сверить провода с каталогом.
func (f *fleet) Sync() {
	want := map[string]semas.Sema{}
	for _, s := range f.list() {
		if s.Link == "" {
			f.mu.Lock()
			told := f.silent[s.Key]
			f.silent[s.Key] = true
			f.mu.Unlock()
			if !told {
				log.Printf("связь с Сёмой: у %s нет адреса провода — запустите агента с -link или подключите Сёму заново", s.Name())
			}
			continue
		}
		want[s.Key] = s
	}
	f.mu.Lock()
	changed := !f.synced
	f.synced = true
	for k, w := range f.wires {
		s, ok := want[k]
		if ok && s.Link == w.s.Link && s.ID.Cert == w.s.ID.Cert {
			continue
		}
		w.cancel()
		w.conn.Reconnect()
		delete(f.wires, k)
		changed = true
		log.Printf("связь с Сёмой: провод к %s погашен", w.s.Name())
	}
	type starting struct {
		w   *wire
		ctx context.Context
	}
	var start []starting
	for k, s := range want {
		if _, ok := f.wires[k]; ok {
			continue
		}
		c := f.build(s)
		ctx, cancel := context.WithCancel(context.Background())
		w := &wire{s: s, conn: c, cancel: cancel}
		f.wires[k] = w
		start = append(start, starting{w, ctx})
		changed = true
	}
	list := f.semasLocked()
	f.mu.Unlock()
	for _, st := range start {
		if !st.w.s.Main() {
			log.Printf("связь с Сёмой: поднимаю провод к %s (%s)", st.w.s.Name(), st.w.s.Link)
		}
		go f.run(st.ctx, st.w.conn)
		if f.managed != nil {
			go f.managed(st.ctx, st.w.s, st.w.conn)
		}
	}
	if len(want) == 0 && changed {
		log.Printf("связь с Сёмой: ни одна Сёма не подключена — жду подключения из приложения или -enroll")
	}
	if changed && f.onChange != nil {
		f.onChange(list)
	}
}

func (f *fleet) semasLocked() []semas.Sema {
	out := make([]semas.Sema, 0, len(f.wires))
	for _, w := range f.wires {
		out = append(out, w.s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Main() != out[j].Main() {
			return out[i].Main()
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Loop — пересмотр каталога раз в полминуты.
func (f *fleet) Loop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.Sync()
		}
	}
}

func (f *fleet) conn(key string) *semalink.Conn {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.wires[key]; w != nil {
		return w.conn
	}
	return nil
}

// foldersNow — назначения папок; файл перечитывается, когда изменился
// (его правят и окно, и человек руками на Linux).
func (f *fleet) foldersNow() map[string]string {
	st, err := os.Stat(semas.FoldersPath(f.home))
	f.foldersMu.Lock()
	defer f.foldersMu.Unlock()
	if err != nil {
		f.folders, f.foldersMod = nil, time.Time{}
		return nil
	}
	if f.folders == nil || !st.ModTime().Equal(f.foldersMod) {
		f.folders, f.foldersMod = semas.LoadFolders(f.home), st.ModTime()
	}
	return f.folders
}

// Route — ключ Сёмы для вызова: по папке из параметров.
func (f *fleet) Route(params any) string {
	path := ""
	switch p := params.(type) {
	case map[string]any:
		path, _ = p["path"].(string)
	case json.RawMessage:
		var m struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(p, &m)
		path = m.Path
	}
	return semas.Route(f.foldersNow(), path)
}

// Call — вызов Сёмы, которой отдана папка вызова (memoryCaller).
func (f *fleet) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	key := f.Route(params)
	c := f.conn(key)
	if c == nil {
		if key != "" {
			return nil, fmt.Errorf("папка отдана Сёме «%s», а она не подключена — назначьте папку заново в Sema Desk", key)
		}
		return nil, errNoSema
	}
	raw, err := c.Call(ctx, method, params)
	if err != nil && key != "" {
		return raw, fmt.Errorf("Сёма «%s»: %w", key, err)
	}
	return raw, err
}

// reconnect — «Переподключиться» у одной Сёмы.
func (f *fleet) reconnect(key string) {
	if c := f.conn(key); c != nil {
		log.Printf("связь с Сёмой: переподключаюсь по просьбе человека")
		c.Reconnect()
	}
}

// add — «Подключить» из окна: вход по коду, провод без перезапуска.
func (f *fleet) add(addr, code, link string) (string, error) {
	s, err := semas.Add(f.home, semas.AddInput{Addr: addr, Code: code, Link: link,
		Role: string(f.role), Can: f.can}, f.enroll)
	if err != nil {
		return "", err
	}
	log.Printf("связь с Сёмой: подключена %s, агент там — «%s»", s.Name(), s.ID.Name)
	f.Sync()
	return s.Name(), nil
}

// remove — «Убрать»: папка Сёмы уезжает в semas-removed, провод гаснет.
func (f *fleet) remove(key string) error {
	dst, err := semas.Remove(f.home, key)
	if err != nil {
		return err
	}
	log.Printf("связь с Сёмой: %s убрана, удостоверение лежит в %s; отозвать агента — на её экране «Агенты»", key, dst)
	f.Sync()
	return nil
}

// setFolder — назначить папке Сёму ("" — снова главная).
func (f *fleet) setFolder(path, key string) error {
	if err := semas.SetFolder(f.home, path, key); err != nil {
		return err
	}
	if key == "" {
		log.Printf("память: папка %s снова пишет в главную Сёму", path)
	} else {
		log.Printf("память: папка %s пишет в Сёму %s", path, key)
	}
	if f.onFolders != nil {
		f.onFolders(semas.LoadFolders(f.home))
	}
	return nil
}
