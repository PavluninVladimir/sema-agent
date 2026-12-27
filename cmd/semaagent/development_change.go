package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Контракт — буквальное имя метода, маршрута или поля в двух и более рабочих копиях.
type changeRecord struct {
	Task, Contract, Status, Decision, Checked, Report string
	Roots                                             []string
	Updated                                           time.Time
}
type changeRequest struct {
	Task, Contract, Decision, File, Patch, Revision string
	Repo                                            int
}

func (c settings) roots() []string { return append([]string{c.Root}, c.Related...) }
func (c settings) ledger() string  { return "changes-" + digest(c.Root) + ".json" }
func (d *studio) records(c settings) ([]changeRecord, error) {
	rows := []changeRecord{}
	if e := d.read(c.ledger(), &rows); e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	return rows, nil
}
func gitAt(ctx context.Context, root string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root, "--literal-pathspecs"}, args...)...)
	b, e := cmd.Output()
	if e != nil {
		return "", fmt.Errorf("проверка Git не пройдена в %s (%s) %s", root, args[0], clipBytes(string(b), 600))
	}
	return string(b), nil
}

func scanChange(ctx context.Context, c settings, contract string, verify bool) (string, string, error) {
	h := sha256.New()
	var report strings.Builder
	for _, path := range c.roots() {
		head, e := gitAt(ctx, path, "rev-parse", "HEAD")
		if e != nil {
			return "", "", e
		}
		list, e := gitAt(ctx, path, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
		if e != nil {
			return "", "", e
		}
		fmt.Fprintf(h, "%q %q\n", path, head)
		fmt.Fprintf(&report, "%s · %.10s\n", path, head)
		if verify {
			if _, e = gitAt(ctx, path, "diff", "--check", "HEAD", "--", "."); e != nil {
				return "", "", e
			}
		}
		root, e := os.OpenRoot(path)
		if e != nil {
			return "", "", e
		}
		defer root.Close()
		count := 0
		for _, file := range strings.Split(list, "\x00") {
			if file == "" {
				continue
			}
			if e = ctx.Err(); e != nil {
				return "", "", e
			}
			fi, e := root.Lstat(file)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil {
				return "", "", e
			}
			if !fi.Mode().IsRegular() {
				continue
			}
			f, e := root.Open(file)
			if e != nil {
				return "", "", e
			}
			fmt.Fprintf(h, "%q %d %d\n", file, fi.Mode(), fi.Size())
			if !sources.MatchString(file) || exclude.MatchString(file) || fi.Size() > 512<<10 {
				_, e = io.Copy(h, f)
				f.Close()
				if e != nil {
					return "", "", e
				}
				continue
			}
			raw, e := io.ReadAll(f)
			f.Close()
			if e != nil {
				return "", "", e
			}
			h.Write(raw)
			if verify && strings.HasSuffix(file, ".go") {
				if _, e = parser.ParseFile(token.NewFileSet(), file, raw, parser.SkipObjectResolution); e != nil {
					return "", "", e
				}
			}
			if contract == "" || keyHeader.Match(raw) {
				continue
			}
			for n, line := range strings.Split(string(raw), "\n") {
				if strings.Contains(line, contract) {
					count++
					if count <= 10 {
						fmt.Fprintf(&report, "  %s:%d · %s\n", file, n+1, clipBytes(strings.TrimSpace(line), 180))
					}
				}
			}
		}
		if contract != "" {
			fmt.Fprintf(&report, "Совпадений — %d\n", count)
			if verify && count == 0 {
				return "", "", fmt.Errorf("контракт %q не найден в %s", contract, path)
			}
		}
	}
	if verify {
		report.WriteString("Пройдены git diff --check и разбор синтаксиса Go. Совпадения контракта требуют проверки смысла. Тесты проекта не запускались.")
	}
	return fmt.Sprintf("%x", h.Sum(nil)), report.String(), nil
}

func applySource(ctx context.Context, dir, file, patch string, write bool) error {
	if !filepath.IsLocal(file) || file != filepath.Clean(file) || !sources.MatchString(file) || exclude.MatchString(file) || strings.ContainsAny(file, "*?[]\\\n\r") || strings.Contains("/"+file+"/", "/.git/") {
		return errors.New("нужен путь к исходнику в проекте")
	}
	prefix, e := gitAt(ctx, dir, "rev-parse", "--show-prefix")
	if e != nil || strings.TrimSpace(prefix) != "" {
		return errors.New("для записи выберите корень Git")
	}
	path := filepath.Join(dir, file)
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() {
		return errors.New("нужен существующий обычный файл")
	}
	if _, e = gitAt(ctx, dir, "ls-files", "--error-unmatch", "--", file); e != nil {
		return e
	}
	if keyHeader.MatchString(patch) || !strings.HasPrefix(patch, "--- a/"+file+"\n+++ b/"+file+"\n@@ ") || strings.Contains(patch, "\ndiff ") || strings.Contains(patch, "\n--- ") || strings.Count(patch, "\n+++ ") != 1 {
		return errors.New("ожидается один unified diff с заголовками --- a/путь и +++ b/путь")
	}
	before, e := os.ReadFile(path)
	if e != nil || len(before) > 512<<10 || keyHeader.Match(before) {
		return errors.New("файл недоступен для правки")
	}
	args := []string{"-C", dir, "apply", "--whitespace=error", "--include=" + file}
	if !write {
		args = append(args, "--check")
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdin = strings.NewReader(patch)
	if b, e := cmd.CombinedOutput(); e != nil {
		return fmt.Errorf("патч не принят %s", clipBytes(string(b), 400))
	}
	if write {
		after, readErr := os.ReadFile(path)
		if readErr != nil || string(before) == string(after) {
			return errors.New("не удалось подтвердить изменение файла")
		}
	}
	return nil
}
func (d *studio) change(ctx context.Context, c settings, op string, a changeRequest) (changeRecord, error) {
	d.files.Lock()
	defer d.files.Unlock()
	var rec changeRecord
	rows, e := d.records(c)
	if e != nil {
		return rec, e
	}
	if strings.TrimSpace(a.Task) == "" {
		return rec, errors.New("укажите задачу")
	}
	idx := -1
	for i, v := range rows {
		if a.Task == v.Task {
			idx = i
			rec = v
			break
		}
	}
	if rec.Status == "Завершено" {
		return rec, errors.New("для новой доработки задайте другое название")
	}
	if len(c.Related) > 0 && strings.TrimSpace(a.Contract) == "" {
		return rec, errors.New("укажите общее имя контракта")
	}
	rev, report, e := scanChange(ctx, c, a.Contract, op == "verify" || op == "finish")
	if e != nil {
		return rec, e
	}
	switch op {
	case "scan":
		rec.Status = "Исследование"
	case "preview", "apply":
		if a.Repo < 0 || a.Repo >= len(c.roots()) {
			return rec, errors.New("нет проекта")
		}
		dir := c.roots()[a.Repo]
		if e = applySource(ctx, dir, a.File, a.Patch, false); e != nil {
			return rec, e
		}
		if op == "preview" {
			return changeRecord{Checked: digest(rev + dir + a.Patch), Report: "Патч применим. Подтвердите изменение файла.\n" + a.Patch}, nil
		}
		if a.Revision != digest(rev+dir+a.Patch) {
			return rec, errors.New("повторите просмотр патча")
		}
		if e = applySource(ctx, dir, a.File, a.Patch, true); e != nil {
			return rec, e
		}
		rec.Status = "Изменено"
		report = "Патч применён к " + filepath.Join(dir, a.File) + ". Выполните проверку."
	case "verify":
		rec.Status = "Проверено"
		rec.Checked = rev
	case "finish":
		if rec.Status != "Проверено" || rec.Checked != rev || rec.Contract != a.Contract || strings.TrimSpace(a.Decision) == "" {
			return rec, errors.New("нужны актуальная проверка и решение")
		}
		rec.Status = "Завершено"
	default:
		return rec, errors.New("неизвестный шаг")
	}
	if op == "scan" || op == "apply" {
		rec.Checked = ""
	}
	rec.Updated = time.Now()
	rec.Task = a.Task
	rec.Contract = a.Contract
	rec.Decision = a.Decision
	rec.Roots = c.roots()
	rec.Report = report
	if idx >= 0 {
		rows = append(rows[:idx], rows[idx+1:]...)
	}
	rows = append([]changeRecord{rec}, rows...)
	return rec, d.save(c.ledger(), rows)
}
func (d *studio) decisionTools() []tool {
	var ts []tool
	for _, name := range []string{"change_resume", "change_decisions"} {
		ts = append(ts, tool{Name: name, Desc: "Восстановить состояние работы или найти принятые решения по задаче в локальной памяти проекта.", Schema: schema(map[string]string{"path": "корень проекта", "task": "часть названия или контракта"}, "path", "task"), Run: func(a map[string]any) (string, error) {
			c, e := d.config()
			if e != nil {
				return "", e
			}
			q := strings.ToLower(str(a, "task"))
			if q == "" || c.Root == "" || str(a, "path") != c.Root {
				return "", errors.New("проверьте проект и задачу")
			}
			if !d.allow(str(a, "client"), c.Root, "Чтение памяти решений и связанных проектов") {
				return "", errors.New("доступ отклонён")
			}
			rows, e := d.records(c)
			if e != nil {
				return "", e
			}
			var b strings.Builder
			for _, r := range rows {
				if (name == "change_decisions" && r.Status != "Завершено") || !strings.Contains(strings.ToLower(r.Task+" "+r.Contract), q) {
					continue
				}
				raw, _ := json.Marshal(r)
				b.Write(raw)
				b.WriteByte('\n')
				if name == "change_resume" || b.Len() >= c.Budget*3 {
					break
				}
			}
			if b.Len() == 0 {
				return "Совпадений нет", nil
			}
			return clipBytes(b.String(), c.Budget*3), nil
		}})
	}
	return ts
}
