package gate

// Постоянное соединение потоков (решение 10 изменения agent-gateway).
//
// 6 декабря 2026 через шлюз пустой /api/health отвечал 0,44–2,9 с, а дома —
// 15–40 мс; «Почта» собиралась на сервере за 44–63 мс. На каждый запрос
// шлюз просил новый поток, Сёма звонил заново (TCP, TLS со взаимной
// проверкой, первый кадр), а после ответа соединение закрывалось: четыре-пять
// обходов «дом ↔ VPS» на запрос, и на канале с потерями каждое новое
// соединение вдобавок ждало повтора SYN.
//
// Теперь, если Сёма умеет (вопрос «шлюз.умения»), поток один и держится
// постоянно: внутри TLS потока идёт HTTP/2 без своего шифрования (h2c), и по
// одному соединению идут все запросы разом. Держит его шлюз: открывает, как
// только Сёма на связи, раз в KeepEvery трогает лёгким запросом (у сервера
// Сёмы простой ограничен минутой) и после обрыва открывает новое сразу, не
// дожидаясь браузера. Смена протокола (/api/ws) в HTTP/2 не переносится и
// идёт, как раньше, своим потоком. Сёма не умеет — тоже как раньше: поток на
// запрос.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/link"
)

// KeepEvery — как часто шлюз трогает постоянное соединение. У HTTP-сервера
// Сёмы простой соединения ограничен минутой (IdleTimeout), и молчащее он
// закрыл бы.
const KeepEvery = 30 * time.Second

// upstreamHost — имя Сёмы в адресе внесённого запроса. Ничего не значит:
// соединение даёт наш dial, а не разрешение имени. Но одно на все запросы —
// по нему транспорт узнаёт своё постоянное соединение.
const upstreamHost = "сёма"

// keeper — как запросы идут к Сёме: по постоянному соединению или потоком
// на запрос.
type keeper struct {
	h2c atomic.Bool // Сёма сказал, что умеет постоянное соединение
	h1  *http.Transport
	h2  *http.Transport
	// closed — постоянное соединение закрылось: открыть новое сразу
	closed chan struct{}
	every  time.Duration
	tick   time.Duration
	quiet  atomic.Bool // неудача трогания уже в журнале: не писать каждую
	// touched — сколько раз соединение тронули удачно: оно открыто и
	// отвечает. Первое касание и есть «соединение готово»
	touched atomic.Int64
}

func (g *Gateway) newKeeper() *keeper {
	k := &keeper{closed: make(chan struct{}, 1), every: KeepEvery, tick: time.Second}
	// поток на запрос: так было всегда, так идут смена протокола и запросы
	// к Сёме, не умеющему постоянного соединения
	k.h1 = &http.Transport{
		DialContext: g.stream,
		// соединения не переиспользуем: каждое — свой поток до Сёмы, и
		// держать их простаивающими значит держать открытыми сокеты
		// через полмира
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 2 * time.Minute,
	}
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	k.h2 = &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := g.stream(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &watchedConn{Conn: c, closed: k.closed}, nil
		},
		Protocols:             p,
		ResponseHeaderTimeout: 2 * time.Minute,
		// мёртвое соединение (сменился внешний адрес дома) замечаем пингом,
		// а не таймаутом TCP через четверть часа
		HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 10 * time.Second},
	}
	return k
}

// RoundTrip — запрос браузера к Сёме.
func (k *keeper) RoundTrip(r *http.Request) (*http.Response, error) {
	if k.h2c.Load() && r.Header.Get("Upgrade") == "" {
		return k.h2.RoundTrip(r)
	}
	return k.h1.RoundTrip(r)
}

// watchedConn — постоянное соединение, которое говорит, что закрылось.
type watchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *watchedConn) Close() error {
	c.once.Do(func() {
		select {
		case c.closed <- struct{}{}:
		default:
		}
	})
	return c.Conn.Close()
}

// KeepStreams держит постоянное соединение, пока жив ctx. Сёма не на
// связи — ждёт; не умеет — ничего не держит, запросы идут потоком на запрос.
func (g *Gateway) KeepStreams(ctx context.Context) {
	k := g.keep
	t := time.NewTicker(k.tick)
	defer t.Stop()
	var next time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-k.closed:
			next = time.Time{} // соединение закрылось — новое сразу
		}
		if g.sema == nil || !g.sema.Live() {
			next = time.Time{} // вернётся — тронуть сразу
			continue
		}
		if time.Now().Before(next) {
			continue
		}
		if g.touch(ctx) {
			next = time.Now().Add(k.every)
		} else {
			next = time.Time{} // не вышло — попробовать на следующем тике
		}
	}
}

// touch — узнать, умеет ли Сёма постоянное соединение, и тронуть его
// лёгким запросом: нет соединения — откроется, есть — не закроется
// простоем. false — тронуть не вышло.
func (g *Gateway) touch(ctx context.Context) bool {
	k := g.keep
	g.learnH2C(ctx)
	if !k.h2c.Load() {
		return true
	}
	cctx, cancel := context.WithTimeout(ctx, StreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodHead, "http://sema/api/health", nil)
	if err != nil {
		return false
	}
	req.URL.Host = upstreamHost
	if g.cfg.Domain != "" {
		req.Host = g.cfg.Domain
	}
	// запрос шлюза, а не браузера: без заголовка Сёма приняла бы его за
	// запрос со своей машины
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	resp, err := k.h2.RoundTrip(req)
	if err != nil {
		if !k.quiet.Swap(true) {
			log.Printf("шлюз: постоянное соединение не открылось: %v — пробую снова", err)
		}
		return false
	}
	_ = resp.Body.Close()
	k.touched.Add(1)
	if k.quiet.Swap(false) {
		log.Printf("шлюз: постоянное соединение снова открыто")
	}
	return true
}

// learnH2C — спросить Сёму, умеет ли он постоянное соединение. Отказ
// (старый Сёма такого вопроса не знает) — нет. Обрыв провода или срок —
// не ответ: прежнее знание остаётся.
func (g *Gateway) learnH2C(ctx context.Context) {
	k := g.keep
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := g.sema.Call(cctx, "шлюз.умения", map[string]any{})
	if err != nil && (errors.Is(err, link.ErrNoLink) || cctx.Err() != nil) {
		return
	}
	on := false
	if err == nil {
		var r struct {
			H2C bool `json:"h2c"`
		}
		on = json.Unmarshal(raw, &r) == nil && r.H2C
	}
	if was := k.h2c.Swap(on); was != on {
		if on {
			log.Printf("шлюз: соединение с Сёмой постоянное — все запросы идут по одному (h2c)")
		} else {
			log.Printf("шлюз: соединение на каждый запрос — Сёма постоянного не умеет")
			k.h2.CloseIdleConnections()
		}
	}
}
