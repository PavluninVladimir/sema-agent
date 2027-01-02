package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
)

const codeProjectMethod = "code/project"
const codeProjectAction = "Чтение кода проекта · " + codeProjectMethod

type codeProjectArgs struct {
	Root string `json:"root"`
	File string `json:"file,omitempty"`
}

func readCodeProject(home string, p repoProfile, file string) (any, error) {
	cfg, err := newStudio(home, nil).config()
	if err != nil {
		return nil, err
	}
	if !cfg.Ask {
		return projectCode(p, file)
	}
	c, err := dialLocal(socketPath(home))
	if err != nil {
		return nil, errors.New("доступ не разрешён: местный агент недоступен")
	}
	defer c.Close()
	params, err := json.Marshal(codeProjectArgs{Root: p.Root, File: file})
	if err != nil {
		return nil, err
	}
	reply, err := c.ask(request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: codeProjectMethod, Params: params})
	if err != nil {
		return nil, err
	}
	if reply.Error != nil {
		return nil, errors.New(reply.Error.Message)
	}
	if reply.Result == nil {
		return nil, errors.New("местный агент не вернул содержимое проекта")
	}
	return reply.Result, nil
}

func (d *studio) readCodeProject(ctx context.Context, args codeProjectArgs) (any, error) {
	home := filepath.Dir(d.dir)
	before, err := repoProfileFor(home, args.Root)
	if err != nil {
		return nil, err
	}
	if err := d.authorize(ctx, "semaagent CLI", before.Root, codeProjectAction); err != nil {
		return nil, err
	}
	current, err := repoProfileFor(home, args.Root)
	if err != nil {
		return nil, err
	}
	if before.Root != current.Root || before.Effective != current.Effective {
		return nil, errors.New("назначение проекта изменилось, запросите доступ заново")
	}
	return projectCode(current, args.File)
}
