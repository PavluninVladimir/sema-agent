package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type studio struct {
	dir                   string
	ask                   func(string) bool
	dialogs, files, index sync.Mutex
	memory                memoryCaller
}

func newStudio(home string, mem memoryCaller) *studio {
	return &studio{dir: filepath.Join(home, "development"), ask: confirmLocal, memory: mem}
}

func confirmLocal(message string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const script = `on run argv
 set r to display dialog (item 1 of argv) with title "Сёма · Запрос доступа" buttons {"Запретить", "Разрешить"} default button 1 cancel button 1 giving up after 40
 if gave up of r then return "no"
 return button returned of r
end run`
	out, e := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script, "--", message).Output()
	return e == nil && strings.TrimSpace(string(out)) == "Разрешить"
}

func (d *studio) allow(client, path, action string) bool {
	d.dialogs.Lock()
	defer d.dialogs.Unlock()
	if client == "" {
		client = "неизвестный клиент"
	}
	return d.ask(fmt.Sprintf("Разрешить один раз?\n%s\nКлиент или роль: %q\nПуть: %q", action, client, path))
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
			if cfg.Ask {
				p, c := str(a, "path"), str(a, "client")
				action := "Чтение кода проекта"
				if isMemoryTool(t.Name) {
					action = "Чтение памяти"
					p = WorkRoot(p)
				}
				if t.Name == "memory_remember" || t.Name == "memory_session_end" {
					action = "Запись в память"
				}
				if strings.HasPrefix(t.Name, "change_") || t.Name == "code_slice" {
					action = "Индексация проекта и поиск по коду локальной моделью"
				}
				if !d.allow(c, p, action+" · "+t.Name) {
					return "", fmt.Errorf("доступ не разрешён")
				}
				if (t.Name == "context" || t.Name == "symbols") && c != "" && d.memory != nil && !d.allow(c, p, "Знания из памяти для карточки") {
					args := map[string]any{}
					for k, v := range a {
						if k != "client" {
							args[k] = v
						}
					}
					out, e := t.Run(args)
					return out + "\nПамять не разрешена.", e
				}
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
