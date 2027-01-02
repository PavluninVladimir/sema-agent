package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestSpacePairingRoundTrip(t *testing.T) {
	f := newFleet(t.TempDir(), "")
	accepted := make(chan bool, 1)
	asked := make(chan desk.PermissionScope, 1)
	permission := func(ctx context.Context, p desk.PermissionScope) bool {
		asked <- p
		select {
		case answer := <-accepted:
			return answer
		case <-ctx.Done():
			return false
		}
	}
	type host struct {
		net.Conn
		r *bufio.Reader
	}
	attach := func(name, addr string, role Role) host {
		t.Helper()
		id := semalink.Identity{Role: string(role), Root: name, Name: "Mac-Desktop"}
		s := semas.Sema{Key: name, Dir: t.TempDir(), ID: id, Conf: semas.Conf{Link: "127.0.0.1:8888", Addr: addr}}
		c := semalink.New(id, s.Link, []string{"обмен"}, string(role), "test", nil)
		f.enableSpacePairing(c, s, permission)
		f.wires[name] = &wire{s: s, conn: c}
		local, remote := net.Pipe()
		t.Cleanup(func() { remote.Close(); local.Close() })
		remote.SetDeadline(time.Now().Add(5 * time.Second))
		go c.Hold(t.Context(), local)
		h := host{remote, bufio.NewReader(remote)}
		if _, err := readFrame(h.r); err != nil {
			t.Fatal(err)
		}
		return h
	}
	send := func(h host, q any) {
		t.Helper()
		b, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fmt.Fprintf(h, "Content-Length: %d\r\n\r\n%s", len(b), b); err != nil {
			t.Fatal(err)
		}
	}
	read := func(h host) string {
		t.Helper()
		b, err := readFrame(h.r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	source := attach("desk", "http://127.0.0.1:8888", RoleResident)
	target := attach("server", "https://sema.local:8443/path", RoleResident)
	attach("gateway", "https://gateway.local", RoleGateway)
	list := map[string]any{"method": spaceListMethod, "id": 1}
	send(target, list)
	if res := read(target); !strings.Contains(res, "-32601") {
		t.Fatal("remote could enumerate devices")
	}
	send(source, list)
	var found struct{ Result pairingList }
	if err := json.Unmarshal([]byte(read(source)), &found); err != nil || len(found.Result.Devices) != 1 || found.Result.Devices[0] != (pairingDevice{pairingAddress("server"), "sema.local:8443"}) {
		t.Fatalf("devices: %+v", found)
	}
	code := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"V":1,"Node":{"Address":"%s"},"Expires":%d}`, pairingAddress("desk"), time.Now().Unix()+55)))
	invite := func(target string) {
		send(source, map[string]any{"id": 2, "method": spaceInviteMethod, "params": map[string]string{"address": pairingAddress(target), "code": code}})
	}
	for _, name := range []string{"desk", "unknown", "gateway"} {
		invite(name)
		if res := read(source); !strings.Contains(res, "error") || strings.Contains(res, code) {
			t.Fatal("unexpected route")
		}
	}
	invite("server")
	accepted <- false
	if got := read(source); !strings.Contains(got, "error") || strings.Contains(got, code) {
		t.Fatal("not denied")
	}
	if scope := <-asked; !scope.OnceOnly || scope.Destination != "sema.local:8443" || strings.Contains(fmt.Sprint(scope), code) {
		t.Fatal("bad scope")
	}
	invite("server")
	accepted <- true
	var forwarded struct {
		Method string
		ID     int
		Params struct{ From, Code string }
	}
	if err := json.Unmarshal([]byte(read(target)), &forwarded); err != nil || forwarded.Method != spaceReceiveMethod || forwarded.Params.From != pairingAddress("desk") || forwarded.Params.Code != code {
		t.Fatal("wrong delivery")
	}
	send(target, map[string]any{"id": forwarded.ID, "result": map[string]any{"id": "10000000-0000-0000-0000-000000000001", "joined": true, "secret": code}})
	if res := read(source); !strings.Contains(res, `"joined":true`) || strings.Contains(res, code) {
		t.Fatal("invalid confirmation")
	}
	<-asked
	invite("server")
	<-asked
	f.mu.Lock()
	delete(f.wires, "server")
	f.mu.Unlock()
	accepted <- true
	if res := read(source); !strings.Contains(res, "error") {
		t.Fatal("target removed during approval")
	}
}

func TestSpaceDeliveryError(t *testing.T) {
	for err, want := range map[error]string{context.DeadlineExceeded: "space_pair_timeout", fmt.Errorf("Сёма не отвечает на «обмен.приглашение»: агенту доступны память и уведомления"): "space_pair_unsupported", fmt.Errorf("secret"): "вторая Сёма не приняла приглашение. Проверьте версию и разрешение обмена"} {
		if got := spaceDeliveryError(err).Error(); got != want {
			t.Fatal(got)
		}
	}
}
