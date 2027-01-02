package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func codeTestRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	codeTestGit(t, dir, "init", "-q")
	return dir
}

func codeTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func codeTestWrite(t *testing.T, root, rel, data string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCodeProfilePinsGitRootAndKeepsSiblingRoute(t *testing.T) {
	home := t.TempDir()
	root := codeTestRepo(t, filepath.Join(t.TempDir(), "project"))
	sibling := codeTestRepo(t, filepath.Join(filepath.Dir(root), "project2"))
	codeTestWrite(t, filepath.Dir(root), "CLAUDE.md", "workspace")
	codeTestWrite(t, root, "pkg/main.go", "package client")
	main := semas.Sema{ID: semalink.Identity{Name: "primary-agent", Root: "primary-root", Cert: "primary-cert", Key: "primary-key"}}
	saved := semas.Sema{Key: "remote", ID: semalink.Identity{Name: "remote-agent", Root: "remote-root", Cert: "remote-cert", Key: "remote-key"}}
	for dir, s := range map[string]semas.Sema{home: main, filepath.Join(home, "semas", saved.Key): saved} {
		if err := semalink.Save(dir, s.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := semas.SetFolder(home, filepath.Dir(root), saved.Key); err != nil {
		t.Fatal(err)
	}
	prev := codeHome
	codeHome = home
	t.Cleanup(func() { codeHome = prev })

	deep := filepath.Join(root, "pkg")
	p, err := repoProfileFor(home, deep)
	if err != nil || p.Root != root || p.Direct != "" || p.Effective != saved.Key {
		t.Fatalf("inherited profile from nested path: %+v, %v", p, err)
	}
	if got := WorkRoot(deep); got != filepath.Dir(root) {
		t.Fatalf("unassigned repo did not inherit umbrella root: %q", got)
	}
	key := profileID(main)
	p, err = setRepoProfile(home, root, "", key)
	if err != nil || p.Direct != key || p.Effective != key {
		t.Fatalf("explicit main profile was not pinned: %+v, %v", p, err)
	}
	if got := WorkRoot(deep); got != root {
		t.Fatalf("explicit repository route resolved under umbrella: %q", got)
	}
	for _, tc := range []struct{ root, expected, next string }{
		{root, "", noCodeMemory},
		{root, key, profileID(semas.Sema{ID: semalink.Identity{Root: "other", Cert: main.ID.Cert}})},
		{deep, key, noCodeMemory},
	} {
		if _, err := setRepoProfile(home, tc.root, tc.expected, tc.next); err == nil {
			t.Fatalf("accepted stale, wrong, or non-root profile %+v", tc)
		}
	}
	folders, err := semas.ReadFolders(home)
	if err != nil || folders[root] != key || semas.Route(folders, sibling) != saved.Key {
		t.Fatalf("route leaked to sibling or changed on rejection: %+v, %v", folders, err)
	}
	p, err = setRepoProfile(home, root, key, "")
	if err != nil || p.Direct != "" || p.Effective != saved.Key {
		t.Fatalf("restoring inheritance: %+v, %v", p, err)
	}
}

func TestCodeProfileMissingWrongAndDisabledNeverFallback(t *testing.T) {
	f := newFleet(t.TempDir(), "")
	root := codeTestRepo(t, t.TempDir())
	pinned := semas.Sema{Key: "remote", ID: semalink.Identity{Root: "remote-root", Cert: "remote-cert"}}
	wrongRoot := pinned
	wrongRoot.ID.Root = "other-root"
	wrongCert := pinned
	wrongCert.ID.Cert = "other-cert"
	main := semas.Sema{ID: semalink.Identity{Root: "primary-root", Cert: "primary-cert"}}
	f.wires[""] = &wire{s: main, conn: semalink.New(main.ID, "", nil, "resident", "test", nil)}
	memoryCall := func() error {
		_, err := f.Call(context.Background(), "memory.recall", map[string]any{"path": root})
		return err
	}
	if err := semas.SetFolder(f.home, root, profileID(pinned)); err != nil {
		t.Fatal(err)
	}
	for _, w := range []semas.Sema{wrongRoot, wrongCert} {
		f.wires[pinned.Key] = &wire{s: w, conn: semalink.New(w.ID, "", nil, "resident", "test", nil)}
		if err := memoryCall(); err == nil || errors.Is(err, semalink.ErrNoLink) {
			t.Fatalf("wrong identity reached a wire: %v", err)
		}
	}
	delete(f.wires, pinned.Key)
	if err := memoryCall(); err == nil || errors.Is(err, semalink.ErrNoLink) {
		t.Fatalf("missing pinned identity fell through to primary: %v", err)
	}

	// Re-enrollment under a renamed display label does not change the pin.
	pinned.Key = "remote-renamed"
	f.wires[pinned.Key] = &wire{s: pinned, conn: semalink.New(pinned.ID, "", nil, "resident", "test", nil)}
	if err := memoryCall(); err == nil || !errors.Is(err, semalink.ErrNoLink) || !strings.Contains(err.Error(), pinned.Key) {
		t.Fatalf("offline pinned identity was not selected: %v", err)
	}
	f.wires["duplicate"] = f.wires[pinned.Key]
	if err := memoryCall(); err == nil || errors.Is(err, semalink.ErrNoLink) {
		t.Fatalf("ambiguous identity reached a wire: %v", err)
	}
	delete(f.wires, "duplicate")

	if err := semas.SetFolder(f.home, root, noCodeMemory); err != nil {
		t.Fatal(err)
	}
	if err := memoryCall(); err == nil || errors.Is(err, semalink.ErrNoLink) {
		t.Fatalf("disabled memory fell through to a wire: %v", err)
	}
}

func TestCodeProfileSymlinkCannotBypassPin(t *testing.T) {
	f := newFleet(t.TempDir(), "")
	root := codeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	alias := filepath.Join(filepath.Dir(root), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if err := semas.SetFolder(f.home, root, noCodeMemory); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, filepath.Join(alias, "new", "main.go")} {
		got, err := f.Route(map[string]any{"path": path})
		if err != nil || got != noCodeMemory {
			t.Fatalf("same repository gets different memory policy through symlink: %q, %v", got, err)
		}
	}
	remote := semas.Sema{ID: semalink.Identity{Root: "other", Cert: "other"}}
	if err := semas.SetFolder(f.home, alias, profileID(remote)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Route(map[string]any{"path": alias}); err == nil {
		t.Fatal("conflicting lexical and canonical pins did not fail closed")
	}
}

func TestNewGitWorkspaceLocalByDefault(t *testing.T) {
	home := t.TempDir()
	root := codeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	p, err := repoProfileFor(home, root)
	if err != nil || p.Direct != "" || p.Effective != noCodeMemory {
		t.Fatalf("default: %v %v", p, err)
	}
	f := &fleet{home: home}
	for _, path := range []string{root, filepath.Join(root, "new", "future.go")} {
		got, e := f.Route(map[string]any{"path": path})
		if e != nil || got != noCodeMemory {
			t.Fatalf("route: %q %v", got, e)
		}
	}
}

func TestLocalFirstUmbrella(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "local-first"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	f := &fleet{home: home}
	for _, path := range []string{"", t.TempDir()} {
		got, e := f.Route(map[string]any{"path": path})
		if e != nil || got != noCodeMemory {
			t.Fatalf("route: %q %v", got, e)
		}
	}
}
