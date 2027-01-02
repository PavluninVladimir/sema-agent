package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

// Отдельный одноразовый процесс. Сетевой адрес идентифицирует провод,
// запрос с приглашением проходит исключительно через сокет пространства.
func pairDesktop(home string, input io.Reader) error {
	var p struct{ Socket, Link, Code string }
	if json.NewDecoder(io.LimitReader(input, 8192)).Decode(&p) != nil || !filepath.IsAbs(p.Socket) || filepath.Base(p.Socket) != "sema.sock" || p.Code == "" {
		return errors.New("неверное приглашение Сёмы на Mac")
	}
	a, err := netip.ParseAddrPort(p.Link)
	if err != nil || a.Port() == 0 || a.Addr().String() != "127.0.0.1" || p.Link != a.String() {
		return errors.New("нужен локальный адрес агента")
	}
	st, err := os.Lstat(p.Socket)
	if err != nil || st.Mode()&os.ModeSocket == 0 || st.Mode().Perm()&0077 != 0 {
		return errors.New("нет закрытого сокета пространства")
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", p.Socket)
	}}
	defer tr.CloseIdleConnections()
	_, err = semas.Add(home, semas.AddInput{Addr: "http://" + p.Link, Link: p.Link, Code: p.Code, Role: string(RoleResident), Can: capabilitiesFor(RoleResident), Extra: true}, func(addr, code, role string, can []string) (link.Identity, error) {
		return link.EnrollWithClient(&http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, addr, code, role, can)
	})
	return err
}
