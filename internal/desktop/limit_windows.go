package desktop

import (
	"github.com/lxn/walk"
	ui "github.com/lxn/walk/declarative"
)

// limitRow is the bandwidth limit of a connection, typed in MiB/s like the
// Speed column of the transfer list. Empty means full bandwidth.
func limitRow(edit **walk.LineEdit, row int, changed func()) []ui.Widget {
	return []ui.Widget{
		ui.Label{Text: "Bandwidth limit", Row: row},
		ui.Composite{Layout: ui.HBox{MarginsZero: true, Spacing: 8}, Row: row, Column: 1, Children: []ui.Widget{
			ui.LineEdit{AssignTo: edit, CueBanner: "Full", MaxSize: ui.Size{Width: 70}, OnTextChanged: changed},
			ui.Label{Text: "MiB/s for uploads and for downloads. Leave empty for full bandwidth.", TextColor: mutedText},
			ui.HSpacer{},
		}},
	}
}
