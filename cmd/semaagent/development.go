package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

type studio struct {
	dir                              string
	ask                              func(string) bool // test adapter, nil in production
	desk                             *desk.Desk
	menuSocket                       string
	dialogs, files, index, codeEdits sync.Mutex
	memory                           memoryCaller
}

func newStudio(home string, mem memoryCaller) *studio {
	return &studio{dir: filepath.Join(home, "development"), memory: mem}
}

func (d *studio) permissionScope(client, path, action string) (desk.PermissionScope, error) {
	var scope desk.PermissionScope
	if strings.TrimSpace(path) == "" {
		return scope, errors.New("не задан путь проекта")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return scope, err
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return scope, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return scope, err
	}
	if !info.IsDir() {
		root = filepath.Dir(root)
	}
	routePath := root
	if repo := gitRoot(root); repo != "" {
		root, err = filepath.EvalSymlinks(repo)
		if err != nil {
			return scope, err
		}
	}
	if !memoryPermissionAction(action) {
		routePath = root
	}
	route, err := d.permissionRouteForAction(routePath, client, action)
	if err != nil {
		return scope, err
	}
	stations := d.permissionStations()
	profile := route
	switch {
	case route == noCodeMemory:
		profile = "Без памяти"
	case isCodeProfileRoute(route), strings.HasPrefix(route, "dev1:"):
	default:
		profile = "Локальный профиль"
		if route != "" {
			profile = "Отключённый профиль: " + route
		}
		for _, station := range stations {
			if station.Key == route {
				if stable := profileID(station); stable != "" {
					profile = stable
				}
				break
			}
		}
	}
	client = strings.TrimSpace(client)
	if client == "" {
		client = desk.AnonymousPermissionClient
	}
	return desk.PermissionScope{Client: client, Root: root, Action: action, Profile: profile,
		Destination: permissionDestination(client, action, route, stations)}, nil
}

func (d *studio) permissionRoute(path string) (string, error) {
	if routed, ok := d.memory.(interface{ Route(any) (string, error) }); ok {
		return routed.Route(map[string]any{"path": path})
	}
	folders, err := semas.ReadFolders(filepath.Dir(d.dir))
	return semas.Route(folders, path), err
}

func (d *studio) permissionRouteForAction(path, client, action string) (string, error) {
	if f, ok := d.memory.(*fleet); ok && memoryPermissionAction(action) &&
		action != "Запись принципов проекта в память" && action != "Чтение и передача памяти модели" {
		key, _, err := f.memoryRoute(path, client)
		if errors.Is(err, errDefaultMemoryNeedsFolder) {
			return noCodeMemory, nil
		}
		return key, err
	}
	return d.permissionRoute(path)
}

func (d *studio) permissionStations() []semas.Sema {
	if f, ok := d.memory.(*fleet); ok {
		return f.list()
	}
	return semas.List(filepath.Dir(d.dir))
}

func memoryPermissionAction(action string) bool {
	if action == "Чтение памяти решений и связанных проектов" {
		return false // the decisions ledger stays on this station
	}
	for _, prefix := range []string{"Чтение памяти", "Запись в память", "Запись заметки в память", "Запись принципов проекта в память", "Знания из памяти для карточки", "Чтение и передача памяти модели"} {
		if strings.HasPrefix(action, prefix) {
			return true
		}
	}
	return false
}

func permissionStation(route string, stations []semas.Sema) (semas.Sema, bool) {
	for _, station := range stations {
		if station.Key == route || profileID(station) == route && route != "" {
			return station, true
		}
	}
	return semas.Sema{}, false
}

func permissionDestination(client, action, route string, stations []semas.Sema) string {
	memory := memoryPermissionAction(action)
	switch {
	case !memory:
		if action == codeWriteAction {
			return "Редактор кода Сёмы на Mac и рабочее дерево на этом компьютере"
		}
		if strings.HasPrefix(action, "Индекс проекта и карточки для модели") || strings.HasPrefix(action, "Чтение отчётов предыдущего этапа") {
			return "Модель этапа разработки — получит выбранные материалы"
		}
		if strings.HasPrefix(action, "Запуск внешнего исполнителя") {
			return "Внешний исполнитель — возможна передача данных провайдеру"
		}
		if key, ok := strings.CutPrefix(client, "Сервер Сёмы · "); ok {
			if station, found := permissionStation(key, stations); found {
				return "Чтение на этом Mac. Ответ получит " + station.Name() + ", без обращения к памяти"
			}
			return "Чтение на этом Mac. Ответ получит подключённый сервер Сёмы, без обращения к памяти"
		}
		if strings.HasPrefix(action, "Чтение кода проекта") || strings.HasPrefix(action, "Индексация проекта") || action == "Чтение памяти решений и связанных проектов" {
			return "На этом Mac — без передачи в память"
		}
		return "Получатель не определён"
	case route == noCodeMemory:
		return "На этом Mac — память отключена"
	case strings.HasPrefix(route, semas.CodeProfilesPrefix):
		if source, ok := selectedCodePrimary(route, stations); ok {
			return "Память: " + source.Name() + ". Подтверждённые записи копируются на выбранные подключения при разрешении обеих сторон"
		}
		return "Главное подключение памяти недоступно"
	case strings.HasPrefix(route, "dev1:"):
		parts := strings.Split(route, ":")
		if len(parts) == 3 {
			names := []string{"Клиентский Сёма", "Серверный Сёма"}
			for _, station := range stations {
				if station.ID.Root == "" {
					continue
				}
				for i, root := range parts[1:] {
					if digest(station.ID.Root) == root {
						names[i] = station.Name()
						if desktopSource(station) {
							names[i] = "Клиентский Сёма"
						}
					}
				}
			}
			return "Память: " + names[0] + " или " + names[1]
		}
		return "Память связанной пары Клиентского и Серверного Сёмы"
	default:
		if station, found := permissionStation(route, stations); found {
			if action == "Чтение и передача памяти модели" {
				return "Память: " + station.Name() + "; результат получит модель этапа"
			}
			return "Память: " + station.Name()
		}
		return "Подключение памяти недоступно"
	}
}

func (d *studio) needsPermission(ask bool, path, action string) bool {
	return d.needsClientPermission(ask, "", path, action)
}

func (d *studio) needsClientPermission(ask bool, client, path, action string) bool {
	if !memoryPermissionAction(action) {
		return ask
	}
	home := filepath.Dir(d.dir)
	_, localFirstErr := os.Stat(filepath.Join(home, "local-first"))
	if !ask && os.IsNotExist(localFirstErr) {
		return false
	}
	route, err := d.permissionRouteForAction(path, client, action)
	if err != nil {
		return true
	}
	if route == noCodeMemory {
		return false
	}
	if ask {
		return true
	}
	if route == "" {
		return false
	}
	station, found := permissionStation(route, d.permissionStations())
	if !found {
		return true
	}
	host, _, err := net.SplitHostPort(station.Link)
	return err != nil || (!strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback())
}

func (d *studio) allowContext(ctx context.Context, client, path, action string) bool {
	scope, err := d.permissionScope(client, path, action)
	if err != nil {
		return false
	}
	if memoryPermissionAction(action) && scope.Profile == "Без памяти" {
		return true // fleet.Call rejects memory on this route
	}
	allowed := false
	if d.ask != nil {
		allowed = d.ask(fmt.Sprintf("Разрешить один раз?\n%s\nКлиент или роль: %q\nПуть: %q", action, scope.Client, scope.Root))
	} else if d.desk != nil {
		allowed = d.desk.RequestPermission(ctx, scope)
	} else if d.menuSocket != "" {
		allowed = requestStudioPermission(ctx, d.menuSocket, studioPermissionArgs{Client: scope.Client, Path: scope.Root, Action: action})
	}
	if !allowed {
		return false
	}
	current, err := d.permissionScope(client, path, action)
	return err == nil && current.SameAuthority(scope) && ctx.Err() == nil
}

func (d *studio) allow(client, path, action string) bool {
	return d.allowContext(context.Background(), client, path, action)
}

func (d *studio) authorize(ctx context.Context, client, path, action string) error {
	cfg, err := d.config()
	if err != nil {
		return err
	}
	if d.needsClientPermission(cfg.Ask, client, path, action) && !d.allowContext(ctx, client, path, action) {
		return errors.New("доступ не разрешён")
	}
	return nil
}

const permissionClientKey = "_sema_permission_client"

func consentClient(args map[string]any) string {
	if name := str(args, permissionClientKey); name != "" {
		return name
	}
	return str(args, "client")
}

func (d *studio) guard(ts []tool) {
	for i, t := range ts {
		switch t.Name {
		case "code_slice", "change_plan", "change_impact", "change_verify", "change_diff", "symbols", "context", "impact", "definition", "diagnostics", "search", "change_context", "code_knowledge", "memory_recall", "memory_session_start", "memory_remember", "memory_session_end":
		default:
			continue
		}
		ts[i].Run = func(a map[string]any) (string, error) {
			cfg, err := d.config()
			if err != nil {
				return "", err
			}
			p, c := str(a, "path"), consentClient(a)
			action := "Чтение кода проекта"
			if isMemoryTool(t.Name) {
				action = "Чтение памяти"
				p = memoryCallRoot(d.memory, p, str(a, "client"))
			}
			if t.Name == "memory_remember" || t.Name == "memory_session_end" {
				action = "Запись в память"
			}
			if strings.HasPrefix(t.Name, "change_") || t.Name == "code_slice" {
				action = "Индексация проекта и поиск по коду локальной моделью"
			}
			action += " · " + t.Name
			if d.needsClientPermission(cfg.Ask, c, p, action) && !d.allow(c, p, action) {
				return "", fmt.Errorf("доступ не разрешён")
			}
			if (t.Name == "context" || t.Name == "symbols") && str(a, "client") != "" && d.memory != nil {
				const memoryAction = "Знания из памяти для карточки"
				memoryPath := WorkRoot(filepath.Dir(p))
				if !d.needsClientPermission(cfg.Ask, c, memoryPath, memoryAction) || d.allow(c, memoryPath, memoryAction) {
					return t.Run(a)
				}
				args := map[string]any{}
				for k, v := range a {
					if k != "client" {
						args[k] = v
					}
				}
				out, e := t.Run(args)
				return out + "\nПамять не разрешена.", e
			}
			return t.Run(a)
		}
	}
}

func (d *studio) read(file string, v any) error {
	b, e := os.ReadFile(filepath.Join(d.dir, file))
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}
func (d *studio) save(file string, v any) error {
	if e := os.MkdirAll(d.dir, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(d.dir, ".new-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(v)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), filepath.Join(d.dir, file))
}
