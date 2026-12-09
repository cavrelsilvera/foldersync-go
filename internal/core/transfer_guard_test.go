package core

import (
	"errors"
	"testing"
)

func TestAFileIsNeverTransferredTwiceAtOnce(t *testing.T) {
	var m transferMonitor
	view := TransferView{PairID: "p", File: "upload/DOC_PRT.7z.008", Upload: true, Size: 10}
	first, err := m.start(view)
	if err != nil || first == nil {
		t.Fatalf("first transfer: %v", err)
	}
	if _, err := m.start(view); !errors.Is(err, errAlreadyTransferring) {
		t.Fatalf("second upload of the same file started: %v", err)
	}
	download := view
	download.Upload = false
	if _, err := m.start(download); err != nil {
		t.Errorf("a download of the same name was refused: %v", err)
	}
	other := view
	other.PairID = "q"
	if _, err := m.start(other); err != nil {
		t.Errorf("the same name in another pair was refused: %v", err)
	}
	first.finish(nil, false)
	if _, err := m.start(view); err != nil {
		t.Errorf("the file could not be sent again after the first upload finished: %v", err)
	}
}
