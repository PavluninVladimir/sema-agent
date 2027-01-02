package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func permissionHandshake(d *Desk) {
	d.fromHelper([]byte(`{"вид":"привет","протокол":1,"permissions":true}`))
}

func beginPermission(t *testing.T, d *Desk, scope PermissionScope) (<-chan bool, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	t.Cleanup(cancel)
	result := make(chan bool, 1)
	go func() { result <- d.RequestPermission(ctx, scope) }()
	var id string
	waitFor(t, func() bool {
		pending, _ := d.permissions.views()
		for _, request := range pending {
			if request.PermissionScope == scope {
				id = request.ID
				return true
			}
		}
		return false
	})
	return result, id
}

func decidePermission(d *Desk, id, decision string) {
	data, _ := json.Marshal(map[string]string{"вид": "permission_decision", "id": id, "decision": decision})
	d.fromHelper(data)
}

func TestPermissionDecisionsAndScope(t *testing.T) {
	home := t.TempDir()
	d := New(home, nil, nil)
	scope := PermissionScope{Client: "Codex", Root: t.TempDir(), Action: "Чтение кода", Profile: "code1:profile"}
	if d.RequestPermission(t.Context(), scope) {
		t.Fatal("offline helper allowed a request")
	}
	d.fromHelper([]byte(`{"вид":"привет","протокол":1}`))
	if d.RequestPermission(t.Context(), scope) {
		t.Fatal("old helper allowed a request")
	}
	permissionHandshake(d)
	first, id := beginPermission(t, d, scope)
	decidePermission(d, id, "once")
	if !<-first {
		t.Fatal("once was denied")
	}
	next, id := beginPermission(t, d, scope)
	decidePermission(d, id, "deny")
	if <-next {
		t.Fatal("deny was accepted")
	}
	keep, id := beginPermission(t, d, scope)
	decidePermission(d, id, "remember")
	if !<-keep || !d.RequestPermission(t.Context(), scope) {
		t.Fatal("remembered request was denied")
	}
	for _, different := range []PermissionScope{
		{Client: "Другой", Root: scope.Root, Action: scope.Action, Profile: scope.Profile},
		{Client: scope.Client, Root: filepath.Join(scope.Root, "sub"), Action: scope.Action, Profile: scope.Profile},
		{Client: scope.Client, Root: scope.Root, Action: "Запись в память", Profile: scope.Profile},
		{Client: scope.Client, Root: scope.Root, Action: scope.Action, Profile: "code1:other"},
	} {
		result, id := beginPermission(t, d, different)
		decidePermission(d, id, "deny")
		if <-result {
			t.Fatalf("grant crossed scope: %+v", different)
		}
	}

	restarted := New(home, nil, nil)
	if restarted.RequestPermission(t.Context(), scope) {
		t.Fatal("disconnected helper used a persisted grant")
	}
	permissionHandshake(restarted)
	if !restarted.RequestPermission(t.Context(), scope) {
		t.Fatal("restart lost a remembered grant")
	}
	_, grants := restarted.permissions.views()
	if len(grants) != 1 {
		t.Fatalf("grants = %v", grants)
	}
	data, _ := json.Marshal(map[string]string{"вид": "permission_revoke", "id": grants[0].ID})
	restarted.fromHelper(data)
	reloaded := New(home, nil, nil)
	_, grants = reloaded.permissions.views()
	if len(grants) != 0 {
		t.Fatal("revocation was not persisted")
	}
}

func TestPermissionExpiresAndCancels(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	permissionHandshake(d)
	scope := PermissionScope{Client: "Codex", Root: t.TempDir(), Action: "Чтение кода", Profile: "code1:profile"}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan bool, 1)
	go func() { result <- d.RequestPermission(ctx, scope) }()
	var id string
	waitFor(t, func() bool {
		pending, _ := d.permissions.views()
		if len(pending) > 0 {
			id = pending[0].ID
		}
		return id != ""
	})
	cancel()
	decidePermission(d, id, "remember")
	if <-result {
		t.Fatal("canceled request was approved")
	}
	if pending, grants := d.permissions.views(); len(pending) != 0 || len(grants) != 0 {
		t.Fatalf("late decision retained data: %v %v", pending, grants)
	}
	due, end := context.WithTimeout(t.Context(), time.Millisecond)
	defer end()
	if d.RequestPermission(due, scope) {
		t.Fatal("unanswered permission was approved")
	}
	pending, _ := beginPermission(t, d, scope)
	d.permissions.setOnline(false)
	if <-pending {
		t.Fatal("disconnected helper approved pending request")
	}
}

func TestPermissionDestinationDoesNotChangeGrantScope(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	permissionHandshake(d)
	scope := PermissionScope{Client: "Codex", Root: t.TempDir(), Action: "Чтение памяти", Profile: "code1:stable", Destination: "Первое имя"}
	result, id := beginPermission(t, d, scope)
	decidePermission(d, id, "remember")
	if !<-result {
		t.Fatal("permission was not remembered")
	}
	scope.Destination = "Новое имя"
	if !d.RequestPermission(t.Context(), scope) {
		t.Fatal("changing the display label invalidated permission")
	}
	_, grants := d.permissions.views()
	data, err := json.Marshal(grants)
	if err != nil || len(grants) != 1 || grants[0].Destination != scope.Destination ||
		!bytes.Contains(data, []byte(`"destination":"Новое имя"`)) {
		t.Fatalf("incorrect destination on wire: %s (%v)", data, err)
	}
}

func TestOneTimePairingCannotRemember(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	permissionHandshake(d)
	scope := PermissionScope{Client: "Сёма Деск", Root: t.TempDir(), Profile: "pairing", Action: "Подключить", Destination: "sema.local"}
	result, id := beginPermission(t, d, scope)
	decidePermission(d, id, "remember")
	if !<-result {
		t.Fatal("cannot create test grant")
	}
	scope.OnceOnly = true
	for _, decision := range []string{"remember", "deny", "once", "deny"} {
		result, id = beginPermission(t, d, scope)
		decidePermission(d, id, decision)
		if <-result != (decision == "once") {
			t.Fatal(decision)
		}
	}
	_, grants := d.permissions.views()
	if len(grants) != 1 || grants[0].OnceOnly {
		t.Fatal("unexpected persistent permission")
	}
}
