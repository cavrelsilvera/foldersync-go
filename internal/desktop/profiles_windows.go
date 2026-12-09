package desktop

import (
	"slices"

	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"

	"foldersync/internal/core"
)

type profilePicker struct {
	list    *walk.ComboBox
	name    *walk.LineEdit
	items   []core.ConnectionSummary
	loading bool
}

func (p *profilePicker) row(changed func()) ui.Widget {
	return ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Children: []ui.Widget{
		ui.Label{Text: "Connection"},
		ui.ComboBox{AssignTo: &p.list, OnCurrentIndexChanged: func() {
			if !p.loading && p.name != nil && len(p.items) > 0 {
				changed()
			}
		}},
		ui.HSpacer{Size: 8},
		ui.Label{Text: "Name"},
		ui.LineEdit{AssignTo: &p.name, CueBanner: "Connection name"},
	}}
}

func (p *profilePicker) reload(app *core.App, protocol, id string) {
	p.loading = true
	defer func() { p.loading = false }()
	p.items = nil
	var labels []string
	for _, profile := range app.ConnectionSummaries() {
		if profile.Protocol == protocol {
			p.items = append(p.items, profile)
			labels = append(labels, profile.Label())
		}
	}
	p.items = append(p.items, core.ConnectionSummary{ID: core.NewConnectionID, Protocol: protocol})
	labels = append(labels, "New connection…")
	p.list.SetModel(labels)
	p.list.SetCurrentIndex(max(0, slices.IndexFunc(p.items, func(profile core.ConnectionSummary) bool { return profile.ID == id })))
}

func (p *profilePicker) selection() core.ConnectionSummary {
	i := p.list.CurrentIndex()
	if i >= 0 && i < len(p.items) {
		return p.items[i]
	}
	return core.ConnectionSummary{}
}

func (p *profilePicker) enabled(idle bool) {
	p.list.SetEnabled(idle)
	p.name.SetEnabled(idle && p.selection().ID != "")
}
