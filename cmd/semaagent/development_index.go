package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type fragment struct {
	File, Name, Text string
	Line             int
	Vector           []float64
}
type snapshot struct {
	Model string
	Parts []fragment
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func clipBytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var declaration = regexp.MustCompile(`^\s*(?:(?:export|pub|async|public|private|static|default)\s+)*(?:func(?:\s+\([^)]*\))?|fn|type|function|class|interface|def|struct|enum|const|#{1,4})\s+([^\s(<:{=]+)`)
var words = regexp.MustCompile(`[\pL\pN_]+`)
var sources = regexp.MustCompile(`\.(go|rs|java|swift|kt|js|ts|jsx|tsx|py|vue|sql|md|c|cpp|h|cs|rb|php)$`)
var keyHeader = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
var exclude = regexp.MustCompile(`(?i)(^|/)(vendor|target|node_modules|dist|build|\.git|\.env[^/]*|[^/]*(secret|credential|private_key)[^/]*)(/|$)`)

func splitSource(file, text string) []fragment {
	var out []fragment
	cur := fragment{File: file, Line: 1}
	flush := func() {
		if strings.TrimSpace(cur.Text) != "" {
			out = append(out, cur)
		}
	}
	for i, s := range strings.Split(text, "\n") {
		m := declaration.FindStringSubmatch(s)
		if m != nil || len(cur.Text)+len(s) > 3500 {
			flush()
			cur = fragment{File: file, Line: i + 1, Name: cur.Name}
			if m != nil {
				cur.Name = m[1]
			}
		}
		cur.Text += clipBytes(s, 3500) + "\n"
	}
	flush()
	return out
}

func (c settings) post(ctx context.Context, route string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/v1/%s", c.Port, route), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("%s: %s", route, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(out)
}
func (c settings) embed(ctx context.Context, text []string) ([][]float64, error) {
	var r struct {
		Data []struct {
			Index     int
			Embedding []float64
		}
	}
	err := c.post(ctx, "embeddings", map[string]any{"model": c.Embedding, "input": text}, &r)
	if err != nil {
		return nil, err
	}
	out := make([][]float64, len(text))
	if len(r.Data) != len(out) {
		return nil, errors.New("не все векторы получены")
	}
	for _, v := range r.Data {
		if v.Index < 0 || v.Index >= len(out) || out[v.Index] != nil || len(v.Embedding) == 0 {
			return nil, errors.New("неверный ответ модели эмбеддингов")
		}
		out[v.Index] = v.Embedding
	}
	return out, nil
}
func partKey(p fragment) string { return digest(p.File + "\n" + p.Text) }
func (d *studio) refresh(ctx context.Context, c settings) ([]fragment, error) {
	d.index.Lock()
	defer d.index.Unlock()
	if c.Root == "" || !filepath.IsAbs(c.Root) {
		return nil, errors.New("выберите абсолютный путь к проекту")
	}
	root, e := os.OpenRoot(c.Root)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	list, e := exec.CommandContext(ctx, "git", "-C", c.Root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if e != nil {
		return nil, errors.New("не удалось получить файлы Git")
	}
	file := digest(c.Root) + ".json"
	var old snapshot
	cache := map[string][]float64{}
	model := fmt.Sprintf("%d/%s", c.Port, c.Embedding)
	same := d.read(file, &old) == nil && old.Model == model
	if same {
		for _, p := range old.Parts {
			cache[partKey(p)] = p.Vector
		}
	}
	var parts []fragment
	var pending []int
	for _, path := range strings.Split(string(list), "\x00") {
		if !sources.MatchString(path) || exclude.MatchString(path) {
			continue
		}
		info, e := root.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || info.Size() > 512<<10 {
			continue
		}
		b, e := root.ReadFile(path)
		if e != nil || !utf8.Valid(b) || keyHeader.Match(b) {
			continue
		}
		for _, p := range splitSource(path, string(b)) {
			if same {
				if len(parts) >= len(old.Parts) {
					same = false
				} else {
					prev := old.Parts[len(parts)]
					same = prev.File == p.File && prev.Line == p.Line && prev.Name == p.Name && prev.Text == p.Text
				}
			}
			p.Vector = cache[partKey(p)]
			if len(p.Vector) == 0 && c.Embedding != "" {
				pending = append(pending, len(parts))
			}
			parts = append(parts, p)
		}
	}
	if same && len(old.Parts) == len(parts) && len(pending) == 0 {
		return parts, nil
	}
	for len(pending) > 0 {
		ids := pending[:min(len(pending), 16)]
		var batch []string
		for _, i := range ids {
			batch = append(batch, parts[i].File+"\n"+parts[i].Text)
		}
		vs, e := c.embed(ctx, batch)
		if e != nil {
			return nil, e
		}
		for j, i := range ids {
			parts[i].Vector = vs[j]
		}
		pending = pending[len(ids):]
	}
	if e = d.save(file, snapshot{model, parts}); e != nil {
		return nil, e
	}
	return parts, nil
}
func cosine(a, b []float64) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, x, y float64
	for i, v := range a {
		dot += v * b[i]
		x += v * v
		y += b[i] * b[i]
	}
	if x*y == 0 {
		return 0
	}
	return dot / math.Sqrt(x*y)
}
func (d *studio) find(ctx context.Context, c settings, q, prefix string, budget int) (string, error) {
	if strings.TrimSpace(q) == "" {
		return "", errors.New("задайте вопрос")
	}
	ps, e := d.refresh(ctx, c)
	if e != nil {
		return "", e
	}
	var v []float64
	if c.Embedding != "" {
		vs, e := c.embed(ctx, []string{q})
		if e != nil {
			return "", e
		}
		v = vs[0]
	}
	type hit struct {
		p     fragment
		score float64
	}
	var hits []hit
	names := map[string][]string{}
	terms := words.FindAllString(strings.ToLower(q), -1)
	for _, p := range ps {
		if prefix != "" && p.File != prefix && !strings.HasPrefix(p.File, strings.TrimSuffix(prefix, "/")+"/") {
			continue
		}
		if p.Name != "" {
			names[p.Name] = append(names[p.Name], fmt.Sprintf("%s:%d", p.File, p.Line))
		}
		score := cosine(v, p.Vector)
		path, body := strings.ToLower(p.Name+" "+p.File), strings.ToLower(p.Text)
		for _, w := range terms {
			if strings.ToLower(p.Name) == w {
				score += 2
			} else if strings.Contains(path, w) {
				score += .35
			} else if len(w) > 2 && strings.Contains(body, w) {
				score += .08
			}
		}
		if score > 0 {
			hits = append(hits, hit{p, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	var b strings.Builder
	limit := budget * 3
	for _, h := range hits {
		if b.Len() >= limit {
			break
		}
		p := h.p
		fmt.Fprintf(&b, "\n%s:%d %s\n", p.File, p.Line, p.Name)
		seen := map[string]bool{}
		for _, w := range words.FindAllString(p.Text, -1) {
			if w != p.Name && !seen[w] && len(names[w]) == 1 {
				fmt.Fprintf(&b, "≈ %s → %s\n", w, names[w][0])
				seen[w] = true
				if len(seen) == 4 {
					break
				}
			}
		}
		b.WriteString(p.Text)
	}
	if b.Len() == 0 {
		return "Совпадений нет", nil
	}
	return clipBytes(b.String(), limit), nil
}
func (d *studio) contextTool() tool {
	return tool{Name: "change_context", Desc: "Контекст доработки по задаче. Поиск по именам и настроенным локальным эмбеддингам. ≈ означает предположительную связь.", Schema: schema(map[string]string{"path": "корень проекта", "task": "задача"}, "path", "task"), Run: func(a map[string]any) (string, error) {
		c, e := d.config()
		if e != nil {
			return "", e
		}
		if c.Root == "" || c.Root != str(a, "path") {
			return "", errors.New("выберите этот проект в разделе разработки агента")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		return d.find(ctx, c, str(a, "task"), "", c.Budget)
	}}
}

// Изменения только в отслеживаемых исходниках. Не запускаем фильтры внешнего diff.
func (d *studio) changes(ctx context.Context, c settings) (string, error) {
	ps, e := d.refresh(ctx, c)
	if e != nil {
		return "", e
	}
	raw, e := exec.CommandContext(ctx, "git", "-C", c.Root, "diff", "--name-only", "--relative", "--no-ext-diff", "--no-textconv", "-z", "HEAD", "--", ".").Output()
	if e != nil {
		return "", errors.New("не удалось сравнить с HEAD")
	}
	var paths []string
	for _, p := range strings.Split(string(raw), "\x00") {
		if sources.MatchString(p) && !exclude.MatchString(p) {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return "Нет правок отслеживаемых исходников относительно HEAD.", nil
	}
	args := []string{"-C", c.Root, "--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--relative", "HEAD", "--"}
	diff, e := exec.CommandContext(ctx, "git", append(args, paths...)...).Output()
	if e != nil {
		return "", e
	}
	if keyHeader.Match(diff) {
		return "", errors.New("в изменениях есть заголовок приватного ключа")
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, p := range ps {
		if seen[p.File] || !(strings.Contains(p.File, "test") || strings.Contains(p.File, "spec.")) {
			continue
		}
		for _, f := range paths {
			if filepath.Dir(p.File) == filepath.Dir(f) {
				seen[p.File] = true
				fmt.Fprintf(&b, "≈ %s\n", p.File)
				break
			}
		}
	}
	return clipBytes("Тесты в изменённых папках (не запускались)\n"+b.String()+"\n"+string(diff), c.Budget*3), nil
}

func (d *studio) readTools() []tool {
	var ts []tool
	for _, def := range [][2]string{
		{"code_slice", "Прочитать конкретное объявление в выбранном проекте по относительному пути и имени."},
		{"change_diff", "Изменения отслеживаемых исходников относительно HEAD и предполагаемые тесты."},
		{"change_verify", "Перечислить тесты в затронутых папках, без запуска."},
		{"change_impact", "Найти предположительные ссылки на имя в проекте."},
		{"change_plan", "Получить ориентиры для плана доработки по задаче, связанным объявлениям и тестам."},
	} {
		name := def[0]
		props := map[string]string{"path": "корень проекта"}
		keys := []string{"path"}
		if name == "code_slice" || name == "change_impact" {
			props["symbol"] = "имя символа"
			keys = append(keys, "symbol")
		}
		if name == "code_slice" {
			props["file"] = "файл от корня"
			keys = append(keys, "file")
		}
		if name == "change_plan" {
			props["task"] = "задача"
			keys = append(keys, "task")
		}
		ts = append(ts, tool{Name: name, Desc: def[1], Schema: schema(props, keys...), Run: func(a map[string]any) (string, error) {
			c, e := d.config()
			if e != nil {
				return "", e
			}
			if c.Root == "" || str(a, "path") != c.Root {
				return "", errors.New("не выбран проект")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			switch name {
			case "change_diff", "change_verify":
				s, e := d.changes(ctx, c)
				if name == "change_verify" {
					s, _, _ = strings.Cut(s, "\n\n")
				}
				return s, e
			case "change_plan":
				s, e := d.find(ctx, c, str(a, "task"), "", c.Budget)
				if e != nil {
					return "", e
				}
				return clipBytes("1. Уточнить требования и точки входа.\n2. Сверить предполагаемые связи (≈) через impact.\n3. Проверить затронутые тесты.\n"+s, c.Budget*3), nil
			}
			ps, e := d.refresh(ctx, c)
			if e != nil {
				return "", e
			}
			symbol := str(a, "symbol")
			if symbol == "" {
				return "", errors.New("не задан символ")
			}
			var b strings.Builder
			for _, p := range ps {
				if name == "code_slice" {
					if p.Name == symbol && p.File == str(a, "file") {
						fmt.Fprintf(&b, "%s:%d\n%s", p.File, p.Line, p.Text)
					}
				} else {
					for _, w := range words.FindAllString(p.Text, -1) {
						if w == symbol {
							fmt.Fprintf(&b, "≈ %s:%d %s\n", p.File, p.Line, p.Name)
							break
						}
					}
				}
				if b.Len() >= c.Budget*3 {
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
