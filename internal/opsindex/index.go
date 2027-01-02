// Package opsindex читает планы Замысла и прежние планы OpenSpec.
package opsindex

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type Item struct {
	Decision  string   `json:"decision,omitempty"`
	Files     []string `json:"files,omitempty"`
	Executor  string   `json:"executor,omitempty"`
	Source    string   `json:"source"`
	PlanTitle string   `json:"planTitle,omitempty"`
	Criteria  []string `json:"criteria,omitempty"`
	ID        string   `json:"id"`
	Root      string   `json:"root"`
	Change    string   `json:"change"`
	Number    string   `json:"number"`
	Title     string   `json:"title"`
	Goal      string   `json:"goal"`
	Revision  string   `json:"revision"`
	Done      bool     `json:"done"`
}

var ErrConflict = errors.New("пункт OpenSpec изменился или больше не доступен")

type task struct {
	Item
	mark   int
	detail string
}

type plan struct {
	dir, name, requirements string
	native                  bool
	data                    []byte
	info                    os.FileInfo
	tasks                   []task
}

func legacyPlans(repo string) (string, []string, error) {
	for path := repo; ; path = filepath.Dir(path) {
		root, err := os.OpenRoot(path)
		if err != nil {
			return "", nil, err
		}
		spec, err := openDirectory(root, "openspec")
		root.Close()
		if os.IsNotExist(err) {
			if filepath.Dir(path) == path {
				return "", nil, nil
			}
			continue
		}
		if err != nil {
			return "", nil, err
		}
		dir, err := openDirectory(spec, "changes")
		spec.Close()
		if os.IsNotExist(err) {
			return path, nil, nil
		}
		if err == nil {
			f, err := dir.Open(".")
			if err != nil {
				dir.Close()
				return "", nil, err
			}
			entries, err := f.ReadDir(-1)
			f.Close()
			dir.Close()
			if err != nil {
				return "", nil, err
			}
			var names []string
			for _, entry := range entries {
				if entry.Name() != "archive" && entry.IsDir() && changeName.MatchString(entry.Name()) {
					names = append(names, entry.Name())
				}
			}
			slices.Sort(names)
			return path, names, nil
		}
		return "", nil, err
	}
}

var changeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func plainPath(root *os.Root, path string) error {
	if !filepath.IsLocal(path) {
		return errors.New("путь OpenSpec вне корня")
	}
	prefix := ""
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		prefix = filepath.Join(prefix, part)
		info, err := root.Lstat(prefix)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("символьная ссылка в пути OpenSpec")
		}
	}
	return nil
}

func scan(repo string, visit func(string, plan) (bool, error)) error {
	path, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return err
	}
	legacyRoot, changes, err := legacyPlans(path)
	if err != nil {
		return err
	}
	for _, location := range []string{path, legacyRoot} {
		if location == "" {
			continue
		}
		names, err := nativePlanNames(location)
		if err != nil {
			return err
		}
		for _, name := range names {
			p, err := loadNative(location, name)
			if err != nil {
				return err
			}
			if stop, err := visit(location, p); stop || err != nil {
				return err
			}
		}
		if location == legacyRoot {
			break
		}
	}
	for _, change := range changes {
		p, err := load(legacyRoot, change)
		if err != nil {
			return fmt.Errorf("OpenSpec %s: %w", change, err)
		}
		if stop, err := visit(legacyRoot, p); stop || err != nil {
			return err
		}
	}
	return nil
}

func List(repo string) ([]Item, error) {
	items := []Item{}
	err := scan(repo, func(_ string, p plan) (bool, error) {
		for _, t := range p.tasks {
			items = append(items, t.Item)
		}
		return false, nil
	})
	return items, err
}

func load(path, change string) (plan, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return plan{}, err
	}
	defer root.Close()
	changeDir := filepath.Join("openspec", "changes", change)
	dir, err := openPath(root, changeDir)
	if err != nil {
		return plan{}, err
	}
	defer dir.Close()

	const taskName = "tasks.md"
	data, info, err := readRegular(dir, taskName)
	if errors.Is(err, os.ErrNotExist) {
		return plan{}, nil
	}
	if err != nil {
		return plan{}, err
	}
	proposal, requirements, err := planRequirements(dir)
	if err != nil {
		return plan{}, err
	}
	return plan{
		dir: filepath.Join(path, changeDir), name: taskName, data: data, info: info, requirements: requirements,
		tasks: parse(data, path, change, proposalGoal(proposal), requirements),
	}, nil
}

func planRequirements(dir *os.Root) (string, string, error) {
	revision := sha256.New()
	var proposal string
	for _, name := range []string{"proposal.md", "design.md", ".openspec.yaml"} {
		body, _, err := readRegular(dir, name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		fmt.Fprintf(revision, "%q:%x\n", name, sha256.Sum256(body))
		if name == "proposal.md" {
			proposal = string(body)
		}
	}
	err := fs.WalkDir(dir.FS(), "specs", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == "specs" && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("символьная ссылка в спецификациях OpenSpec")
		}
		if entry.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		body, _, err := readRegular(dir, filepath.FromSlash(path))
		if err != nil {
			return err
		}
		fmt.Fprintf(revision, "%q:%x\n", path, sha256.Sum256(body))
		return nil
	})
	return proposal, hex.EncodeToString(revision.Sum(nil)), err
}

// Открываем каждый каталог относительно предыдущего дескриптора.
func openPath(root *os.Root, path string) (*os.Root, error) {
	if !filepath.IsLocal(path) {
		return nil, errors.New("путь OpenSpec вне корня")
	}
	current := root
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		next, err := openDirectory(current, part)
		if current != root {
			current.Close()
		}
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

func openDirectory(root *os.Root, name string) (*os.Root, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, errors.New("папка OpenSpec изменилась")
	}
	dir, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := dir.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		dir.Close()
		return nil, ErrConflict
	}
	return dir, nil
}

func readRegular(root *os.Root, name string) ([]byte, os.FileInfo, error) {
	if err := plainPath(root, name); err != nil {
		return nil, nil, err
	}
	before, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("ожидался обычный файл OpenSpec")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(before, info) {
		return nil, nil, ErrConflict
	}
	const maxFileSize = 8 << 20
	data, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxFileSize {
		return nil, nil, errors.New("файл OpenSpec превышает 8 МБ")
	}
	return data, info, nil
}

func proposalGoal(proposal string) string {
	inWhy := false
	var body []string
	for line := range strings.SplitSeq(proposal, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			if inWhy {
				break
			}
			inWhy = strings.TrimSpace(strings.TrimLeft(line, "#")) == "Why"
			continue
		}
		if inWhy && line != "" {
			body = append(body, line)
		}
	}
	return strings.Join(body, " ")
}

var checkbox = regexp.MustCompile(`^[ \t]*(?:[-+*]|[0-9]+[.)])[ \t]+\[([ xX])\][ \t]+(.+)$`)
var number = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)*)(?:[.)])?[ \t]+`)

func parse(data []byte, root, change, goal, requirements string) []task {
	var items []task
	var details []string
	var fence byte
	var fenceSize int
	offset := 0
	finish := func() {
		if len(items) == 0 {
			return
		}
		last := &items[len(items)-1]
		last.detail = strings.Join(details, "\n")
		last.Revision = digest(last.ID, requirements, last.detail)
		details = nil
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		start := offset
		offset += len(line) + 1
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			count := len(trimmed) - len(strings.TrimLeft(trimmed, string(trimmed[0])))
			if fence == 0 {
				fence, fenceSize = trimmed[0], count
			} else if trimmed[0] == fence && count >= fenceSize && strings.TrimSpace(trimmed[count:]) == "" {
				fence = 0
				continue
			}
		}
		if fence != 0 {
			if len(items) > 0 && items[len(items)-1].Revision == "" {
				details = append(details, line)
			}
			continue
		}
		match := checkbox.FindStringSubmatchIndex(line)
		if match != nil {
			if len(items) > 0 && items[len(items)-1].Revision == "" {
				finish()
			}
			title := strings.TrimSpace(line[match[4]:match[5]])
			label := ""
			if n := number.FindStringSubmatchIndex(title); n != nil {
				label, title = title[n[2]:n[3]], title[n[1]:]
			}
			if title == "" {
				continue
			}
			items = append(items, task{Item: Item{
				ID: digest(root, change, title), Root: root, Change: change, Number: label,
				Source: "openspec", Title: title, Goal: goal, Done: line[match[2]] != ' ',
			}, mark: start + match[2]})
			continue
		}
		if len(items) == 0 || items[len(items)-1].Revision != "" || trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			finish()
			continue
		}
		details = append(details, trimmed)
	}
	if len(items) > 0 && items[len(items)-1].Revision == "" {
		finish()
	}
	counts := make(map[string]int)
	for _, item := range items {
		counts[item.ID]++
	}
	unique := make(map[string]int)
	for i := range items {
		item := &items[i]
		if counts[item.ID] > 1 {
			item.ID = digest(item.ID, item.detail)
			item.Revision = digest(item.ID, requirements, item.detail)
		}
		unique[item.ID]++
	}
	// Полностью одинаковые пункты нельзя надёжно различить после перенумерации.
	return slices.DeleteFunc(items, func(t task) bool { return unique[t.ID] != 1 })
}

func digest(fields ...string) string {
	h := sha256.New()
	for _, field := range fields {
		fmt.Fprintf(h, "%q\n", field)
	}
	return hex.EncodeToString(h.Sum(nil))
}

var writeMu sync.Mutex

func Accept(repo, id, revision string) error {
	if id == "" || revision == "" {
		return ErrConflict
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	found := false
	err := scan(repo, func(root string, p plan) (bool, error) {
		for _, t := range p.tasks {
			if t.ID != id {
				continue
			}
			found = true
			if t.Revision != revision {
				return true, ErrConflict
			}
			if t.Done {
				return true, nil
			}
			return true, mark(root, p, t.mark)
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !found {
		return ErrConflict
	}
	return nil
}

func mark(rootPath string, p plan, position int) error {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	rel, err := filepath.Rel(rootPath, p.dir)
	if err != nil {
		return err
	}
	dir, err := openPath(root, rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	newData := bytes.Clone(p.data)
	newData[position] = 'x'
	tmpName := ".tasks-" + rand.Text()
	tmp, err := dir.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, p.info.Mode().Perm())
	if err != nil {
		return err
	}
	defer dir.Remove(tmpName)
	_, writeErr := tmp.Write(newData)
	chmodErr := tmp.Chmod(p.info.Mode().Perm())
	syncErr := tmp.Sync()
	if err := errors.Join(writeErr, chmodErr, syncErr, tmp.Close()); err != nil {
		return err
	}

	if !p.native {
		_, requirements, err := planRequirements(dir)
		if err != nil {
			return err
		}
		if requirements != p.requirements {
			return ErrConflict
		}
	}
	current, info, err := readRegular(dir, p.name)
	if err != nil {
		return err
	}
	if !os.SameFile(p.info, info) || p.info.Mode() != info.Mode() || !bytes.Equal(current, p.data) {
		return ErrConflict
	}
	return dir.Rename(tmpName, p.name)
}
