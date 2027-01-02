package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCodeMapUsesGitFilesAndOnlyUnambiguousLexicalEdges(t *testing.T) {
	root := codeTestRepo(t, t.TempDir())
	codeTestWrite(t, root, ".gitignore", "ignored/\n")
	codeTestWrite(t, root, "app.go", "package sample\nfunc Source() { Target(); Twin(); Ignored() }\nfunc Lone() {}\n")
	codeTestWrite(t, root, "targets.go", "package sample\nfunc Target() {}\nfunc Twin() {}\n")
	codeTestWrite(t, root, "untracked.go", "package sample\nfunc Twin() {}\n")
	codeTestWrite(t, root, "ignored/source.go", "package sample\nfunc Ignored() {}\n")
	codeTestWrite(t, root, "vendor/stuff.go", "package sample\nfunc Vendor() {}\n")
	codeTestWrite(t, root, "private_key/token.go", "package sample\nfunc Hidden() {}\n")
	codeTestWrite(t, root, "asset.txt", "func Unsupported() {}\n")
	codeTestWrite(t, root, "README.md", "# Outside the symbol list\n")
	codeTestGit(t, root, "add", "--", "app.go", "targets.go", "vendor/stuff.go", "private_key/token.go")

	raw, err := projectCode(repoProfile{Root: root}, "")
	if err != nil {
		t.Fatal(err)
	}
	graph, ok := raw.(codeMap)
	if !ok {
		t.Fatalf("graph is %T", raw)
	}
	files := slices.Clone(graph.Files)
	slices.Sort(files)
	if want := []string{"README.md", "app.go", "targets.go", "untracked.go"}; !slices.Equal(files, want) {
		t.Fatalf("graph files = %v, want %v", files, want)
	}

	var source *codeSymbol
	twins := 0
	for i, n := range graph.Nodes {
		switch n.Name {
		case "Source":
			source = &graph.Nodes[i]
		case "Twin":
			twins++
		}
	}
	if source == nil || source.File != "app.go" || source.Line != 2 || twins != 2 {
		t.Fatalf("unexpected symbol locations: %+v", graph.Nodes)
	}
	if len(source.Out) != 1 {
		t.Fatalf("source edges = %v, want only Target", source.Out)
	}
	edge := source.Out[0]
	if edge < 0 || edge >= len(graph.Nodes) || graph.Nodes[edge].Name != "Target" {
		t.Fatalf("source outbound edge %d is not Target", edge)
	}
}

func TestCodeSourceReadRequiresAllowedGitFileAndSafeContent(t *testing.T) {
	root := codeTestRepo(t, t.TempDir())
	p := repoProfile{Root: root}
	codeTestWrite(t, root, "read.go", "package sample\n")
	codeTestWrite(t, root, ".gitignore", "ignored.go\n")
	codeTestWrite(t, root, "ignored.go", "package nope\n")
	codeTestWrite(t, root, ".env.go", "package nope\n")
	codeTestWrite(t, root, "binary.go", "\xff")
	codeTestWrite(t, root, "pem.go", "-----BEGIN TEST "+"PRIVATE KEY-----\n")
	codeTestWrite(t, root, "large.go", strings.Repeat("x", (512<<10)+1))
	if err := os.Symlink("read.go", filepath.Join(root, "alias.go")); err != nil {
		t.Fatal(err)
	}
	raw, err := projectCode(p, "read.go")
	if err != nil || raw != "package sample\n" {
		t.Fatalf("source = %v, %v", raw, err)
	}
	for _, file := range []string{"ignored.go", ".env.go", "binary.go", "pem.go", "large.go", "alias.go",
		"missing.go", "../read.go", filepath.Join(root, "read.go")} {
		if leaked, err := projectCode(p, file); err == nil {
			t.Errorf("restricted file %s was readable (%T)", file, leaked)
		}
	}
}

func TestCodeSourceDoesNotFollowExcludedParentSymlink(t *testing.T) {
	root := codeTestRepo(t, t.TempDir())
	p := repoProfile{Root: root}
	codeTestWrite(t, root, "src/code.go", "package sample\n")
	codeTestGit(t, root, "add", "--", "src/code.go")
	if err := os.Rename(filepath.Join(root, "src"), filepath.Join(root, "private_key")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private_key", filepath.Join(root, "src")); err != nil {
		t.Fatal(err)
	}
	if _, err := projectCode(p, "src/code.go"); err == nil {
		t.Fatal("reading a tracked path followed a parent symlink into an excluded directory")
	}
}
