package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	codeEditMethod  = "code/edit"
	codeSaveMethod  = "code/save"
	codeWriteAction = "Редактирование исходных файлов проекта"
	codeDeskClient  = "Редактор кода Sema Desk"
	codeEditLimit   = 512 << 10
	codeEditJSONMax = 7 << 20 // две строки с экранированием JSON плюс служебные поля
)

var (
	errCodeEditFile = errors.New("Файл недоступен для редактирования")
	errCodeConflict = errors.New("Файл изменился на диске. Откройте свежую версию перед сохранением")
	codeEditSecret  = regexp.MustCompile(`\b(?:gh[pousr]_[0-9A-Za-z]{30,}|github_pat_[0-9A-Za-z_]{40,}|(?:AKIA|ASIA)[A-Z0-9]{16}|xox[baprs]-[0-9A-Za-z-]{15,}|sk_(?:live|test)_[0-9A-Za-z]{20,}|sk-(?:proj-)?[0-9A-Za-z_-]{30,})\b`)
)

type codeEditArgs struct {
	Root     string  `json:"root"`
	File     string  `json:"file"`
	Original *string `json:"original,omitempty"`
	Content  *string `json:"content,omitempty"`
}

func codeEditCLI(home, root, file string, save bool, input io.Reader, output io.Writer) error {
	path, err := codeEditPath(file)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(root) || len(root) > 4096 {
		return errors.New("Укажите полный путь к рабочему дереву Git")
	}
	args := codeEditArgs{Root: root, File: path}
	method := codeEditMethod
	if save {
		var in struct {
			Original *string `json:"original"`
			Content  *string `json:"content"`
		}
		raw, err := io.ReadAll(io.LimitReader(input, codeEditJSONMax+1))
		if err != nil || len(raw) > codeEditJSONMax || !utf8.Valid(raw) || decodeCodeEditJSON(raw, &in) != nil ||
			in.Original == nil || in.Content == nil || !editableCodeText(*in.Original) || !editableCodeText(*in.Content) {
			return errors.New("Ожидался JSON с двумя текстовыми версиями исходника размером до 512 КиБ каждая")
		}
		args.Original, args.Content = in.Original, in.Content
		method = codeSaveMethod
	}
	conn, err := dialLocal(socketPath(home))
	if err != nil {
		return errors.New("Редактирование недоступно без запущенного локального агента Сёмы")
	}
	defer conn.Close()
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	response, err := conn.askWithin(request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method, Params: raw}, 60*time.Second)
	if err != nil {
		return errors.New("Локальный агент не подтвердил операцию с исходником")
	}
	if response.Error != nil {
		return errors.New(response.Error.Message)
	}
	if save {
		if response.Result != true {
			return errors.New("Локальный агент не подтвердил запись")
		}
		return nil
	}
	text, ok := response.Result.(string)
	if !ok {
		return errors.New("Локальный агент не вернул исходник")
	}
	return json.NewEncoder(output).Encode(text)
}

func decodeCodeEditJSON(raw []byte, output any) error {
	if len(raw) > codeEditJSONMax || !utf8.Valid(raw) {
		return errCodeEditFile
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(output); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errCodeEditFile
	}
	return nil
}

func codeEditPath(file string) (string, error) {
	file = filepath.ToSlash(file)
	if !filepath.IsLocal(file) || !utf8.ValidString(file) || len(file) > 4096 ||
		strings.ContainsAny(file, "\\:\x00\r\n") || !sources.MatchString(file) || exclude.MatchString(file) {
		return "", errCodeEditFile
	}
	for part := range strings.SplitSeq(file, "/") {
		switch strings.ToLower(part) {
		case "", ".", "..", ".ssh", ".aws", ".gnupg", ".sema-agent", ".codex", ".claude", ".agents", ".pi", ".config":
			return "", errCodeEditFile
		}
	}
	return file, nil
}

func editableCodeText(text string) bool {
	return len(text) <= codeEditLimit && utf8.ValidString(text) &&
		strings.IndexFunc(text, func(r rune) bool {
			return (r < 0x20 && r != '\t' && r != '\n' && r != '\r') || r == 0x7f
		}) < 0 && !keyHeader.MatchString(text) && !codeEditSecret.MatchString(text)
}

func editableRepo(home, path string) (repoProfile, error) {
	if !filepath.IsAbs(path) || len(path) > 4096 {
		return repoProfile{}, errCodeEditFile
	}
	p, err := repoProfileFor(home, path)
	canonical, canonicalErr := filepath.EvalSymlinks(path)
	if err != nil || canonicalErr != nil || canonical != p.Root || p.Root == string(filepath.Separator) {
		return repoProfile{}, errors.New("Редактировать можно из корня рабочего дерева Git")
	}
	return p, nil
}

func requireGitCodeFile(ctx context.Context, root, file string) error {
	cmd := exec.CommandContext(ctx, "git", "--literal-pathspecs", "-c", "core.fsmonitor=false",
		"-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", file)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	raw, err := cmd.Output()
	if err != nil {
		return errCodeEditFile
	}
	for name := range strings.SplitSeq(string(raw), "\x00") {
		if name == file {
			return nil
		}
	}
	return errCodeEditFile
}

func codeSourceParent(root *os.Root, file string) (*os.Root, string, error) {
	parent, name := root, filepath.Base(file)
	dir := filepath.Dir(file)
	if dir == "." {
		return parent, name, nil
	}
	for part := range strings.SplitSeq(dir, string(filepath.Separator)) {
		info, err := parent.Lstat(part)
		if err != nil || !info.IsDir() {
			if parent != root {
				parent.Close()
			}
			return nil, "", errCodeEditFile
		}
		next, err := parent.OpenRoot(part)
		if parent != root {
			parent.Close()
		}
		if err != nil {
			return nil, "", errCodeEditFile
		}
		actual, err := next.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			next.Close()
			return nil, "", errCodeEditFile
		}
		parent = next
	}
	return parent, name, nil
}

func readCodeForWrite(parent *os.Root, name string) (string, os.FileInfo, error) {
	before, err := parent.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0222 == 0 ||
		before.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || before.Size() > codeEditLimit {
		return "", nil, errCodeEditFile
	}
	// Открываем с правом записи, чтобы атомарная замена не обходила ACL файла.
	f, err := parent.OpenFile(name, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, errCodeEditFile
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(before, actual) {
		return "", nil, errCodeConflict
	}
	stat, ok := actual.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 || int(stat.Uid) != os.Geteuid() {
		return "", nil, errCodeEditFile
	}
	raw, err := io.ReadAll(io.LimitReader(f, codeEditLimit+1))
	after, statErr := f.Stat()
	if err != nil || statErr != nil || !editableCodeText(string(raw)) {
		return "", nil, errCodeEditFile
	}
	if !sameCodeEditVersion(actual, after) {
		return "", nil, errCodeConflict
	}
	return string(raw), actual, nil
}

func sameCodeEditRoot(root *os.Root, path string) bool {
	pinned, err := root.Stat(".")
	actual, pathErr := os.Lstat(path)
	return err == nil && pathErr == nil && os.SameFile(pinned, actual)
}

func sameCodeEditVersion(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() &&
		a.ModTime().Equal(b.ModTime())
}

func tempCodeEditFile(parent *os.Root) (*os.File, string, error) {
	name := ".sema-edit-" + rand.Text()
	f, err := parent.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	return f, name, err
}

func (d *studio) editCode(ctx context.Context, a codeEditArgs, save bool) (any, error) {
	file, err := codeEditPath(a.File)
	if err != nil {
		return nil, err
	}
	if save {
		if a.Original == nil || a.Content == nil || !editableCodeText(*a.Original) || !editableCodeText(*a.Content) {
			return nil, errCodeEditFile
		}
	} else if a.Original != nil || a.Content != nil {
		return nil, errCodeEditFile
	}
	home := filepath.Dir(d.dir)
	before, err := editableRepo(home, a.Root)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(before.Root)
	if err != nil {
		return nil, errCodeEditFile
	}
	defer root.Close()
	// Разрешение чтения или отключённый запрос чтения не дают права записи.
	if !d.allowContext(ctx, codeDeskClient, before.Root, codeWriteAction) {
		return nil, errors.New("Нет разрешения на редактирование этого рабочего дерева")
	}
	current, err := editableRepo(home, a.Root)
	if err != nil || current.Root != before.Root || current.Direct != before.Direct || current.Effective != before.Effective {
		return nil, errors.New("Назначение рабочего дерева изменилось. Запросите доступ заново")
	}
	d.codeEdits.Lock()
	defer d.codeEdits.Unlock()
	if ctx.Err() != nil {
		return nil, errors.New("Время запроса на редактирование истекло")
	}
	if err := requireGitCodeFile(ctx, current.Root, file); err != nil {
		return nil, err
	}
	if !sameCodeEditRoot(root, current.Root) {
		return nil, errCodeConflict
	}
	parent, name, err := codeSourceParent(root, file)
	if err != nil {
		return nil, err
	}
	if parent != root {
		defer parent.Close()
	}
	text, version, err := readCodeForWrite(parent, name)
	if err != nil {
		return nil, err
	}
	if save && text != *a.Original {
		return nil, errCodeConflict
	}
	// Проверяем возможность атомарной замены уже при открытии редактора.
	f, temp, err := tempCodeEditFile(parent)
	if err != nil {
		return nil, errors.New("Нет разрешения создать файл в папке исходника")
	}
	defer parent.Remove(temp)
	defer f.Close()
	if !save {
		return text, nil
	}
	if text == *a.Content {
		return true, nil
	}
	if err := writeCodeEditFile(f, version, *a.Content); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, errors.New("Не удалось завершить запись новой версии файла")
	}
	return commitCodeEdit(ctx, home, current, root, parent, file, name, temp, text, version)
}

func writeCodeEditFile(f *os.File, version os.FileInfo, content string) error {
	info, err := f.Stat()
	if err != nil {
		return errors.New("Не удалось подтвердить права новой версии")
	}
	group := version.Sys().(*syscall.Stat_t).Gid
	if info.Sys().(*syscall.Stat_t).Gid != group && f.Chown(-1, int(group)) != nil {
		return errors.New("Не удалось сохранить группу исходного файла")
	}
	if _, err := f.WriteString(content); err != nil {
		return errors.New("Не удалось записать новую версию файла")
	}
	if err := f.Chmod(version.Mode().Perm()); err != nil {
		return errors.New("Не удалось сохранить режим исходного файла")
	}
	if err := f.Sync(); err != nil {
		return errors.New("Не удалось сохранить новую версию на диск")
	}
	return nil
}

func commitCodeEdit(ctx context.Context, home string, profile repoProfile, root, parent *os.Root,
	file, name, temp, original string, version os.FileInfo) (any, error) {
	if ctx.Err() != nil {
		return nil, errCodeConflict
	}
	current, err := editableRepo(home, profile.Root)
	if err != nil || current.Root != profile.Root || current.Direct != profile.Direct || current.Effective != profile.Effective {
		return nil, errCodeConflict
	}
	if !sameCodeEditRoot(root, profile.Root) {
		return nil, errCodeConflict
	}
	now, _, err := codeSourceParent(root, file)
	if err != nil {
		return nil, errCodeConflict
	}
	if now != root {
		defer now.Close()
	}
	a, err := parent.Stat(".")
	b, currentErr := now.Stat(".")
	if err != nil || currentErr != nil || !os.SameFile(a, b) {
		return nil, errCodeConflict
	}
	text, actual, err := readCodeForWrite(parent, name)
	if err != nil || text != original || !sameCodeEditVersion(version, actual) {
		return nil, errCodeConflict
	}
	if err := parent.Rename(temp, name); err != nil {
		return nil, errors.New("Не удалось атомарно заменить исходный файл")
	}
	return true, nil
}
