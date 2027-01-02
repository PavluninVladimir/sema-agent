package desk

// Несколько Сём в окне приложения. Агент держит провод к каждой
// подключённой Сёме, а окно показывает их списком: связь, сколько ждёт,
// «Добавить Сёму…», «Убрать» и папки, память которых идёт не в главную.
//
// Поля состояния верхнего уровня (связь, ждут, адрес) по-прежнему о
// главной: приложение, не знающее «сёмы», рисует её одну и не ломается.
// Только «ждут» — сумма по всем: точка у значка про всё, что ждёт человека.

import (
	"log"
	"sort"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

// SemaView — одна Сёма в окне.
type SemaView struct {
	DesktopAgentLink string `json:"desktop_agent_link,omitempty"`
	Desktop          bool   `json:"desktop,omitempty"`
	Profile          string `json:"профиль,omitempty"`
	Key              string `json:"ключ"`
	Name             string `json:"имя"`
	Addr             string `json:"адрес,omitempty"`
	Link             bool   `json:"связь"`
	Since            string `json:"с,omitempty"`
	Err              string `json:"ошибка,omitempty"`
	Wait             int    `json:"ждут"`
	Main             bool   `json:"главная"`
	// Agent — как этот агент назван у той Сёмы: экран агента там
	// (settings:agents@<имя>) — место, где выбирают, как он обновляется
	Agent string `json:"агент_имя,omitempty"`
	// Version — версия этой Сёмы, как её назвала она сама (Сёма с 9 декабря 2026);
	// окно подписывает её «Служба»
	Version string `json:"версия,omitempty"`
}

// SemaInfo — что известно о Сёме без провода: из каталога агента.
type SemaInfo struct {
	DesktopAgentLink                string
	Desktop                         bool
	Key, Name, Addr, Agent, Profile string
}

// FolderView — папка, память которой идёт в названную Сёму.
type FolderView struct {
	Path          string   `json:"путь"`
	Sema          string   `json:"сёма"`
	Profiles      []string `json:"профили,omitempty"`
	HistoryImport bool     `json:"импорт_истории"`
	Name          string   `json:"название,omitempty"`
	Inherited     bool     `json:"наследуется,omitempty"`
}

// AddView — как идёт подключение Сёмы из окна.
type AddView struct {
	Busy bool   `json:"идёт,omitempty"`
	Err  string `json:"ошибка,omitempty"`
	Done string `json:"готово,omitempty"`
}

// Actions — что агент делает по просьбам окна. Ключ "" — главная Сёма.
type Actions struct {
	Open      func(key, screen string)
	Reconnect func(key string)
	// Add — подключить Сёму по адресу и коду; отвечает, как её назвать
	Add                   func(addr, code, link string) (string, error)
	Remove                func(key string) error
	Folder                func(path, key string) error
	FolderHistory         func(path, key string, history *bool) error
	MemoryRequestDecision func(id, decision string) error
}

// SetActions — подключить ответы на просьбы окна про Сёмы.
func (d *Desk) SetActions(a Actions) {
	d.mu.Lock()
	d.actions = a
	d.state.MemoryFolderProfiles = a.FolderHistory != nil
	d.mu.Unlock()
	d.push()
}

// SetSemas — состав подключённых Сём; связь и счётчики тех, что были,
// сохраняются.
func (d *Desk) SetSemas(list []SemaInfo) {
	d.mu.Lock()
	old := map[string]SemaView{}
	for _, v := range d.state.Semas {
		old[v.Key] = v
	}
	views := make([]SemaView, 0, len(list))
	for _, s := range list {
		v := old[s.Key]
		v.Profile = s.Profile
		v.Desktop = s.Desktop
		v.DesktopAgentLink = s.DesktopAgentLink
		v.Key, v.Name, v.Main, v.Agent = s.Key, s.Name, s.Key == "", s.Agent
		if s.Addr != "" && v.Addr == "" {
			v.Addr = s.Addr
		}
		views = append(views, v)
	}
	sort.SliceStable(views, func(i, j int) bool { return views[i].Main && !views[j].Main })
	d.state.Semas = views
	if d.desktopFolderKey != "" {
		found := false
		for _, peer := range views {
			if peer.Desktop && peer.Key == d.desktopFolderKey {
				found = true
				break
			}
		}
		if !found {
			d.desktopFolderKey, d.desktopFolders, d.desktopFolderRoute = "", nil, nil
		}
	}
	d.updateFoldersLocked()
	d.syncTopLocked()
	d.mu.Unlock()
	d.push()
}

// SemaLink — связь с одной Сёмой.
func (d *Desk) SemaLink(key string, up bool, since time.Time, why string) {
	d.editSema(key, func(v *SemaView) {
		v.Link, v.Err = up, why
		if !since.IsZero() {
			v.Since = since.Format("15:04")
		}
	})
}

// SemaCount — сколько записей ждёт человека в этой Сёме.
func (d *Desk) SemaCount(key string, n int) {
	d.editSema(key, func(v *SemaView) { v.Wait = n })
}

// SemaAddress — адрес этой Сёмы в браузере, как его назвала она сама.
func (d *Desk) SemaAddress(key, addr string) {
	if addr == "" {
		return
	}
	d.editSema(key, func(v *SemaView) { v.Addr = addr })
}

// SemaVersion — версия этой Сёмы. Пустой ответ (Сёма до 9 декабря 2026 её не
// называет) прежнюю не стирает.
func (d *Desk) SemaVersion(key, v string) {
	if v == "" {
		return
	}
	d.editSema(key, func(s *SemaView) { s.Version = v })
}

// SemaAddr — адрес Сёмы, где открывать её экраны.
func (d *Desk) SemaAddr(key string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range d.state.Semas {
		if v.Key == key {
			return v.Addr
		}
	}
	if key == "" {
		return d.address
	}
	return ""
}

// SetFolders — назначения папок для окна.
func (d *Desk) SetFolders(m map[string]string) {
	d.mu.Lock()
	d.folderRoutes = m
	d.updateFoldersLocked()
	d.mu.Unlock()
	d.push()
}

type DesktopFolder struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// SetDesktopFolders заменяет снимок активного пространства в меню.
func (d *Desk) SetDesktopFolders(key string, folders []DesktopFolder, route func(string) (string, error)) {
	d.mu.Lock()
	d.desktopFolderKey, d.desktopFolders, d.desktopFolderRoute = key, folders, route
	d.updateFoldersLocked()
	d.mu.Unlock()
	d.push()
}

func (d *Desk) updateFoldersLocked() {
	byPath := make(map[string]FolderView, len(d.folderRoutes)+len(d.desktopFolders))
	settings, _ := semas.ReadFolderSettings(d.home)
	for path, route := range d.folderRoutes {
		byPath[path] = FolderView{Path: path, Sema: route, Profiles: semas.CodeProfiles(route), HistoryImport: route != "" && settings.History[path] == route}
	}

	for _, peer := range d.state.Semas {
		if d.desktopFolderKey == "" || d.desktopFolderKey != peer.Key || !peer.Desktop || !peer.Link {
			continue
		}
		for _, folder := range d.desktopFolders {
			_, explicit := d.folderRoutes[folder.Path]
			route := semas.Route(d.folderRoutes, folder.Path)
			if d.desktopFolderRoute != nil {
				effective, err := d.desktopFolderRoute(folder.Path)
				if err != nil {
					route = "unavailable"
				} else {
					route = effective
				}
			}
			byPath[folder.Path] = FolderView{
				Path: folder.Path, Name: folder.Name,
				Sema: route, Profiles: semas.CodeProfiles(route), Inherited: !explicit,
				HistoryImport: explicit && route != "" && settings.History[folder.Path] == route,
			}
		}
		break
	}

	list := make([]FolderView, 0, len(byPath))
	for _, folder := range byPath {
		list = append(list, folder)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	d.state.Folders = list
}

func (d *Desk) editSema(key string, f func(*SemaView)) {
	d.mu.Lock()
	found := false
	refreshFolders := false
	for i := range d.state.Semas {
		if d.state.Semas[i].Key == key {
			wasUp := d.state.Semas[i].Link
			f(&d.state.Semas[i])
			refreshFolders = key == d.desktopFolderKey && wasUp != d.state.Semas[i].Link
			found = true
			break
		}
	}
	if !found {
		// провод заговорил раньше, чем окно узнало состав: заводим
		v := SemaView{Key: key, Name: key, Main: key == ""}
		f(&v)
		d.state.Semas = append(d.state.Semas, v)
	}
	if refreshFolders {
		d.updateFoldersLocked()
	}
	d.syncTopLocked()
	d.mu.Unlock()
	d.push()
}

// syncTopLocked — поля верхнего уровня по главной, «ждут» — сумма.
func (d *Desk) syncTopLocked() {
	total := 0
	for _, v := range d.state.Semas {
		total += v.Wait
		if v.Main {
			d.state.Link, d.state.Since, d.state.Err = v.Link, v.Since, v.Err
			if v.Addr != "" {
				d.state.Addr, d.address = v.Addr, v.Addr
			}
			d.state.Sema = v.Version
		}
	}
	d.state.Wait = total
}

// addSema — «Подключить» из окна: ход и итог видны в состоянии.
func (d *Desk) addSema(addr, code, linkAddr string) {
	d.mu.Lock()
	add := d.actions.Add
	if add == nil || (d.state.Adding != nil && d.state.Adding.Busy) {
		d.mu.Unlock()
		return
	}
	d.state.Adding = &AddView{Busy: true}
	d.mu.Unlock()
	d.push()
	name, err := add(addr, code, linkAddr)
	d.mu.Lock()
	if err != nil {
		log.Printf("связь с Сёмой: подключить %s не вышло: %v", addr, err)
		d.state.Adding = &AddView{Err: err.Error()}
	} else {
		d.state.Adding = &AddView{Done: name}
	}
	d.mu.Unlock()
	d.push()
}

func (d *Desk) removeSema(key string) {
	d.mu.Lock()
	remove := d.actions.Remove
	d.mu.Unlock()
	if remove == nil {
		return
	}
	if err := remove(key); err != nil {
		log.Printf("связь с Сёмой: убрать %s не вышло: %v", key, err)
		d.mu.Lock()
		d.state.Adding = &AddView{Err: err.Error()}
		d.mu.Unlock()
		d.push()
	}
}

func (d *Desk) setFolderProfiles(path string, ids []string, history *bool) {
	if path == "" {
		return
	}
	key, err := semas.CodeProfileRoute(ids)
	if err != nil {
		log.Printf("память: папку %s не назначить: %v", path, err)
		return
	}
	d.mu.Lock()
	save := d.actions.FolderHistory
	d.mu.Unlock()
	if save != nil {
		if err := save(path, key, history); err != nil {
			log.Printf("память: папку %s не назначить: %v", path, err)
		}
	}
}

func (d *Desk) setFolder(path, key string) {
	d.mu.Lock()
	folder := d.actions.Folder
	d.mu.Unlock()
	if folder == nil || path == "" {
		return
	}
	if err := folder(path, key); err != nil {
		log.Printf("память: папку %s не назначить: %v", path, err)
	}
}
