package core

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// TransferView describes one active or recently finished payload transfer.
type TransferView struct {
	ID                       uint64
	PairID, Pair, File       string
	LocalRoot, RemoteRoot    string
	Upload                   bool
	Size, Bytes, ResumeBytes int64
	Started, Finished        time.Time
	Error                    string
	Stopped                  bool
	Queued                   bool // waits for a free transfer slot
}

const recentTransfers = 60

type transferMonitor struct {
	mu     sync.Mutex
	next   uint64
	active map[uint64]*transferProgress
	recent []TransferView
	queued map[string]TransferView // files that joined a running sync
	runs   map[string]*runTotals
}

type transferProgress struct {
	owner   *transferMonitor
	view    TransferView
	bytes   atomic.Int64
	resumed atomic.Int64
	moved   *atomic.Int64 // bytes the run moved in this direction, when counted
}

// add counts bytes that just moved.
func (p *transferProgress) add(n int64) {
	p.bytes.Add(n)
	if p.moved != nil {
		p.moved.Add(n)
	}
}

// errAlreadyTransferring stops a second transfer of a file that is still
// being sent in the same direction for the same pair.
var errAlreadyTransferring = errors.New("it is already being transferred; this second copy was skipped")

func (m *transferMonitor) start(view TransferView) (*transferProgress, error) {
	if m == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.active {
		if p.view.PairID == view.PairID && p.view.File == view.File && p.view.Upload == view.Upload {
			return nil, errAlreadyTransferring
		}
	}
	delete(m.queued, queueKey(view))
	if m.active == nil {
		m.active = make(map[uint64]*transferProgress)
	}
	m.next++
	view.ID, view.Started = m.next, time.Now()
	progress := &transferProgress{owner: m, view: view}
	m.active[m.next] = progress
	return progress, nil
}

func (p *transferProgress) startAt(offset int64) {
	if p != nil {
		p.resumed.Store(offset)
		p.bytes.Store(offset)
	}
}

// resumedAt is the byte the transfer started from; 0 when it started fresh.
func (p *transferProgress) resumedAt() int64 {
	if p == nil {
		return 0
	}
	return p.resumed.Load()
}

func (p *transferProgress) setBytes(total int64) {
	if p != nil {
		if old := p.bytes.Swap(total); p.moved != nil && total > old {
			p.moved.Add(total - old)
		}
	}
}

func (p *transferProgress) snapshot() TransferView {
	view := p.view
	view.Bytes = min(p.bytes.Load(), view.Size)
	view.ResumeBytes = p.resumed.Load()
	return view
}

func (p *transferProgress) finish(err error, stopped bool) {
	if p == nil {
		return
	}
	m := p.owner
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.active, p.view.ID)
	view := p.snapshot()
	view.Finished = time.Now()
	view.Stopped = stopped && err != nil
	if err != nil {
		view.Error = err.Error()
	} else {
		if t := m.runs[p.view.PairID]; t != nil {
			t.done += p.view.Size
		}
		view.Bytes = view.Size
	}
	if len(m.recent) == recentTransfers {
		copy(m.recent, m.recent[1:])
		m.recent = m.recent[:recentTransfers-1]
	}
	m.recent = append(m.recent, view)
}

func (m *transferMonitor) snapshot() []TransferView {
	m.mu.Lock()
	defer m.mu.Unlock()
	views := make([]TransferView, 0, len(m.active)+len(m.queued)+len(m.recent))
	for _, p := range m.active {
		views = append(views, p.snapshot())
	}
	for _, v := range m.queued {
		views = append(views, v)
	}
	// Files that start together keep one order: the map has none.
	slices.SortFunc(views, func(a, b TransferView) int {
		return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.ID, b.ID))
	})
	for i := len(m.recent) - 1; i >= 0; i-- {
		views = append(views, m.recent[i])
	}
	return views
}

type downloadProgressWriter struct {
	io.Writer
	progress *transferProgress
}

func (w downloadProgressWriter) Write(buf []byte) (int, error) {
	n, err := w.Writer.Write(buf)
	w.progress.add(int64(n))
	return n, err
}

type uploadProgressReader struct {
	io.Reader
	progress *transferProgress
}

func (r uploadProgressReader) Read(buf []byte) (int, error) {
	n, err := r.Reader.Read(buf)
	r.progress.add(int64(n))
	return n, err
}

func (r *run) beginTransfer(rel string, upload bool, size int64) (*transferProgress, error) {
	p, err := r.transfers.start(TransferView{
		PairID: r.pair.ID, Pair: r.pair.Name, File: rel, LocalRoot: r.pair.Local, RemoteRoot: r.pair.Remote,
		Upload: upload, Size: size,
	})
	if p != nil {
		p.moved = r.movedBytes(upload)
		verb := "downloading"
		if upload {
			verb = "uploading"
		}
		r.info("%s %s (%d bytes)", verb, rel, size)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	return p, nil
}
