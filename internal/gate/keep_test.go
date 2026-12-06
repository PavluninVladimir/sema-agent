package gate

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// keepOn — шлюз держит постоянное соединение; ждём, пока оно открылось.
func keepOn(t *testing.T, env *harness) {
	t.Helper()
	env.g.keep.tick = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go env.g.KeepStreams(ctx)
	// готово — когда тронуто, а не когда попрошено: поток просят раньше,
	// чем соединение открылось, и холодный транспорт дозвонился бы на
	// каждый запрос сам
	waitUntil(t, "постоянное соединение открыто", func() bool { return env.g.keep.touched.Load() >= 1 })
	if n := env.sema.streams(); n != 1 {
		t.Fatalf("на открытие постоянного соединения ушло %d потоков", n)
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("не дождались: %s", what)
}

func protoSema() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Proto)
	})
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Errorf("%s: %v", url, err)
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// Сёма умеет — все запросы, сколько бы их ни шло разом, идут по одному
// соединению, открытому заранее: ни одной новой просьбы потока.
func TestPersistentConnectionCarriesManyRequests(t *testing.T) {
	env := buildHarness(t, protoSema(), nil, true)
	keepOn(t, env)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := get(t, env.edge.URL+"/api/health"); got != "HTTP/2.0" {
				t.Errorf("запрос дошёл по %q, а не по постоянному соединению", got)
			}
		}()
	}
	wg.Wait()
	if n := env.sema.streams(); n != 1 {
		t.Fatalf("двенадцать запросов попросили %d потоков, а не ни одного нового", n)
	}
}

// Соединение оборвалось (сменился внешний адрес дома) — шлюз открывает
// новое сам, не дожидаясь браузера, и следующий запрос его уже застаёт.
func TestPersistentConnectionReopensWithoutRequest(t *testing.T) {
	env := buildHarness(t, protoSema(), nil, true)
	keepOn(t, env)
	before := env.g.keep.touched.Load()
	env.sema.dropStreams()
	waitUntil(t, "новое соединение без запроса", func() bool {
		return env.sema.streams() >= 2 && env.g.keep.touched.Load() > before
	})
	n := env.sema.streams()
	if got := get(t, env.edge.URL+"/api/health"); got != "HTTP/2.0" {
		t.Fatalf("после обрыва запрос дошёл по %q", got)
	}
	if m := env.sema.streams(); m != n {
		t.Fatalf("запрос после обрыва попросил свой поток: было %d, стало %d", n, m)
	}
}

// Старый Сёма вопроса «шлюз.умения» не знает — поток на запрос, как было.
func TestOldSemaGetsStreamPerRequest(t *testing.T) {
	env := buildHarness(t, protoSema(), nil, false)
	env.g.keep.tick = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go env.g.KeepStreams(ctx)
	time.Sleep(50 * time.Millisecond) // хранитель успел спросить и получить отказ
	for i := range 3 {
		if got := get(t, env.edge.URL+"/api/health"); got != "HTTP/1.1" {
			t.Fatalf("запрос %d к старому Сёме дошёл по %q", i, got)
		}
	}
	if n := env.sema.streams(); n != 3 {
		t.Fatalf("три запроса к старому Сёме — %d потоков, а не три", n)
	}
}

// Живое обновление — смена протокола HTTP/1.1, в HTTP/2 она не
// переносится: идёт своим потоком и при постоянном соединении.
func TestLiveUpdateKeepsOwnStream(t *testing.T) {
	env := buildHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ws" {
			fmt.Fprint(w, r.Proto)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("перехват: %v", err)
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"))
		_, _ = conn.Write([]byte(`{"экраны":["health"]}`))
		_, _ = io.Copy(io.Discard, conn)
	}), nil, true)
	keepOn(t, env)
	req, _ := http.NewRequest("GET", env.edge.URL+"/api/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatalf("провод не поднялся: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("смены протокола не было: %d", resp.StatusCode)
	}
	buf := make([]byte, 64)
	n, _ := resp.Body.Read(buf)
	if !strings.Contains(string(buf[:n]), "health") {
		t.Fatalf("кадр доехал не тот: %q", buf[:n])
	}
	if s := env.sema.streams(); s != 2 {
		t.Fatalf("провод живого обновления: потоков %d, а не постоянный плюс свой", s)
	}
	if got := get(t, env.edge.URL+"/api/health"); got != "HTTP/2.0" {
		t.Fatalf("при открытом проводе экран пошёл по %q", got)
	}
}

// Тяжёлое скачивание по постоянному соединению не держит экран: HTTP/2
// разводит запросы внутри одного TCP.
func TestHeavyStreamDoesNotBlockOthersOverPersistent(t *testing.T) {
	heavyStreamCheck(t, true)
}
