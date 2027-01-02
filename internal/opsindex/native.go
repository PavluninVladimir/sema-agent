package opsindex

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const nativeDirectory = ".sema/plans"
const tasksHeading = "\n## Задачи\n\n"
const criteriaHeading = "\n## Критерии приёмки\n\n"
const decisionHeading = "\n## Решение\n\n"
const filesHeading = "\n## Связанные файлы\n\n"
const executorHeading = "\n## Исполнитель\n\n"

type PlanMetadata struct {
	Decision string
	Files    []string
	Executor string
}

const goalHeading = "\n## Цель\n\n"

func nativePlanNames(rootPath string) ([]string, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := openPath(root, filepath.FromSlash(nativeDirectory))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".md" && changeName.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

func nativeItems(data []byte, rootPath, name string) ([]task, error) {
	header, body, ok := strings.Cut(string(data), tasksHeading)
	if !ok {
		return nil, errors.New("в замысле нет раздела «Задачи»")
	}
	title, sections, ok := strings.Cut(header, goalHeading)
	goal, checks, another := strings.Cut(sections, criteriaHeading)
	if !ok || !another || !strings.HasPrefix(title, "# ") {
		return nil, errors.New("не удалось прочитать заголовок, цель и критерии замысла")
	}
	checks, metadata, err := readMetadata(checks)
	if err != nil {
		return nil, err
	}
	criteria := []string{}
	for line := range strings.SplitSeq(strings.TrimSpace(checks), "\n") {
		if check, found := strings.CutPrefix(line, "- "); found {
			criteria = append(criteria, check)
		}
	}
	change := strings.TrimSuffix(name, ".md")
	items := parse([]byte(body), rootPath, ".sema/plans/"+change, strings.TrimSpace(goal), digest(header))
	for i := range items {
		item := &items[i]
		item.Source = "zamysel"
		item.Change = change
		item.PlanTitle = strings.TrimSpace(strings.TrimPrefix(title, "# "))
		item.Criteria = criteria
		item.Decision, item.Files, item.Executor = metadata.Decision, metadata.Files, metadata.Executor
		item.mark += len(header) + len(tasksHeading)
	}
	return items, nil
}

func loadNative(rootPath, name string) (plan, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return plan{}, err
	}
	defer root.Close()
	dir, err := openPath(root, filepath.FromSlash(nativeDirectory))
	if err != nil {
		return plan{}, err
	}
	defer dir.Close()
	data, info, err := readRegular(dir, name)
	if err != nil {
		return plan{}, err
	}
	items, err := nativeItems(data, rootPath, name)
	if err != nil {
		return plan{}, fmt.Errorf("замысел %s: %w", name, err)
	}
	return plan{native: true, dir: filepath.Join(rootPath, nativeDirectory), name: name, data: data, info: info, tasks: items}, nil
}

func Create(repo, title, goal string, criteria, tasks []string, metadata PlanMetadata) ([]Item, error) {
	title, goal = strings.TrimSpace(title), strings.TrimSpace(goal)
	if !plainLine(title, 256) || goal == "" || len(goal) > 8192 ||
		strings.ContainsAny(goal, "\r\x00") || strings.Contains(goal, tasksHeading) ||
		strings.Contains(goal, criteriaHeading) || len(criteria) == 0 || len(criteria) > 100 || len(tasks) == 0 || len(tasks) > 100 {
		return nil, errors.New("укажите название, цель, критерии приёмки и пункты замысла")
	}
	metadata.Decision = strings.TrimSpace(metadata.Decision)
	if err := metadata.validate(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, path := range metadata.Files {
		if err := plainPath(root, filepath.FromSlash(path)); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("связанный файл %q: %w", path, err)
		}
	}
	var body strings.Builder
	fmt.Fprintf(&body, "# %s\n%s%s\n%s", title, goalHeading, goal, criteriaHeading)
	for _, field := range criteria {
		field = strings.TrimSpace(field)
		if !plainLine(field, 1024) {
			return nil, errors.New("каждый критерий должен занимать одну строку")
		}
		fmt.Fprintf(&body, "- %s\n", field)
	}
	if metadata.Decision != "" {
		fmt.Fprintf(&body, "%s%s\n", decisionHeading, metadata.Decision)
	}
	if len(metadata.Files) != 0 {
		body.WriteString(filesHeading)
		for _, path := range metadata.Files {
			fmt.Fprintf(&body, "- `%s`\n", path)
		}
	}
	if metadata.Executor != "" {
		fmt.Fprintf(&body, "%s%s\n", executorHeading, metadata.Executor)
	}
	body.WriteString(tasksHeading)
	seen := map[string]bool{}
	for i, field := range tasks {
		field = strings.TrimSpace(field)
		if !plainLine(field, 1024) || seen[field] {
			return nil, errors.New("пункты должны различаться и занимать одну строку")
		}
		seen[field] = true
		fmt.Fprintf(&body, "- [ ] %d. %s\n", i+1, field)
	}
	name := "zamysel-" + digest(title)[:20] + ".md"
	items, err := nativeItems([]byte(body.String()), repo, name)
	if err != nil {
		return nil, err
	}

	if err := root.Mkdir(".sema", 0755); err != nil && !os.IsExist(err) {
		return nil, err
	}
	sema, err := openDirectory(root, ".sema")
	if err != nil {
		return nil, err
	}
	defer sema.Close()
	if err := sema.Mkdir("plans", 0755); err != nil && !os.IsExist(err) {
		return nil, err
	}
	dir, err := openDirectory(sema, "plans")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	temp := ".new-" + rand.Text()
	file, err := dir.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	defer dir.Remove(temp)
	_, writeErr := file.WriteString(body.String())
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return nil, err
	}
	if err := dir.Link(temp, name); err != nil {
		if os.IsExist(err) {
			return nil, errors.New("замысел с таким названием уже существует")
		}
		return nil, err
	}
	result := make([]Item, 0, len(items))
	for _, item := range items {
		result = append(result, item.Item)
	}
	return result, nil
}

func plainLine(text string, maxLength int) bool {
	return text != "" && len(text) <= maxLength && !strings.ContainsFunc(text, unicode.IsControl)
}

func readMetadata(checks string) (string, PlanMetadata, error) {
	var metadata PlanMetadata
	if content, executor, found := strings.Cut(checks, executorHeading); found {
		checks, metadata.Executor = content, strings.TrimSpace(executor)
		if metadata.Executor == "" {
			return "", metadata, errors.New("пустой исполнитель в замысле")
		}
	}
	if content, files, found := strings.Cut(checks, filesHeading); found {
		checks = content
		for line := range strings.SplitSeq(strings.TrimSpace(files), "\n") {
			path, prefix := strings.CutPrefix(line, "- `")
			path, suffix := strings.CutSuffix(path, "`")
			if !prefix || !suffix {
				return "", metadata, errors.New("неверная разметка связанных файлов")
			}
			metadata.Files = append(metadata.Files, path)
		}
	}
	if content, decision, found := strings.Cut(checks, decisionHeading); found {
		checks, metadata.Decision = content, strings.TrimSpace(decision)
	}
	return checks, metadata, metadata.validate()
}

func (metadata PlanMetadata) validate() error {
	switch metadata.Executor {
	case "", "codex", "claude", "pi":
	default:
		return errors.New("исполнитель должен быть codex, claude или pi")
	}
	if len(metadata.Decision) > 8192 || len(metadata.Files) > 100 {
		return errors.New("слишком большой раздел решения или связанных файлов")
	}
	for line := range strings.SplitSeq(metadata.Decision, "\n") {
		if line != "" && (!plainLine(line, 8192) || strings.HasPrefix(strings.TrimSpace(line), "#")) {
			return errors.New("решение должно быть текстом без заголовков и управляющих символов")
		}
	}
	seen := map[string]bool{}
	for _, path := range metadata.Files {
		if !plainLine(path, 1024) || path != strings.TrimSpace(path) || strings.ContainsAny(path, "`\\:") ||
			!filepath.IsLocal(path) || path == "." || filepath.ToSlash(filepath.Clean(path)) != path || seen[path] {
			return fmt.Errorf("неверный или повторяющийся путь связанного файла %q", path)
		}
		seen[path] = true
	}
	return nil
}
