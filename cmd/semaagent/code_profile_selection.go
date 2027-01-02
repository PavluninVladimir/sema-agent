package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func isCodeProfileRoute(route string) bool {
	return strings.HasPrefix(route, codePin) || strings.HasPrefix(route, semas.CodeProfilesPrefix)
}

func validateCodeProfileSelection(stations []semas.Sema, route string) (string, error) {
	ids := []string{route}
	if raw, multiple := strings.CutPrefix(route, semas.CodeProfilesPrefix); multiple {
		ids = strings.Split(raw, ",")
		if len(ids) < 2 {
			return "", errors.New("для нескольких подключений укажите все выбранные профили")
		}
	}
	normalized, err := semas.CodeProfileRoute(ids)
	if err != nil {
		return "", err
	}
	roots := make(map[string]bool, len(ids))
	for _, id := range ids {
		station, ok := uniqueProfileStation(id, stations)
		if !ok {
			return "", errors.New("подключение изменилось, обновите список")
		}
		if len(ids) == 1 {
			break
		}
		if roots[station.ID.Root] || roleFromIdentity(station.ID.Role, true) != RoleResident {
			return "", errors.New("для копирования выберите разные подключения Сёмы с ролью «Устройство»")
		}
		roots[station.ID.Root] = true
	}
	return normalized, nil
}

func uniqueProfileStation(id string, stations []semas.Sema) (semas.Sema, bool) {
	var found semas.Sema
	matches := 0
	for _, station := range stations {
		if profileID(station) == id {
			found = station
			matches++
		}
	}
	return found, matches == 1
}

func selectedCodePrimary(route string, stations []semas.Sema) (semas.Sema, bool) {
	ids := semas.CodeProfiles(route)
	if len(ids) < 2 {
		return semas.Sema{}, false
	}
	return uniqueProfileStation(ids[0], stations)
}

// Requests go to the selected source; replication of authorized records remains
// the responsibility of the federation implementation on that source.
func (f *fleet) callSelectedCodeProfile(ctx context.Context, route, method string, params any) (json.RawMessage, error) {
	source, ok := selectedCodePrimary(route, f.list())
	if !ok {
		return nil, errors.New("главная Сёма в назначении папки недоступна")
	}
	wire, err := f.pinnedCodeConn(profileID(source))
	if err != nil {
		return nil, err
	}
	if roleFromIdentity(wire.s.ID.Role, true) != RoleResident {
		return nil, errors.New("главная Сёма больше недоступна для копирования памяти")
	}
	if args, ok := params.(map[string]any); ok && strings.HasPrefix(method, "память.") {
		if !filepath.IsAbs(str(args, "path")) {
			return nil, errors.New("укажите полную рабочую папку")
		}
		path, err := codeRoutePath(str(args, "path"))
		if err != nil {
			return nil, err
		}
		request := make(map[string]any, len(args))
		for key, value := range args {
			request[key] = value
		}
		request["path"] = path
		if client := str(args, "client"); desktopSource(wire.s) && defaultMemoryClient(client) {
			request["client"] = defaultMemoryConsumer(strings.TrimPrefix(client, "Хук · "))
		}
		params = request
	}
	return wire.conn.Call(ctx, method, params)
}

const codeMemoryFoldersMethod = "обмен.память_папок"

type codeMemoryFolder struct {
	PathDigest string   `json:"path_digest"`
	Peers      []string `json:"peers"`
	Restricted bool     `json:"restricted"`
}

type codeMemoryFolders struct {
	Folders []codeMemoryFolder `json:"folders"`
}

func (f *fleet) enableCodeMemoryFolders(c *semalink.Conn, source semas.Sema) {
	c.Handle(codeMemoryFoldersMethod, func(_ context.Context, payload json.RawMessage) (any, error) {
		var args map[string]json.RawMessage
		if len(payload) > 1024 || json.Unmarshal(payload, &args) != nil || args == nil || len(args) != 0 {
			return nil, routeDenied
		}
		f.mu.Lock()
		current := f.wires[source.Key]
		active := current != nil && current.conn == c && profileID(current.s) == profileID(source)
		f.mu.Unlock()
		if !active || roleFromIdentity(source.ID.Role, true) != RoleResident {
			return nil, routeDenied
		}
		return f.codeMemoryFoldersFor(source)
	})
}

func (f *fleet) codeMemoryFoldersFor(source semas.Sema) (codeMemoryFolders, error) {
	reply := codeMemoryFolders{Folders: []codeMemoryFolder{}}
	stations := f.list()
	id := profileID(source)
	if _, ok := uniqueProfileStation(id, stations); id == "" || !ok {
		return reply, routeDenied
	}
	folders, err := semas.ReadFolders(f.home)
	if err != nil {
		return reply, err
	}
	for path, route := range folders {
		ids := semas.CodeProfiles(route)
		if len(ids) < 2 || ids[0] != id || !memoryRequestPath(path) {
			continue
		}
		entry := codeMemoryFolder{PathDigest: digest(path), Peers: []string{}, Restricted: true}
		seen := map[string]bool{source.ID.Root: true}
		for _, peerID := range ids[1:] {
			peer, ok := uniqueProfileStation(peerID, stations)
			if !ok || seen[peer.ID.Root] || roleFromIdentity(peer.ID.Role, true) != RoleResident {
				continue
			}
			seen[peer.ID.Root] = true
			entry.Peers = append(entry.Peers, pairingAddress(peer.ID.Root))
		}
		reply.Folders = append(reply.Folders, entry)
	}
	sort.Slice(reply.Folders, func(i, j int) bool {
		return reply.Folders[i].PathDigest < reply.Folders[j].PathDigest
	})
	return reply, nil
}
