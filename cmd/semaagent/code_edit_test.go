package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func codeEditFixture(t *testing.T) (string, string, *studio) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s (%v)", raw, err)
	}
	home := t.TempDir()
	d := newStudio(home, nil)
	d.ask = func(string) bool { return true }
	return root, home, d
}

func codeEditWrite(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func TestDeskCodeEditPreservesBytesModeAndChecksVersion(t *testing.T) {
	root, _, d := codeEditFixture(t)
	const original = "package project\r\n\r\n// α line  \r\n"
	const changed = "package project\n\n// новый текст"
	name := filepath.Join(root, "sample.go")
	codeEditWrite(t, name, original, 0750)
	args := codeEditArgs{Root: root, File: "sample.go"}
	d.ask = func(prompt string) bool {
		return strings.Contains(prompt, codeWriteAction) && strings.Contains(prompt, root)
	}
	if out, err := d.editCode(t.Context(), args, false); err != nil || out != original {
		t.Fatalf("open got %q with %v", out, err)
	}
	args.Original, args.Content = new(original), new(changed)
	if out, err := d.editCode(t.Context(), args, true); err != nil || out != true {
		t.Fatalf("save failed: %v %v", out, err)
	}
	info, err := os.Stat(name)
	if err != nil || info.Mode().Perm() != 0750 {
		t.Fatalf("mode lost: %v %v", info, err)
	}
	if _, err := d.editCode(t.Context(), args, true); !errors.Is(err, errCodeConflict) {
		t.Fatalf("accepted stale version: %v", err)
	}
	raw, err := os.ReadFile(name)
	if err != nil || string(raw) != changed {
		t.Fatalf("bytes lost: %q %v", raw, err)
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 2 {
		t.Fatalf("temporary files left behind: %v %v", files, err)
	}
}

func TestDeskCodeEditRejectsPathsSecretsAndNoWriteGrant(t *testing.T) {
	root, _, d := codeEditFixture(t)
	outside := filepath.Join(t.TempDir(), "outside.go")
	codeEditWrite(t, outside, "outside", 0600)
	codeEditWrite(t, filepath.Join(root, "safe.go"), "package sample\n", 0600)
	codeEditWrite(t, filepath.Join(root, "readonly.go"), "package sample\n", 0400)
	codeEditWrite(t, filepath.Join(root, "binary.go"), "abc\x00def", 0600)
	codeEditWrite(t, filepath.Join(root, "key.go"), "-----BEGIN PRIVATE KEY-----\n", 0600)
	codeEditWrite(t, filepath.Join(root, ".env.go"), "test", 0600)
	codeEditWrite(t, filepath.Join(root, "credentials.go"), "test", 0600)
	codeEditWrite(t, filepath.Join(root, ".gitignore"), "ignored.go\n", 0600)
	codeEditWrite(t, filepath.Join(root, "ignored.go"), "test", 0600)
	codeEditWrite(t, filepath.Join(root, ".git", "hidden.go"), "test", 0600)
	for name, target := range map[string]string{
		"outside.go": outside, "inside.go": "safe.go", "dirlink": filepath.Dir(outside),
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(outside, filepath.Join(root, "hard.go")); err != nil {
		t.Fatal(err)
	}
	bad := []string{"../outside.go", "nested/../safe.go", "./safe.go", outside, "outside.go", "inside.go", "dirlink/outside.go",
		"hard.go", "readonly.go", "binary.go", "key.go", ".env.go", "credentials.go", "ignored.go", ".git/hidden.go"}
	for _, file := range bad {
		t.Run(file, func(t *testing.T) {
			args := codeEditArgs{Root: root, File: file}
			if value, err := d.editCode(t.Context(), args, false); err == nil || value != nil {
				t.Fatal("opened forbidden source")
			}
			args.Original, args.Content = new("outside"), new("changed")
			if value, err := d.editCode(t.Context(), args, true); err == nil || value != nil {
				t.Fatal("wrote forbidden source")
			}
		})
	}
	args := codeEditArgs{Root: root, File: "safe.go"}
	d.ask = func(string) bool { return false }
	if value, err := d.editCode(t.Context(), args, false); err == nil || value != nil {
		t.Fatal("read without write permission")
	}
	value, err := os.ReadFile(outside)
	if err != nil || string(value) != "outside" {
		t.Fatal("outside file changed")
	}
}

func TestDeskCodeEditRejectsChangedProfileAndSecretContent(t *testing.T) {
	root, home, d := codeEditFixture(t)
	const file, text = "sample.go", "package sample"
	codeEditWrite(t, filepath.Join(root, file), text, 0600)
	args := codeEditArgs{Root: root, File: file}
	d.ask = func(string) bool {
		if err := semas.SetFolder(home, root, "code1:changed"); err != nil {
			t.Fatal(err)
		}
		return true
	}
	if value, err := d.editCode(t.Context(), args, false); err == nil || value != nil {
		t.Fatal("read source after profile changed")
	}
	d.ask = func(string) bool { return true }
	args.Original, args.Content = new(text), new("-----BEGIN PRIVATE KEY-----")
	if value, err := d.editCode(t.Context(), args, true); err == nil || value != nil {
		t.Fatal("wrote private key")
	}
}

func TestDeskCodeEditLocalCLIContract(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	root, _, _ := codeEditFixture(t)
	d := newStudio(dir, nil)
	d.ask = func(string) bool { return true }
	listener, err := net.Listen("unix", socketPath(dir))
	if err != nil {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	defer listener.Close()
	const original = "fn sample() { /* \"α\" */ }\n"
	file := "code.rs"
	codeEditWrite(t, filepath.Join(root, file), original, 0600)
	srv := &server{dev: d}
	req := request{Method: codeEditMethod, Params: json.RawMessage(`{"root":"/","file":"code.rs"}`)}
	if response := srv.handle(req, &session{client: "MCP"}); response.Error == nil {
		t.Fatal("stdio client allowed to edit")
	}
	go srv.serveLocal(listener)
	var out bytes.Buffer
	if err := codeEditCLI(dir, root, file, false, nil, &out); err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(out.Bytes(), &text); err != nil || text != original {
		t.Fatalf("CLI returned %q, err=%v", out.String(), err)
	}
	out.Reset()
	payload, _ := json.Marshal(map[string]string{"original": original, "content": ""})
	if err := codeEditCLI(dir, root, file, true, bytes.NewReader(payload), &out); err != nil || out.Len() != 0 {
		t.Fatalf("CLI save stdout=%q, err=%v", out.String(), err)
	}
	info, err := os.Stat(filepath.Join(root, file))
	if err != nil || info.Size() != 0 {
		t.Fatal("empty edit did not save")
	}
	if err := codeEditCLI(dir, root, file, true, strings.NewReader(`{"original":""}`), &out); err == nil {
		t.Fatal("accepted missing content")
	}
}

func TestDeskCodeEditCommitRefusesChangeAfterPreparingTemporaryFile(t *testing.T) {
	rootDir, home, _ := codeEditFixture(t)
	path := filepath.Join(rootDir, "source.go")
	codeEditWrite(t, path, "before", 0600)
	profile, err := editableRepo(home, rootDir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	original, version, err := readCodeForWrite(root, "source.go")
	if err != nil {
		t.Fatal(err)
	}
	f, temp, err := tempCodeEditFile(root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Remove(temp)
	if err := writeCodeEditFile(f, version, "mine"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	codeEditWrite(t, path, "theirs", 0600)
	if _, err := commitCodeEdit(context.Background(), home, profile, root, root, "source.go", "source.go", temp, original, version); !errors.Is(err, errCodeConflict) {
		t.Fatalf("commit failed to detect writer: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "theirs" {
		t.Fatal("editor overwrote another writer")
	}
}
