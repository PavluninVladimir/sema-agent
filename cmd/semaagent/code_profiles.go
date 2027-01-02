package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

// The connection name is only a display label. Bind to the actual paired
// station and agent identity, including when it is currently the primary.
const codePin = "code1:"
const noCodeMemory = "code1:off"

type profileChoice struct {
	ID, Name string
	Local    bool
}
type repoProfile struct {
	Root, Direct, Effective, Name     string
	Choices                           []profileChoice
	SelectionSupported, HistoryImport bool
	DirectProfiles, EffectiveProfiles []string
}

func profileID(s semas.Sema) string {
	if s.ID.Root == "" || s.ID.Cert == "" {
		return ""
	}
	return codePin + digest(s.ID.Root+"\x00"+s.ID.Cert)
}
func (f *fleet) pinnedCodeConn(key string) (*wire, error) {
	if key == noCodeMemory {
		return nil, errMemoryOff
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var found *wire
	for _, w := range f.wires {
		if profileID(w.s) != key {
			continue
		}
		if found != nil {
			return nil, errors.New("подключение профиля неоднозначно")
		}
		found = w
	}
	if found == nil || found.conn == nil {
		return nil, errors.New("профиль кода не подключён или его удостоверение изменилось. Проверьте назначение репозитория")
	}
	return found, nil
}

func repoProfileFor(home, dir string) (repoProfile, error) {
	var p repoProfile
	if !filepath.IsAbs(dir) {
		return p, errors.New("укажите полный путь к репозиторию")
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return p, errors.New("папка недоступна")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return p, errors.New("укажите папку репозитория")
	}
	p.Root = gitRoot(dir)
	if p.Root == "" {
		return p, errors.New("в этой папке нет репозитория Git")
	}
	settings, err := semas.ReadFolderSettings(home)
	if err != nil {
		return p, err
	}
	folders := settings.Map
	p.Direct = folders[p.Root]
	p.HistoryImport = p.Direct != "" && settings.History[p.Root] == p.Direct
	p.SelectionSupported = true
	p.DirectProfiles = append([]string{}, semas.CodeProfiles(p.Direct)...)
	p.EffectiveProfiles = append([]string{}, semas.CodeProfiles(semas.Route(folders, p.Root))...)
	p.Effective = semas.Route(folders, p.Root)
	p.Name = "Подключение недоступно"
	if p.Effective == "" {
		p.Effective = noCodeMemory
	}
	if strings.HasPrefix(p.Effective, "dev1:") {
		p.Name = "Связанная пара Клиентского и Серверного Сёмы"
	}
	if p.Effective == noCodeMemory {
		p.Name = "Только на этом компьютере"
	}
	p.Choices = []profileChoice{
		{ID: "", Name: "Наследовать назначение папки"},
		{ID: noCodeMemory, Name: "Только на этом компьютере"},
	}
	var selectedNames []string
	for _, s := range semas.List(home) {
		id := profileID(s)
		if id == "" {
			continue
		}
		label := fmt.Sprintf("%s · %s", s.Name(), s.ID.Name)
		if desktopSource(s) {
			label = "Сёма на этом Mac"
		}
		if s.Main() {
			label += " · основная"
		}
		if p.Effective == s.Key || p.Effective == id {
			p.Name = label
			p.EffectiveProfiles = []string{id}
		}
		if slices.Contains(p.EffectiveProfiles, id) {
			selectedNames = append(selectedNames, label)
		}
		p.Choices = append(p.Choices, profileChoice{ID: id, Name: label, Local: desktopSource(s)})
	}
	if len(p.EffectiveProfiles) > 1 {
		p.Name = strings.Join(selectedNames, ", ")
		if len(selectedNames) != len(p.EffectiveProfiles) {
			if p.Name != "" {
				p.Name += ", "
			}
			p.Name += "есть недоступные подключения"
		}
	}
	return p, nil
}
func setRepoProfile(home, root, expected, id string) (repoProfile, error) {
	return setRepoProfileHistory(home, root, expected, id, nil)
}

func setRepoProfileHistory(home, root, expected, id string, history *bool) (repoProfile, error) {
	p, err := repoProfileFor(home, root)
	if err != nil {
		return p, err
	}
	if p.Root != root || p.Direct != expected {
		return p, errors.New("назначение изменилось, обновите список")
	}
	if strings.HasPrefix(p.Direct, "dev1:") {
		return p, errors.New("сначала отключите обмен между двумя Сёмами в настройках агента")
	}
	if id != "" && id != noCodeMemory {
		id, err = validateCodeProfileSelection(semas.List(home), id)
		if err != nil {
			return p, err
		}
	}
	if err = semas.SetFolderHistory(home, root, id, history); err != nil {
		return p, err
	}
	return repoProfileFor(home, root)
}
