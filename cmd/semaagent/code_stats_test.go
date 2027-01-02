package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/lsp"
)

func TestSymbolReadStatisticsUseDeliveredMCPText(t *testing.T) {
	home := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", root, "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "sample.go")
	source := "package demo\n\nfunc Value() int { return 7 }\n\n// unique padding must never appear in the statistics\n"
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	tags := filepath.Join(home, "ctags")
	if err := os.WriteFile(tags, []byte("#!/bin/sh\nprintf 'Value\\tsample.go\\t3;\\\"\\tline:3\\tkind:function\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	pool := lsp.NewPool(&lsp.Registry{}, 1, time.Minute)
	defer pool.Close()
	pool.SetTools(lsp.Tools{Ctags: []string{tags}})
	d := newStudio(home, nil)
	cfg := defaults()
	cfg.Root, cfg.Embedding, cfg.Ask = root, "", false
	if err := d.save("settings.json", cfg); err != nil {
		t.Fatal(err)
	}
	s := &server{codeStatsFile: codeStatsPath(home), dev: d}
	s.tools = append(tools(pool, s), d.readTools()...)
	d.guard(s.tools)
	call := func(tool string, args map[string]string) string {
		t.Helper()
		params, _ := json.Marshal(map[string]any{"name": tool, "arguments": args})
		req, _ := json.Marshal(request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "tools/call", Params: params})
		var out bytes.Buffer
		s.serveStdio(bytes.NewReader(req), &out)
		var reply struct {
			Result struct {
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal(out.Bytes(), &reply); err != nil || len(reply.Result.Content) != 1 {
			t.Fatalf("bad MCP response: %s (%v)", out.String(), err)
		}
		return reply.Result.Content[0].Text
	}
	contextText := call("context", map[string]string{"path": file, "name": "Value"})
	sliceText := call("code_slice", map[string]string{"path": root, "file": "sample.go", "symbol": "Value"})
	call("context", map[string]string{"path": file, "name": "Missing"})
	call("code_slice", map[string]string{"path": root, "file": "sample.go", "symbol": "Missing"})
	got, err := readCodeStats(home, root)
	want := codeReadStats{Reads: 2, Compared: 2, FullBytes: int64(2 * len(source)), SentBytes: int64(len(contextText) + len(sliceText))}
	if err != nil || got != want {
		t.Fatalf("stats = %+v, %v; want %+v (%q, %q)", got, err, want, contextText, sliceText)
	}
	cfg.Ask = true
	if err := d.save("settings.json", cfg); err != nil {
		t.Fatal(err)
	}
	call("code_slice", map[string]string{"path": root, "file": "sample.go", "symbol": "Value"})
	if after, err := readCodeStats(home, file); err != nil || after != want {
		t.Fatalf("denial changed stats: %+v, %v", after, err)
	}
	raw, err := os.ReadFile(codeStatsPath(home))
	if err != nil || strings.Contains(string(raw), root) || strings.Contains(string(raw), "unique padding") {
		t.Fatalf("statistics contain identifying data: %s (%v)", raw, err)
	}
}

type failedCodeResponseWriter struct{}

func (failedCodeResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("connection closed")
}

func TestCodeStatsIgnoreUndeliveredResponses(t *testing.T) {
	s := &server{codeStatsFile: codeStatsPath(t.TempDir())}
	resp := &response{Result: "failure", sentBytes: 7, codeRead: &codeMeasurement{path: "."}}
	if err := s.writeResponse(json.NewEncoder(failedCodeResponseWriter{}), resp); err == nil {
		t.Fatal("expected write error")
	}
	if _, err := os.Stat(s.codeStatsFile); !os.IsNotExist(err) {
		t.Fatalf("statistics created for failed write: %v", err)
	}
}

func TestCodeStatsConcurrentWritesPreserveCounters(t *testing.T) {
	path := codeStatsPath(t.TempDir())
	repo := "/fixture/project"
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if err := addCodeStats(path, repo, codeMeasurement{size: 35, compared: true}, 11); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	entries, err := loadCodeStats(path)
	want := codeReadStats{Reads: 8, Compared: 8, FullBytes: 280, SentBytes: 88}
	if got := entries[digest(repo)].codeReadStats; err != nil || got != want {
		t.Fatalf("concurrent counters = %+v, %v; want %+v", got, err, want)
	}
}
