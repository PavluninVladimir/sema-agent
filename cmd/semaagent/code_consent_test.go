package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestCodeProjectConsentUsesActiveProfile(t *testing.T) {
	home := t.TempDir()
	d := newStudio(home, nil)
	cfg := defaults()
	cfg.Ask = true
	if err := d.save("settings.json", cfg); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", root, "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	const file = "file.go"
	if err := os.WriteFile(filepath.Join(root, file), []byte("package sample\n"), 0600); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(codeProjectArgs{Root: root, File: file})
	srv := &server{dev: d}
	req := request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: codeProjectMethod, Params: params}
	result := srv.handle(req, &session{})
	if result.Error == nil || result.Result != nil {
		t.Fatal("daemon read code without the helper")
	}
	p, err := repoProfileFor(home, root)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := readCodeProject(home, p, file); err == nil || out != nil {
		t.Fatal("CLI read code without the daemon")
	}
	d.ask = func(string) bool {
		if err := semas.SetFolder(home, root, "code1:changed"); err != nil {
			t.Fatal(err)
		}
		return true
	}
	result = srv.handle(req, &session{})
	if result.Error == nil || result.Result != nil {
		t.Fatal("daemon allowed a read in a profile changed during consent")
	}
	d.ask = func(string) bool { return true }
	result = srv.handle(req, &session{})
	if result.Error != nil || result.Result == nil {
		t.Fatalf("authorized read failed: %+v", result.Error)
	}
}
