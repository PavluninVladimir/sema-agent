package main

import (
	"strings"
	"testing"
)

func TestReadMemoryGate(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		allowed        bool
	}{
		{"empty-accessible", "session_id: 17\nПамять по этой папке пока пуста.", true},
		{"knowledge", "session_id: 17\nФакты и решения", true},
		{"no-areas", "session_id: 17\n" + noMemoryAreas + " — выдайте области.", false},
		{"cloud-closed", "session_id: 17\nПамять Сёмы: области Проект закрыты для облачной модели — открыть можно тумблером.", false},
		{"wrong-folder", "Для Codex подтвердите назначение в Сёме на Mac.", false},
		{"invalid-session", "session_id: 0\nПамять по этой папке пока пуста.", false},
		{"offline", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readMemoryGate(tc.response)
			if got.Version != 1 || got.Allowed != tc.allowed || (got.Context != "") != tc.allowed || (got.Reason == "") != tc.allowed {
				t.Fatalf("unexpected result %+v", got)
			}
		})
	}
}

func TestMemoryGateWithoutWorkspace(t *testing.T) {
	got := memoryGate("Codex", t.TempDir(), strings.NewReader(`{"cwd":"relative","prompt":"private"}`))
	if got.Allowed || got.Context != "" || got.Reason != memoryGateUnavailable {
		t.Fatalf("unexpected result %+v", got)
	}
}

func TestReadGateRecallUsesOnlyPermittedContext(t *testing.T) {
	for _, raw := range []string{"", memoryOffNotice, "Области Проект закрыты для облачной модели"} {
		if got := readGateRecall(raw); got.Allowed || got.Context != "" {
			t.Fatalf("unavailable recall admitted: %+v", got)
		}
	}
	for _, raw := range []string{"Факты и решения", "В памяти ничего подходящего (или области не выданы)."} {
		if got := readGateRecall(raw); !got.Allowed || got.Context == "" || got.Reason != "" {
			t.Fatalf("available recall blocked: %+v", got)
		}
	}
}
