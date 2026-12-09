package desktop

import (
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/lxn/walk"

	"foldersync/internal/core"
)

// The twelve uploads from a 0.2.28 run whose list showed some names twice.
var twelveUploads = []string{"DOC_PRT.7z.007", "DOC_PRT11.7z.001", "DOC_PRT3.7z.001", "DOC_PRT2.7z.001",
	"DOC_PRT12.7z.001", "DOC_PRT.7z.001", "DOC_PRT.7z.006", "DOC_PRT13.7z.001", "DOC_PRT.7z.008",
	"DOC_PRT3.7z.003", "DOC_PRT3.7z.002", "DOC_PRT10.7z.001"}

// Rows that change places must be painted again. walk resets the list
// without invalidating it, so rows kept the pixels of the file that was
// there before, beside new numbers: different files looked like one file
// listed twice.
func TestReorderedTransfersAreRepainted(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	app, err := core.Open(t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	d, err := createDesktop(app)
	if err != nil {
		t.Fatal(err)
	}
	defer d.window.Dispose()
	defer d.monitor.stop()
	d.window.Show()
	d.window.SetBounds(walk.Rectangle{X: 40, Y: 40, Width: 1280, Height: 1000})
	painted := map[int]string{}
	paintedCell = func(row, col int, text string) {
		if col == transferFileColumn {
			painted[row] = text
		}
	}
	defer func() { paintedCell = nil }()
	now := time.Now()
	rates := map[uint64]int64{}
	var views []core.TransferView
	for i, name := range twelveUploads {
		id := uint64(i + 1)
		views = append(views, core.TransferView{ID: id, PairID: "p", Pair: "upload", File: name,
			LocalRoot: `F:\ftp_transfer\upload`, RemoteRoot: "/", Upload: true, Size: 12 << 30, Bytes: 2 << 30,
			Started: now.Add(-time.Minute)})
		rates[id] = int64(i+1) << 18
	}
	// The mass restart: every upload starts again under a new transfer.
	restarted := make([]core.TransferView, len(views))
	for i, v := range views {
		v.ID, v.Bytes = v.ID+100, 1<<20
		restarted[len(views)-1-i] = v
	}
	p := &d.transfers
	onScreen := func(what string) {
		if len(painted) == 0 {
			t.Fatalf("%s: no rows were painted", what)
		}
		for row, text := range painted {
			if row < len(p.model.rows) && text != p.model.rows[row].name {
				t.Errorf("%s: row %d shows %s, but holds %s", what, row, text, p.model.rows[row].name)
			}
		}
	}
	steps := []func(){
		func() {
			d.tabs.SetCurrentIndex(transfersTab)
			p.views, p.rates = views, rates
			p.render(now, rates)
		},
		func() {
			onScreen("first view")
			p.sort = transferSort{Column: transferSpeedColumn, Descending: true}
			p.resort = true
			p.render(now, rates)
		},
		func() {
			onScreen("sorted by speed")
			p.views = restarted
			p.render(now, nil)
		},
		func() {
			onScreen("after every upload restarted")
			// 0.2.28 listed files that started together in a new order on
			// every tick; the selected row stayed first.
			rows := slices.Clone(p.model.rows)
			slices.Reverse(rows[1:])
			p.updateRows(rows, rows[0].key)
		},
		func() { onScreen("after the rows below the selection changed places") },
	}
	steps = append(steps, func() {
		done := restarted[0]
		done.ID, done.File, done.Finished = 500, "DOC_PRT9.7z.001", now
		p.views = append(slices.Clone(restarted), done)
		p.render(now, nil)
		if len(p.model.rows) != len(twelveUploads)+1 || !p.clear.Enabled() {
			t.Errorf("finished file not listed or Clear completed off: %d rows", len(p.model.rows))
		}
		p.clearFinished()
		if len(p.model.rows) != len(twelveUploads) || p.clear.Enabled() {
			t.Errorf("Clear completed left %d rows, button on %v", len(p.model.rows), p.clear.Enabled())
		}
		p.render(now, nil)
		if len(p.model.rows) != len(twelveUploads) {
			t.Error("a cleared file came back on the next refresh")
		}
	})
	// 0.2.28: a new order and new numbers on every tick, for a while.
	for tick := range 30 {
		steps = append(steps, func() {
			onScreen(fmt.Sprintf("tick %d", tick))
			rows := slices.Clone(p.model.rows)
			rand.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
			for i := range rows {
				rows[i].cells[transferSpeedColumn] = fmt.Sprint(rand.Int())
				rows[i].progress++
			}
			p.updateRows(rows, p.model.rows[0].key)
		})
	}
	var next func(i int)
	next = func(i int) {
		if i == len(steps) {
			d.window.Close()
			return
		}
		steps[i]()
		time.AfterFunc(150*time.Millisecond, func() { d.window.Synchronize(func() { next(i + 1) }) })
	}
	d.window.Starting().Attach(func() {
		time.AfterFunc(300*time.Millisecond, func() { d.window.Synchronize(func() { next(0) }) })
	})
	d.window.Run()
}
