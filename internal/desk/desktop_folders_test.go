package desk

import (
	"testing"
	"time"
)

func TestDesktopFolderSnapshotRequiresLivePair(t *testing.T) {
	d := &Desk{}
	d.SetFolders(map[string]string{"/project": "code1:off"})
	d.SetDesktopFolders("desktop", []DesktopFolder{{Path: "/project/sub", Name: "Проект"}}, nil)
	if len(d.state.Folders) != 1 {
		t.Fatalf("папка без пары: %+v", d.state.Folders)
	}
	d.SetSemas([]SemaInfo{{Key: "desktop", Desktop: true}})
	d.SemaLink("desktop", true, time.Time{}, "")
	rows := d.state.Folders
	if len(rows) != 2 || rows[1].Name != "Проект" || !rows[1].Inherited || rows[1].Sema != "code1:off" {
		t.Fatalf("папка с живой парой: %+v", rows)
	}
	d.SemaLink("desktop", false, time.Time{}, "")
	if len(d.state.Folders) != 1 {
		t.Fatalf("папка отключённой пары: %+v", d.state.Folders)
	}
	d.SetSemas(nil)
	d.SetSemas([]SemaInfo{{Key: "desktop", Desktop: true}})
	d.SemaLink("desktop", true, time.Time{}, "")
	if len(d.state.Folders) != 1 {
		t.Fatalf("после удаления пары остались данные: %+v", d.state.Folders)
	}
}
