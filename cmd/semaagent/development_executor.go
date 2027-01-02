package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

type stationPass struct {
	ID, Epoch string
	Expires   time.Time
}

func (d *studio) epoch() (string, error) {
	path := filepath.Join(d.dir, "revocation")
	b, e := os.ReadFile(path)
	if errors.Is(e, os.ErrNotExist) {
		return "initial", nil
	}
	return string(b), e
}
func (d *studio) profile(c settings, r specialist) (managedProfile, error) {
	home := filepath.Dir(d.dir)
	id, ok := semalink.Load(home)
	if ok {
		root, e := filepath.EvalSymlinks(c.Root)
		if e != nil {
			return managedProfile{}, e
		}
		for _, p := range managedProfiles(semas.Sema{Dir: home, ID: id}) {
			if p.Label == r.Executor && p.Model == r.Model && p.Folder == root && p.allowed(true) {
				return p, nil
			}
		}
	}
	return managedProfile{}, errors.New("нет проверенного профиля executors.json с этой моделью и папкой")
}

func (d *studio) permission(c settings, r specialist, p managedProfile, action string) (stationPass, error) {
	raw, _ := json.Marshal(c)
	epoch, e := d.epoch()
	if e != nil {
		return stationPass{}, e
	}
	key := digest(p.key + "\x00" + digest(string(raw)) + "\x00" + r.Name + "\x00" + action)
	d.dialogs.Lock()
	defer d.dialogs.Unlock()
	var pass stationPass
	file := "access-" + key + ".json"
	if d.read(file, &pass) == nil && pass.ID == key && pass.Epoch == epoch && time.Now().Before(pass.Expires) {
		return pass, nil
	}
	msg := fmt.Sprintf("Разрешить на 10 минут?\n%s\nРоль %q · профиль %q · модель %q\n%s\nПрограмма может передать данные провайдеру.\n%s\nSHA-256 %s", action, r.Name, p.Label, p.Model, p.Folder, p.Executable, p.SHA256)
	confirm := confirmExternalExecutor
	if d.ask != nil {
		confirm = d.ask
	}
	if !confirm(msg) {
		return pass, errors.New("доступ отклонён")
	}
	pass = stationPass{key, epoch, time.Now().Add(10 * time.Minute)}
	return pass, d.save(file, pass)
}
func (d *studio) validPass(p managedProfile, passes []stationPass) bool {
	epoch, e := d.epoch()
	if e != nil || len(passes) == 0 || !p.allowed(true) {
		return false
	}
	for _, a := range passes {
		if a.Epoch != epoch || !time.Now().Before(a.Expires) {
			return false
		}
	}
	return true
}

func (d *studio) external(ctx context.Context, p managedProfile, passes []stationPass, goal, brief string) (string, error) {
	if !d.validPass(p, passes) {
		return "", errors.New("доступ отозван, истёк или профиль изменён")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.TimeoutSeconds)*time.Second)
	defer cancel()
	r := p.execute(ctx, managedJob{ID: time.Now().UnixNano(), Turns: 1, Goal: goal, Brief: brief, Next: "Укажи основание вывода и способ проверки. Не изменяй файлы."})
	if r.Outcome != "pass" {
		return "", fmt.Errorf("%s · %s", r.Outcome, r.Result)
	}
	return r.Result + "\n" + r.Evidence, nil
}

// External executors retain their existing separate ten-minute station pass.
func confirmExternalExecutor(message string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const script = `on run argv
 set r to display dialog (item 1 of argv) with title "Сёма · Запрос доступа" buttons {"Запретить", "Разрешить"} default button 1 cancel button 1 giving up after 40
 if gave up of r then return "no"
 return button returned of r
end run`
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script, "--", message).Output()
	return err == nil && strings.TrimSpace(string(out)) == "Разрешить"
}
