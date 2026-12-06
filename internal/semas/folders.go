package semas

// Память по папке. Каждый вызов памяти несёт корень работы (path); папке
// человек назначает Сёму в приложении, и память этой папки идёт туда.
// Без назначения — главная.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const foldersName = "folders.json"

type foldersFile struct {
	Map map[string]string `json:"папки"`
}

// FoldersPath — где лежат назначения.
func FoldersPath(home string) string { return filepath.Join(home, foldersName) }

// LoadFolders — папка → ключ Сёмы; нет файла — пусто.
func LoadFolders(home string) map[string]string {
	var f foldersFile
	if raw, err := os.ReadFile(FoldersPath(home)); err == nil {
		_ = json.Unmarshal(raw, &f)
	}
	if f.Map == nil {
		f.Map = map[string]string{}
	}
	return f.Map
}

// SetFolder — назначить папке Сёму; пустой ключ снимает назначение
// (память папки снова идёт в главную).
func SetFolder(home, path, key string) error {
	path = cleanPath(path)
	m := LoadFolders(home)
	if key == "" {
		delete(m, path)
	} else {
		m[path] = key
	}
	body, err := json.MarshalIndent(foldersFile{Map: m}, "", "  ")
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
