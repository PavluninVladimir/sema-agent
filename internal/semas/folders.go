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

type foldersFile struct {
	Map map[string]string `json:"папки"`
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
	raw, err := os.ReadFile(FoldersPath(home))
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f foldersFile
	if json.Unmarshal(raw, &f) != nil || f.Map == nil {
		return nil, errors.New("не удалось прочитать назначения папок")
	}
	return f.Map, nil
}

// SetFolder — назначить папке Сёму; пустой ключ снимает назначение
// (память папки снова идёт в главную).
func SetFolder(home, path, key string) error {
	path = cleanPath(path)
	m, err := ReadFolders(home)
	if err != nil {
		return err
	}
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
