package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bulkFixture(t *testing.T, n int) (string, openSpecRequest) {
	t.Helper()
	home, repo := t.TempDir(), t.TempDir()
	dir := filepath.Join(repo, "openspec", "changes", "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&text, "- [ ] 1.%d Сделать пункт %d\n", i, i)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks.md"), []byte(text.String()), 0600); err != nil {
		t.Fatal(err)
	}
	r := openSpecRequest{Operation: "list", Profile: "test", Project: "tasks:personal@p", Repo: repo}
	res, err := runOpenSpec(home, r, "")
	if err != nil || len(res.Items) != n {
		t.Fatal(err, len(res.Items))
	}
	for _, x := range res.Items {
		r.Batch = append(r.Batch, approvalEntry{ID: x.ID, Revision: x.Revision, Task: "task-" + x.ID})
	}
	r.Operation = "check_batch"
	return home, r
}
func TestApprovalBatch(t *testing.T) {
	home, r := bulkFixture(t, 4)
	if _, err := runOpenSpec(home, r, "codex"); err == nil {
		t.Fatal("executor approval")
	}
	if v, err := runOpenSpec(home, r, ""); err != nil || len(v.Items) != 4 {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "openspec-queue.json")); !os.IsNotExist(err) {
		t.Fatal("check wrote queue")
	}
	r.Operation = "approve_batch"
	bad := r
	bad.Batch = append([]approvalEntry{r.Batch[0]}, r.Batch...)
	if _, err := runOpenSpec(home, bad, ""); err == nil {
		t.Fatal("duplicate")
	}
	other := r
	other.Profile = "another"
	other.Batch = r.Batch[:1]
	if _, err := runOpenSpec(home, other, ""); err != nil {
		t.Fatal(err)
	}
	r.Batch[1].Revision = "stale"
	r.Batch[2].Events = 1
	if v, err := runOpenSpec(home, r, ""); err != nil || len(v.Items) != 1 || v.Items[0].ID != r.Batch[3].ID || v.Items[0].Status != "queued" {
		t.Fatal(err, len(v.Items))
	}
	if v, err := runOpenSpec(home, r, ""); err != nil || len(v.Items) != 0 {
		t.Fatal("repeated", err)
	}
}
func TestApprovalBatchScale(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	home, r := bulkFixture(t, 966)
	entries := r.Batch
	start := time.Now()
	for i := 0; i < len(entries); i += 16 {
		r.Batch = entries[i:min(i+16, len(entries))]
		for _, op := range []string{"check_batch", "approve_batch"} {
			r.Operation = op
			v, err := runOpenSpec(home, r, "")
			if err != nil || len(v.Items) != len(r.Batch) {
				t.Fatal(i, err, len(v.Items))
			}
		}
	}
	t.Log("966 cards in 61 groups", time.Since(start))
	r.Batch = nil
	r.Operation = "list"
	v, err := runOpenSpec(home, r, "")
	if err != nil || len(v.Items) != 966 {
		t.Fatal(err)
	}
	for _, x := range v.Items {
		if x.Status != "queued" || x.Task != "task-"+x.ID || len(x.History) != 1 {
			t.Fatal(x.ID)
		}
	}
}
