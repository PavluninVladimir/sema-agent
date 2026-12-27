package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

const developmentRPC = "память.development.v1"

var routeDenied = errors.New("обмен для этого проекта недоступен: проверьте назначение и удостоверения обоих Сём")

type developmentPair struct {
	route semas.DevelopmentRoute
	links map[string]*semalink.Conn
}

func (p developmentPair) other(id string) string {
	if id == p.route.Desk {
		return p.route.Server
	}
	return p.route.Desk
}
func (p developmentPair) decide(assigned string) (string, semas.DeliveryAction) {
	return p.route.Decide(assigned, p.links[p.route.Desk].Live(), p.links[p.route.Server].Live())
}

// Ключи адресов у двух локальных пространств могут совпадать после
// перезапуска. Используем полные отпечатки закреплённых root.pem.
func (f *fleet) developmentPair(route, path string) (developmentPair, error) {
	var p developmentPair
	parts := strings.Split(route, ":")
	if len(parts) != 3 || parts[0] != "dev1" || parts[1] == parts[2] || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return p, routeDenied
	}
	folders := semas.LoadFolders(f.home)
	if folders[path] != route || semas.Route(folders, path) != route {
		return p, routeDenied
	}
	p.route = semas.DevelopmentRoute{Desk: parts[1], Server: parts[2], AllowServer: true}
	p.links = make(map[string]*semalink.Conn)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, w := range f.wires {
		if w.s.ID.Root == "" {
			continue
		}
		fp := fmt.Sprintf("%x", sha256.Sum256([]byte(w.s.ID.Root)))
		if fp != p.route.Desk && fp != p.route.Server {
			continue
		}
		if p.links[fp] != nil || w.conn == nil {
			return p, routeDenied
		}
		if fp == p.route.Desk {
			host, _, err := net.SplitHostPort(w.s.Link)
			if err != nil || !net.ParseIP(host).IsLoopback() {
				return p, routeDenied
			}
		}
		p.links[fp] = w.conn
	}
	if len(p.links) != 2 {
		return p, routeDenied
	}
	return p, nil
}

type developmentFrame struct {
	Event   string `json:"event"`
	Peer    string `json:"peer"`
	Path    string `json:"path"`
	Client  string `json:"client"`
	Stage   string `json:"stage"`
	Expires int64  `json:"expires"`
	Text    string `json:"text,omitempty"`
}

func (f *fleet) exchange(ctx context.Context, s *developmentState, n pendingNote, to, stage, text string) (string, error) {
	p, err := f.developmentPair(s.Route, s.Path)
	if err != nil {
		return "", err
	}
	c := p.links[to]
	if c == nil || !c.Live() {
		return "", errors.New("узел обмена не подключён")
	}
	msg := developmentFrame{n.ID, p.other(to), s.Path, s.Client, stage, n.Expires, text}
	raw, err := c.Call(ctx, developmentRPC, msg)
	if err != nil {
		return "", fmt.Errorf("обмен с узлом: %v", err)
	}
	var ack struct{ Event, Stage, Result string }
	if json.Unmarshal(raw, &ack) != nil || ack.Event != n.ID || ack.Stage != stage || len(ack.Result) > 32768 {
		return "", errors.New("неверное подтверждение обмена")
	}
	return ack.Result, nil
}
func newPending(text, source string) pendingNote {
	var id [16]byte
	rand.Read(id[:])
	return pendingNote{ID: hex.EncodeToString(id[:]), Source: source, Text: text, Expires: time.Now().Unix() + 86400}
}

func (f *fleet) developmentCall(ctx context.Context, key, method string, params any) (json.RawMessage, error) {
	var h struct{ Path, Client, Text string }
	raw, err := json.Marshal(params)
	if err != nil || json.Unmarshal(raw, &h) != nil || h.Client == "" || strings.ContainsAny(h.Path+h.Client, "\x00") {
		return nil, routeDenied
	}
	name := developmentFile(f.home, h.Path, h.Client)
	defer f.development.lock(name)()
	p, err := f.developmentPair(key, h.Path)
	if err != nil {
		return nil, err
	}
	s, err := f.development.read(name)
	if errors.Is(err, os.ErrNotExist) {
		s = developmentState{Route: key, Path: h.Path, Client: h.Client}
	} else if err != nil {
		return nil, err
	}
	if s.Route != key || s.Client != h.Client || s.Path != h.Path {
		return nil, routeDenied
	}
	target, action := p.decide(s.Assigned)
	if action == semas.BlockDelivery {
		return nil, routeDenied
	}
	if method == "память.note" {
		if h.Text == "" || len(h.Text) > 32768 {
			return nil, errors.New("пустая или слишком большая заметка")
		}
		s.Pending = append(s.Pending, newPending(h.Text, target))
		if err = f.development.save(name, &s); err != nil {
			return nil, err
		}
		f.drainDevelopment(ctx, name, &s)
		if len(s.Pending) > 0 {
			return json.RawMessage(`{"text":"Заметка в локальной очереди."}`), nil
		}
		return json.RawMessage(`{"text":"Заметка принята."}`), nil
	}
	if action == semas.WaitForPeer {
		return nil, errors.New("ожидается выбранный Сёма")
	}
	if method == "память.memory_session_end" || method == "память.memory_session_start" {
		f.drainDevelopment(ctx, name, &s)
		for _, n := range s.Pending {
			if !n.Processed {
				return nil, errors.New("ещё не подтверждены заметки сессии")
			}
		}
	}
	// Проверяем разрешение до выдачи запроса и его аргументов.
	if _, err = f.exchange(ctx, &s, newPending("", target), target, "check-process", ""); err != nil {
		return nil, err
	}
	if method == "память.memory_session_start" && s.Assigned == "" {
		s.Assigned = target
		if err = f.development.save(name, &s); err != nil {
			return nil, err
		}
	}
	// Не превращаем обрыв после отправки в автоматический повтор на другом узле.
	reply, err := p.links[target].Call(ctx, method, params)
	if err != nil {
		return nil, fmt.Errorf("нет подтверждения от выбранного Сёмы: %v", err)
	}
	if method == "память.memory_session_end" {
		s.Assigned = ""
		if err = f.development.save(name, &s); err != nil {
			return nil, err
		}
	}
	return reply, nil
}

// Выполняется под замком потока. Пропущенный импорт не задерживает
// последующие локальные заметки. Подтверждённый префикс убираем по порядку.
func (f *fleet) drainDevelopment(ctx context.Context, name string, s *developmentState) {
	for len(s.Pending) > 0 && s.Pending[0].Expires <= time.Now().Unix() {
		s.Cursor++
		s.Pending = s.Pending[1:]
		log.Print("обмен: истёк срок заметки")
		if f.development.save(name, s) != nil {
			return
		}
	}
	p, err := f.developmentPair(s.Route, s.Path)
	if err != nil {
		return
	}
	blocked := false
	for i := 0; i < len(s.Pending); {
		n := &s.Pending[i]
		if blocked && n.Processed {
			i++
			continue
		}
		if n.LocalOnly {
			s.Cursor++
			s.Pending = s.Pending[1:]
			if f.development.save(name, s) != nil {
				return
			}
			continue
		}
		if n.Source == "" {
			id, act := p.decide(s.Assigned)
			if act == semas.WaitForPeer || act == semas.BlockDelivery {
				return
			}
			n.Source = id
			if f.development.save(name, s) != nil {
				return
			}
		}
		if p.links[n.Source] == nil {
			return
		}
		if _, err = f.exchange(ctx, s, *n, n.Source, "check-process", ""); err != nil {
			if n.Processed {
				blocked = true
				i++
				continue
			}
			return
		}
		result, err := f.exchange(ctx, s, *n, n.Source, "process", n.Text)
		if err != nil {
			return
		}
		if !n.Processed || result == "" {
			n.Processed = true
			n.LocalOnly = result == ""
			if f.development.save(name, s) != nil {
				return
			}
		}
		if result != "" {
			if !blocked {
				dest := p.other(n.Source)
				_, err = f.exchange(ctx, s, *n, dest, "check-result", "")
				if err == nil {
					_, err = f.exchange(ctx, s, *n, dest, "result", result)
				}
				blocked = err != nil
			}
			if blocked {
				i++
				continue
			}
		}
		if blocked {
			i++
			continue
		}
		s.Cursor++
		s.Pending = s.Pending[1:]
		if f.development.save(name, s) != nil {
			return
		}
	}
}

func (f *fleet) retryDevelopment(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		files, _ := filepath.Glob(filepath.Join(f.home, "development", "*.queue"))
		for _, file := range files {
			if ctx.Err() != nil {
				return
			}
			unlock := f.development.lock(file)
			s, err := f.development.read(file)
			if err == nil && len(s.Pending) > 0 && developmentFile(f.home, s.Path, s.Client) == file {
				attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
				f.drainDevelopment(attempt, file, &s)
				cancel()
			} else if err != nil {
				log.Print("обмен: очередь недоступна")
			}
			unlock()
		}
	}
}

func configureDevelopment(home, link string, list bool, project, desk, server string) error {
	f := newFleet(home, link)
	all := f.list()
	if list {
		for _, s := range all {
			fmt.Printf("%s · %s · %s · %x\n", s.Name(), s.ID.Name, s.Link, sha256.Sum256([]byte(s.ID.Root)))
		}
		return nil
	}
	if project == "" || desk == server || len(desk) != 64 || len(server) != 64 {
		return routeDenied
	}
	path, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil || !st.IsDir() || WorkRoot(path) != path {
		return errors.New("укажите существующий корень проекта для хуков и MCP")
	}
	found := map[string]bool{}
	for _, s := range all {
		fp := fmt.Sprintf("%x", sha256.Sum256([]byte(s.ID.Root)))
		if fp != desk && fp != server {
			continue
		}
		host, _, err := net.SplitHostPort(s.Link)
		if err != nil || found[fp] || fp == desk && !net.ParseIP(host).IsLoopback() {
			return routeDenied
		}
		found[fp] = true
	}
	if !found[desk] || !found[server] {
		return routeDenied
	}
	folders, err := semas.ReadFolders(home)
	if err != nil {
		return err
	}
	route := "dev1:" + desk + ":" + server
	if old := folders[path]; old != "" && old != route {
		return errors.New("у проекта уже есть назначение, сначала снимите его в настройках")
	}
	return semas.SetFolder(home, path, route)
}
