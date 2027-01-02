package semas

// Память по папке. Каждый вызов памяти несёт корень работы (path); папке
// человек назначает Сёму в приложении, и память этой папки идёт туда.
// Без назначения — главная.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const foldersName = "folders.json"

type FolderSettings struct {
	Map     map[string]string `json:"папки"`
	History map[string]string `json:"импорт_истории,omitempty"`
}

// FoldersPath — где лежат назначения.
func FoldersPath(home string) string { return filepath.Join(home, foldersName) }

// LoadFolders — папка → ключ Сёмы; нет файла — пусто.
func LoadFolders(home string) map[string]string {
	folders, _ := ReadFolders(home)
	return folders
}

// ReadFolders отличает чистую установку от повреждённого назначения.
// При ошибке нельзя молча отправить рабочие данные главному Сёме.
func ReadFolders(home string) (map[string]string, error) {
	f, err := ReadFolderSettings(home)
	return f.Map, err
}

// ReadFolderSettings returns folder routes and their separately confirmed
// imports from a single snapshot.
func ReadFolderSettings(home string) (FolderSettings, error) {
	raw, err := os.ReadFile(FoldersPath(home))
	if os.IsNotExist(err) {
		return FolderSettings{Map: map[string]string{}}, nil
	}
	if err != nil {
		return FolderSettings{}, err
	}
	var f FolderSettings
	if json.Unmarshal(raw, &f) != nil || f.Map == nil {
		return FolderSettings{}, errors.New("не удалось прочитать назначения папок")
	}
	return f, nil
}

// SetFolder — назначить папке Сёму; пустой ключ снимает назначение
// (память папки снова идёт в главную).
func SetFolder(home, path, key string) error {
	return SetFolderHistory(home, path, key, nil)
}

// SetFolderHistory changes a route and its history consent as one disk update.
// Consent is tied to the exact route and is cleared by a change of route.
func SetFolderHistory(home, path, key string, enabled *bool) error {
	path = cleanPath(path)
	f, err := ReadFolderSettings(home)
	if err != nil {
		return err
	}
	if f.Map[path] != key || enabled != nil && !*enabled {
		delete(f.History, path)
	}
	if enabled != nil && *enabled {
		if len(CodeProfiles(key)) == 0 || !filepath.IsAbs(path) {
			return errors.New("для импорта истории укажите главную Сёму и рабочую папку")
		}
		if f.History == nil {
			f.History = make(map[string]string)
		}
		f.History[path] = key
	}
	if key == "" {
		delete(f.Map, path)
	} else {
		f.Map[path] = key
	}
	body, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return writeAtomic(FoldersPath(home), append(body, '\n'))
}

// Route — ключ Сёмы для пути: самое длинное совпадение папки целиком
// (/repo не совпадает с /repo2), без совпадения — "" (главная).
func Route(folders map[string]string, path string) string {
	path = cleanPath(path)
	if path == "" {
		return ""
	}
	best, key := -1, ""
	for dir, k := range folders {
		dir = cleanPath(dir)
		if dir == "" {
			continue
		}
		if path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/") {
			if len(dir) > best {
				best, key = len(dir), k
			}
		}
	}
	return key
}

func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}
