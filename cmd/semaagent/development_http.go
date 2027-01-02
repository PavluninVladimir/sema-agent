package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

//go:embed development.html
var developmentPage string

func (d *studio) serve() error {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return e
	}
	secret := rand.Text()
	host := l.Addr().String()
	fmt.Printf("Сёма · Разработка   http://%s/#%s\n", host, secret)
	srv := http.Server{Handler: d.handler(host, secret), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second}
	return srv.Serve(l)
}
func (d *studio) handler(host, key string) http.Handler {
	busy := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.Host != host {
			http.Error(w, "host", 403)
			return
		}
		if r.URL.Path == "/" && r.Method == "GET" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, developmentPage)
			return
		}
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Origin") != "http://"+host {
			http.Error(w, "Нет доступа", 403)
			return
		}
		var a struct {
			Change            changeRequest
			Config            settings
			Task, Team, Retry string
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&a) != nil {
			http.Error(w, "Проверьте параметры", 400)
			return
		}
		c, e := d.config()
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		var out any
		switch r.URL.Path {
		case "/settings":
			if c.Root == "" {
				c.Ask = true
			}
			out = c
		case "/save":
			e = d.configure(a.Config)
			out = a.Config
		case "/catalog":
			var catalog struct {
				Roles  []specialist
				Teams  []team
				Skills map[string]string
			}
			if e = d.read("desk-catalog.json", &catalog); e == nil {
				c.Roles, c.Skills, c.Teams = catalog.Roles, catalog.Skills, catalog.Teams
				if c.Skills == nil || c.Roles == nil || c.Teams == nil {
					e = fmt.Errorf("проверьте каталог Сёмы на Mac")
				} else {
					out = c
				}
			}
		case "/revoke":
			e = d.save("revocation", rand.Text())
			out = "Временный доступ отозван"
		case "/versions":
			out, e = d.versions()
		case "/records":
			out, e = d.records(c)
		case "/scan", "/preview", "/apply", "/verify", "/finish":
			if e = c.validate(); e == nil {
				out, e = d.change(r.Context(), c, strings.TrimPrefix(r.URL.Path, "/"), a.Change)
			}
		case "/history":
			rows := []job{}
			if e = d.read("history.json", &rows); os.IsNotExist(e) {
				e = nil
			}
			out = rows
		case "/run", "/find", "/index", "/changes":
			select {
			case busy <- struct{}{}:
				defer func() { <-busy }()
			default:
				http.Error(w, "Уже выполняется задача", 409)
				return
			}
			if e = c.validate(); e != nil {
				break
			}
			if r.URL.Path == "/changes" {
				out, e = d.changes(r.Context(), c)
				break
			}
			if r.URL.Path == "/index" {
				var ps []fragment
				ps, e = d.refresh(r.Context(), c)
				out = fmt.Sprintf("Фрагментов в индексе — %d", len(ps))
				break
			}
			if strings.TrimSpace(a.Task) == "" {
				e = fmt.Errorf("Введите задачу")
				break
			}
			if r.URL.Path == "/find" {
				out, e = d.find(r.Context(), c, a.Task, "", c.Budget)
				break
			}
			e = fmt.Errorf("Выберите команду")
			for _, t := range c.Teams {
				if t.Name == a.Team {
					if a.Retry == "" {
						out, e = d.run(r.Context(), c, t, a.Task)
					} else {
						var rows []job
						if e = d.read("history.json", &rows); e != nil {
							break
						}
						e = fmt.Errorf("запуск не найден")
						for _, row := range rows {
							if row.Time.Format(time.RFC3339Nano) == a.Retry {
								out, e = d.resume(r.Context(), c, t, a.Task, &row)
								break
							}
						}
					}
					break
				}
			}
		default:
			http.NotFound(w, r)
			return
		}
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}
