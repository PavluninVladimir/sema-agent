package opsindex

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPlanIndexAndAcceptance(t *testing.T) {
	outer := t.TempDir()
	inner := filepath.Join(outer, "server")
	tasks := "- [ ] 1.1 Первый\r\n  Проверка первого\r\n- [ ] 1.2 Второй\r\n"
	file := makePlan(t, outer, tasks)
	innerFile := makePlan(t, inner, tasks)
	outer, inner = canonical(t, outer), canonical(t, inner)
	member := filepath.Join(outer, "client")
	if err := os.Mkdir(member, 0755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	outerItems := listItems(t, outer, 2)
	innerItems := listItems(t, inner, 2)
	memberItems := listItems(t, member, 2)
	listItems(t, outside, 0)
	if !reflect.DeepEqual(outerItems[0], memberItems[0]) || outerItems[0].ID == innerItems[0].ID {
		t.Fatalf("корни: %v %v %v", outerItems, memberItems, innerItems)
	}
	first, second := outerItems[0], outerItems[1]
	if first.Title != "Первый" || first.Number != "1.1" || first.Goal != "Цель изменения." || first.Done {
		t.Fatalf("первый пункт: %+v", first)
	}
	moved := "- [x] 2.8 Второй\r\n- [ ] 2.9 Первый\r\n  Проверка первого\r\n"
	write(t, file, moved)
	if err := Accept(inner, first.ID, first.Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("приёмка в другом корне: %v", err)
	}
	if err := Accept(outer, first.ID, first.Revision); err != nil {
		t.Fatal(err)
	}
	expectFile(t, file, "- [x] 2.8 Второй\r\n- [x] 2.9 Первый\r\n  Проверка первого\r\n")
	expectFile(t, innerFile, tasks)
	if err := Accept(outer, first.ID, first.Revision); err != nil {
		t.Fatalf("повтор приёмки: %v", err)
	}
	items := listItems(t, outer, 2)
	if items[0].ID != second.ID || items[1].ID != first.ID || !items[1].Done {
		t.Fatalf("отмеченные пункты: %v", items)
	}

	write(t, file, tasks)
	write(t, filepath.Join(filepath.Dir(file), "proposal.md"), "## Why\nИная цель.\n")
	if err := Accept(outer, first.ID, first.Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("приёмка устаревших требований: %v", err)
	}
	expectFile(t, file, tasks)
}

func TestPlanRejectsSymlink(t *testing.T) {
	outer := t.TempDir()
	tasks := "- [ ] 1.1 Первый\n"
	file := makePlan(t, outer, tasks)
	outer = canonical(t, outer)
	first := listItems(t, outer, 1)[0]
	external := filepath.Join(t.TempDir(), "tasks.md")
	write(t, external, tasks)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, file); err != nil {
		t.Fatal(err)
	}
	if err := Accept(outer, first.ID, first.Revision); err == nil {
		t.Fatal("приёмка прошла по символьной ссылке")
	}
	info, err := os.Lstat(file)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("состояние ссылки: %v %v", info, err)
	}
	expectFile(t, external, tasks)
}

func TestMarkRejectsConcurrentEdit(t *testing.T) {
	root := t.TempDir()
	file := makePlan(t, root, "- [ ] Первый\n")
	root = canonical(t, root)
	p, err := load(root, "sample")
	if err != nil {
		t.Fatal(err)
	}
	updated := "- [ ] Первый\n- [ ] Второй\n"
	write(t, file, updated)
	if err := mark(root, p, p.tasks[0].mark); !errors.Is(err, ErrConflict) {
		t.Fatalf("приёмка изменила чужую редакцию: %v", err)
	}
	expectFile(t, file, updated)
}

func TestParseFencesAndDuplicates(t *testing.T) {
	data := []byte("# План\n```md\n- [ ] 1 Пример\n```\n- [ ] 1 Работа\n- [x] 2 Работа\n* [X] 3 Проверка\n")
	items := parse(data, "/root", "change", "", "")
	if len(items) != 1 || items[0].Number != "3" || !items[0].Done || data[items[0].mark] != 'X' {
		t.Fatalf("задачи: %+v", items)
	}
}

func TestRealRootsReadOnly(t *testing.T) {
	for _, path := range filepath.SplitList(os.Getenv("SEMA_TEST_OPENSPEC_ROOTS")) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			items, err := List(path)
			if err != nil || len(items) == 0 {
				t.Fatalf("список %s: %d задач, %v", path, len(items), err)
			}
			t.Logf("%s: %d задач", items[0].Root, len(items))
		})
	}
}

func makePlan(t *testing.T, root, tasks string) string {
	t.Helper()
	dir := filepath.Join(root, "openspec", "changes", "sample")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "proposal.md"), "## Why\nЦель изменения.\n## What Changes\nПлан.\n")
	name := filepath.Join(dir, "tasks.md")
	write(t, name, tasks)
	return canonical(t, name)
}

func canonical(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func listItems(t *testing.T, path string, count int) []Item {
	t.Helper()
	items, err := List(canonical(t, path))
	if err != nil || len(items) != count {
		t.Fatalf("список %s: %v, %v", path, items, err)
	}
	return items
}

func write(t *testing.T, name, data string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(data), 0640); err != nil {
		t.Fatal(err)
	}
}

func expectFile(t *testing.T, name, data string) {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil || !bytes.Equal(b, []byte(data)) {
		t.Fatalf("содержимое файла %s: %q, %v", name, b, err)
	}
}

func TestParseSeparatesSameTitleByDetails(t *testing.T) {
	base := []byte("- [ ] 1 Тесты:\n  - проверить запись\n- [ ] 2 Тесты:\n  - проверить чтение\n")
	items := parse(base, "/root", "change", "", "revision")
	if len(items) != 2 || items[0].ID == items[1].ID {
		t.Fatalf("задачи: %+v", items)
	}
	moved := []byte("- [x] 3 Тесты:\n  - проверить чтение\n- [ ] 4 Тесты:\n  - проверить запись\n")
	updated := parse(moved, "/root", "change", "", "revision")
	if len(updated) != 2 || items[0].ID != updated[1].ID || items[1].Revision != updated[0].Revision {
		t.Fatalf("задачи после перемещения: %+v", updated)
	}
}

func TestNativeAndLegacyPlansCoexist(t *testing.T) {
	root := canonical(t, t.TempDir())
	repo := filepath.Join(root, "client")
	if err := os.Mkdir(repo, 0755); err != nil {
		t.Fatal(err)
	}
	legacyFile := makePlan(t, root, "- [ ] Первый\n")
	legacy := listItems(t, repo, 1)[0]
	created, err := Create(repo, "План", "Цель", []string{"Проверка"}, []string{"Первый"}, PlanMetadata{})
	if err != nil || len(created) != 1 {
		t.Fatalf("создание: %+v %v", created, err)
	}
	native := created[0]
	items := listItems(t, repo, 2)
	if native.ID == legacy.ID || items[0].Source != "zamysel" || !reflect.DeepEqual(items[1], legacy) {
		t.Fatalf("список: %+v", items)
	}
	file := filepath.Join(repo, nativeDirectory, native.Change+".md")
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	edited := bytes.Replace(body, []byte("- Проверка"), []byte("- Другая проверка"), 1)
	write(t, file, string(edited))
	if err := Accept(repo, native.ID, native.Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("устаревшая приёмка: %v", err)
	}
	expectFile(t, file, string(edited))
	if err := Accept(repo, legacy.ID, legacy.Revision); err != nil {
		t.Fatal(err)
	}
	expectFile(t, legacyFile, "- [x] Первый\n")
}

func TestNativeCreateRejectsSymlink(t *testing.T) {
	repo, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo, ".sema")); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(repo, "План", "Цель", []string{"Проверка"}, []string{"Первый"}, PlanMetadata{}); err == nil {
		t.Fatal("создание прошло через символьную ссылку")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Fatalf("изменилось содержимое внешнего каталога: %v %v", files, err)
	}
}

func TestNativeMetadataValidation(t *testing.T) {
	repo := t.TempDir()
	for _, path := range []string{"../outside", "/absolute", "some/../file", "a\x00b", "a`b", "a\\b", "a\nb", "a//b"} {
		meta := PlanMetadata{Files: []string{path}}
		if _, err := Create(repo, "План", "Цель", []string{"Проверка"}, []string{"Шаг"}, meta); err == nil {
			t.Fatalf("разрешён неверный путь %q", path)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	for _, meta := range []PlanMetadata{
		{Files: []string{"link/file"}},
		{Files: []string{"name", "name"}},
		{Decision: "Действие\n\n## Исполнитель\n\nclaude"},
		{Executor: "cursor"},
	} {
		if _, err := Create(repo, "План", "Цель", []string{"Проверка"}, []string{"Шаг"}, meta); err == nil {
			t.Fatalf("разрешены неверные метаданные: %+v", meta)
		}
	}
	listItems(t, repo, 0)
}
