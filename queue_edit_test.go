package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched/internal/api"
	"glitched/internal/daemon"
	"glitched/internal/provider"
	"glitched/internal/provider/fake"
)

// queuedPaste is the long paste the queued message of queuedPieces carries.
var queuedPaste = strings.Repeat("Traceback line\n", 140)

// queuedPieces is the app on a thread waiting on an approval, with the
// user's own half-typed draft in the composer and one message queued
// from pieces: words, a file chip, a long paste and an image. Another
// client queued it, as the engine has it: this app has never seen its
// image's bytes.
func queuedPieces(t *testing.T) (h *harness, th thread, img api.Image) {
	t.Helper()
	h, th, d := askingOn(t)
	data := pngOf(t, 30, 20, false)
	img = imageOf(data, "image/png", 30, 20)
	img.Name = "Pasted image 1"
	draft := &api.Draft{Words: "fix the tests", Attachments: []api.DraftAttachment{
		{Name: "go.mod", Detail: "1 KB", Path: "/work/go.mod"},
		{Name: "Pasted text", Detail: "140 lines", Text: queuedPaste},
		{Name: img.Name, Detail: sizeLabel(img.Size), Image: img.Hash},
	}}
	submit(t, d, th.id(), api.MessageDispatch{Text: queuedText("fix the tests"), Mode: api.AfterActive, Draft: draft, Images: []api.Image{img}})
	h.until("the queued message", func() bool { return len(queueTexts(h)) == 1 && h.tt.HasText("fix the tests") })
	h.a.draft = "my own draft"
	h.tt.Advance(time.Second)
	return h, th, img
}

// askingOn is asking, with its engine.
func askingOn(t *testing.T) (*harness, thread, *daemon.Daemon) {
	t.Helper()
	return askingOnScript(t, runTests)
}

// askingOnScript is askingOn, its engine's turns script.
func askingOnScript(t *testing.T, script []provider.Event) (*harness, thread, *daemon.Daemon) {
	t.Helper()
	dir := tempDir(t)
	d := engine(t, daemon.Config{Dir: dir}, fake.New(script))
	h := start(t, dir)
	h.a.draft = "Run the sidebar tests."
	h.tt.Frame()
	h.click("Send")
	h.until("the approval card", func() bool { return h.tt.HasText("Approval needed") })
	h.tt.Advance(time.Second)
	return h, h.a.current(), d
}

// submit gives d's thread id body, as another client would.
func submit(t *testing.T, d *daemon.Daemon, id api.ID, body api.Intent) {
	t.Helper()
	if _, err := d.Endpoint().Submit(context.Background(), api.Command{ID: api.NewID(), Target: id, Body: body}); err != nil {
		t.Fatal(err)
	}
}

// queuedText is the text the agent gets for the queued message of
// queuedPieces with words.
func queuedText(words string) string {
	return words + "\n\n@/work/go.mod\n\n" + strings.TrimSpace(queuedPaste)
}

// chipNames are the composer's chips' names, in order.
func chipNames(a *app) []string {
	var out []string
	for _, at := range a.attachments {
		out = append(out, at.name)
	}
	return out
}

// editOpen is whether the composer edits a queued message, as it says.
func editOpen(h *harness) bool {
	return h.a.queueEditing.on() && h.tt.HasText("Editing queued message")
}

// queuedEdits are the QueueEdits the thread has on their way, or refused.
func queuedEdits(th thread) int {
	n := 0
	for _, p := range th.Pending {
		if _, ok := p.Body.(api.QueueEdit); ok {
			n++
		}
	}
	return n
}

// Edit takes the queued message into the main composer, words, chips and
// image, under a bar that says so, and sets the user's own draft aside:
// Send is Save, with no Queue or Stop beside it, and the row reads
// Editing with a Cancel.
func TestEditTakesTheQueuedMessageIntoTheComposer(t *testing.T) {
	h, _, img := queuedPieces(t)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	a := h.a
	if a.draft != "fix the tests" || a.code.on {
		t.Errorf("the composer holds %q (code %v); want the queued words", a.draft, a.code.on)
	}
	if got := chipNames(a); !slices.Equal(got, []string{"go.mod", "Pasted text", "Pasted image 1"}) {
		t.Fatalf("the composer's chips are %q", got)
	}
	if at := a.attachments[0]; at.path != "/work/go.mod" {
		t.Errorf("the file chip's path is %q", at.path)
	}
	if at := a.attachments[1]; at.text != queuedPaste {
		t.Errorf("the paste chip holds %d characters, want %d", len(at.text), len(queuedPaste))
	}
	if at := a.attachments[2]; at.img == nil || at.img.Hash != img.Hash {
		t.Fatalf("the image chip is %+v; want the queued image", at.img)
	}
	h.until("the image's picture", func() bool { return a.attachments[2].thumb != nil })
	if a.message(a.current()) != queuedText("fix the tests") {
		t.Errorf("the composer's message is %q; want the queued one's", a.message(a.current()))
	}
	for _, name := range []string{"Save", "Cancel"} {
		if _, ok := h.tt.Access(name); !ok {
			t.Errorf("no %s while editing: %q", name, h.tt.Texts())
		}
	}
	for _, name := range []string{"Queue", "Stop", "Send", "Edit"} {
		if n, ok := h.tt.Access(name); ok {
			t.Errorf("%s shows while editing, at %+v", name, n.Bounds)
		}
	}
	if !h.tt.HasText("Editing") || !h.tt.HasText("Enter to save · Esc to cancel") {
		t.Errorf("the row and the bar say %q", h.tt.Texts())
	}
}

// Enter saves the edit back into its place in the queue, sending nothing
// to the agent, and the user's own draft comes back.
func TestEnterSavesTheEditIntoTheQueue(t *testing.T) {
	h, th, img := queuedPieces(t)
	run := th.View.Turn.Run
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("fix the tests, and skip the flaky one")
	h.tt.Key(0, ui.KeyEnter)
	h.until("the edit saved", func() bool {
		q := waiting(h.a.current())
		return len(q) == 1 && q[0].Text == queuedText("fix the tests, and skip the flaky one")
	})
	u := waiting(h.a.current())[0]
	if u.Draft == nil || u.Draft.Words != "fix the tests, and skip the flaky one" || len(u.Draft.Attachments) != 3 || len(u.Images) != 1 || u.Images[0].Hash != img.Hash {
		t.Errorf("saved as draft %+v with images %+v; want the new words and the same chips and image", u.Draft, u.Images)
	}
	if h.a.queueEditing.on() || h.a.draft != "my own draft" || len(h.a.attachments) != 0 {
		t.Errorf("after the save the composer holds %q and %q, editing %v; want the user's own draft back", h.a.draft, chipNames(h.a), h.a.queueEditing.on())
	}
	if v := h.a.current().View; v.Turn == nil || v.Turn.Run != run || v.Run != api.RunWaiting || v.Queued != 1 {
		t.Fatalf("saving changed the run: %v, %+v, queued %d", v.Run, v.Turn, v.Queued)
	}
}

// Escape leaves the queued message as it was, and gives the user's draft
// back; so does Cancel in its row.
func TestEscapeAndCancelLeaveTheQueuedMessageAsItWas(t *testing.T) {
	h, th, _ := queuedPieces(t)
	for _, leave := range []func(){
		func() { h.tt.Key(0, ui.KeyEscape) },
		func() { h.click("Cancel") },
	} {
		h.click("Edit")
		h.until("the edit", func() bool { return editOpen(h) })
		h.tt.Key(ui.Cmd, ui.KeyA)
		h.tt.Type("thrown away")
		h.tt.Frame()
		leave()
		h.tt.Advance(time.Second)
		if h.a.queueEditing.on() || h.tt.HasText("Editing queued message") || h.a.draft != "my own draft" || len(h.a.attachments) != 0 {
			t.Fatalf("after leaving, editing %v, the composer holds %q and %q", h.a.queueEditing.on(), h.a.draft, chipNames(h.a))
		}
		if q := queueTexts(h); len(q) != 1 || q[0] != queuedText("fix the tests") || queuedEdits(th) != 0 {
			t.Fatalf("leaving changed the queue to %q, %d edits sent", q, queuedEdits(th))
		}
	}
}

// A save that changes nothing sends nothing.
func TestAnUntouchedSaveSendsNothing(t *testing.T) {
	h, th, _ := queuedPieces(t)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Advance(time.Second)
	if h.a.queueEditing.on() || h.a.draft != "my own draft" {
		t.Fatalf("Enter left the edit open, or the draft %q", h.a.draft)
	}
	if n := queuedEdits(th); n != 0 || len(h.a.queueSaves) != 0 {
		t.Fatalf("an untouched save sent %d edits (%d kept)", n, len(h.a.queueSaves))
	}
}

// A queued message's images are edited as its chips are: one removed
// goes, one pasted comes, and the engine keeps the new one's bytes.
func TestAQueuedMessagesImagesAreEditedInTheComposer(t *testing.T) {
	h, _, _ := queuedPieces(t)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.click("Remove Pasted image 1")
	data := pngOf(t, 24, 24, false)
	h.a.pasteImage(data)
	h.prepared()
	fresh := *h.a.attachments[len(h.a.attachments)-1].img
	h.tt.Frame()
	h.click("Save")
	h.until("the images saved", func() bool {
		q := waiting(h.a.current())
		return len(q) == 1 && len(q[0].Images) == 1 && q[0].Images[0].Hash == fresh.Hash
	})
	var got []byte
	h.a.backend.Image(h.local(), fresh.Hash, func(data []byte, _ string, err error) { got = data })
	h.until("the new image's bytes", func() bool { return got != nil })
	if !bytes.Equal(got, fresh.Data) {
		t.Errorf("the engine keeps %d bytes for the new image, want %d", len(got), len(fresh.Data))
	}
	if u := waiting(h.a.current())[0]; u.Text != queuedText("fix the tests") {
		t.Errorf("the images' edit changed the text to %q", u.Text)
	}
}

// A message queued with words alone, as an older client or the engine
// queues it, is edited as its text.
func TestAQueuedMessageWithoutPiecesIsEditedAsItsText(t *testing.T) {
	h, th := asking(t, runTests)
	h.a.backend.Send(th.env, th.id(), "Plain\n\nwords", api.AfterActive)
	h.until("the queued message", func() bool { return len(queueTexts(h)) == 1 })
	h.tt.Advance(time.Second)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	if h.a.draft != "Plain\n\nwords" || len(h.a.attachments) != 0 {
		t.Fatalf("the composer holds %q and %q", h.a.draft, chipNames(h.a))
	}
}

// An edit the engine refuses, as the message went meanwhile, comes back
// to the composer after the user's own draft, with a toast, and isn't
// also listed as a failed command.
func TestARefusedSaveComesBackToTheComposer(t *testing.T) {
	h, queue := heldQueue(t, 0)
	// Queued here only: the engine doesn't have it, and refuses its edit.
	queue("Gone already", 0, api.Defer)
	h.a.draft = "mine"
	h.tt.Advance(time.Second)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("Changed meanwhile")
	h.tt.Key(0, ui.KeyEnter)
	h.until("the refusal's toast", func() bool { return h.tt.HasText("Couldn't edit the queued message") })
	h.tt.Frame()
	if h.a.draft != "mine\n\nChanged meanwhile" || h.a.queueEditing.on() {
		t.Errorf("after the refusal the composer holds %q, editing %v; want the user's draft, then the edit", h.a.draft, h.a.queueEditing.on())
	}
	if n := queuedEdits(h.a.current()); n != 0 {
		t.Errorf("the refused edit is still listed, %d times", n)
	}
}

// An edit whose message leaves the queue ends on its own: untouched, the
// user's draft comes back; changed, the changes and the user's draft are
// both in the composer.
func TestAnEditEndsOnItsOwnAsItsMessageGoes(t *testing.T) {
	for _, changed := range []bool{false, true} {
		h, th, _ := queuedPieces(t)
		h.click("Edit")
		h.until("the edit", func() bool { return editOpen(h) })
		if changed {
			h.tt.Key(ui.Cmd, ui.KeyA)
			h.tt.Type("changed words")
			h.tt.Frame()
		}
		h.a.backend.CancelQueued(th.env, th.id(), waiting(th)[0].Message)
		h.until("the message gone", func() bool { return len(queueTexts(h)) == 0 })
		h.tt.Advance(time.Second)
		if h.a.queueEditing.on() || h.tt.HasText("Editing queued message") {
			t.Fatalf("changed %v: the edit stays open with its message gone", changed)
		}
		want, chips := "my own draft", 0
		if changed {
			want, chips = "changed words\n\nmy own draft", 3
		}
		if h.a.draft != want || len(h.a.attachments) != chips {
			t.Errorf("changed %v: the composer holds %q and %q; want %q and %d chips", changed, h.a.draft, chipNames(h.a), want, chips)
		}
	}
}

// Leaving the thread ends its edit as the message going does.
func TestLeavingTheThreadEndsItsEdit(t *testing.T) {
	h, _, _ := queuedPieces(t)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.a.startIn(draft{})
	h.tt.Advance(time.Second)
	if h.a.queueEditing.on() || h.a.draft != "my own draft" || len(h.a.attachments) != 0 {
		t.Fatalf("in a new draft, editing %v, the composer holds %q and %q", h.a.queueEditing.on(), h.a.draft, chipNames(h.a))
	}
}

// Edit on a second row ends the first's edit: the second's message is in
// the composer, and leaving it gives the user's own draft back.
func TestASecondEditEndsTheFirst(t *testing.T) {
	h, th, _ := queuedPieces(t)
	h.a.backend.Send(th.env, th.id(), "then update the changelog", api.AfterActive)
	h.until("the second row", func() bool { return len(queueTexts(h)) == 2 })
	h.a.draft = "my own draft"
	h.tt.Advance(time.Second)
	h.click("Edit")
	h.until("the first's edit", func() bool { return editOpen(h) && h.a.draft == "fix the tests" })
	h.click("Edit")
	h.until("the second's edit", func() bool { return h.a.draft == "then update the changelog" })
	if len(h.a.attachments) != 0 {
		t.Errorf("the second's edit holds the first's chips: %q", chipNames(h.a))
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Advance(time.Second)
	if h.a.queueEditing.on() || h.a.draft != "my own draft" || len(h.a.attachments) != 0 {
		t.Fatalf("after the second's edit, the composer holds %q and %q", h.a.draft, chipNames(h.a))
	}
}

// While the agent works, ⌘⏎, which queues a draft, saves an edit: it
// neither queues another message nor stops the agent, and there's no Stop
// beside Save.
func TestCmdEnterSavesAnEditWhileTheAgentWorks(t *testing.T) {
	h := enterReady(t, burst{}, "Start work.")
	h.until("the agent at work", func() bool { return h.a.current().View.Run == api.RunRunning })
	th := h.a.current()
	h.a.backend.Send(th.env, th.id(), "The queued text", api.AfterActive)
	h.until("the queued row", func() bool { return len(queueTexts(h)) == 1 })
	h.tt.Advance(time.Second)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	if _, ok := h.tt.Access("Stop"); ok {
		t.Errorf("Stop shows while editing")
	}
	// Emptied, the edit has nothing to save: ⌘⏎ doesn't stop the agent
	// as it would with an empty composer.
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Key(0, ui.KeyBackspace)
	h.tt.Key(ui.Cmd, ui.KeyEnter)
	h.tt.Advance(time.Second)
	if v := h.a.current().View; v.Run != api.RunRunning || !editOpen(h) {
		t.Fatalf("⌘⏎ in an emptied edit left the run %v, editing %v", v.Run, editOpen(h))
	}
	h.tt.Type("Changed by keyboard")
	h.tt.Key(ui.Cmd, ui.KeyEnter)
	h.until("the edit saved", func() bool { q := queueTexts(h); return len(q) == 1 && q[0] == "Changed by keyboard" })
	h.tt.Advance(time.Second)
	if v := h.a.current().View; v.Run != api.RunRunning || v.Queued != 1 {
		t.Fatalf("⌘⏎ while editing left the run %v with %d queued", v.Run, v.Queued)
	}
}

// Another writer of the composer, as Edit & resend, ends an open edit
// first, so the queued message is left as it was.
func TestEditAndResendEndsAnOpenEdit(t *testing.T) {
	h, th, _ := queuedPieces(t)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	// The message in the timeline, not the thread's row in the sidebar,
	// which its title is.
	var msg ui.Rect
	for _, n := range h.tt.AccessAll() {
		if n.Name == "Run the sidebar tests." && n.Bounds.X > h.a.sidebarWidth+200 {
			msg = n.Bounds
		}
	}
	if msg.W == 0 {
		t.Fatalf("no message in the timeline: %q", h.tt.Texts())
	}
	h.tt.Move(800, 30)
	h.tt.Advance(time.Second)
	h.tt.Move(msg.X+msg.W/2, msg.Y+msg.H/2)
	h.tt.Advance(time.Second)
	settlePlugins(t, h.a, h.tt, h.p)
	h.click("Edit & resend")
	h.tt.Advance(time.Second)
	if h.a.queueEditing.on() || h.a.draft != "Run the sidebar tests." || len(h.a.attachments) != 0 {
		t.Fatalf("after Edit & resend, editing %v, the composer holds %q and %q", h.a.queueEditing.on(), h.a.draft, chipNames(h.a))
	}
	if queuedEdits(th) != 0 || queueTexts(h)[0] != queuedText("fix the tests") {
		t.Fatalf("Edit & resend changed the queued message")
	}
}

// Edit & resend brings a message back whole: its words, its chips and
// its images.
func TestEditAndResendBringsBackTheChipsAndImages(t *testing.T) {
	h, th, eng := askingOn(t)
	data := pngOf(t, 30, 20, false)
	img := imageOf(data, "image/png", 30, 20)
	img.Name = "Pasted image 1"
	d := &api.Draft{Words: "look", Attachments: []api.DraftAttachment{
		{Name: "go.mod", Detail: "1 KB", Path: "/work/go.mod"},
		{Name: img.Name, Detail: sizeLabel(img.Size), Image: img.Hash},
	}}
	submit(t, eng, th.id(), api.MessageDispatch{Text: "look\n\n@/work/go.mod", Mode: api.SteerActive, Draft: d, Images: []api.Image{img}})
	h.until("the message", func() bool {
		for _, e := range entriesOf(h.a.current()) {
			if e.kind == entryUser && e.text == "look\n\n@/work/go.mod" && e.note == "" {
				return true
			}
		}
		return false
	})
	h.tt.Advance(time.Second)
	pointAt(t, h, "look")
	h.click("Edit & resend")
	h.tt.Frame()
	if h.a.draft != "look" || !slices.Equal(chipNames(h.a), []string{"go.mod", "Pasted image 1"}) {
		t.Fatalf("Edit & resend put %q and %q in the composer", h.a.draft, chipNames(h.a))
	}
	if at := h.a.attachments[1]; at.img == nil || at.img.Hash != img.Hash {
		t.Fatalf("the image chip is %+v", at.img)
	}
	h.until("the image's bytes", func() bool { im := h.a.attachments[1].img; return im.Data != nil })
	if !bytes.Equal(h.a.attachments[1].img.Data, data) {
		t.Errorf("the image chip holds other bytes")
	}
}

// A file chip from a server's message, edited or sent again, goes to
// that server's threads only: anywhere else, it stays, saying so.
func TestAChipFromAServersMessageIsOnlyOnThatServer(t *testing.T) {
	h := machines(t)
	a := h.a
	rot := h.thread("Rotate the API keys")
	a.select_(rot)
	h.tt.Frame()
	a.setPieces(a.loadPieces(rot, "", &api.Draft{Words: "rotate", Attachments: []api.DraftAttachment{{Name: "keys.txt", Path: "/srv/api/keys.txt"}}}, nil))
	h.tt.Advance(time.Second)
	if got := a.message(a.current()); got != "rotate\n\n@/srv/api/keys.txt" || h.tt.HasText("Not on devbox") {
		t.Errorf("on devbox's thread the message is %q; want the chip's path", got)
	}
	a.select_(h.thread("SIP re-INVITE handling"))
	h.tt.Frame()
	h.tt.Advance(time.Second)
	if !h.tt.HasText("Only on devbox") || a.message(a.current()) != "rotate" {
		t.Errorf("on this machine's thread the message is %q and the window shows %q; want the chip held, Only on devbox", a.message(a.current()), h.tt.Texts())
	}
}

// ⌘Z after Edit doesn't reach back into the user's own draft: each edit
// starts its own history.
func TestUndoStaysInTheEdit(t *testing.T) {
	h, _, _ := queuedPieces(t)
	h.a.draft = ""
	h.tt.Frame()
	h.a.focusPane(0, -1)
	h.tt.Frame()
	h.tt.Type("typed by hand")
	h.tt.Frame()
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Key(ui.Cmd, ui.KeyZ)
	h.tt.Frame()
	if h.a.draft != "fix the tests" {
		t.Fatalf("⌘Z in the edit made the composer %q", h.a.draft)
	}
}

// A queued message with code blocks is edited with them, and saved
// untouched, sends nothing: its pieces come back as they went.
func TestAQueuedMessagesCodeBlocksAreEditedAsCodeBlocks(t *testing.T) {
	h, th, d := askingOn(t)
	draft := &api.Draft{Code: []api.DraftPiece{{Text: "run this"}, {Code: true, Tag: "go", Text: "fmt.Println(1)"}, {Text: "and say what it prints"}}}
	h.a.setPieces(h.a.loadPieces(th, "", draft, nil))
	text := h.a.message(th)
	h.a.setPieces(composerPieces{draft: "my own draft"})
	submit(t, d, th.id(), api.MessageDispatch{Text: text, Mode: api.AfterActive, Draft: draft})
	h.until("the queued message", func() bool { return len(queueTexts(h)) == 1 })
	h.tt.Advance(time.Second)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	if !h.a.code.on || len(h.a.code.segs) != 3 || !h.a.code.segs[1].code || h.a.code.segs[1].tag != "go" || h.a.code.segs[1].text != "fmt.Println(1)" {
		t.Fatalf("the composer holds code %v, %d pieces; want the message's code block", h.a.code.on, len(h.a.code.segs))
	}
	h.click("Save")
	h.tt.Advance(time.Second)
	if h.a.queueEditing.on() || queuedEdits(th) != 0 || h.a.draft != "my own draft" || h.a.code.on {
		t.Fatalf("an untouched save of code blocks: editing %v, %d edits sent, the composer %q (code %v)", h.a.queueEditing.on(), queuedEdits(th), h.a.draft, h.a.code.on)
	}
}

// An image chip loaded as a ref, its bytes still on their way from the
// engine, and sent in that frame, leaves its bytes to be read in full:
// none is kept for it, as an empty picture would stay.
func TestARefImageSentBeforeItsBytesKeepsThem(t *testing.T) {
	h, th, img := queuedPieces(t)
	if len(img.Data) == 0 {
		t.Fatal("the queued image has no bytes to compare")
	}
	h.a.setPieces(h.a.loadPieces(th, "again", nil, []api.Image{img.Ref()}))
	h.a.send(th)
	var got []byte
	done := false
	h.a.backend.Image(h.local(), img.Hash, func(data []byte, _ string, err error) { got, done = data, true })
	h.until("the image read", func() bool { return done })
	if !bytes.Equal(got, img.Data) {
		t.Errorf("reading the sent image gives %d bytes, want %d", len(got), len(img.Data))
	}
}

// A quick ask while a queued message is edited, and changed, sends its
// question alone to its new thread: the edit, as it ended, and the user's
// own draft, chips and all, stay in the composer.
func TestAQuickAskInAnEditSendsTheQuestionAlone(t *testing.T) {
	h, th, _ := queuedPieces(t)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("changed words")
	h.tt.Frame()
	h.a.quick.project, h.a.quick.query = 0, "A quick question"
	h.a.startQuickThread()
	quick := h.thread("A quick question")
	var asked *entry
	h.until("the question", func() bool {
		for _, e := range entriesOf(h.thread("A quick question")) {
			if e.kind == entryUser {
				asked = &e
				return true
			}
		}
		return false
	})
	if asked.text != "A quick question" || asked.draft != nil || len(asked.images) != 0 {
		t.Errorf("the quick ask sent %q, draft %+v, %d images; want the question alone", asked.text, asked.draft, len(asked.images))
	}
	if h.a.queueEditing.on() || h.a.draft != "changed words\n\nmy own draft" || !slices.Equal(chipNames(h.a), []string{"go.mod", "Pasted text", "Pasted image 1"}) {
		t.Errorf("after the quick ask, editing %v, the composer holds %q and %q; want the edit and the user's draft", h.a.queueEditing.on(), h.a.draft, chipNames(h.a))
	}
	if queuedEdits(th) != 0 || quick.id() == th.id() {
		t.Errorf("the quick ask edited the queued message, or went to its thread")
	}
}

// A queued message of words and images with no pieces, as another client
// queues it, or one whose pieces were too long to keep, saved untouched
// sends nothing, and gives the user's draft back; so does its edit ending
// on its own.
func TestAnUntouchedEditOfAMessageWithImagesAndNoPiecesSendsNothing(t *testing.T) {
	for _, end := range []string{"save", "message gone"} {
		t.Run(end, func(t *testing.T) {
			h, th, d := askingOn(t)
			img := imageOf(pngOf(t, 30, 20, false), "image/png", 30, 20)
			submit(t, d, th.id(), api.MessageDispatch{Text: "look at this", Mode: api.AfterActive, Images: []api.Image{img}})
			h.until("the queued message", func() bool { return len(queueTexts(h)) == 1 })
			h.a.draft = "my own draft"
			h.tt.Advance(time.Second)
			h.click("Edit")
			h.until("the edit", func() bool { return editOpen(h) })
			if end == "save" {
				h.tt.Key(0, ui.KeyEnter)
			} else {
				h.a.backend.CancelQueued(th.env, th.id(), waiting(th)[0].Message)
				h.until("the message gone", func() bool { return len(queueTexts(h)) == 0 })
			}
			h.tt.Advance(time.Second)
			if n := queuedEdits(h.a.current()); n != 0 || len(h.a.queueSaves) != 0 {
				t.Errorf("an untouched edit sent %d edits (%d kept)", n, len(h.a.queueSaves))
			}
			if h.a.queueEditing.on() || h.a.draft != "my own draft" || len(h.a.attachments) != 0 {
				t.Errorf("after the edit, editing %v, the composer holds %q and %q; want the user's draft alone", h.a.queueEditing.on(), h.a.draft, chipNames(h.a))
			}
		})
	}
}

// Edit & resend puts the message's words in the composer in place of the
// user's, and adds its chips and images to the user's own, which stay: a
// chip of the same file comes in once.
func TestEditAndResendKeepsTheUsersOwnChips(t *testing.T) {
	h, th, eng := askingOn(t)
	data := pngOf(t, 30, 20, false)
	img := imageOf(data, "image/png", 30, 20)
	img.Name = "Pasted image 1"
	d := &api.Draft{Words: "look", Attachments: []api.DraftAttachment{
		{Name: "go.mod", Detail: "1 KB", Path: "/work/go.mod"},
		{Name: img.Name, Detail: sizeLabel(img.Size), Image: img.Hash},
	}}
	submit(t, eng, th.id(), api.MessageDispatch{Text: "look\n\n@/work/go.mod", Mode: api.SteerActive, Draft: d, Images: []api.Image{img}})
	h.until("the message", func() bool {
		for _, e := range entriesOf(h.a.current()) {
			if e.kind == entryUser && e.text == "look\n\n@/work/go.mod" && e.note == "" {
				return true
			}
		}
		return false
	})
	h.a.draft = "my own words"
	h.a.attachments = []attachment{
		{name: "notes.md", detail: "2 KB", path: "/work/notes.md"},
		{name: "go.mod", detail: "1 KB", path: "/work/go.mod"},
	}
	h.tt.Advance(time.Second)
	pointAt(t, h, "look")
	h.click("Edit & resend")
	h.tt.Frame()
	if h.a.draft != "look" || !slices.Equal(chipNames(h.a), []string{"notes.md", "go.mod", "Pasted image 1"}) {
		t.Fatalf("Edit & resend put %q and %q in the composer; want the message's words, the user's chips, then the message's new ones", h.a.draft, chipNames(h.a))
	}
	if at := h.a.attachments[2]; at.img == nil || at.img.Hash != img.Hash {
		t.Errorf("the image chip is %+v", at.img)
	}
}

// After Enter saves an edit, the focus stays in the composer, which holds
// the user's draft again: what's typed next goes in it, and a second
// Enter doesn't open the edit again.
func TestASavedEditLeavesTheFocusInTheComposer(t *testing.T) {
	h, _, _ := queuedPieces(t)
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("fix the tests, and skip the flaky one")
	h.tt.Key(0, ui.KeyEnter)
	h.until("the edit saved", func() bool {
		q := waiting(h.a.current())
		return len(q) == 1 && q[0].Text == queuedText("fix the tests, and skip the flaky one")
	})
	h.tt.Frame()
	h.tt.Type("!")
	h.tt.Frame()
	if h.a.draft != "my own draft!" {
		t.Errorf("typed after the save, the composer holds %q; want the user's draft and what was typed", h.a.draft)
	}
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Advance(time.Second)
	if editOpen(h) {
		t.Errorf("a second Enter after the save opened the edit again with %q", h.a.draft)
	}
}

// With a card waiting, two messages queued, and the composer editing one
// of them with its chips, at 1320 by 860 points, the card's header and
// its answers stay in view above the queue and the composer, its texts
// scrolling in it once it's tall.
func TestTheWaitingCardStaysAboveTheQueueAndATallComposer(t *testing.T) {
	for name, cmd := range map[string]string{
		"short": "bun run test -- Sidebar",
		"tall":  "go test ./sample\n" + strings.Repeat("go env\n", 30),
	} {
		t.Run(name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"command": cmd, "cwd": "/work", "reason": "Check the change"})
			h, th, d := askingOnScript(t, []provider.Event{provider.RequestOpened{ID: "ask-1", Kind: api.KindApproval, Body: body}})
			h.tt.SetSize(1320, 860)
			draft := &api.Draft{Words: "fix the tests", Attachments: []api.DraftAttachment{
				{Name: "go.mod", Detail: "1 KB", Path: "/work/go.mod"},
				{Name: "Pasted text", Detail: "140 lines", Text: queuedPaste},
			}}
			submit(t, d, th.id(), api.MessageDispatch{Text: queuedText("fix the tests"), Mode: api.AfterActive, Draft: draft})
			submit(t, d, th.id(), api.MessageDispatch{Text: "then update the changelog", Mode: api.AfterActive})
			h.until("two queued", func() bool { return len(queueTexts(h)) == 2 })
			h.tt.Advance(time.Second)
			h.click("Edit")
			h.until("the edit", func() bool { return editOpen(h) && len(h.a.attachments) == 2 })
			h.tt.Advance(time.Second)
			queue, ok := h.tt.Access("Queued messages")
			if !ok {
				t.Fatalf("no queue in %q", h.tt.Texts())
			}
			if !onScreen(h.tt, "Approval needed") {
				t.Errorf("the card's header is out of view")
			}
			for _, s := range []string{"Allow once", "Deny"} {
				r, ok := h.tt.Find(s)
				if !ok {
					t.Fatalf("no %s in %q", s, h.tt.Texts())
				}
				if meets(r, queue.Bounds) || r.Y+r.H > h.a.composerAt.Y || r.Y < h.a.paneAt.Y {
					t.Errorf("%s at %+v is under the queue at %+v or the composer at %+v", s, r, queue.Bounds, h.a.composerAt)
				}
			}
		})
	}
}

// A draft whose code pieces aren't the composer's text, code, text, as
// another client may send, is edited without a crash: a lone block gets
// its text around it, and pieces with no code are words.
func TestADraftOfAnotherShapeIsEditedAsTheComposersShape(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  []api.DraftPiece
		on    bool
		segs  int
		words string
	}{
		{"a lone block", []api.DraftPiece{{Code: true, Tag: "go", Text: "fmt.Println(1)"}}, true, 3, ""},
		{"two blocks", []api.DraftPiece{{Code: true, Text: "a"}, {Code: true, Text: "b"}}, true, 5, ""},
		{"words only", []api.DraftPiece{{Text: "just"}, {Text: "words"}}, false, 0, "just\n\nwords"},
		{"empty pieces", []api.DraftPiece{{Text: ""}}, false, 0, "the words"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, th, d := askingOn(t)
			draft := &api.Draft{Code: tc.code}
			if tc.name == "empty pieces" {
				draft.Words = "the words"
			}
			submit(t, d, th.id(), api.MessageDispatch{Text: "the text", Mode: api.AfterActive, Draft: draft})
			h.until("the queued message", func() bool { return len(queueTexts(h)) == 1 })
			h.tt.Advance(time.Second)
			h.click("Edit")
			h.until("the edit", func() bool { return editOpen(h) })
			if h.a.code.on != tc.on || len(h.a.code.segs) != tc.segs {
				t.Fatalf("code %v with %d pieces, want %v with %d", h.a.code.on, len(h.a.code.segs), tc.on, tc.segs)
			}
			for i, s := range h.a.code.segs {
				if s.code != (i%2 == 1) {
					t.Fatalf("piece %d is code %v; want text, code, text, …", i, s.code)
				}
			}
			if !tc.on && h.a.draft != tc.words {
				t.Fatalf("the words are %q, want %q", h.a.draft, tc.words)
			}
		})
	}
}
