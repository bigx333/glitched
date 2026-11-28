package main

import (
	"encoding/json"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched/internal/api"
	"glitched/internal/daemon"
	"glitched/internal/plugins"
	"glitched/internal/plugins/bundled"
	"glitched/internal/plugins/pack"
	"glitched/internal/provider/fake"
)

// queueTexts is what the queue over the composer lists, in its order.
func queueTexts(h *harness) []string {
	var out []string
	for _, u := range waiting(h.a.current()) {
		out = append(out, u.Text)
	}
	return out
}

// The messages that wait their turn are listed over the composer, not in
// the timeline, each with what can be done with it: Remove takes one out,
// Move down and Move up move it past its neighbour, Edit changes its words
// in the main composer, ⌘⏎ saving them and Escape leaving them, and Send
// now hands it to the agent's turn. None of it stops the run.
func TestTheQueueOverTheComposerManagesEachMessage(t *testing.T) {
	h, th := asking(t, runTests)
	run := h.a.current().View.Turn.Run
	for _, text := range []string{"First queued.", "Second queued.", "Third queued."} {
		h.a.backend.Send(th.env, th.id(), text, api.AfterActive)
	}
	h.until("the three queued over the composer", func() bool {
		return slices.Equal(queueTexts(h), []string{"First queued.", "Second queued.", "Third queued."}) && h.tt.HasText("Third queued.")
	})
	// The queue's card grows up into sight.
	h.tt.Advance(time.Second)
	for _, e := range entriesOf(h.a.current()) {
		if e.kind == entryUser && e.text != "Run the sidebar tests." {
			t.Fatalf("the timeline lists %q, which waits its turn in the queue", e.text)
		}
	}

	h.click("Remove")
	h.until("the first removed", func() bool { return slices.Equal(queueTexts(h), []string{"Second queued.", "Third queued."}) })
	// The row that went fades out where it was.
	h.tt.Advance(time.Second)
	h.click("Move down")
	h.until("the second moved down", func() bool { return slices.Equal(queueTexts(h), []string{"Third queued.", "Second queued."}) })
	h.click("Move up")
	h.until("the second moved back up", func() bool { return slices.Equal(queueTexts(h), []string{"Second queued.", "Third queued."}) })

	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Key(0, ui.KeyEscape)
	h.until("the edit left", func() bool { _, edit := h.tt.Access("Edit"); return !editOpen(h) && edit })
	h.click("Edit")
	h.until("the edit again", func() bool { return editOpen(h) && h.a.draft == "Second queued." })
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("Second, shorter.")
	h.tt.Key(ui.Cmd, ui.KeyEnter)
	h.until("the edit saved", func() bool {
		return slices.Equal(queueTexts(h), []string{"Second, shorter.", "Third queued."}) && !editOpen(h)
	})
	if v := h.a.current().View; v.Turn == nil || v.Turn.Run != run || v.Run != api.RunWaiting {
		t.Fatalf("saving with ⌘⏎ changed the run: %v, %+v; want it waiting on its approval", v.Run, v.Turn)
	}

	h.click("Send now")
	h.until("the message steered into the turn", func() bool {
		return slices.Equal(queueTexts(h), []string{"Third queued."}) && h.a.current().View.Queued == 1
	})
	if v := h.a.current().View; v.Turn == nil || v.Turn.Run != run {
		t.Fatalf("Send now changed the run: %+v; want the message steered into it", v.Turn)
	}
	h.tt.Advance(time.Second)
}

// The built-in Queue's main.ts and its native copy draw the same row,
// node for node, wherever the row is.
func TestTheBuiltInQueueIsItsNativeCopy(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "queue")
	src, err := fs.Sub(bundled.FS, "queue")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(folder, src); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(folder, "signature.json"))
	key, err := pack.LoadKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := pack.Sign(folder, key); err != nil {
		t.Fatal(err)
	}
	q := make(chan func(), 1024)
	h := plugins.Open(t.TempDir(), plugins.Options{Post: func(fn func()) { q <- fn }, Bundled: os.DirFS(root), ReleaseKeys: []string{key.Public()}})
	t.Cleanup(h.Close)
	s := h.App("queue")
	if s == nil {
		t.Fatalf("the built-in didn't load: %v", h.Failed("queue"))
	}
	for i, r := range []queueRow{
		{Key: "a", Index: 0, Count: 1},
		{Key: "b", Index: 1, Count: 3, Held: true},
		{Key: "c", Index: 2, Count: 3, Editing: true},
	} {
		key := string(rune('a' + i))
		s.SetItems("row", []plugins.PlaceItem{{Key: key, Version: key, Context: r}})
		deadline := time.After(5 * time.Second)
		for s.PlaceView("row", key) == nil && s.Err == nil {
			select {
			case fn := <-q:
				fn()
			case <-deadline:
				t.Fatalf("the built-in drew nothing for %+v: %v", r, s.Err)
			}
		}
		if got, want := s.PlaceView("row", key), queueRowNode(r); !reflect.DeepEqual(got, want) {
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(want)
			t.Errorf("for %+v main.ts drew %s, its native copy %s", r, g, w)
		}
	}
}

// heldQueue is a thread with n messages held in its queue, "Queued turn
// 0" first, laid out; queue folds another in at pos, as the engine would.
func heldQueue(t *testing.T, n int) (h *harness, queue func(text string, pos int64, mode api.DispatchMode)) {
	t.Helper()
	dir := tempDir(t)
	d := engine(t, daemon.Config{Dir: dir}, fake.New(fake.Turn(false)))
	seed(t, d, "/work/glitched", "Queued history")
	h = start(t, dir)
	th := h.thread("Queued history")
	h.a.select_(th)
	h.until("initial snapshot", func() bool { return th.Transcript != nil && th.Transcript.Cursor.Seq > 0 })
	tr := th.Transcript
	queue = func(text string, pos int64, mode api.DispatchMode) {
		applyTo(t, tr, tr.Cursor.Log, api.MessageQueued{Message: api.NewID(), Text: text, Pos: pos, Mode: mode, Held: mode == api.Defer})
		h.a.changed()
	}
	for i := range n {
		queue(fmt.Sprintf("Queued turn %d", i), int64(i), api.Defer)
	}
	h.tt.Advance(time.Second)
	return h, queue
}

// removeOf is whether the focus is on the Remove of the row showing text,
// as drawn: a row scrolled out of the queue's sight shows nothing.
func removeOf(h *harness, text string) bool {
	row, ok := h.tt.Find(text)
	if !ok || row.H <= 0 {
		return false
	}
	n, ok := focusedNode(h)
	if !ok || n.Name != "Remove" || n.Bounds.H <= 0 {
		return false
	}
	mid := n.Bounds.Y + n.Bounds.H/2
	return mid > row.Y-4 && mid < row.Y+row.H+4
}

// tabToRemoveOf tabs till the Remove of the row showing text has the focus.
func tabToRemoveOf(t *testing.T, h *harness, text string) {
	t.Helper()
	for range 400 {
		if removeOf(h, text) {
			return
		}
		h.tt.Key(0, ui.KeyTab)
		h.tt.Frame()
	}
	t.Fatalf("setup: Tab never reached the Remove of %q: %q", text, h.tt.Texts())
}

// A queued message's row keeps the keyboard focus as messages are queued
// ahead of it: the focus follows the message, not the place it was in.
func TestAQueuedRowKeepsTheFocus(t *testing.T) {
	h, queue := heldQueue(t, 12)
	tabToRemoveOf(t, h, "Queued turn 3")
	queue("New first", -1, api.RestartActive)
	queue("New second", -2, api.RestartActive)
	h.tt.Frame()
	if !removeOf(h, "Queued turn 3") {
		t.Fatalf("after two messages queued ahead, the focus left turn 3's Remove: %q", h.tt.Texts())
	}
}

// The queue scrolls to keep the row with the focus in sight as messages
// queued ahead of it push it past the queue's end.
func TestTheQueueKeepsTheFocusedRowInSight(t *testing.T) {
	h, queue := heldQueue(t, 12)
	tabToRemoveOf(t, h, "Queued turn 5")
	for i := range 4 {
		queue(fmt.Sprintf("New %d", i), int64(-1-i), api.RestartActive)
	}
	h.tt.Frame()
	if !removeOf(h, "Queued turn 5") {
		r, _ := h.tt.Find("Queued turn 5")
		n, _ := focusedNode(h)
		t.Fatalf("after four messages queued ahead, turn 5 is drawn at %v and the focus, on %q, at %v; want both in sight", r, n.Name, n.Bounds)
	}
}

// Each of a row's actions sits where the same action sits in the other
// rows, whether or not the row can move up or down.
func TestTheQueuesActionsLineUpAcrossRows(t *testing.T) {
	h, _ := heldQueue(t, 3)
	xs := map[string][]float32{}
	for _, n := range h.tt.AccessAll() {
		switch n.Name {
		case "Send now", "Edit", "Move up", "Move down", "Remove":
			xs[n.Name] = append(xs[n.Name], n.Bounds.X)
		}
	}
	for _, a := range []struct {
		name string
		rows int
	}{{"Send now", 3}, {"Edit", 3}, {"Remove", 3}, {"Move up", 2}, {"Move down", 2}} {
		name := a.name
		if len(xs[name]) != a.rows {
			t.Errorf("%d of %s, want %d", len(xs[name]), name, a.rows)
			continue
		}
		for _, x := range xs[name] {
			if x != xs[name][0] {
				t.Errorf("%s at x %v across the rows; want them lined up", name, xs[name])
				break
			}
		}
	}
}

// inkWidth is how wide the text at r is drawn: from the first column of
// its box with a pixel that stands out from the queue's ground just over
// the box to the last. It looks down the whole box, not along one row, so
// that where the text falls between pixels doesn't move its ends; and the
// frosted ground shifts a little with what's behind it, so a pixel counts
// only as far from its ground as text is drawn.
func inkWidth(img *image.RGBA, r ui.Rect) float32 {
	above := int(r.Y) - 1
	first, last := -1, -1
	for x := int(r.X); x <= int(r.X+r.W); x++ {
		g := img.RGBAAt(x, above)
		for y := int(r.Y); y <= int(r.Y+r.H); y++ {
			p := img.RGBAAt(x, y)
			if max(absDiff(p.R, g.R), absDiff(p.G, g.G), absDiff(p.B, g.B)) > 32 {
				if first < 0 {
					first = x
				}
				last = x
				break
			}
		}
	}
	if first < 0 {
		return 0
	}
	return float32(last - first + 1)
}

// At the window's narrowest, a short queued message shows whole, drawn as
// wide as at a wide window: the row's actions give way to it.
func TestAQueuedMessageFitsAtTheNarrowestWindow(t *testing.T) {
	h, th := asking(t, runTests)
	messages := []string{"Then update the docs.", "Dark beta 241", "Finally, open a pull request today."}
	for _, text := range messages {
		h.a.backend.Send(th.env, th.id(), text, api.AfterActive)
	}
	h.until("the queued messages", func() bool { return h.a.current().View.Queued == 3 && h.tt.HasText(messages[2]) })
	h.tt.SetSize(1320, 860)
	h.tt.Advance(time.Second)
	if !labelled(t, h.tt) {
		t.Errorf("at 1320 points, with room for every message, Send now has no label")
	}
	label := sendNows(t, h.tt)[0].Bounds.W
	h.tt.SetSize(760, 860)
	h.tt.Advance(time.Second)
	if labelled(t, h.tt) {
		t.Errorf("at 760 points Send now keeps its label")
	}
	icon := sendNows(t, h.tt)[0].Bounds.W
	if r, _ := h.tt.Find(messages[2]); r.W-(label-icon) >= natural(messages[2]) {
		t.Fatalf("setup: at 760 points %q would show whole beside a labelled Send now", messages[2])
	}
	for _, s := range messages {
		r, ok := h.tt.Find(s)
		if !ok {
			t.Fatalf("no %q in %q", s, h.tt.Texts())
		}
		if w, want := inkWidth(h.tt.Image(), r), inkOf(t, s); w < want-1 || want < 8 {
			t.Errorf("%q at %+v is drawn %.0f points wide; want %.0f as drawn alone", s, r, w, want)
		}
	}
	for _, name := range []string{"Send now", "Edit", "Remove"} {
		if n, ok := h.tt.Access(name); !ok || n.Bounds.X+n.Bounds.W > 760 {
			t.Errorf("%s at %+v, want it in the window", name, n.Bounds)
		}
	}
}

// focusedNode is what has the keyboard focus, as assistive technology
// reads it.
func focusedNode(h *harness) (ui.AccessInfo, bool) {
	for _, n := range h.tt.AccessAll() {
		if n.Focused {
			return n, true
		}
	}
	return ui.AccessInfo{}, false
}

// tabTo tabs till name has the focus.
func tabTo(t *testing.T, h *harness, name string) {
	t.Helper()
	for range 150 {
		if n, ok := focusedNode(h); ok && n.Name == name {
			return
		}
		h.tt.Key(0, ui.KeyTab)
		h.tt.Frame()
	}
	t.Fatalf("Tab never reached %q", name)
}

// A queued message's words are edited from the keyboard alone: Edit
// gives the focus to the main composer, holding them; saved, the focus
// stays in the composer, the user's draft back in it, and left, it goes
// back to the row's Edit.
func TestAQueuedMessageIsEditedFromTheKeyboard(t *testing.T) {
	h := enterReady(t, burst{}, "Start work.")
	h.until("the agent at work", func() bool { return h.a.current().View.Run == api.RunRunning })
	th := h.a.current()
	h.a.backend.Send(th.env, th.id(), "The queued text", api.AfterActive)
	h.until("the queued row", func() bool { _, edit := h.tt.Access("Edit"); return len(queueTexts(h)) == 1 && edit })
	tabTo(t, h, "Edit")
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	h.tt.Frame()
	if n, ok := focusedNode(h); !ok || !n.Multiline || !editOpen(h) {
		t.Fatalf("Edit gave the focus to %+v; want the composer, editing", n)
	}
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("Changed by keyboard")
	h.tt.Key(0, ui.KeyEnter)
	h.until("the edit saved", func() bool { q := queueTexts(h); return len(q) == 1 && q[0] == "Changed by keyboard" })
	h.tt.Frame()
	if n, ok := focusedNode(h); !ok || !n.Multiline || editOpen(h) {
		t.Errorf("after the save the focus is on %+v; want the composer", n)
	}
	tabTo(t, h, "Edit")
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	h.tt.Frame()
	h.tt.Type("Discard this")
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	h.tt.Frame()
	if n, ok := focusedNode(h); !ok || n.Name != "Edit" {
		t.Errorf("after Escape the focus is on %+v; want the row's Edit", n)
	}
	if q := queueTexts(h); editOpen(h) || q[0] != "Changed by keyboard" {
		t.Fatalf("Escape kept the edit: %q", q)
	}
}
