package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/update"
)

// Обновление агента (изменение agent-self-update). Сёма спрашивает агента,
// а не агент Сёму: у шлюза провод открывает Сёма, и вопрос в одну сторону
// одинаков для обеих ролей. Обновление — не способность: Сёма выбирает
// только момент, а что ставить, решает агент — последний выпуск своего
// репозитория со сверкой суммы.

// newChecker — проверка выпусков демона по флагам.
func newChecker(f *agentFlags, home string) *update.Checker {
	via := strings.TrimSpace(*f.updateVia)
	if via != "" && !update.ValidVia(via) {
		log.Printf("обновление: способ «%s» не понят (request, launchd:<метка> или systemd-user:<служба>) — ставить не возьмусь", via)
	}
	c := &update.Checker{
		Client:  update.NewClient(*f.updateRepo),
		Home:    home,
		Version: Version,
		Via:     via,
		Every:   *f.updateCheck,
	}
	c.Start = startInstall(home, via, *f.updateRepo)
	return c
}

// updateHandlers — методы провода для Сёмы.
func updateHandlers(c *update.Checker) map[string]semalink.Handler {
	return map[string]semalink.Handler{
		"обновление.сведения": func(ctx context.Context, _ json.RawMessage) (any, error) {
			return c.Info(), nil
		},
		"обновление.проверить": func(ctx context.Context, _ json.RawMessage) (any, error) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return c.Check(ctx), nil
		},
		"обновление.поставить": func(ctx context.Context, params json.RawMessage) (any, error) {
			var p struct {
				Version string `json:"version"`
			}
			if err := json.Unmarshal(params, &p); err != nil || p.Version == "" {
				return nil, fmt.Errorf("не назван номер выпуска")
			}
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return c.Install(ctx, p.Version)
		},
	}
}

// startInstall — как запустить установку на этой машине.
//
//   - request: только записать просьбу. Бинарник системной службы меняет
//     установщик от root, которого будит systemd (*.path): процесс,
//     смотрящий в интернет, переписать свой бинарник не может;
//   - launchd:<метка>: установщик — отдельный процесс в своей сессии, он
//     переживает перезапуск демона launchd'ом;
//   - systemd-user:<служба>: установщик — своя временная служба
//     (systemd-run): systemd гасит при перезапуске всю группу службы, и
//     дочерний процесс погиб бы вместе с демоном.
func startInstall(home, via, repo string) func(ctx context.Context, version string) error {
	return func(ctx context.Context, version string) error {
		if via == "request" {
			return update.Request(home, version)
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		args := []string{"-update-apply", "-update-want", version, "-update-restart", via, "-home", home}
		if repo != "" {
			args = append(args, "-update-repo", repo)
		}
		var cmd *exec.Cmd
		if strings.HasPrefix(via, "systemd-user:") {
			unit := "semaagent-update-" + strconv.FormatInt(time.Now().Unix(), 10)
			cmd = exec.Command("systemd-run", append([]string{"--user", "--collect", "--unit", unit, self}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return fmt.Errorf("systemd-run: %v %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		}
		if err := os.MkdirAll(update.Dir(home), 0o700); err != nil {
			return err
		}
		logf, err := os.OpenFile(filepath.Join(update.Dir(home), "apply.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer logf.Close()
		cmd = exec.Command(self, args...)
		cmd.Stdout, cmd.Stderr = logf, logf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
}

// runInstaller — режим -update-apply: один проход установки и выход.
// Код возврата 0 — новая версия поднялась (или уже стояла).
func runInstaller(f *agentFlags) int {
	restart, err := update.RestartCommand(*f.updateRestart)
	if err != nil {
		log.Printf("обновление: %v", err)
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		log.Printf("обновление: свой бинарник не найден: %v", err)
		return 2
	}
	in := &update.Installer{
		Home:    *f.home,
		Binary:  self,
		Want:    *f.updateWant,
		Client:  update.NewClient(*f.updateRepo),
		Restart: restart,
	}
	// на медленной сети 12 МБ идут минутами (6 декабря 2026 — 34 КБ/с);
	// тишину ловит сам клиент, а этот срок — только последняя граница
	ctx, cancel := context.WithTimeout(context.Background(), update.InstallLimit)
	defer cancel()
	res := in.Run(ctx)
	if !res.OK {
		log.Printf("обновление %s → %s не вышло: %s", res.From, res.Version, res.Why)
		return 1
	}
	log.Printf("обновление %s → %s: готово %s", res.From, res.Version, res.Why)
	return 0
}
