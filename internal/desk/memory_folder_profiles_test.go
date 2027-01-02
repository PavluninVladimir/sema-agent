package desk

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestFolderProfilesCapabilityAndVersionedCommand(t *testing.T) {
	d := New(t.TempDir(), nil, nil)
	snapshot := func() bool {
		t.Helper()
		raw, err := json.Marshal(d.state)
		if err != nil {
			t.Fatal(err)
		}
		var state map[string]any
		if err := json.Unmarshal(raw, &state); err != nil {
			t.Fatal(err)
		}
		return state["memory_folder_profiles"] == true
	}

	type change struct {
		path, route string
		history     *bool
	}
	changes := make(chan change, 8)
	legacy := func(path, route string) error {
		changes <- change{path: path, route: route}
		return nil
	}
	d.SetActions(Actions{Folder: legacy})
	if snapshot() {
		t.Fatal("snapshot advertises a missing handler")
	}
	d.SetActions(Actions{
		Folder: legacy,
		FolderHistory: func(path, route string, history *bool) error {
			changes <- change{path: path, route: route, history: history}
			return nil
		},
	})
	if !snapshot() {
		t.Fatal("snapshot omits the installed handler")
	}

	id := "code1:" + strings.Repeat("a", 64)
	newFields := `"путь":"/repo","профили":["` + id + `"],"импорт_истории":true`
	d.fromHelper([]byte(`{"вид":"папка",` + newFields + `}`))
	d.fromHelper([]byte(`{"вид":"папка","путь":"/repo"}`))
	d.fromHelper([]byte(`{"вид":"профили папки","путь":"/repo","сёма":""}`))
	d.fromHelper([]byte(`{"вид":"профили папки",` + newFields + `}`))
	select {
	case got := <-changes:
		if got.path != "/repo" || got.route != id || got.history == nil || !*got.history {
			t.Fatalf("new command did not reach the new handler: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("new command did not reach a handler")
	}

	d.fromHelper([]byte(`{"вид":"папка","путь":"/repo","сёма":""}`))
	select {
	case got := <-changes:
		if got.path != "/repo" || got.route != "" || got.history != nil {
			t.Fatalf("explicit legacy clear did not reach the legacy handler: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("explicit legacy clear did not reach a handler")
	}
	select {
	case got := <-changes:
		t.Fatalf("malformed or mismatched command changed configuration: %+v", got)
	case <-time.After(25 * time.Millisecond):
	}
}
