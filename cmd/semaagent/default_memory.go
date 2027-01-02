package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

const defaultMemoryFile = "default-code-memory"

func defaultMemoryClient(client string) bool {
	switch executorClient(strings.TrimPrefix(client, "Хук · ")) {
	case "Codex", "Pi":
		return true
	default:
		return false
	}
}

func defaultMemoryConsumer(client string) string {
	if executorClient(client) == "Pi" {
		return "pi"
	}
	return "Codex"
}

func memoryWorkRoot(home, path, client string) string {
	if defaultMemoryClient(client) {
		if _, err := os.Stat(filepath.Join(home, defaultMemoryFile)); err == nil {
			// Default memory keeps the actual repository, even if an umbrella
			// CLAUDE.md would normally group it with other repositories.
			if root := gitRoot(path); root != "" {
				return root
			}
			if filepath.IsAbs(path) {
				if info, err := os.Stat(path); err == nil && !info.IsDir() {
					return filepath.Dir(path)
				}
				return path
			}
		}
	}
	return WorkRoot(path)
}

func defaultMemoryTarget(s semas.Sema) bool {
	return desktopSource(s) && profileID(s) != ""
}

var errDefaultMemoryNeedsFolder = errors.New("папке ещё не назначена локальная память")

func defaultMemoryProfile(home string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(home, defaultMemoryFile))
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(key, codePin) || key == codePin || key == noCodeMemory {
		return "", errors.New("неверный локальный профиль памяти по умолчанию")
	}
	return key, nil
}

func assignDefaultMemoryFolder(home, path string) (string, error) {
	key, err := defaultMemoryProfile(home)
	if err != nil {
		return "", err
	}
	if err := validateDefaultMemoryTarget(home, key); err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("укажите полный путь к рабочей папке")
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return "", errors.New("рабочая папка недоступна")
	}
	if repo := gitRoot(root); repo != "" {
		root, err = filepath.EvalSymlinks(repo)
		if err != nil {
			return "", err
		}
	}
	folders, err := semas.ReadFolders(home)
	if err != nil {
		return "", err
	}
	for _, current := range []string{folders[root], folders[path]} {
		if current != "" && current != key {
			return "", errors.New("папке уже назначен другой режим памяти; измените его в Сёме на Mac")
		}
	}
	if semas.Route(folders, root) == noCodeMemory || semas.Route(folders, path) == noCodeMemory {
		return "", errors.New("память для папки выключена; измените назначение в Сёме на Mac")
	}
	return root, semas.SetFolder(home, root, key)
}

func validateDefaultMemoryTarget(home, key string) error {
	matches := 0
	local := false
	for _, station := range semas.List(home) {
		if profileID(station) == key {
			matches++
			local = defaultMemoryTarget(station)
		}
	}
	if matches != 1 || !local {
		return errors.New("укажите code1: профиль подключённой Сёмы на этом Mac")
	}
	return nil
}

func setDefaultMemory(home, key string) error {
	path := filepath.Join(home, defaultMemoryFile)
	if key == "off" {
		if err := os.Remove(path); !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := validateDefaultMemoryTarget(home, key); err != nil {
		return err
	}
	f, err := os.CreateTemp(home, ".default-code-memory-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintln(f, key)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// memoryRoute checks an explicit assignment both before and after symlink
// resolution. A conflicting pair of assignments must never use the default.
// A nonempty canonical path indicates that the configured Desktop and the
// explicitly assigned working root agree.
func (f *fleet) memoryRoute(path, client string) (key, canonical string, err error) {
	legacy := func() (string, string, error) {
		key, err := f.Route(map[string]any{"path": path})
		return key, "", err
	}
	if !defaultMemoryClient(client) || !filepath.IsAbs(path) {
		return legacy()
	}
	key, err = defaultMemoryProfile(f.home)
	if os.IsNotExist(err) {
		return legacy()
	}
	if err != nil {
		return "", "", err
	}
	folders, err := semas.ReadFolders(f.home)
	if err != nil {
		return "", "", err
	}
	canonical, err = codeRoutePath(path)
	if err != nil {
		return "", "", err
	}
	lexical := semas.Route(folders, path)
	real := semas.Route(folders, canonical)
	if lexical == noCodeMemory || real == noCodeMemory {
		return noCodeMemory, "", nil
	}
	if lexical != "" && real != "" && lexical != real {
		return "", "", errors.New("путь и его целевая папка имеют разные назначения памяти")
	}
	assigned := folders[canonical]
	if assigned == "" {
		assigned = folders[path]
	}
	if assigned == key {
		return key, canonical, nil
	}
	if assigned != "" {
		return assigned, "", nil
	}
	return key, canonical, errDefaultMemoryNeedsFolder
}

const noMemoryAreas = "Память Сёмы: этому агенту в этой папке области ещё не выданы"

func (s *server) reportDefaultMemoryStart(path, client, text string, callErr error, hook bool) (string, error, bool) {
	f, ok := s.sema.(*fleet)
	if !ok || !defaultMemoryClient(client) {
		return text, callErr, false
	}
	key, root, routeErr := f.memoryRoute(path, client)
	if root == "" {
		return text, callErr, false
	}
	var message, reason string
	client = defaultMemoryConsumer(client)
	if errors.Is(callErr, errDefaultMemoryNeedsFolder) && errors.Is(routeErr, errDefaultMemoryNeedsFolder) {
		reason = "folder"
		message = fmt.Sprintf("Для %s в папке %s подтвердите назначение в Сёме на Mac («Папки и память кода») или командой semaagent -code-memory-folder %q.", client, root, root)
	} else if routeErr == nil && callErr == nil && strings.HasPrefix(text, noMemoryAreas+" —") {
		reason = "areas"
		message = fmt.Sprintf("Откройте «Память → Области и доступ» в Сёме на Mac и выдайте отдельную область чтения и записи для %s · %s.", client, root)
	} else {
		return text, callErr, true
	}
	first := s.logMemoryAreaAlert(key, root, client, reason, time.Now())
	if first && s.memoryAreaNotice != nil {
		if station, found := permissionStation(key, f.list()); found && defaultMemoryTarget(station) {
			go s.memoryAreaNotice(station.Key, root, message)
		}
	}
	if hook && !first {
		return "", nil, true
	}
	return message, nil, true
}

func (s *server) logMemoryAreaAlert(key, path, client, reason string, now time.Time) bool {
	const ttl = 30 * time.Minute
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memoryAreaAlerts == nil {
		s.memoryAreaAlerts = make(map[[4]string]time.Time)
	}
	for pair, expires := range s.memoryAreaAlerts {
		if !now.Before(expires) {
			delete(s.memoryAreaAlerts, pair)
		}
	}
	pair := [4]string{key, path, client, reason}
	if _, found := s.memoryAreaAlerts[pair]; found {
		return false
	}
	s.memoryAreaAlerts[pair] = now.Add(ttl)
	return true
}
