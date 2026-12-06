package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/textproto"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

// wireSema — Сёма с настоящим проводом: свой корень, TLS 1.3 со
// взаимной проверкой, кадры Content-Length. На вопрос отвечает своим
// именем — так видно, в какую Сёму ушёл вызов.
type wireSema struct {
	label   string
	root    *x509.Certificate
	rootKey ed25519.PrivateKey
	rootPEM string
	ln      net.Listener
	// reply — свои ответы на методы; прочим отвечает своим именем
	reply map[string]any

	mu     sync.Mutex
	hellos int
	open   int
}

func newWireSema(t *testing.T, label string) *wireSema {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "корень " + label},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(der)
	s := &wireSema{label: label, root: root, rootKey: priv,
		rootPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
	srvCert, srvKey := s.issue(t, "sema", x509.ExtKeyUsageServerAuth)
	pair, err := tls.X509KeyPair([]byte(srvCert), []byte(srvKey))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair},
		ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	s.ln = ln
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

// issue — сертификат, подписанный корнем этой Сёмы.
func (s *wireSema) issue(t *testing.T, name string, use x509.ExtKeyUsage) (certPEM, keyPEM string) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{use}}
	if use == x509.ExtKeyUsageServerAuth {
		tmpl.DNSNames = []string{name} // агент проверяет Сёму по имени «sema»
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, s.root, pub, s.rootKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(priv)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func (s *wireSema) serve(c net.Conn) {
	defer c.Close()
	s.mu.Lock()
	s.open++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.open--
		s.mu.Unlock()
	}()
	r := bufio.NewReader(c)
	var wmu sync.Mutex
	for {
		body, err := readFrame(r)
		if err != nil {
			return
		}
		var req struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &req) != nil {
			continue
		}
		if req.Method == "hello" {
			s.mu.Lock()
			s.hellos++
			s.mu.Unlock()
		}
		if req.ID == nil || req.Method == "" {
			continue
		}
		var result any = map[string]any{"text": s.label}
		if r, ok := s.reply[req.Method]; ok {
			result = r
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
		wmu.Lock()
		_, _ = fmt.Fprintf(c, "Content-Length: %d\r\n\r\n%s", len(out), out)
		wmu.Unlock()
	}
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	h, err := textproto.NewReader(r).ReadMIMEHeader()
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(h.Get("Content-Length"))
	if err != nil {
		return nil, err
	}
	body := make([]byte, n)
	_, err = io.ReadFull(r, body)
	return body, err
}

func (s *wireSema) connected() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

// Две Сёмы на настоящих проводах: обе на связи одновременно, память
// папки уходит в свою, «Убрать» рвёт провод только к убранной.
func TestFleetTwoSemasOverRealWire(t *testing.T) {
	a, b := newWireSema(t, "A"), newWireSema(t, "B")
	byHost := map[string]*wireSema{"a.test": a, "b.test": b}
	home := t.TempDir()
	f := newFleet(home, "")
	f.enroll = func(semaURL, code, role string, can []string) (semalink.Identity, error) {
		s := byHost[strings.TrimPrefix(strings.TrimPrefix(semaURL, "https://"), "http://")]
		cert, key := s.issue(t, "мак", x509.ExtKeyUsageClientAuth)
		return semalink.Identity{Name: "мак", Role: role, Cert: cert, Key: key, Root: s.rootPEM}, nil
	}
	f.build = func(s semas.Sema) *semalink.Conn {
		c := semalink.New(s.ID, s.Link, []string{"память"}, "житель", "test", nil)
		c.Name = s.Key
		return c
	}
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		f.mu.Lock()
		for _, w := range f.wires {
			w.cancel()
			w.conn.Reconnect()
		}
		f.mu.Unlock()
	})
	if _, err := f.add("a.test", "1", a.ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.add("b.test", "2", b.ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("не дождались: %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	until("оба провода", func() bool { return a.connected() == 1 && b.connected() == 1 })

	work := filepath.Join(t.TempDir(), "work")
	if err := f.setFolder(work, "b.test"); err != nil {
		t.Fatal(err)
	}
	ask := func(path string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		raw, err := f.Call(ctx, "память.memory_recall", map[string]any{"path": path, "query": "x"})
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var out struct{ Text string }
		_ = json.Unmarshal(raw, &out)
		return out.Text
	}
	if got := ask(filepath.Join(work, "pkg")); got != "B" {
		t.Fatalf("память рабочей папки ушла в %q", got)
	}
	if got := ask("/elsewhere"); got != "A" {
		t.Fatalf("память прочих папок ушла в %q, ждали главную", got)
	}
	if err := f.remove("b.test"); err != nil {
		t.Fatal(err)
	}
	until("провод к убранной погас", func() bool { return b.connected() == 0 })
	if a.connected() != 1 {
		t.Fatal("«Убрать» задело главную")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := f.Call(ctx, "память.memory_recall", map[string]any{"path": work}); err == nil ||
		!strings.Contains(err.Error(), "не подключена") {
		t.Fatalf("папка убранной Сёмы ушла в главную: %v", err)
	}
	a.mu.Lock()
	hellos := a.hellos
	a.mu.Unlock()
	if hellos == 0 {
		t.Fatal("агент не представился главной")
	}
}

// Адрес для браузера приложение узнаёт сразу после подключения, ещё до
// разрешения способностей: по нему открывается экран «Способности», и
// адрес подключения (sema.local) там не годится — ключ входа выдан домену.
func TestDeskLearnsWebAddressOnConnect(t *testing.T) {
	s := newWireSema(t, "A")
	s.reply = map[string]any{"сёма.адрес": map[string]any{"адрес": "https://sema.example.org"}}
	home := t.TempDir()
	n := newNotifier(home)
	f := newFleet(home, "")
	f.enroll = func(semaURL, code, role string, can []string) (semalink.Identity, error) {
		cert, key := s.issue(t, "мак", x509.ExtKeyUsageClientAuth)
		return semalink.Identity{Name: "мак", Role: role, Cert: cert, Key: key, Root: s.rootPEM}, nil
	}
	keys := make(chan string, 1)
	f.build = func(sm semas.Sema) *semalink.Conn {
		select { // у главной ключ провода пустой
		case keys <- sm.Key:
		default:
		}
		c := semalink.New(sm.ID, sm.Link, []string{"уведомления"}, "житель", "test", nil)
		c.Name = sm.Key
		c.OnState = n.stateFor(sm.Key, c)
		return c
	}
	t.Cleanup(func() {
		f.mu.Lock()
		for _, w := range f.wires {
			w.cancel()
			w.conn.Reconnect()
		}
		f.mu.Unlock()
	})
	if _, err := f.add("http://sema.local:8765", "1", s.ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	key := <-keys
	deadline := time.Now().Add(5 * time.Second)
	for n.desk.SemaAddr(key) != "https://sema.example.org" {
		if time.Now().After(deadline) {
			t.Fatalf("адрес для браузера не пришёл: %q", n.desk.SemaAddr(key))
		}
		time.Sleep(20 * time.Millisecond)
	}
}
