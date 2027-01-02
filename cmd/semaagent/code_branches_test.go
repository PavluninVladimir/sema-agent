package main

import (
	"context"
	"strings"
	"testing"
)

func TestLocalBranchList(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	run := func(args ...string) {
		if _, e := gitAt(ctx, root, args...); e != nil {
			t.Fatal(e)
		}
	}
	run("init", "-b", "main")
	run("-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "test")
	run("branch", "task/one")
	run("update-ref", "refs/remotes/origin/main", "HEAD")
	run("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	b := readBranches(ctx, root)
	if b.Current != "main" || strings.Join(b.Local, ",") != "main,task/one" || strings.Join(b.Remote, ",") != "origin/main" {
		t.Fatal(b)
	}
	run("checkout", "--detach", "HEAD")
	if b = readBranches(ctx, root); b.Current != "" || b.Commit == "" {
		t.Fatal(b)
	}
}
