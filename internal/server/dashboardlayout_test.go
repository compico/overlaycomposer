package server

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/compico/overlaycomposer/internal/dashboard"
	"github.com/compico/overlaycomposer/internal/store"
)

func dashEnv(t *testing.T) *Server {
	st, err := store.Open(filepath.Join(t.TempDir(), "oc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &Server{d: Deps{Store: st}}
	s.app = fiber.New()
	s.dashboardRoutes()
	return s
}

func dashGet(t *testing.T, s *Server) (layout struct {
	Rev    int
	Panels []struct{ ID string }
}, saved bool) {
	t.Helper()
	code, body, _ := deckReq(t, s, "GET", "/api/dashboard/layout", "", false)
	if code != 200 {
		t.Fatalf("GET: %d %s", code, body)
	}
	var out struct {
		Layout  json.RawMessage
		Saved   bool
		Widgets []struct{ Plugin string }
		Grid    struct{ Cols, MaxRows, RowPx, MaxPanels int }
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Grid.Cols != 12 || out.Widgets == nil {
		t.Fatalf("сетка и список виджетов всегда в ответе: %s", body)
	}
	if err := json.Unmarshal(out.Layout, &layout); err != nil {
		t.Fatal(err)
	}
	return layout, out.Saved
}

const dashPanel = `{"id":"chat","plugin":"twitch-tools","widget":"chat","w":6,"h":6}`

func TestDashboardLayoutAPI(t *testing.T) {
	s := dashEnv(t)
	if l, saved := dashGet(t, s); saved || l.Rev != 0 || l.Panels == nil {
		t.Fatalf("по умолчанию: %+v saved=%v", l, saved)
	}
	// Сохранение: нужен заголовок приложения, ревизия должна совпасть, раскладка — пройти проверку.
	put := `{"rev":0,"panels":[` + dashPanel + `]}`
	if c, _, _ := deckReq(t, s, "PUT", "/api/dashboard/layout", put, false); c != 400 {
		t.Fatalf("без заголовка: %d", c)
	}
	if c, _, _ := deckReq(t, s, "PUT", "/api/dashboard/layout", `{"rev":0,"panels":[{"id":"a","plugin":"p","widget":"w","w":0,"h":1}]}`, true); c != 400 {
		t.Fatalf("плохой размер: %d", c)
	}
	if c, b, _ := deckReq(t, s, "PUT", "/api/dashboard/layout", put, true); c != 200 {
		t.Fatalf("сохранение: %d %s", c, b)
	}
	if l, saved := dashGet(t, s); !saved || l.Rev != 1 || len(l.Panels) != 1 || l.Panels[0].ID != "chat" {
		t.Fatalf("после сохранения: %+v saved=%v", l, saved)
	}
	if c, _, _ := deckReq(t, s, "PUT", "/api/dashboard/layout", put, true); c != 409 {
		t.Fatalf("старая ревизия должна давать 409, получили %d", c)
	}
	// Сброс: раскладка по умолчанию, ревизия не откатывается.
	if c, _, _ := deckReq(t, s, "DELETE", "/api/dashboard/layout", "", false); c != 400 {
		t.Fatalf("сброс без заголовка: %d", c)
	}
	if c, _, _ := deckReq(t, s, "DELETE", "/api/dashboard/layout", "", true); c != 200 {
		t.Fatalf("сброс: %d", c)
	}
	if l, saved := dashGet(t, s); saved || l.Rev != 2 {
		t.Fatalf("после сброса ревизия растёт: %+v saved=%v", l, saved)
	}
}

func TestDashboardBundleStore(t *testing.T) {
	s := dashEnv(t)
	st := s.dashboardBundleStore()
	if _, saved := st.Layout(); saved {
		t.Fatal("своей раскладки ещё нет")
	}
	l := dashboard.Layout{Panels: []dashboard.Panel{{ID: "chat", Plugin: "twitch-tools", Widget: "chat-mod", W: 6, H: 6}}}
	if err := st.Save(l); err != nil {
		t.Fatal(err)
	}
	got, saved := dashGet(t, s)
	if !saved || got.Rev != 1 || len(got.Panels) != 1 || got.Panels[0].ID != "chat" {
		t.Fatalf("после импорта: %+v saved=%v", got, saved)
	}
	// ревизия растёт: страница, открытая до импорта (rev 0), при сохранении получит конфликт и перечитает раскладку
	code, _, _ := deckReq(t, s, "PUT", "/api/dashboard/layout", `{"rev":0,"panels":[]}`, true)
	if code != 409 {
		t.Fatalf("устаревшая ревизия после импорта: %d", code)
	}
	if err := st.Save(l); err != nil {
		t.Fatal(err)
	}
	if got, _ = dashGet(t, s); got.Rev != 2 {
		t.Fatalf("rev: %d", got.Rev)
	}
	if s.dashboardWidgetKnown("twitch-tools", "chat-mod") {
		t.Fatal("без плагинов виджетов нет")
	}
}
