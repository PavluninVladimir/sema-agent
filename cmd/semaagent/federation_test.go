package main

import (
	"context"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFederationRelayProcess(t *testing.T) {
	home := os.Getenv("SEMA_FED_TEST_HOME")
	if home == "" {
		t.Skip("запускается серверным стендом")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := newFleet(home, "")
	f.build = func(s semas.Sema) *semalink.Conn {
		c := semalink.New(s.ID, s.Link, []string{"обмен"}, "житель", "test", nil)
		f.enableFederation(c, s.ID.Root)
		return c
	}
	f.Sync()
	if len(f.wires) != 3 {
		t.Fatal("нет трёх подключений")
	}
	for _, w := range f.wires {
		for !w.conn.Live() {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "connected"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		if _, err := os.Stat(filepath.Join(home, "stop")); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(ctx.Err())
}
