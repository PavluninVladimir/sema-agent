package gate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPWAShellPaths(t *testing.T) {
	handler := newFilter(Config{}, time.Now).wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	check := func(path string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want {
			t.Errorf("%s: код шлюза %d, ожидали %d", path, w.Code, want)
		}
	}
	for _, path := range []string{
		"/", "/index.html", "/app.js?v=test", "/shell.css?v=test", "/desk_shell.js", "/desk_shell.css",
		"/calendar_parity.js", "/calendar_parity.css", "/agenda_parity.js", "/agenda_parity.css",
		"/content_parity.js", "/content_parity.css", "/wiki-editor.js?v=test", "/task_quick.js?v=test",
		"/personal_signals.js?v=test", "/project_workspace.css?v=test", "/workspace.html", "/workspace.js",
		"/style.css", "/fonts.css", "/htmx.js", "/icon-interface.svg", "/manifest.webmanifest",
		"/icon.svg", "/icon-badge.svg", "/sw.js", "/fonts/golos-lat.woff2",
		"/diagram-modules/bpmn/index.html", "/diagram-modules/bpmn/editor.js", "/diagram-modules/bpmn/editor.css",
		"/diagram-modules/excalidraw/index.html", "/diagram-modules/excalidraw/editor.js", "/diagram-modules/excalidraw/editor.css",
		"/diagram-modules/swagger/index.html", "/diagram-modules/swagger/editor.js", "/diagram-modules/swagger/editor.css",
		"/diagram-modules/excalidraw/fonts/Assistant/Assistant-Regular.woff2",
	} {
		check(path, http.StatusNoContent)
	}
	for _, path := range []string{
		"/other.css", "/shell.css.map", "/desk_shell.js/other", "/unknown_parity.js", "/api/agents/enroll",
		"/diagram-modules/bpmn/editor.js.map", "/diagram-modules/swagger/other.html",
		"/diagram-modules/excalidraw/fonts/Assistant/Assistant-Regular.ttf",
		"/diagram-modules/excalidraw/fonts/Assistant/extra/Assistant-Regular.woff2",
		"/diagram-modules/other/fonts/Assistant/Assistant-Regular.woff2",
	} {
		check(path, http.StatusNotFound)
	}
}

func TestPWABrowserAPIPaths(t *testing.T) {
	file := "/api/pwa/calendar/file/ews-meeting/" + strings.Repeat("a", 64)
	handler := newFilter(Config{}, time.Now).wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/pwa/calendar?screen=calendar", http.StatusNoContent},
		{http.MethodPost, "/api/pwa/calendar", http.StatusNoContent},
		{http.MethodGet, "/api/pwa/agenda?date=2026-12-30", http.StatusNoContent},
		{http.MethodPut, "/api/pwa/agenda", http.StatusNoContent},
		{http.MethodGet, file, http.StatusNoContent},
		{http.MethodPost, "/api/tasks/quick", http.StatusNoContent},
		{http.MethodPost, "/api/pwa/wiki/property-type", http.StatusNoContent},
		{http.MethodGet, "/api/pwa/calendar/file/ews-meeting/short", http.StatusNotFound},
		{http.MethodGet, file + "/extra", http.StatusNotFound},
		{http.MethodGet, "/api/pwa/calendar/private", http.StatusNotFound},
		{http.MethodPost, "/api/pwa/wiki/admin", http.StatusNotFound},
		{http.MethodPost, "/api/tasks/quick/internal", http.StatusNotFound},
		{http.MethodGet, "/api/desk/agenda", http.StatusNotFound},
		{http.MethodPost, "/api/desk/vault/field", http.StatusNotFound},
		{http.MethodPost, "/api/agents/enroll", http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.want {
			t.Errorf("%s %s: код шлюза %d, ожидали %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
}
