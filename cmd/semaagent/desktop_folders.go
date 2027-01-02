package main

import (
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
)

const desktopFoldersMethod = "desktop/folders"

type desktopFoldersInput struct {
	Link    string               `json:"link"`
	Folders []desk.DesktopFolder `json:"folders"`
}

func publishDesktopFolders(home string, input io.Reader) error {
	dec := json.NewDecoder(io.LimitReader(input, 1<<20))
	dec.DisallowUnknownFields()
	var payload desktopFoldersInput
	if err := dec.Decode(&payload); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("ожидался один снимок папок")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	c, err := dialLocal(socketPath(home))
	if err != nil {
		return err
	}
	defer c.Close()
	reply, err := c.ask(request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: desktopFoldersMethod, Params: raw})
	if err != nil {
		return err
	}
	if reply.Error != nil {
		return errors.New(reply.Error.Message)
	}
	return nil
}

func (f *fleet) publishDesktopFolders(d *desk.Desk, input desktopFoldersInput) error {
	if len(input.Folders) > 1024 || len(input.Link) > 100 {
		return errors.New("слишком большой список папок")
	}
	if input.Link == "" && len(input.Folders) == 0 {
		d.SetDesktopFolders("", nil, nil)
		return nil
	}
	for i, item := range input.Folders {
		if !filepath.IsAbs(item.Path) || len(item.Path) > 4096 || len(item.Name) > 512 || strings.ContainsRune(item.Path, 0) {
			return errors.New("неверная папка Сёмы на Mac")
		}
		input.Folders[i].Path = filepath.Clean(item.Path)
		input.Folders[i].Name = strings.TrimSpace(item.Name)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var key string
	for k, w := range f.wires {
		if w.s.Link != input.Link || !desktopSource(w.s) || w.conn == nil || !w.conn.Live() {
			continue
		}
		if key != "" {
			return errSpaceTarget
		}
		key = k
	}
	if key == "" {
		return errSpaceTarget
	}
	d.SetDesktopFolders(key, input.Folders, func(path string) (string, error) {
		return f.Route(map[string]any{"path": WorkRoot(path)})
	})
	return nil
}
