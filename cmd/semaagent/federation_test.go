package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestFederationRelayProcess(t *testing.T) {
	home := os.Getenv("SEMA_FED_TEST_HOME")
	if home == "" {
		t.Skip("запускается серверным стендом")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := newFleet(home, "")
	f.build = func(s semas.Sema) *semalink.Conn {
		c := semalink.New(s.ID, s.Link, []string{"обмен"}, "житель", "test", nil)
		f.enableFederation(c, s.ID.Root)
		return c
	}
	f.Sync()
	if len(f.wires) != 3 {
		t.Fatal("нет трёх подключений")
	}
	for _, w := range f.wires {
		for !w.conn.Live() {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "connected"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		if _, err := os.Stat(filepath.Join(home, "stop")); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(ctx.Err())
}

func TestFederationRelayRoutesOnlyToRequestedResident(t *testing.T) {
	f := newFleet(t.TempDir(), "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	connect := func(name string, role Role) string {
		t.Helper()
		s := newWireSema(t, name)
		cert, key := s.issue(t, "relay", x509.ExtKeyUsageClientAuth)
		id := semalink.Identity{Name: "relay", Role: string(role), Cert: cert, Key: key, Root: s.rootPEM}
		addr := s.ln.Addr().String()
		c := semalink.New(id, addr, []string{"обмен"}, string(role), "test", nil)
		t.Cleanup(c.Reconnect)
		wireCtx, stop := context.WithCancel(ctx)
		t.Cleanup(stop)
		go c.Run(wireCtx)
		f.wires[name] = &wire{s: semas.Sema{ID: id}, conn: c, cancel: stop}
		for !c.Live() {
			select {
			case <-ctx.Done():
				t.Fatalf("провод %s не поднялся: %v", name, ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
		return fmt.Sprintf("%x", sha256.Sum256([]byte(id.Root)))
	}

	a := connect("desk", RoleResident)
	b := connect("server", RoleResident)
	_ = connect("other", RoleResident)
	gateway := connect("gateway", RoleGateway)

	packet := func(from, to string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"v":1,"from":{"address":%q},"to":%q,"body":"c2VhbGVk"}`, from, to))
	}
	assertRoute := func(from, to, want string) {
		t.Helper()
		got, err := f.federationHandler(from)(ctx, packet(from, to))
		if err != nil {
			t.Fatal(err)
		}
		var response struct{ Text string }
		if err := json.Unmarshal(got.(json.RawMessage), &response); err != nil || response.Text != want {
			t.Fatalf("ответ от %q, ожидался %q: %v", response.Text, want, err)
		}
	}
	assertDenied := func(request json.RawMessage) {
		t.Helper()
		if got, err := f.federationHandler(a)(ctx, request); err == nil || got != nil {
			t.Fatalf("маршрут должен быть отклонён: ответ %v, ошибка %v", got, err)
		}
	}

	assertRoute(a, b, "server")
	assertRoute(b, a, "desk")
	assertDenied(packet(b, a))
	assertDenied(packet(a, a))
	assertDenied(packet(a, gateway))
	assertDenied(packet(a, "127.0.0.1:42"))

	// Даже два соединения с одним отпечатком не дают выбрать адресата.
	server := f.wires["server"]
	f.wires["duplicate"] = server
	assertDenied(packet(a, b))
	delete(f.wires, "duplicate")

	server.cancel()
	server.conn.Reconnect()
	assertDenied(packet(a, b))
}
