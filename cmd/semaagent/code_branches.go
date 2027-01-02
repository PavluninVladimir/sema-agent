package main

import (
	"context"
	"strings"
)

type branchList struct {
	Current, Commit string
	Local, Remote   []string
	Limited         bool
}

func readBranches(ctx context.Context, root string) branchList {
	b := branchList{Local: []string{}, Remote: []string{}}
	if s, e := gitAt(ctx, root, "symbolic-ref", "--quiet", "--short", "HEAD"); e == nil {
		b.Current = strings.TrimSpace(s)
	} else if s, e := gitAt(ctx, root, "rev-parse", "--short", "HEAD"); e == nil {
		b.Commit = strings.TrimSpace(s)
	}
	refs, e := gitAt(ctx, root, "for-each-ref", "--count=1001", "--format=%(refname)%00%(symref)", "refs/heads/", "refs/remotes/")
	if e != nil {
		b.Limited = true
		return b
	}
	for i, s := range strings.Split(strings.TrimSpace(refs), "\n") {
		if i == 1000 {
			b.Limited = true
			break
		}
		ref, sym, ok := strings.Cut(s, "\x00")
		if !ok || sym != "" {
			continue
		}
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			b.Local = append(b.Local, name)
		}
		if name, ok := strings.CutPrefix(ref, "refs/remotes/"); ok {
			b.Remote = append(b.Remote, name)
		}
	}
	return b
}
