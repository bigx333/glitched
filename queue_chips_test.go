package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"glitched/internal/api"
)

// countText is how many times the window shows s.
func countText(h *harness, s string) int {
	n := 0
	for _, t := range h.tt.Texts() {
		if t == s {
			n++
		}
	}
	return n
}

// A queued row shows its message as it was made: its words, then small
// chips for its file, its paste and its image, not the text they make.
func TestAQueuedRowShowsItsWordsAndChips(t *testing.T) {
	h, _, _ := queuedPieces(t)
	h.tt.SetSize(1320, 860)
	h.tt.Advance(time.Second)
	if !h.tt.HasText("fix the tests") {
		t.Fatalf("the row doesn't show its words: %q", h.tt.Texts())
	}
	if h.tt.HasText(oneLine(queuedText("fix the tests"))) {
		t.Errorf("the row shows the text its chips make")
	}
	for _, chip := range []string{"go.mod", "Pasted text", "Pasted image 1"} {
		if !h.tt.HasText(chip) {
			t.Errorf("no chip %q on the row: %q", chip, h.tt.Texts())
		}
	}
	words, _ := h.tt.Find("fix the tests")
	chip, _ := h.tt.Find("go.mod")
	if chip.Y > words.Y+words.H || chip.Y+chip.H < words.Y || chip.X < words.X+words.W {
		t.Errorf("the chip at %+v isn't on the words' line, after them at %+v", chip, words)
	}
	if !labelled(t, h.tt) {
		t.Errorf("at 1320 points the row's words and chips leave Send now no label")
	}
}

// A message queued as chips alone, with no words, shows its chips.
func TestAQueuedRowOfChipsAloneShowsThem(t *testing.T) {
	h, th, d := askingOn(t)
	submit(t, d, th.id(), api.MessageDispatch{Text: "@/work/go.mod", Mode: api.AfterActive,
		Draft: &api.Draft{Attachments: []api.DraftAttachment{{Name: "go.mod", Detail: "1 KB", Path: "/work/go.mod"}}}})
	h.until("the queued row", func() bool { return len(queueTexts(h)) == 1 })
	h.tt.Advance(time.Second)
	if !h.tt.HasText("go.mod") || h.tt.HasText("@/work/go.mod") {
		t.Fatalf("the row of a chip alone shows %q", h.tt.Texts())
	}
}

// In a narrow window, a row with many chips stays one line: the chips,
// which a short message's words leave Send now room for, give it its icon
// alone, those that don't fit are "+N", and every action stays in the
// window.
func TestAQueuedRowsChipsThatDontFitAreCounted(t *testing.T) {
	h, th, d := askingOn(t)
	var atts []api.DraftAttachment
	var paths []string
	for i := range 6 {
		p := fmt.Sprintf("/work/internal/store/migration_%d_index_test_output.log", i)
		paths = append(paths, "@"+p)
		atts = append(atts, api.DraftAttachment{Name: p[strings.LastIndex(p, "/")+1:], Path: p})
	}
	words := "fix the tests"
	submit(t, d, th.id(), api.MessageDispatch{Text: words + "\n\n" + strings.Join(paths, "\n\n"), Mode: api.AfterActive, Draft: &api.Draft{Words: words, Attachments: atts}})
	h.until("the queued row", func() bool { return len(queueTexts(h)) == 1 })
	h.tt.SetSize(760, 860)
	h.tt.Advance(time.Second)
	more := false
	for _, s := range h.tt.Texts() {
		more = more || strings.HasPrefix(s, "+") && len(s) <= 3
	}
	if !more {
		t.Errorf("at 760 points six long chips show no +N: %q", h.tt.Texts())
	}
	if labelled(t, h.tt) {
		t.Errorf("at 760 points Send now keeps its label beside six chips")
	}
	send := sendNows(t, h.tt)[0]
	for _, name := range []string{"Send now", "Edit", "Remove"} {
		if n, ok := h.tt.Access(name); !ok || n.Bounds.X+n.Bounds.W > 760 || n.Bounds.Y != send.Bounds.Y {
			t.Errorf("%s at %+v, want it in the window, on the row's line", name, n.Bounds)
		}
	}
}

// The row being edited is its words alone, a line high: its chips are in
// the composer.
func TestTheRowBeingEditedIsItsWordsAlone(t *testing.T) {
	h, _, _ := queuedPieces(t)
	if n := countText(h, "go.mod"); n != 1 {
		t.Fatalf("setup: %d go.mod chips before the edit", n)
	}
	h.click("Edit")
	h.until("the edit", func() bool { return editOpen(h) })
	h.tt.Advance(time.Second)
	if n := countText(h, "go.mod"); n != 1 {
		t.Errorf("while editing the window shows %d go.mod chips; want the composer's alone", n)
	}
	if !h.tt.HasText("Editing") {
		t.Errorf("the row being edited shows %q", h.tt.Texts())
	}
}
