package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type codeSymbol struct {
	Name, File string
	Line       int
	Out        []int
}
type codeMap struct {
	Git branchList
	repoProfile
	Files   []string
	Nodes   []codeSymbol
	Limited bool
}

func localSource(root *os.Root, file string) (string, error) {
	if !filepath.IsLocal(file) || !sources.MatchString(file) || exclude.MatchString(file) {
		return "", errors.New("файл исключён")
	}
	parent, name, err := codeSourceParent(root, filepath.Clean(file))
	if err != nil {
		return "", errors.New("папка исходника недоступна")
	}
	if parent != root {
		defer parent.Close()
	}
	info, err := parent.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512<<10 {
		return "", errors.New("файл недоступен или больше 512 КиБ")
	}
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return "", errors.New("исходный файл изменился")
	}
	raw, err := io.ReadAll(io.LimitReader(f, (512<<10)+1))
	if err != nil || len(raw) > 512<<10 || !utf8.Valid(raw) || keyHeader.Match(raw) {
		return "", errors.New("файл недоступен для просмотра")
	}
	return string(raw), nil
}

func projectCode(p repoProfile, file string) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := os.OpenRoot(p.Root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	list, err := exec.CommandContext(ctx, "git", "-C", p.Root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, errors.New("не удалось прочитать список файлов Git")
	}
	paths := strings.Split(string(list), "\x00")
	if file != "" {
		for _, path := range paths {
			if file == path {
				return localSource(root, path)
			}
		}
		return nil, errors.New("файл отсутствует в проекте")
	}
	out := codeMap{Git: readBranches(ctx, p.Root), repoProfile: p, Files: []string{}, Nodes: []codeSymbol{}}
	names := map[string]int{}
	refs := [][]string{}
	size := 0
	for _, path := range paths {
		if ctx.Err() != nil || size >= 64<<20 || len(out.Nodes) >= 60000 || len(out.Files) >= 15000 {
			out.Limited = true
			break
		}
		if path == "" || !utf8.ValidString(path) {
			continue
		}
		source, e := localSource(root, path)
		if e != nil {
			continue
		}
		out.Files = append(out.Files, path)
		size += len(source)
		if strings.HasSuffix(path, ".md") {
			continue
		}
		current := -1
		var seen map[string]bool
		for line, s := range strings.Split(source, "\n") {
			if m := declaration.FindStringSubmatch(s); m != nil {
				name := m[1]
				if len(name) > 160 {
					current = -1
					continue
				}
				if len(out.Nodes) >= 60000 {
					out.Limited = true
					break
				}
				current = len(out.Nodes)
				if _, ok := names[name]; ok {
					names[name] = -1
				} else {
					names[name] = current
				}
				out.Nodes = append(out.Nodes, codeSymbol{Name: name, File: path, Line: line + 1, Out: []int{}})
				refs = append(refs, nil)
				seen = map[string]bool{name: true}
			}
			if current < 0 || len(seen) >= 256 || strings.HasPrefix(strings.TrimSpace(s), "//") {
				continue
			}
			for _, word := range words.FindAllString(s, 256) {
				if len(word) < 3 || len(word) > 160 || seen[word] {
					continue
				}
				seen[word] = true
				refs[current] = append(refs[current], word)
			}
		}
	}
	for i, words := range refs {
		for _, w := range words {
			if j, ok := names[w]; ok && j >= 0 {
				out.Nodes[i].Out = append(out.Nodes[i].Out, j)
			}
		}
	}
	if len(out.Files) == 0 {
		return nil, fmt.Errorf("в проекте нет доступных исходников")
	}
	return out, nil
}
