package main

import (
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStandaloneConsentUsesDaemon(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "sema-studio-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	panel := newStudio(home, nil)
	panel.menuSocket = socketPath(home)
	path := t.TempDir()
	if panel.allowContext(t.Context(), "Ревьюер", path, "Чтение кода") {
		t.Fatal("standalone panel authorized without the daemon")
	}
	listener, err := net.Listen("unix", panel.menuSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	daemon := newStudio(home, nil)
	var helperEnabled atomic.Bool
	daemon.ask = func(message string) bool {
		return helperEnabled.Load() && strings.Contains(message, "Панель разработки · Ревьюер")
	}
	srv := &server{dev: daemon}
	go srv.serveLocal(listener)
	if panel.allowContext(t.Context(), "Ревьюер", path, "Чтение кода") {
		t.Fatal("standalone panel authorized without the helper")
	}
	helperEnabled.Store(true)
	if !panel.allowContext(t.Context(), "Ревьюер", path, "Чтение кода") {
		t.Fatal("daemon did not authorize the standalone panel")
	}
	if panel.allowContext(t.Context(), "Другой", path, "Чтение кода") {
		t.Fatal("standalone permission was shared with another client")
	}
}
