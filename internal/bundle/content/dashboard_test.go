package content

import (
	"context"
	"strings"
	"testing"

	"github.com/compico/overlaycomposer/internal/bundle"
	"github.com/compico/overlaycomposer/internal/dashboard"
)

type memDashboard struct {
	l     dashboard.Layout
	saved bool
}

func (m *memDashboard) Layout() (dashboard.Layout, bool) { return m.l, m.saved }
func (m *memDashboard) Save(l dashboard.Layout) error {
	l.Rev = m.l.Rev + 1
	m.l, m.saved = l, true
	return nil
}

func twoPanels() dashboard.Layout {
	return dashboard.Layout{Panels: []dashboard.Panel{
		{ID: "chat", Plugin: "twitch-tools", Widget: "chat-mod", W: 6, H: 6},
		{ID: "stream", Plugin: "twitch-tools", Widget: "stream", W: 6, H: 3},
	}}
}

func TestDashboardExportPlanApply(t *testing.T) {
	l := twoPanels()
	l.Rev = 5
	src := &Dashboard{Store: &memDashboard{l: l, saved: true}}
	raw, err := src.Export(context.Background())
	if err != nil || strings.Contains(string(raw), `"rev":5`) {
		t.Fatalf("ревизия локальная и в файл не попадает: %s %v", raw, err)
	}

	dst := &memDashboard{l: dashboard.Layout{Rev: 9}}
	sec := &Dashboard{Store: dst, WidgetKnown: func(p, w string) bool { return w == "chat-mod" }}
	items, err := sec.Plan(context.Background(), raw)
	if err != nil || len(items) != 1 || items[0].Status != bundle.StatusNew || !items[0].Warning ||
		!strings.Contains(items[0].Reason, "Widgets not available: twitch-tools/stream") || strings.Contains(items[0].Reason, "chat-mod") {
		t.Fatalf("%+v %v", items, err)
	}
	if items[0].Name != "Dashboard (2 panels)" {
		t.Fatalf("имя: %q", items[0].Name)
	}
	out, err := sec.Apply(context.Background(), raw, map[string]string{DashboardID: bundle.ModeReplace})
	if err != nil || len(out) != 1 || !out[0].OK || !strings.Contains(out[0].Note, "twitch-tools/stream") {
		t.Fatalf("%+v %v", out, err)
	}
	if !dst.saved || dst.l.Rev != 10 || len(dst.l.Panels) != 2 {
		t.Fatalf("rev должен стать выше текущего: %+v", dst)
	}
	// то же самое → same, изменённая → replace
	if items, _ = sec.Plan(context.Background(), raw); items[0].Status != bundle.StatusSame {
		t.Fatalf("%+v", items)
	}
	dst.l.Panels[0].W = 3
	if items, _ = sec.Plan(context.Background(), raw); items[0].Status != bundle.StatusReplace || !strings.Contains(items[0].Reason, "Replaces") {
		t.Fatalf("%+v", items)
	}
}

func TestDashboardUnsavedExportsNothing(t *testing.T) {
	sec := &Dashboard{Store: &memDashboard{l: twoPanels()}} // раскладка по умолчанию, своей нет
	raw, err := sec.Export(context.Background())
	if err != nil || strings.Contains(string(raw), "panels") {
		t.Fatalf("%s %v", raw, err)
	}
	if items, err := sec.Plan(context.Background(), raw); err != nil || len(items) != 0 {
		t.Fatalf("%+v %v", items, err)
	}
	if out, _ := sec.Apply(context.Background(), raw, map[string]string{DashboardID: bundle.ModeReplace}); len(out) != 1 || out[0].OK {
		t.Fatalf("%+v", out)
	}
}

func TestDashboardBadLayoutAndModes(t *testing.T) {
	sec := &Dashboard{Store: &memDashboard{}}
	for _, bad := range []string{
		`{"layout":{"rev":0,"panels":[{"id":"a","plugin":"p","widget":"w","w":13,"h":1}]}}`,  // ширина больше сетки
		`{"layout":{"rev":0,"panels":[],"extra":1}}`,                                         // неизвестное поле
		`{"layout":{"rev":0,"panels":[{"id":"A b","plugin":"p","widget":"w","w":1,"h":1}]}}`, // плохой id
	} {
		items, err := sec.Plan(context.Background(), []byte(bad))
		if err != nil || len(items) != 1 || items[0].Status != bundle.StatusProblem || items[0].Reason == "" {
			t.Fatalf("%s → %+v %v", bad, items, err)
		}
		if out, _ := sec.Apply(context.Background(), []byte(bad), map[string]string{DashboardID: bundle.ModeReplace}); out[0].OK {
			t.Fatalf("негодная раскладка применилась: %s", bad)
		}
	}
	if _, err := sec.Plan(context.Background(), []byte(`nope`)); err != nil {
		t.Fatal(err) // нечитаемая секция — тоже проблема элемента или пустой план, но не паника
	}
	raw, _ := (&Dashboard{Store: &memDashboard{l: twoPanels(), saved: true}}).Export(context.Background())
	if out, _ := sec.Apply(context.Background(), raw, map[string]string{DashboardID: bundle.ModeCopy}); out[0].OK {
		t.Fatalf("копия не поддерживается: %+v", out)
	}
	if out, err := sec.Apply(context.Background(), raw, map[string]string{}); err != nil || out != nil {
		t.Fatalf("без выбора ничего не делаем: %+v %v", out, err)
	}
}
