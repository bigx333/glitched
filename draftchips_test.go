package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched/internal/api"
	"glitched/internal/client"
)

// sentRow draws the timeline row e alone, in a thread on a machine of its
// own, whose images come from the manager's cache, w points wide.
func sentRow(t *testing.T, e *entry, w int, kept ...[]byte) (*app, *ui.Tester, *posts) {
	t.Helper()
	a := offline(t)
	for _, data := range kept {
		a.backend.Keep(sha256Of(data), data)
	}
	p, _ := offlinePosts.Load(a)
	env := &client.Env{Name: "laptop", Kind: client.Local, Status: client.Online{}}
	th := thread{env, &client.Thread{View: api.Thread{ID: api.NewID()}}}
	tt := ui.NewTester(func(c *ui.Context) {
		defer a.syncPlaces()
		ui.Column(c).Fill().Padding(16).Children(func() {
			a.entry(c, th, rows{es: []entry{*e}}, 0)
		})
	}, w, 600)
	return a, tt, p.(*posts)
}

// solidPNG is a w×h PNG all of one colour.
func solidPNG(t *testing.T, w, h int, col color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, col)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// drained runs what the app posted, and what its image work posts in
// turn, till it's done and drawn.
func drained(t *testing.T, a *app, tt *ui.Tester, p *posts) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ran := p.run()
		tt.Frame()
		if !ran && a.prepping == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the images never came; the window shows %q", tt.Texts())
		}
		if !ran {
			select {
			case <-p.wake:
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
}

func hasLabelPrefix(tt *ui.Tester, prefix string) bool {
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// A message sent with a draft shows its words in the bubble and its file,
// pasted text and quote as chips under it, not the text the agent was
// given, its paths and paste flattened in: as Glitched draws the row
// itself, and once the built-in Timeline rows does.
func TestASentMessageShowsItsWordsAndChips(t *testing.T) {
	e := entry{key: "m/1", kind: entryUser, text: "> said before\n\nfix the tests @/work/app/report.log\n\nPASTED-LINE-1\nPASTED-LINE-2",
		draft: &api.Draft{Words: "fix the tests", Attachments: []api.DraftAttachment{
			{Name: "report.log", Detail: "12 KB", Path: "/work/app/report.log"},
			{Name: "Pasted text", Detail: "40 lines", Text: "PASTED-LINE-1\nPASTED-LINE-2"},
			{Name: "Quote", Detail: "said before", Text: "said before", Quote: true},
		}}}
	a, tt, p := sentRow(t, &e, 700)
	check := func(when string) {
		t.Helper()
		for _, want := range []string{"fix the tests", "report.log", "12 KB", "Pasted text", "40 lines", "Quote"} {
			if !tt.HasText(want) {
				t.Errorf("%s: no %q: %q", when, want, tt.Texts())
			}
		}
		for _, lump := range []string{"@/work/app/report.log", "PASTED-LINE-1"} {
			if tt.HasText(lump) {
				t.Errorf("%s: shows the flattened %q: %q", when, lump, tt.Texts())
			}
		}
		// Under the bubble.
		words, _ := tt.Find("fix the tests")
		chip, _ := tt.Find("report.log")
		if chip.Y <= words.Y+words.H {
			t.Errorf("%s: the chip at %v isn't under the words at %v", when, chip, words)
		}
	}
	tt.Frame()
	check("before the built-in draws")
	settlePlugins(t, a, tt, p)
	if got := a.partsDrawn["timeline.message"]; got == nil || len(got.copies) != 1 || got.copies[0].plugin != "timeline" {
		t.Fatalf("the built-in doesn't draw the row: %+v", got)
	}
	check("once the built-in draws")
}

// A message with no draft, as an older engine's, a wake or one the
// engine made, shows its text as it always has, and no chips.
func TestAMessageWithNoDraftShowsAsBefore(t *testing.T) {
	e := entry{key: "m/1", kind: entryUser, text: "fix it @/work/app/report.log"}
	a, tt, p := sentRow(t, &e, 700)
	settlePlugins(t, a, tt, p)
	if got := tt.Texts(); len(got) != 1 || got[0] != "fix it @/work/app/report.log" {
		t.Fatalf("want the text as it was, alone: %q", got)
	}
}

// A message of only attachments shows them, and no words: not the text
// the agent was given.
func TestAMessageOfOnlyAttachmentsShowsThem(t *testing.T) {
	e := entry{key: "m/1", kind: entryUser, text: "@/work/app/report.log",
		draft: &api.Draft{Attachments: []api.DraftAttachment{{Name: "report.log", Detail: "12 KB", Path: "/work/app/report.log"}}}}
	a, tt, p := sentRow(t, &e, 700)
	settlePlugins(t, a, tt, p)
	if got := tt.Texts(); len(got) != 2 || got[0] != "report.log" || got[1] != "12 KB" {
		t.Fatalf("want the chip alone: %q", got)
	}
}

// An image under a sent bubble is a picture up to 160 points high,
// keeping its shape, read from the engine by its hash: a placeholder of
// its shape while it's read, then the picture.
func TestASentImageIsALargerThumbnail(t *testing.T) {
	data := solidPNG(t, 300, 200, color.NRGBA{220, 30, 30, 255})
	hash := sha256Of(data)
	e := entry{key: "m/1", kind: entryUser, text: "look",
		images: []api.Image{{Hash: hash, Type: "image/png", Name: "shot.png", Size: int64(len(data)), W: 300, H: 200}},
		draft:  &api.Draft{Words: "look", Attachments: []api.DraftAttachment{{Name: "shot.png", Image: hash}}}}
	a, tt, p := sentRow(t, &e, 700, data)
	tt.Frame()
	if r, ok := tt.Find("Loading shot.png"); !ok || r.H < 159 || r.H > 161 || r.W < 239 || r.W > 241 {
		t.Errorf("while it's read, the placeholder is %v (found %v); want 240×160: %q", r, ok, tt.Texts())
	}
	drained(t, a, tt, p)
	r, ok := tt.Find("shot.png")
	if !ok || r.H < 159 || r.H > 161 || r.W < 239 || r.W > 241 {
		t.Fatalf("the picture is %v (found %v); want 240×160: %q", r, ok, tt.Texts())
	}
	words, _ := tt.Find("look")
	if r.Y <= words.Y+words.H {
		t.Errorf("the picture at %v isn't under the words at %v", r, words)
	}
	img := tt.Image()
	px := img.RGBAAt(int(r.X+r.W/2), int(r.Y+r.H/2))
	if px.R < 180 || px.G > 80 || px.B > 80 {
		t.Errorf("the picture's middle is %v; want the image's red", px)
	}
	if tt.HasText("Image unavailable") {
		t.Errorf("says it's unavailable: %q", tt.Texts())
	}
}

// An image that can't be shown, as bytes that don't decode, shows
// quietly, as a chip saying it's unavailable, with the rest of the
// message as it was.
func TestASentImageThatsGoneShowsQuietly(t *testing.T) {
	bad := []byte("not a picture")
	e := entry{key: "m/1", kind: entryUser, text: "look",
		images: []api.Image{{Hash: sha256Of(bad), Type: "image/png", Name: "shot.png", Size: 840 << 10, W: 300, H: 200}},
		draft:  &api.Draft{Words: "look", Attachments: []api.DraftAttachment{{Name: "shot.png", Image: sha256Of(bad)}}}}
	a, tt, p := sentRow(t, &e, 700, bad)
	drained(t, a, tt, p)
	for _, want := range []string{"look", "shot.png", "Image unavailable"} {
		if !tt.HasText(want) {
			t.Errorf("no %q: %q", want, tt.Texts())
		}
	}
}

// One whose engine isn't reached shows as being read, not as gone.
func TestASentImageWithNoEngineShowsAsLoading(t *testing.T) {
	e := entry{key: "m/1", kind: entryUser, text: "look",
		images: []api.Image{{Hash: strings.Repeat("ab", 32), Type: "image/png", Name: "shot.png", W: 300, H: 200}},
		draft:  &api.Draft{Words: "look", Attachments: []api.DraftAttachment{{Name: "shot.png", Image: strings.Repeat("ab", 32)}}}}
	a, tt, p := sentRow(t, &e, 700)
	drained(t, a, tt, p)
	if _, ok := tt.Find("Loading shot.png"); !ok || tt.HasText("Image unavailable") {
		t.Fatalf("want the placeholder: %q", tt.Texts())
	}
}

// Sent from the composer, a message shows its words alone, not the file's
// @path, then its picture, then its file as a chip; an image the engine
// doesn't keep is gone, as the engine says.
func TestASentMessageFromTheComposerShowsItsChips(t *testing.T) {
	keepTakingImages(t, true)
	h := start(t, tempDir(t))
	a, tt := h.a, h.tt
	a.attachFiles([]string{"go.mod", "resources/icon.png"})
	h.prepared()
	a.draft = "look at these"
	tt.Frame()
	h.click("Send")
	h.until("the picture", func() bool {
		_, ok := tt.Find("icon.png")
		return ok && a.prepping == 0 && len(a.attachments) == 0
	})
	tt.Frame()
	words, _ := tt.Find("look at these")
	pic, _ := tt.Find("icon.png")
	chip, _ := tt.Find("go.mod")
	if words.H == 0 || pic.H < 20 || chip.H == 0 || !(words.Y < pic.Y && pic.Y < chip.Y) {
		t.Errorf("want the words %v, the picture %v, then the chip %v: %q", words, pic, chip, tt.Texts())
	}
	th := a.sentThumb(a.current(), strings.Repeat("cd", 32))
	h.until("the engine's answer", func() bool { return !th.busy })
	if th.gone.IsZero() || th.bmp != nil {
		t.Errorf("an image the engine hasn't is %+v; want it gone", th)
	}
}

// A message with images but no draft still shows them, under its text
// as it was.
func TestImagesWithNoDraftShow(t *testing.T) {
	data := solidPNG(t, 100, 100, color.NRGBA{30, 30, 220, 255})
	hash := sha256Of(data)
	e := entry{key: "m/1", kind: entryUser, text: "look @here",
		images: []api.Image{{Hash: hash, Type: "image/png", Name: "pic.png", Size: int64(len(data)), W: 100, H: 100}}}
	a, tt, p := sentRow(t, &e, 700, data)
	drained(t, a, tt, p)
	if r, ok := tt.Find("pic.png"); !ok || r.W < 99 || r.W > 101 {
		t.Fatalf("the picture is %v (found %v); want it at its own 100×100: %q", r, ok, tt.Texts())
	}
	if !tt.HasText("look @here") {
		t.Errorf("the text isn't as it was: %q", tt.Texts())
	}
}

// A copy of Timeline rows of the user's, which places a bare body in its
// own bubble, shows the chips under it too, once.
func TestAUsersCopyOfTheRowsShowsTheChips(t *testing.T) {
	e := entry{key: "m/1", kind: entryUser, text: "fix @/work/app/report.log",
		draft: &api.Draft{Words: "fix", Attachments: []api.DraftAttachment{{Name: "report.log", Detail: "12 KB", Path: "/work/app/report.log"}}}}
	a, tt, p := sentRow(t, &e, 700)
	writeOwnPlugin(t, a, "my-rows", rowsManifest, rowsModule(`{type:"column", border:"$border", children:[{type:"native", id:"body", name:"transcript.body", props:{bare:true}}]}`))
	allowRows(t, a, "my-rows")
	settlePlugins(t, a, tt, p)
	tt.Advance(time.Second)
	if got := a.partsDrawn["timeline.message"]; got == nil || len(got.copies) != 1 || got.copies[0].plugin != "my-rows" {
		t.Fatalf("my-rows doesn't draw the row: %+v", got)
	}
	if !tt.HasText("report.log") || tt.HasText("@/work") {
		t.Fatalf("want the words and the chip: %q", tt.Texts())
	}
	if n := strings.Count(strings.Join(tt.Texts(), "\x00"), "report.log"); n != 1 {
		t.Errorf("report.log shows %d times: %q", n, tt.Texts())
	}
}

// draftWords is what the bubble says: the words, or runs of words and
// code blocks fenced as the composer sent them.
func TestDraftWords(t *testing.T) {
	for _, c := range []struct {
		d    api.Draft
		want string
	}{
		{api.Draft{Words: "  fix the tests \n"}, "fix the tests"},
		{api.Draft{Code: []api.DraftPiece{{Text: "run this\n"}, {Code: true, Tag: "sh", Text: "go test ./...\n"}, {Text: "  thanks "}}}, "run this\n```sh\ngo test ./...\n```\nthanks"},
		{api.Draft{}, ""},
	} {
		if got := draftWords(&c.d); got != c.want {
			t.Errorf("draftWords(%+v) = %q, want %q", c.d, got, c.want)
		}
	}
}

// Compact, the chips are one line: all of them where they fit, else as
// many as fit, then "+N" for the rest.
func TestCompactChipsFitOneLineThenPlusN(t *testing.T) {
	d := &api.Draft{Attachments: []api.DraftAttachment{
		{Name: "integration-test-results-2026-11-26.log", Path: "/a/integration-test-results-2026-11-26.log"},
		{Name: "report.log", Path: "/a/report.log"},
		{Name: "Pasted text", Text: "x"},
		{Name: "notes.md", Path: "/a/notes.md"},
		{Name: "last.txt", Path: "/a/last.txt"},
	}}
	draw := func(w int) *ui.Tester {
		a := offline(t)
		th := thread{&client.Env{Name: "laptop", Kind: client.Local, Status: client.Online{}}, &client.Thread{}}
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Row(c).Fill().AlignItems(ui.Start).Children(func() {
				ui.Row(c).Width(float32(w)).Children(func() {
					a.draftChips(c, th, d, nil, true)
				})
			})
		}, 900, 100)
		tt.Frame()
		tt.Frame()
		return tt
	}
	wide := draw(880)
	for _, at := range d.Attachments {
		if !wide.HasText(at.Name) {
			t.Errorf("wide, no %q: %q", at.Name, wide.Texts())
		}
	}
	if hasLabelPrefix(wide, "+") {
		t.Errorf("wide, a +N though all fit: %q", wide.Texts())
	}
	for _, at := range d.Attachments {
		if r, ok := wide.Find(at.Name); ok && r.H > compactChipH {
			t.Errorf("wide, %q is %v high; want a line of at most %d", at.Name, r.H, compactChipH)
		}
	}
	narrow := draw(200)
	if !hasLabelPrefix(narrow, "+") {
		t.Errorf("narrow, no +N: %q", narrow.Texts())
	}
	if narrow.HasText("last.txt") {
		t.Errorf("narrow, the last chip shows: %q", narrow.Texts())
	}
	var ys []float32
	for _, s := range narrow.Texts() {
		r, _ := narrow.Find(s)
		ys = append(ys, r.Y)
		if r.X+r.W > 200+0.5 {
			t.Errorf("narrow, %q at %v goes past the strip's 200", s, r)
		}
	}
	for _, y := range ys {
		if y != ys[0] {
			t.Errorf("narrow, the chips aren't one line: %v", ys)
			break
		}
	}
}

// A message of yours whose copy draws its words in its own way, not bare,
// as one placing transcript.body alone, shows its chips in that row too,
// under its words, and once.
func TestANonBareRowShowsTheChips(t *testing.T) {
	e := entry{key: "m/1", kind: entryUser, text: "fix @/work/app/report.log",
		draft: &api.Draft{Words: "fix", Attachments: []api.DraftAttachment{{Name: "report.log", Detail: "12 KB", Path: "/work/app/report.log"}}}}
	a, tt, p := sentRow(t, &e, 700)
	writeOwnPlugin(t, a, "my-rows", rowsManifest, rowsModule(`{type:"native", id:"body", name:"transcript.body"}`))
	allowRows(t, a, "my-rows")
	settlePlugins(t, a, tt, p)
	tt.Advance(time.Second)
	if got := tt.Texts(); len(got) != 3 || got[0] != "fix" || got[1] != "report.log" {
		t.Fatalf("want the words, then the chip, once: %q", got)
	}
}
