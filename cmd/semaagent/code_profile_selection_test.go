package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

func TestCodeProfileSelectionTenStationsAndMissingPrimary(t *testing.T) {
	f, local := defaultMemoryTestFleet(t)
	remote := make([]semas.Sema, 10)
	ids := make([]string, len(remote))
	for i := range remote {
		name := fmt.Sprintf("server-%02d", i)
		remote[i] = semas.Sema{Key: name, ID: semalink.Identity{
			Name: name, Root: name + "-root", Cert: name + "-cert", Key: name + "-key",
		}}
		if err := semalink.Save(filepath.Join(f.home, "semas", name), remote[i].ID); err != nil {
			t.Fatal(err)
		}
		ids[i] = profileID(remote[i])
	}
	// The first checked profile is not the primary unless it is sent first.
	ids[0], ids[8] = ids[8], ids[0]
	request, err := semas.CodeProfileRoute(ids)
	if err != nil {
		t.Fatal(err)
	}
	folder := codeTestRepo(t, t.TempDir())
	p, err := setRepoProfile(f.home, folder, "", request)
	if err != nil || !reflect.DeepEqual(p.DirectProfiles, ids) || !reflect.DeepEqual(p.EffectiveProfiles, ids) {
		t.Fatalf("выбор потерял подключения или мастера: %v %v", p.DirectProfiles, err)
	}
	key, _, err := f.memoryRoute(folder, "Codex")
	if err != nil || key != request {
		t.Fatalf("локальная память по умолчанию подменила явное назначение: %v %v", key, err)
	}
	source := remote[8]
	f.wires[local.Key] = &wire{s: local, conn: semalink.New(local.ID, "", nil, "resident", "test", nil)}
	for _, replica := range []semas.Sema{remote[0], remote[9]} {
		f.wires[replica.Key] = &wire{s: replica, conn: semalink.New(replica.ID, "", nil, "resident", "test", nil)}
	}
	args := map[string]any{"path": folder, "client": "Codex"}
	if _, err := f.Call(context.Background(), "память.memory_recall", args); err == nil || errors.Is(err, semalink.ErrNoLink) {
		t.Fatalf("запрос ушёл через другой профиль при отсутствии мастера: %v", err)
	}
	f.wires[source.Key] = &wire{s: source, conn: semalink.New(source.ID, "", nil, "resident", "test", nil)}
	if _, err := f.Call(context.Background(), "память.memory_recall", args); !errors.Is(err, semalink.ErrNoLink) {
		t.Fatalf("явный мастер не выбран: %v", err)
	}
	metadata, err := f.codeMemoryFoldersFor(source)
	if err != nil || len(metadata.Folders) != 1 || metadata.Folders[0].PathDigest != digest(folder) ||
		len(metadata.Folders[0].Peers) != 9 || !metadata.Folders[0].Restricted {
		t.Fatalf("главный не получил выбранных получателей: %+v %v", metadata, err)
	}
	for _, other := range []semas.Sema{local, remote[0]} {
		metadata, err := f.codeMemoryFoldersFor(other)
		if err != nil || len(metadata.Folders) != 0 {
			t.Fatalf("источник получил чужое назначение: %v %v", other.Key, err)
		}
	}
	ids[0], ids[1] = ids[1], ids[0]
	next, err := semas.CodeProfileRoute(ids)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setRepoProfile(f.home, folder, request, next); err != nil {
		t.Fatal(err)
	}
	metadata, err = f.codeMemoryFoldersFor(source)
	if err != nil || len(metadata.Folders) != 0 {
		t.Fatalf("прежний источник сохранил маршрут: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(f.home, "semas", remote[9].Key)); err != nil {
		t.Fatal(err)
	}
	newSource, _ := uniqueProfileStation(ids[0], remote)
	metadata, err = f.codeMemoryFoldersFor(newSource)
	if err != nil || len(metadata.Folders) != 1 || len(metadata.Folders[0].Peers) != 8 {
		t.Fatalf("удалённый из каталога получатель остался: %v", err)
	}
	if _, err := semas.CodeProfileRoute([]string{ids[0], noCodeMemory}); err == nil {
		t.Fatal("режим отключения попал в новый набор")
	}
	if _, err := validateCodeProfileSelection(remote, next+","+ids[0]); err == nil || !strings.Contains(err.Error(), "список") {
		t.Fatalf("повторный профиль не отклонён: %v", err)
	}
}
