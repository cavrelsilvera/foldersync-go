package desktop

import (
	ui "github.com/lxn/walk/declarative"
)

const (
	moveUploadText   = "After a file is uploaded and verified on the server, move the local copy to .fsync-trash"
	moveDownloadText = "After a file is downloaded and verified on this computer, move the server copy to .fsync-trash"
	moveUnavailable  = "Available with Upload only or Download only, in Copy or Upload each version once mode."
)

// moveSourceGroup holds the option that clears the source after each
// verified transfer. Mirror and two-way never offer it: the next run would
// take the missing source for a deletion.
func (p *pairEditor) moveSourceGroup() ui.GroupBox {
	return pairOptionsGroup("After transfer",
		ui.CheckBox{AssignTo: &p.moveSource, Text: moveUploadText, Checked: p.original.MoveSource, Alignment: ui.AlignHNearVCenter,
			OnCheckedChanged: p.moveSourceChanged,
			ToolTipText:      "Only files this pair transfers from now on, after both copies are checked. Files that fail or change are left in place."},
		pairCheck(&p.deleteSource, "Delete permanently instead of moving to trash", p.original.DeleteSourcePermanently,
			"The source file is deleted and cannot be recovered from .fsync-trash."),
		ui.Label{AssignTo: &p.moveSourceNote, Text: moveUnavailable, TextColor: mutedText, NoPrefix: true},
	)
}

// moveSourceAllowed reports whether the chosen rules allow the option.
func (p *pairEditor) moveSourceAllowed() bool {
	return p.direction.CurrentIndex() != 2 && oneWayModes[max(0, p.mode.CurrentIndex())] != "mirror"
}

// updateMoveSource follows the direction and mode: the wording names the
// side that is cleared, and other rules switch the option off.
func (p *pairEditor) updateMoveSource() {
	if p.moveSource == nil || p.deleteSource == nil || p.moveSourceNote == nil {
		return
	}
	text := moveUploadText
	if p.direction.CurrentIndex() == 1 {
		text = moveDownloadText
	}
	if p.moveSource.Text() != text {
		p.moveSource.SetText(text)
	}
	allowed := p.moveSourceAllowed()
	if !allowed && p.moveSource.Checked() {
		p.moveSource.SetChecked(false)
	}
	idle := !p.job.active
	p.moveSource.SetEnabled(idle && allowed)
	p.deleteSource.SetEnabled(idle && allowed && p.moveSource.Checked())
	p.moveSourceNote.SetVisible(!allowed)
}

// moveSourceChanged explains the option once when it is switched on.
func (p *pairEditor) moveSourceChanged() {
	if p.moveSource.Checked() && p.dialog != nil && p.dialog.Visible() && !p.original.MoveSource {
		side := "this computer"
		if p.direction.CurrentIndex() == 1 {
			side = "the server"
		}
		if !confirm(p.dialog, "Move source files after transfer?",
			"Each file this pair transfers from now on is removed from "+side+" once its copy is checked on the other side. "+
				"It goes to the .fsync-trash folder there unless you also choose to delete permanently.\r\n\r\n"+
				"Files that are already on both sides, files that fail, and files that change during the transfer stay where they are.") {
			p.moveSource.SetChecked(false)
		}
	}
	if !p.moveSource.Checked() {
		p.deleteSource.SetChecked(false)
	}
	p.updateMoveSource()
}
