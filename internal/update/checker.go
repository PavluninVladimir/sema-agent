package update

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// Info — что агент знает об обновлении. Это ответ на вопрос Сёмы
// «обновление.сведения»: Сёма показывает его на экране агента и по нему
// решает, звать ли установку.
type Info struct {
	Version   string     `json:"version"`             // нынешняя
	Latest    string     `json:"latest,omitempty"`    // последний выпуск
	Page      string     `json:"page,omitempty"`      // страница выпуска
	Published *time.Time `json:"published,omitempty"` // когда вышел
	// Newer — выпуск новее нынешней. Сборка руками (Dev) ни с чем не
	// сравнивается: ей последний выпуск предлагается, но сам не ставится
	Newer   bool       `json:"newer"`
	Dev     bool       `json:"dev"`
	Checked *time.Time `json:"checked,omitempty"`
	Error   string     `json:"error,omitempty"` // ошибка последней проверки
	// Via — способ установки на этой машине; пусто — не настроено, и
	// ставить агент не возьмётся
	Via    string  `json:"via"`
	Result *Result `json:"result,omitempty"` // итог прошлой установки
}

// ErrNotSetUp — способ установки на этой машине не задан.
var ErrNotSetUp = errors.New("обновление на этой машине не настроено: службе нужен флаг -update-via (deploy/README.md, раздел «Обновление»)")

// ValidVia — понятен ли способ установки: request, launchd:<метка>,
// systemd-user:<служба>.
func ValidVia(via string) bool {
	if via == "request" {
		return true
	}
	kind, name, ok := strings.Cut(via, ":")
	return ok && name != "" && !strings.ContainsAny(name, " \t\n/") && (kind == "launchd" || kind == "systemd-user")
}

// Checker — проверка выпусков в демоне.
type Checker struct {
	Client  *Client
	Home    string
	Version string
	Via     string
	Every   time.Duration // 0 — сам не проверяет, только по вопросу Сёмы
	// Start — запустить установку номера: записать просьбу (request) или
	// запустить установщик отдельным процессом. Задаёт main по Via
	Start func(ctx context.Context, version string) error

	mu      sync.Mutex
	latest  Release
	checked time.Time
	err     string
}

// Check — спросить последний выпуск сейчас.
func (c *Checker) Check(ctx context.Context) Info {
	rel, err := c.Client.Latest(ctx)
	c.mu.Lock()
	c.checked = time.Now().UTC()
	if err != nil {
		c.err = err.Error()
	} else {
		c.err, c.latest = "", rel
	}
	c.mu.Unlock()
	return c.Info()
}

// Info — что известно сейчас, без сети.
func (c *Checker) Info() Info {
	c.mu.Lock()
	defer c.mu.Unlock()
	in := Info{Version: c.Version, Dev: !IsRelease(c.Version), Error: c.err}
	if ValidVia(c.Via) {
		in.Via = c.Via
	}
	if !c.checked.IsZero() {
		t := c.checked
		in.Checked = &t
	}
	if c.latest.Version != "" {
		in.Latest, in.Page = c.latest.Version, c.latest.Page
		if !c.latest.Published.IsZero() {
			t := c.latest.Published
			in.Published = &t
		}
		in.Newer = Newer(c.latest.Version, c.Version)
	}
	if r, ok := ReadResult(c.Home); ok {
		in.Result = &r
	}
	return in
}

// Install — поставить номер. Ставится только последний выпуск, найденный
// самим агентом: номер в просьбе Сёмы обязан с ним совпасть.
func (c *Checker) Install(ctx context.Context, version string) (Info, error) {
	if !ValidVia(c.Via) || c.Start == nil {
		return c.Info(), ErrNotSetUp
	}
	c.mu.Lock()
	known, stale := c.latest.Version, time.Since(c.checked) > 10*time.Minute
	c.mu.Unlock()
	if known == "" || stale {
		known = c.Check(ctx).Latest
	}
	switch {
	case known == "":
		return c.Info(), errors.New("последний выпуск не узнать: " + c.Info().Error)
	case version != known:
		return c.Info(), fmt.Errorf("последний выпуск — %s, а просили %s", known, version)
	case version == c.Version:
		return c.Info(), fmt.Errorf("версия %s уже стоит", version)
	}
	if err := c.Start(ctx, version); err != nil {
		return c.Info(), fmt.Errorf("установка не запустилась: %w", err)
	}
	log.Printf("обновление: ставлю %s вместо %s (%s)", version, c.Version, c.Via)
	return c.Info(), nil
}

// Loop — проверять через минуту после старта и дальше раз в Every.
func (c *Checker) Loop(ctx context.Context) {
	if c.Every <= 0 {
		return
	}
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		in := c.Check(cctx)
		cancel()
		switch {
		case in.Error != "":
			log.Printf("обновление: проверка не вышла: %s", in.Error)
		case in.Newer:
			log.Printf("обновление: вышла %s, стоит %s", in.Latest, in.Version)
		}
		wait = c.Every
	}
}
