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
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

// errNoSema — ни одной Сёмы: ждать провода бесполезно, его нет вовсе.
var errNoSema = errors.New("ни одна Сёма не подключена: подключите её в Сёме на Mac " +
	"или командой semaagent -enroll <код> -sema <адрес>")

type wire struct {
	s      semas.Sema
	conn   *semalink.Conn
	cancel context.CancelFunc
}

type fleet struct {
	development developmentJournal
	home        string
	linkFlag    string // -link из файла службы: адрес провода главной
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
	onFolders      func(map[string]string)
	memoryRequests *memoryRequests

	mu     sync.Mutex
	wires  map[string]*wire
	synced bool
	silent map[string]bool // про Сёму без адреса провода уже сказали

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
	go f.retryDevelopment(ctx)
	go f.runHistoryImport(ctx)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.Sync()
			if f.memoryRequests != nil {
				f.memoryRequests.refresh()
			}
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

// Route — ключ Сёмы для вызова: по папке из параметров.
func (f *fleet) Route(params any) (string, error) {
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
	folders, err := semas.ReadFolders(f.home)
	if err != nil {
		return "", err
	}
	key := semas.Route(folders, path)
	if key == "" {
		if _, err := os.Stat(filepath.Join(f.home, "local-first")); err == nil {
			return noCodeMemory, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	if !filepath.IsAbs(path) {
		return key, nil
	}
	for _, value := range folders {
		if !isCodeProfileRoute(value) {
			continue
		}
		real, err := codeRoutePath(path)
		if err != nil {
			return "", err
		}
		if canonical := semas.Route(folders, real); isCodeProfileRoute(canonical) {
			if isCodeProfileRoute(key) && key != canonical {
				return "", errors.New("путь и его целевая папка имеют разные профили кода")
			}
			return canonical, nil
		}
		break
	}
	// An unassigned Git workspace must not fall through to the primary server.
	if key == "" {
		real, err := codeRoutePath(path)
		if err != nil {
			return "", err
		}
		for current := real; ; current = filepath.Dir(current) {
			if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
				return noCodeMemory, nil
			} else if !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) {
				return "", err
			}
			if current == filepath.Dir(current) {
				break
			}
		}
	}
	return key, nil
}

// Resolve an existing prefix so a not-yet-created file under a symlink can
// inherit the same repository pin as its directory.
func codeRoutePath(path string) (string, error) {
	dir := strings.TrimRight(path, string(filepath.Separator))
	if dir == "" {
		dir = string(filepath.Separator)
	}
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		split := strings.LastIndexByte(dir, filepath.Separator)
		if !errors.Is(err, os.ErrNotExist) || split < 0 || split == len(dir)-1 {
			return "", fmt.Errorf("не удалось определить папку профиля кода: %w", err)
		}
		if _, lstatErr := os.Lstat(dir); lstatErr == nil {
			// A dangling symlink has a destination we cannot classify.
			return "", errors.New("назначение профиля для недоступной ссылки не определено")
		}
		missing = append(missing, dir[split+1:])
		dir = strings.TrimRight(dir[:split+1], string(filepath.Separator))
		if dir == "" {
			dir = string(filepath.Separator)
		}
	}
}

// Call — вызов Сёмы, которой отдана папка вызова (memoryCaller).
func (f *fleet) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	var key, canonical string
	var err error
	args, mapped := params.(map[string]any)
	name, memoryMethod := strings.CutPrefix(method, "память.")
	if mapped && memoryMethod && (isMemoryTool(name) || name == "note") {
		path, client := str(args, "path"), str(args, "client")
		key, canonical, err = f.memoryRoute(path, client)
		if errors.Is(err, errDefaultMemoryNeedsFolder) && f.memoryRequests != nil {
			f.memoryRequests.record(path, client)
		}
	} else {
		key, err = f.Route(params)
	}
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(key, semas.CodeProfilesPrefix) {
		return f.callSelectedCodeProfile(ctx, key, method, params)
	}
	if strings.HasPrefix(key, codePin) {
		w, err := f.pinnedCodeConn(key)
		if err != nil {
			return nil, err
		}
		if canonical != "" {
			if !defaultMemoryTarget(w.s) {
				return nil, errors.New("профиль памяти по умолчанию больше не связан с локальным пространством Сёмы на Mac")
			}
			request := make(map[string]any, len(args))
			for k, v := range args {
				request[k] = v
			}
			request["path"] = canonical
			request["client"] = defaultMemoryConsumer(str(args, "client"))
			params = request
		}
		raw, err := w.conn.Call(ctx, method, params)
		if err != nil {
			return raw, fmt.Errorf("профиль кода «%s»: %w", w.s.Name(), err)
		}
		return raw, nil
	}
	if strings.HasPrefix(key, "dev1:") {
		return f.developmentCall(ctx, key, method, params)
	}
	c := f.conn(key)
	if c == nil {
		if key != "" {
			return nil, fmt.Errorf("папка отдана Сёме «%s», а она не подключена — назначьте папку заново в Сёме на Mac", key)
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
	return f.setFolderHistory(path, key, nil)
}

func (f *fleet) setFolderHistory(path, key string, history *bool) error {
	folders, err := semas.ReadFolders(f.home)
	if err != nil {
		return err
	}
	if strings.HasPrefix(folders[filepath.Clean(path)], "dev1:") {
		return errors.New("сначала отключите обмен между двумя Сёмами")
	}
	if isCodeProfileRoute(key) && key != noCodeMemory {
		key, err = validateCodeProfileSelection(semas.List(f.home), key)
		if err != nil {
			return err
		}
	}
	if strings.HasPrefix(key, semas.CodeProfilesPrefix) || history != nil && *history {
		if !filepath.IsAbs(path) {
			return errors.New("укажите полную рабочую папку")
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		info, err := os.Stat(real)
		if err != nil || !info.IsDir() {
			return errors.New("рабочая папка недоступна")
		}
		if real != path && folders[path] != "" {
			return errors.New("назначение ссылки уже задано, откройте настройки целевой папки")
		}
		path = real
		if strings.HasPrefix(folders[path], "dev1:") {
			return errors.New("сначала отключите обмен между двумя Сёмами")
		}
	}
	if err := semas.SetFolderHistory(f.home, path, key, history); err != nil {
		return err
	}
	if key == noCodeMemory {
		log.Printf("память: папка %s только на этом компьютере", path)
	} else if key == "" {
		log.Printf("память: папка %s наследует настройки", path)
	} else if isCodeProfileRoute(key) {
		log.Printf("память: для папки %s выбрано подключение", path)
	} else {
		log.Printf("память: папка %s пишет в Сёму %s", path, key)
	}
	if f.onFolders != nil {
		f.onFolders(semas.LoadFolders(f.home))
	}
	return nil
}
