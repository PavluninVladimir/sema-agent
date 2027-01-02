package main

import (
	"testing"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestDesktopFolderPublishRejectsOfflinePair(t *testing.T) {
	f := newFleet(t.TempDir(), "")
	menu := &desk.Desk{}
	const addr = "127.0.0.1:8766"
	f.wires["desktop"] = &wire{s: semas.Sema{Key: "desktop", Conf: semas.Conf{Link: addr, Addr: "http://" + addr}}}
	input := desktopFoldersInput{
		Link: addr, Folders: []desk.DesktopFolder{{Path: t.TempDir(), Name: "Проект"}},
	}
	if err := f.publishDesktopFolders(menu, input); err == nil {
		t.Fatal("каталог принят без подтверждённого провода")
	}
	if err := f.publishDesktopFolders(menu, desktopFoldersInput{}); err != nil {
		t.Fatalf("очистка каталога: %v", err)
	}
}
