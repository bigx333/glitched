package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched/internal/api"
	"glitched/internal/daemon"
	"glitched/internal/provider/fake"
)

// queueCard is the queue's card as drawn, and whether it is.
func queueCard(h *harness) (ui.Rect, bool) {
	n, ok := h.tt.Access("Queued messages")
	return n.Bounds, ok && n.Bounds.H > 0
}

// frames steps the window's clock by 16 ms n times, giving the card's
// height after each step.
func frames(h *harness, n int) []float32 {
	var hs []float32
	for range n {
		h.tt.Advance(16 * time.Millisecond)
		r, _ := queueCard(h)
		hs = append(hs, r.H)
	}
	return hs
}

// growing is whether hs rises from below last to last, never falling.
func growing(hs []float32, last float32) bool {
	if len(hs) == 0 || hs[0] >= last-1 {
		return false
	}
	for i := 1; i < len(hs); i++ {
		if hs[i] < hs[i-1]-0.01 {
			return false
		}
	}
	return hs[len(hs)-1] > last-0.5 && hs[len(hs)-1] < last+0.5
}

// rowOpacity is how far in the row of the queued message id is.
func rowOpacity(h *harness, id api.ID) float32 { return h.a.queueFade[id] }

// A message coming into an empty queue grows the queue's card up out of
// the composer, and fades its row in where it settles: the row is in its
// place from the first frame, its Edit there to click.
func TestTheQueueGrowsAsItsFirstMessageComesIn(t *testing.T) {
	h, th, d := askingOn(t)
	submit(t, d, th.id(), api.MessageDispatch{Text: "then update the changelog", Mode: api.AfterActive})
	h.until("the queued row", func() bool { _, ok := h.tt.Access("Edit"); return ok && len(waiting(h.a.current())) == 1 })
	id := waiting(h.a.current())[0].Message
	edit, _ := h.tt.Access("Edit")
	if op := rowOpacity(h, id); op > 0.5 {
		t.Errorf("the row's first frame is %.2f in; want it fading in", op)
	}
	hs := frames(h, 24)
	card, _ := queueCard(h)
	if !growing(hs, card.H) {
		t.Errorf("the card's heights frame by frame: %v; want them growing to %.1f", hs, card.H)
	}
	if op := rowOpacity(h, id); op < 0.999 {
		t.Errorf("after 380 ms the row is %.2f in", op)
	}
	if settled, _ := h.tt.Access("Edit"); settled.Bounds != edit.Bounds {
		t.Errorf("Edit moved from %+v in the row's first frame to %+v; want it where it settles from the first", edit.Bounds, settled.Bounds)
	}
	if room := h.a.queueRoom(h.a.current()); room < card.H || room > card.H+queueGap+0.5 {
		t.Errorf("the timeline leaves the queue %.1f; its card is %.1f high", room, card.H)
	}
}

// A second message grows the card from where it was, and the new row
// fades in, the first rising with the card's edge.
func TestTheQueueGrowsAsAnotherMessageComesIn(t *testing.T) {
	h, th, d := askingOn(t)
	submit(t, d, th.id(), api.MessageDispatch{Text: "first queued", Mode: api.AfterActive})
	h.until("the first row", func() bool { return len(waiting(h.a.current())) == 1 })
	h.tt.Advance(time.Second)
	one, _ := queueCard(h)
	before := mustFind(t, h, "first queued")
	submit(t, d, th.id(), api.MessageDispatch{Text: "second queued", Mode: api.AfterActive})
	h.until("the second row", func() bool { return len(waiting(h.a.current())) == 2 && h.tt.HasText("second queued") })
	if at := mustFind(t, h, "first queued"); at.Y != before.Y {
		t.Errorf("as the second row comes in, the first jumps from %.1f to %.1f; want it rising with the card's edge", before.Y, at.Y)
	}
	hs := frames(h, 24)
	two, _ := queueCard(h)
	if two.H <= one.H || !growing(hs, two.H) || hs[0] < one.H {
		t.Errorf("from one row at %.1f, the card's heights frame by frame: %v; want them growing to %.1f", one.H, hs, two.H)
	}
	if one.Y+one.H != two.Y+two.H {
		t.Errorf("the card's bottom moved from %.1f to %.1f; want it on the composer", one.Y+one.H, two.Y+two.H)
	}
}

// The last message leaving folds the card down into the composer, its row
// fading where it was; then neither the card nor its room are left.
func TestTheQueueFoldsAsItsLastMessageGoes(t *testing.T) {
	h, th, d := askingOn(t)
	submit(t, d, th.id(), api.MessageDispatch{Text: "then update the changelog", Mode: api.AfterActive})
	h.until("the queued row", func() bool { return len(waiting(h.a.current())) == 1 })
	h.tt.Advance(time.Second)
	card, _ := queueCard(h)
	h.a.backend.CancelQueued(th.env, th.id(), waiting(th)[0].Message)
	h.until("the message gone", func() bool { return len(waiting(h.a.current())) == 0 })
	hs := frames(h, 3)
	mid, drawn := queueCard(h)
	if !drawn || mid.H >= card.H || mid.H <= 0 || hs[2] >= hs[0] {
		t.Errorf("frames after the last message went, the card is %v high (drawn %v); want it folding from %.1f", hs, drawn, card.H)
	}
	if room := h.a.queueRoom(h.a.current()); room <= 0 || room > mid.H+queueGap+0.5 {
		t.Errorf("the timeline leaves the folding card %.1f; it's %.1f high", room, mid.H)
	}
	if len(h.a.queueShown) != 1 || !h.a.queueShown[0].ghost {
		t.Fatalf("the card draws %+v; want the row that went, fading", h.a.queueShown)
	}
	if op := rowOpacity(h, h.a.queueShown[0].u.Message); op <= 0 || op >= 1 {
		t.Errorf("the row that went is %.2f in; want it fading", op)
	}
	if ghost := h.a.queueShown[0].u; ghost.Text != "then update the changelog" {
		t.Errorf("the row fading is %q", ghost.Text)
	}
	h.tt.Advance(time.Second)
	if _, drawn := queueCard(h); drawn || h.a.queueRoom(h.a.current()) != 0 || len(h.a.queueShown) != 0 {
		t.Errorf("once folded, the card is drawn %v, its room %.1f, its rows %d", drawn, h.a.queueRoom(h.a.current()), len(h.a.queueShown))
	}

}

// Shown on a thread switch, or with less motion asked for, the queue is
// as it settles from its first frame.
func TestTheQueueIsAtOnceAsItSettlesWhenItShouldntMove(t *testing.T) {
	dir := tempDir(t)
	d := engine(t, daemon.Config{Dir: dir}, fake.New(fake.Turn(false)))
	seed(t, d, "/work/glitched", "Queued history")
	seed(t, d, "/work/glitched", "Other thread")
	h := start(t, dir)
	queued := h.thread("Queued history")
	other := h.thread("Other thread")
	h.a.select_(queued)
	h.until("the transcript", func() bool { return queued.Transcript != nil && queued.Transcript.Cursor.Seq > 0 })
	tr := queued.Transcript
	for i := range 2 {
		applyTo(t, tr, tr.Cursor.Log, api.MessageQueued{Message: api.NewID(), Text: fmt.Sprintf("Held turn %d", i), Pos: int64(i), Mode: api.Defer, Held: true})
	}
	h.a.changed()
	h.tt.Advance(time.Second)
	settled, _ := queueCard(h)
	h.a.select_(other)
	h.tt.Advance(time.Second)
	h.a.select_(queued)
	h.tt.Frame()
	if card, _ := queueCard(h); card.H != settled.H {
		t.Errorf("back on the thread, the card's first frame is %.1f high; want %.1f, as it settles", card.H, settled.H)
	}
	for _, u := range waiting(h.a.current()) {
		if op := rowOpacity(h, u.Message); op != 1 {
			t.Errorf("back on the thread, a row's first frame is %.2f in", op)
		}
	}

	h.tt.SetPreferences(ui.Preferences{ReduceMotion: true, TextScale: 1})
	applyTo(t, tr, tr.Cursor.Log, api.MessageQueued{Message: api.NewID(), Text: "With less motion", Pos: 5, Mode: api.Defer, Held: true})
	h.a.changed()
	h.tt.Frame()
	h.tt.Frame()
	card, _ := queueCard(h)
	h.tt.Advance(time.Second)
	if after, _ := queueCard(h); after.H != card.H || after.H <= settled.H {
		t.Errorf("with less motion, a row coming in makes the card %.1f high in its first frames, then %.1f", card.H, after.H)
	}
	q := waiting(h.a.current())
	if op := rowOpacity(h, q[len(q)-1].Message); op != 1 {
		t.Errorf("with less motion, the new row is %.2f in", op)
	}
}

// Moved from the keyboard, the queue's rows trade places at once, the
// card as it was.
func TestReorderingTheQueueFromTheKeyboardIsAtOnce(t *testing.T) {
	h, th, d := askingOn(t)
	for _, text := range []string{"Queued turn 0", "Queued turn 1"} {
		submit(t, d, th.id(), api.MessageDispatch{Text: text, Mode: api.AfterActive})
	}
	h.until("the rows", func() bool { return len(queueTexts(h)) == 2 })
	h.tt.Advance(time.Second)
	card, _ := queueCard(h)
	tabTo(t, h, "Move down")
	first, second := mustFind(t, h, "Queued turn 0"), mustFind(t, h, "Queued turn 1")
	h.tt.Key(0, ui.KeyEnter)
	h.until("the move", func() bool { q := queueTexts(h); return len(q) == 2 && q[0] == "Queued turn 1" })
	if a, b := mustFind(t, h, "Queued turn 1"), mustFind(t, h, "Queued turn 0"); a.Y != first.Y || b.Y != second.Y {
		t.Errorf("a frame after the move, the rows are at %.1f and %.1f; want them traded at once, %.1f and %.1f", a.Y, b.Y, first.Y, second.Y)
	}
	if after, _ := queueCard(h); after != card {
		t.Errorf("the move moved the card from %+v to %+v", card, after)
	}
	for _, u := range waiting(h.a.current()) {
		if op := rowOpacity(h, u.Message); op != 1 {
			t.Errorf("a row moved is %.2f in", op)
		}
	}
}

// mustFind is where the window shows s.
func mustFind(t *testing.T, h *harness, s string) ui.Rect {
	t.Helper()
	r, ok := h.tt.Find(s)
	if !ok {
		t.Fatalf("no %q in %q", s, h.tt.Texts())
	}
	return r
}
