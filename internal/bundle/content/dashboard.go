package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/compico/overlaycomposer/internal/bundle"
	"github.com/compico/overlaycomposer/internal/dashboard"
)

// DashboardStore — то, что нужно секции Dashboard от сервера. Save ставит новый rev сам: открытая страница при следующем сохранении
// получит конфликт и перечитает раскладку.
type DashboardStore interface {
	Layout() (l dashboard.Layout, saved bool) // saved=false — раскладка по умолчанию, своей нет
	Save(l dashboard.Layout) error
}

// DashboardID — id единственного элемента секции.
const DashboardID = "layout"

type dashboardData struct {
	Layout json.RawMessage `json:"layout"` // null — своей раскладки нет
}

// Dashboard — секция «dashboard»: раскладка окна управления стримом (панели-виджеты плагинов).
type Dashboard struct {
	Store DashboardStore
	// WidgetKnown — есть ли такой виджет с областью dashboard (nil — не проверять). Нужен только для предупреждений: панель без
	// виджета остаётся в раскладке и показывает подсказку, что установить.
	WidgetKnown func(plugin, widget string) bool
}

func (*Dashboard) Name() string { return "dashboard" }

func (d *Dashboard) Export(context.Context) (json.RawMessage, error) {
	l, saved := d.Store.Layout()
	if !saved {
		return json.Marshal(dashboardData{})
	}
	l.Rev = 0 // ревизия локальная
	raw, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return json.Marshal(dashboardData{Layout: raw})
}

func (d *Dashboard) parse(raw json.RawMessage) (*dashboard.Layout, error) {
	var in dashboardData
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, errors.New("the dashboard section is unreadable")
	}
	if len(in.Layout) == 0 || string(in.Layout) == "null" {
		return nil, nil
	}
	l, err := dashboard.Parse(in.Layout)
	if err != nil {
		return nil, err
	}
	l.Rev = 0
	return &l, nil
}

func (d *Dashboard) Plan(_ context.Context, raw json.RawMessage) ([]bundle.Item, error) {
	l, err := d.parse(raw)
	if err != nil {
		// негодная раскладка — проблема элемента, а не секции: пользователь видит причину в модалке
		return []bundle.Item{{ID: DashboardID, Name: "Dashboard", Status: bundle.StatusProblem, Reason: err.Error()}}, nil
	}
	if l == nil {
		return []bundle.Item{}, nil
	}
	it := bundle.Item{ID: DashboardID, Name: fmt.Sprintf("Dashboard (%d panels)", len(l.Panels))}
	cur, saved := d.Store.Layout()
	cur.Rev = 0
	switch {
	case !saved:
		it.Status = bundle.StatusNew
	case canonEqual(cur, *l):
		it.Status = bundle.StatusSame
	default:
		it.Status, it.Reason, it.Warning = bundle.StatusReplace, "Replaces your current Dashboard layout.", true
	}
	if w := d.warnings(*l); w != "" {
		it.Reason, it.Warning = strings.TrimSpace(it.Reason+" "+w), true
	}
	return []bundle.Item{it}, nil
}

// warnings — какие виджеты на раскладке сейчас недоступны.
func (d *Dashboard) warnings(l dashboard.Layout) string {
	if d.WidgetKnown == nil {
		return ""
	}
	missing := map[string]bool{}
	for _, p := range l.Panels {
		if !d.WidgetKnown(p.Plugin, p.Widget) {
			missing[p.Plugin+"/"+p.Widget] = true
		}
	}
	if len(missing) == 0 {
		return ""
	}
	var list []string
	for k := range missing {
		list = append(list, k)
	}
	sort.Strings(list)
	return "Widgets not available: " + strings.Join(list, ", ") + " (the panels will ask you to install the plugin)."
}

func (d *Dashboard) Apply(_ context.Context, raw json.RawMessage, pick map[string]string) ([]bundle.Outcome, error) {
	mode, ok := pick[DashboardID]
	if !ok {
		return nil, nil
	}
	o := bundle.Outcome{ID: DashboardID}
	l, err := d.parse(raw)
	switch {
	case mode != bundle.ModeReplace:
		o.Error = "the Dashboard layout is imported by replacing only"
	case err != nil:
		o.Error = err.Error()
	case l == nil:
		o.Error = "the file has no Dashboard layout"
	default:
		if err := d.Store.Save(*l); err != nil {
			o.Error = err.Error()
		} else {
			o.OK = true
			o.Note = d.warnings(*l)
		}
	}
	return []bundle.Outcome{o}, nil
}
