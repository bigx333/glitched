package main

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched/internal/api"
	"glitched/internal/client"
)

// A queued message is edited in the main composer, with all it has: its
// lines, code blocks, chips and images, and its autocomplete. Edit sets
// the user's own draft aside and puts the message's pieces in the
// composer; Enter, or Save, gives the message what the composer holds,
// in its place in the queue, and Escape, or Cancel in its row, leaves it
// as it was. Either way the user's draft comes back.

// composerPieces is what the composer holds: its words, or its code
// blocks, and its chips.
type composerPieces struct {
	draft       string
	code        codeBlock
	attachments []attachment
}

// pieces is what the composer holds now.
func (a *app) pieces() composerPieces { return composerPieces{a.draft, a.code, a.attachments} }

// setPieces puts p in the composer, in place of what it held.
func (a *app) setPieces(p composerPieces) {
	a.draft, a.code, a.attachments = p.draft, p.code, p.attachments
}

// queueEdit is the queued message being edited in the composer: message,
// in t, as the composer took it in, and the user's own draft set aside
// while it's edited.
type queueEdit struct {
	message api.ID
	t       thread
	aside   composerPieces
	text    string
	images  []api.Image
	draft   *api.Draft
}

// on is whether a queued message is being edited.
func (e queueEdit) on() bool { return !e.message.IsZero() }

// editing is whether the composer of t edits one of its queued messages.
func (a *app) editing(t thread) bool {
	e := a.queueEditing
	return e.on() && e.t.env == t.env && !t.id().IsZero() && e.t.id() == t.id()
}

// queueSave is an edit saved, by its command, to message in thread on
// env, and the pieces it was made of, which come back to the composer if
// the engine refuses it.
type queueSave struct {
	cmd    api.ID
	env    *client.Env
	thread api.ID
	pieces composerPieces
}

// beginEdit takes the queued message u of t into the composer, ending
// the edit of another first, as it would end on its own.
func (a *app) beginEdit(t thread, u *client.UserEntry) {
	if a.queueEditing.on() {
		a.endEditOnItsOwn()
	}
	a.editSeq++
	a.queueEditing = queueEdit{message: u.Message, t: t, aside: a.pieces()}
	a.setPieces(a.loadPieces(t, u.Text, u.Draft, u.Images))
	// Untouched is as it loads: a message with no pieces, as another
	// client queues it, or one whose pieces were too long to keep, comes
	// in as pieces of its own.
	e := &a.queueEditing
	e.text, e.images, e.draft = a.message(t), a.composedImages(t), a.composedDraft(t)
	a.suggestions, a.composerOpened = nil, true
	a.focusComposer()
}

// focusComposer puts the focus at the end of the composer's words, or in
// its first code block.
func (a *app) focusComposer() {
	if a.code.on {
		a.focusPane(a.code.segs[1].id, -1)
	} else {
		a.focusPane(0, -1)
	}
}

// loadPieces is the composer's pieces of a message to t: text, made of d,
// with images; as its text and images, d nil. A chip's file and an image
// with no bytes yet are where t runs; an image's bytes, and its picture,
// come from t's engine.
func (a *app) loadPieces(t thread, text string, d *api.Draft, images []api.Image) composerPieces {
	if d == nil {
		d = &api.Draft{Words: text}
		for _, im := range images {
			d.Attachments = append(d.Attachments, api.DraftAttachment{Name: cmpName(im.Name), Detail: sizeLabel(im.Size), Image: im.Hash})
		}
	}
	p := composerPieces{draft: d.Words}
	if code, words, ok := composerShape(d.Code); ok {
		p.draft = ""
		p.code.on = true
		for _, dp := range code {
			p.code.segs = append(p.code.segs, a.newSeg(dp.Code, dp.Tag, dp.Text))
		}
	} else if words != "" {
		p.draft = strings.TrimSpace(d.Words + "\n\n" + words)
	}
	on, onName := machineOf(t), ""
	if t.env != nil {
		onName = t.env.Name
	}
	for _, da := range d.Attachments {
		at := attachment{name: da.Name, detail: da.Detail, path: da.Path, text: da.Text, quote: da.Quote, on: on, onName: onName}
		if da.Image != "" {
			i := slices.IndexFunc(images, func(im api.Image) bool { return im.Hash == da.Image })
			if i < 0 {
				continue
			}
			im := images[i]
			at.img, at.prep = &im, a.nextPrep()
			a.picture(t.env, at)
		}
		p.attachments = append(p.attachments, at)
	}
	return p
}

// withChips is atts, then the chips of more not among them already.
func withChips(atts, more []attachment) []attachment {
	out := slices.Clip(atts)
	for _, m := range more {
		if !slices.ContainsFunc(out, func(at attachment) bool { return sameChip(at, m) }) {
			out = append(out, m)
		}
	}
	return out
}

// sameChip is whether x and y attach the same: an image by its bytes, a
// file by its path on its machine, a paste or a quote by its text.
func sameChip(x, y attachment) bool {
	switch {
	case x.img != nil || y.img != nil:
		return x.img != nil && y.img != nil && x.img.Hash == y.img.Hash
	case x.path != "" || y.path != "":
		return x.path == y.path && x.on == y.on
	}
	return x.text == y.text && x.quote == y.quote
}

// cmpName is an image's chip's name: its own, or Image.
func cmpName(name string) string {
	if name == "" {
		return "Image"
	}
	return name
}

// picture gives the image chip at its picture, made off the UI thread,
// and its bytes, from e's engine, when it has none: with them, it can go
// to any machine.
func (a *app) picture(e *client.Env, at attachment) {
	prep, data := at.prep, at.img.Data
	show := func(data []byte) {
		a.offUI(func() func() {
			thumb := thumbOf(data)
			return func() {
				if c := a.chipByPrep(prep); c != nil {
					c.thumb = thumb
					if c.img != nil && c.img.Data == nil {
						im := *c.img
						im.Data = data
						c.img = &im
					}
				}
			}
		})
	}
	if data != nil {
		show(data)
		return
	}
	if e == nil {
		return
	}
	a.backend.Image(e, at.img.Hash, func(data []byte, _ string, err error) {
		if err == nil {
			show(data)
		}
	})
}

// chipByPrep is the chip prep names, in the composer or set aside by an
// edit, or nil.
func (a *app) chipByPrep(prep int) *attachment {
	if i := a.prepIndex(prep); i >= 0 {
		return &a.attachments[i]
	}
	aside := a.queueEditing.aside.attachments
	if i := slices.IndexFunc(aside, func(o attachment) bool { return o.prep == prep }); i >= 0 {
		return &aside[i]
	}
	return nil
}

// editChanged is whether the composer, editing a message of t, holds
// anything else than the message did.
func (a *app) editChanged(t thread) bool {
	e := a.queueEditing
	return a.message(t) != e.text || !sameImages(a.composedImages(t), e.images) || !reflect.DeepEqual(a.composedDraft(t), e.draft)
}

// sameImages is whether x and y are the same images, in order.
func sameImages(x, y []api.Image) bool {
	return slices.EqualFunc(x, y, func(a, b api.Image) bool { return a.Hash == b.Hash })
}

// canSave is whether the composer, editing a message of t, holds a
// message to save: words or an image, every image ready.
func (a *app) canSave(t thread) bool {
	return a.composed(t) && !slices.ContainsFunc(a.attachments, func(at attachment) bool { return at.preparing })
}

// saveQueueEdit gives the message being edited what the composer holds,
// if it's new, and gives the user's draft back, with the chips added
// that couldn't go with the message; the focus stays in the composer, so
// that a second Enter doesn't edit the message again. Images the message
// had go as refs, the engine keeping their bytes; those new go with
// theirs.
func (a *app) saveQueueEdit() {
	e := a.queueEditing
	t := e.t
	if !a.canSave(t) {
		return
	}
	text, images, d, changed := a.message(t), a.composedImages(t), a.composedDraft(t), a.editChanged(t)
	why := holds(a.attachments, t, text)
	var went, kept []attachment
	for i, at := range a.attachments {
		if why[i] != "" {
			kept = append(kept, at)
		} else {
			went = append(went, at)
		}
	}
	edited := composerPieces{a.draft, a.code, went}
	a.endQueueEdit()
	a.focusComposer()
	a.attachments = append(a.attachments, kept...)
	if !changed {
		return
	}
	var list *[]api.Image
	if !sameImages(images, e.images) {
		refs := make([]api.Image, 0, len(images))
		for _, im := range images {
			if slices.ContainsFunc(e.images, func(o api.Image) bool { return o.Hash == im.Hash }) {
				im = im.Ref()
			} else {
				a.backend.Keep(im.Hash, im.Data)
			}
			refs = append(refs, im)
		}
		list = &refs
	}
	if cmd := a.backend.EditQueued(t.env, t.id(), e.message, text, d, list); !cmd.IsZero() {
		a.queueSaves = append(a.queueSaves, queueSave{cmd: cmd, env: t.env, thread: t.id(), pieces: edited})
	}
}

// cancelQueueEdit leaves the message being edited as it was, giving the
// focus to the row's Edit, as a dialog gives it back to what opened it.
func (a *app) cancelQueueEdit() {
	if e := a.queueEditing; e.on() {
		a.endQueueEdit()
		a.queueRefocus = e.message
	}
}

// endQueueEdit ends the edit, giving the user's draft back.
func (a *app) endQueueEdit() {
	e := a.queueEditing
	a.queueEditing = queueEdit{}
	a.setPieces(e.aside)
	a.suggestions = nil
}

// endEditOnItsOwn ends the edit as its message leaves the queue, the
// thread is left, or another edit begins: untouched, the user's draft
// comes back; changed, the changes stay in the composer, the user's
// draft after them.
func (a *app) endEditOnItsOwn() {
	e := a.queueEditing
	if !e.on() {
		return
	}
	edited, changed := a.pieces(), a.editChanged(e.t)
	a.queueEditing = queueEdit{}
	a.suggestions = nil
	if !changed {
		a.setPieces(e.aside)
		return
	}
	a.setPieces(a.mergePieces(edited, e.aside))
}

// leaveEdit ends an edit as its thread is left for t.
func (a *app) leaveEdit(t thread) {
	if e := a.queueEditing; e.on() && (t.env != e.t.env || t.id() != e.t.id()) {
		a.endEditOnItsOwn()
	}
}

// keepQueueEdit ends an edit, in the frame showing t, whose thread isn't
// shown, or whose message no longer waits.
func (a *app) keepQueueEdit(t thread) {
	e := a.queueEditing
	if !e.on() {
		return
	}
	if t.env != e.t.env || t.id() != e.t.id() {
		a.endEditOnItsOwn()
		return
	}
	th := e.t.env.Threads[e.t.id()]
	if th == nil || th.Transcript != nil && !slices.ContainsFunc(waiting(thread{e.t.env, th}), func(u *client.UserEntry) bool { return u.Message == e.message }) {
		a.endEditOnItsOwn()
	}
}

// mergePieces is first's pieces, then then's: words after words, a blank
// line between them, code blocks as they were, and chips in order.
func (a *app) mergePieces(first, then composerPieces) composerPieces {
	atts := append(slices.Clip(first.attachments), then.attachments...)
	if !first.code.on && !then.code.on {
		return composerPieces{draft: joinWords(first.draft, then.draft), attachments: atts}
	}
	segsOf := func(p composerPieces) []*segment {
		if p.code.on {
			return p.code.segs
		}
		return []*segment{a.newSeg(false, "", p.draft)}
	}
	var segs []*segment
	for _, s := range append(slices.Clip(segsOf(first)), segsOf(then)...) {
		if n := len(segs); n > 0 && !s.code && !segs[n-1].code {
			segs[n-1] = a.newSeg(false, "", joinWords(segs[n-1].text, s.text))
			continue
		}
		segs = append(segs, s)
	}
	return composerPieces{code: codeBlock{on: true, segs: segs}, attachments: atts}
}

// joinWords is x, then y, a blank line between them when both say
// something.
func joinWords(x, y string) string {
	x, y = strings.TrimSpace(x), strings.TrimSpace(y)
	switch {
	case x == "":
		return y
	case y == "":
		return x
	}
	return x + "\n\n" + y
}

// takeBackEdits puts the pieces of an edit the engine refused, as its
// message went meanwhile, back in the composer of t, its thread, after
// what the composer holds, and says so; its failure, said by the toast,
// isn't listed too. One for another thread waits for it to show, and one
// that landed, or failed otherwise, is done with.
func (a *app) takeBackEdits(c *ui.Context, t thread) {
	saves := a.queueSaves[:0:0]
	for _, s := range a.queueSaves {
		var p client.Pending
		if th := s.env.Threads[s.thread]; th != nil {
			if i := slices.IndexFunc(th.Pending, func(p client.Pending) bool { return p.Command == s.cmd }); i >= 0 {
				p = th.Pending[i]
			}
		}
		var rej *api.RejectedError
		switch {
		case !p.Command.IsZero() && p.Err == nil:
			saves = append(saves, s) // on its way
			continue
		case !errors.As(p.Err, &rej):
			continue // landed, or listed as failed
		case s.env != t.env || s.thread != t.id() || a.queueEditing.on():
			saves = append(saves, s)
			continue
		}
		a.backend.Dismiss(s.env, s.thread, s.cmd)
		a.setPieces(a.mergePieces(a.pieces(), s.pieces))
		c.AddToast(ui.Toast{Title: "Couldn't edit the queued message", Description: rej.Reason, Type: "info"})
	}
	a.queueSaves = saves
}

// editBar says, over the composer's pieces, that it edits a queued
// message, and how to save it or leave it.
func editBar(c *ui.Context) {
	ui.Row(c).Key("edit-bar").Gap(5).AlignItems(ui.Center).Padding(10, 16, 0).Children(func() {
		ui.Icon(c, icPencil).FontSize(12).TextColor(palette.accent).Shrink(0)
		ui.Text(c, "Editing queued message").FontSize(12).FontWeight(500).TextColor(palette.text).SingleLine().Shrink(0)
		ui.Text(c, "·").FontSize(12).TextColor(palette.faint).Shrink(0)
		ui.Text(c, "Enter to save · Esc to cancel").FontSize(12).TextColor(palette.faint).SingleLine().Shrink(1).MinWidth(0)
	})
}

// editKey is the composer's text area key, keyed anew as each edit
// begins, so that undo doesn't reach back into the draft set aside. It
// stays as the edit ends: a text area anew would take the focus from the
// row's Edit, which it goes back to.
func (a *app) editKey(key string) string {
	if a.editSeq == 0 {
		return key
	}
	return fmt.Sprintf("%s-%d", key, a.editSeq)
}

// composerShape is pieces as the composer holds them, text, code, text,
// …, text first and last, as another client may not have sent them: runs
// of text join, and text, empty, goes between blocks and around them.
// Pieces with no code in them aren't blocks: they are words, joined.
func composerShape(pieces []api.DraftPiece) (shaped []api.DraftPiece, words string, ok bool) {
	var texts []string
	for _, dp := range pieces {
		if dp.Code {
			ok = true
		} else if dp.Text != "" {
			texts = append(texts, dp.Text)
		}
	}
	if !ok {
		return nil, strings.Join(texts, "\n\n"), false
	}
	for _, dp := range pieces {
		last := len(shaped) - 1
		switch {
		case dp.Code && (last < 0 || shaped[last].Code):
			shaped = append(shaped, api.DraftPiece{}, dp)
		case dp.Code:
			shaped = append(shaped, dp)
		case last >= 0 && !shaped[last].Code:
			if dp.Text != "" {
				shaped[last].Text = strings.TrimSpace(shaped[last].Text + "\n\n" + dp.Text)
			}
		default:
			shaped = append(shaped, dp)
		}
	}
	if shaped[len(shaped)-1].Code {
		shaped = append(shaped, api.DraftPiece{})
	}
	return shaped, "", true
}
