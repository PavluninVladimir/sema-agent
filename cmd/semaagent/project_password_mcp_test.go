package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectPasswordMCPUsesTrustedConfigAndProcessDirectory(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "Fixture.app", "Contents", "MacOS", "sema-desk")
	if err := os.MkdirAll(filepath.Dir(app), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(cwd, "reached-app")
	script := `#!/bin/sh
[ "$1" = "--mcp" ] && [ "$2" = "test-space" ] || exit 1
request=$(cat)
case "$request" in
  *'"name":"desk_open","arguments":{"view":"project-password"}'*) ;;
  *) exit 2 ;;
esac
[ ! -e reached-app ] || exit 3
printf 'local session reached\n' > reached-app
printf '{"id":2,"result":{"isError":false,"content":[{"text":"opaque fixture reply"}]}}\n'
`
	if err := os.WriteFile(app, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(deskMCPConfig{Application: app, Space: "test-space"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, projectPasswordConfig)
	if err := os.WriteFile(cfg, settings, 0600); err != nil {
		t.Fatal(err)
	}
	srv := &server{dev: newStudio(home, nil), tools: []tool{projectPasswordTool()}}
	t.Chdir(cwd)
	for _, client := range []string{"Codex", "pi"} {
		sess := &session{executor: client, turn: "fixture", deskMCPDir: cwd}
		text := call(t, srvWith(srv, sess), projectPasswordToolName, map[string]any{"project": "forbidden"})
		if !strings.Contains(text, "не принимает аргументы") {
			t.Fatal("model-supplied project was not rejected")
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatal("application ran on invalid arguments")
		}
		var output bytes.Buffer
		input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"` + client + `"}}}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"project_password_create","arguments":{}}}
`
		srv.serveStdio(strings.NewReader(input), &output)
		text = output.String()
		if !strings.Contains(text, `"name":"project_password_create"`) {
			t.Fatal("tool was not advertised over stdio")
		}
		if !strings.Contains(text, "Подтвердите") || strings.Contains(text, "opaque") {
			t.Fatal("application response was not reduced to safe text")
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal("application was not launched in the MCP directory")
		}
	}
	withoutDirectory := &session{executor: "Codex", turn: "fixture"}
	if got := call(t, srvWith(srv, withoutDirectory), projectPasswordToolName, nil); !strings.Contains(got, "локальный сеанс MCP") {
		t.Fatal("socket without working directory must not route the request")
	}
	menu := filepath.Join(root, "Fixture.app", "Contents", "MacOS", "SemaDesk")
	if err := os.Rename(app, menu); err != nil {
		t.Fatal(err)
	}
	wrongExecutable, err := json.Marshal(deskMCPConfig{Application: menu, Space: "test-space"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, wrongExecutable, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readDeskMCPConfig(home); err == nil {
		t.Fatal("menu executable was accepted as the main application")
	}
	if err := os.Rename(menu, app); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, settings, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readDeskMCPConfig(home); err == nil {
		t.Fatal("non-private owner configuration was accepted")
	}
}
