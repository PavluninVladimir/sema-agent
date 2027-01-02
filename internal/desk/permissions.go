package desk

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const PermissionTimeout = 40 * time.Second

const AnonymousPermissionClient = "неизвестный клиент"

const (
	maxPermissionRequests = 8
	maxPermissionGrants   = 256
)

type PermissionScope struct {
	OnceOnly    bool   `json:"onceOnly,omitempty"`
	Client      string `json:"client"`
	Root        string `json:"root"`
	Action      string `json:"action"`
	Profile     string `json:"profile"`
	Destination string `json:"destination"`
}

// SameAuthority compares the durable scope, independent of display names.
func (s PermissionScope) SameAuthority(other PermissionScope) bool {
	return !s.OnceOnly && !other.OnceOnly && s.Client == other.Client && s.Root == other.Root &&
		s.Action == other.Action && s.Profile == other.Profile
}

type permissionView struct {
	ID string `json:"id"`
	PermissionScope
}

type permissionRequest struct {
	permissionView
	context context.Context
	result  chan bool
}

type permissionStore struct {
	mu      sync.Mutex
	online  bool
	pending map[string]permissionRequest
	grants  map[string]permissionView
	file    string
}

func (s PermissionScope) valid() bool {
	return s.Client != "" && len(s.Client) <= 256 &&
		filepath.IsAbs(s.Root) && filepath.Clean(s.Root) == s.Root && len(s.Root) <= 4096 &&
		s.Action != "" && len(s.Action) <= 512 && s.Profile != "" && len(s.Profile) <= 512 && len(s.Destination) <= 1024
}

func newPermissionStore(home string) *permissionStore {
	s := &permissionStore{
		file:    filepath.Join(home, "studio-permissions.json"),
		pending: make(map[string]permissionRequest), grants: make(map[string]permissionView),
	}
	if info, err := os.Lstat(s.file); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 && info.Size() <= 2<<20 {
		var stored []permissionView
		if b, err := os.ReadFile(s.file); err == nil && json.Unmarshal(b, &stored) == nil && len(stored) <= maxPermissionGrants {
			for _, g := range stored {
				if g.ID != "" && len(g.ID) <= 64 && g.PermissionScope.valid() && !g.OnceOnly && g.Client != AnonymousPermissionClient {
					s.grants[g.ID] = g
				}
			}
		}
	}
	return s
}

func (s *permissionStore) setOnline(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.online = on
	if !on {
		for id, p := range s.pending {
			p.result <- false
			delete(s.pending, id)
		}
	}
}

func (s *permissionStore) begin(ctx context.Context, scope PermissionScope) (permissionRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.online || ctx.Err() != nil {
		return permissionRequest{}, false
	}
	for id, g := range s.grants {
		if g.PermissionScope.SameAuthority(scope) {
			g.Destination = scope.Destination
			s.grants[id] = g
			return permissionRequest{}, true
		}
	}
	if len(s.pending) >= maxPermissionRequests {
		return permissionRequest{}, false
	}
	p := permissionRequest{
		permissionView: permissionView{ID: rand.Text(), PermissionScope: scope},
		context:        ctx, result: make(chan bool, 1),
	}
	s.pending[p.ID] = p
	return p, true
}

func (s *permissionStore) finish(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, id)
}

func (s *permissionStore) decide(id, decision string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[id]
	if !s.online || !ok {
		return
	}
	allow := false
	if p.context.Err() == nil {
		switch decision {
		case "once":
			allow = true
		case "remember":
			if !p.OnceOnly && p.Client != AnonymousPermissionClient && len(s.grants) < maxPermissionGrants {
				g := permissionView{ID: rand.Text(), PermissionScope: p.PermissionScope}
				s.grants[g.ID] = g
				allow = s.save()
				if !allow {
					delete(s.grants, g.ID)
				}
			}
		case "deny":
		default:
			return
		}
	}
	delete(s.pending, id)
	p.result <- allow
}

func (s *permissionStore) revoke(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.grants[id]
	if !s.online || !ok {
		return
	}
	delete(s.grants, id)
	if !s.save() {
		// Revocation takes effect in the running process even if the disk is
		// unavailable. Try to discard the old store so it cannot load again.
		if err := os.Remove(s.file); err != nil && !os.IsNotExist(err) {
			log.Printf("не удалось удалить старые разрешения меню: %v", err)
		}
		log.Printf("разрешение %s отозвано только в запущенном агенте", g.ID)
	}
}

func (s *permissionStore) save() bool {
	all := make([]permissionView, 0, len(s.grants))
	for _, grant := range s.grants {
		all = append(all, grant)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	data, err := json.Marshal(all)
	if err == nil {
		err = writeFileAtomic(s.file, data)
	}
	if err != nil {
		log.Printf("не удалось сохранить разрешения меню: %v", err)
	}
	return err == nil
}

func (s *permissionStore) views() (requests, grants []permissionView) {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests = make([]permissionView, 0, len(s.pending))
	grants = make([]permissionView, 0, len(s.grants))
	for _, p := range s.pending {
		if p.context.Err() == nil {
			requests = append(requests, p.permissionView)
		}
	}
	for _, g := range s.grants {
		grants = append(grants, g)
	}
	sort.Slice(requests, func(i, j int) bool { return requests[i].ID < requests[j].ID })
	sort.Slice(grants, func(i, j int) bool { return grants[i].ID < grants[j].ID })
	return requests, grants
}

// RequestPermission denies when the helper is unavailable, the request
// expires, or the widget cannot persist a requested remembered grant.
func (d *Desk) RequestPermission(ctx context.Context, scope PermissionScope) bool {
	if d == nil || d.permissions == nil || !scope.valid() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, PermissionTimeout)
	defer cancel()
	request, accepted := d.permissions.begin(ctx, scope)
	if !accepted || request.result == nil {
		return accepted
	}
	d.pushPermissions()
	defer func() {
		d.permissions.finish(request.ID)
		d.pushPermissions()
	}()
	select {
	case allowed := <-request.result:
		return allowed && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// A blocked helper pipe must not hold up the permission timeout. At most one
// writer is waiting on the pipe and one further refresh is queued.
func (d *Desk) pushPermissions() {
	d.permissionOnce.Do(func() {
		go func() {
			for range d.permissionQueue {
				d.push()
			}
		}()
	})
	select {
	case d.permissionQueue <- struct{}{}:
	default:
	}
}

func (d *Desk) fromPermissionHelper(line []byte) bool {
	var msg struct {
		Kind     string `json:"вид"`
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}
	if json.Unmarshal(line, &msg) != nil || d.permissions == nil {
		return false
	}
	switch msg.Kind {
	case "permission_decision":
		d.permissions.decide(msg.ID, msg.Decision)
	case "permission_revoke":
		d.permissions.revoke(msg.ID)
	default:
		return false
	}
	d.pushPermissions()
	return true
}
