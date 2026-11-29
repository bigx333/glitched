package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched/internal/api"
	"glitched/internal/client"
	"glitched/internal/daemon"
	"glitched/internal/provider"
	"glitched/internal/provider/fake"
)

// pngOf is a w×h PNG, a smooth gradient, or with noisy random pixels,
// which no encoder makes small.
func pngOf(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for y := range h {
		for x := range w {
			c := color.NRGBA{uint8(x * 255 / w), uint8(y * 255 / h), 128, 255}
			if noisy {
				c = color.NRGBA{uint8(r.Uint32()), uint8(r.Uint32()), uint8(r.Uint32()), 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func sizeOf(t *testing.T, data []byte) (string, int, int) {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("what goes doesn't decode: %v", err)
	}
	return format, cfg.Width, cfg.Height
}

func sha256Of(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// An image over 2000 px on its long edge goes scaled down to it, as a
// PNG within the size the agents take, named by the hash of what goes.
func TestABigImageGoesScaledDown(t *testing.T) {
	im, pic, why := prepImage(pngOf(t, 4000, 3000, false))
	if why != "" || pic == nil {
		t.Fatalf("a 4000×3000 PNG is held: %q", why)
	}
	format, w, h := sizeOf(t, im.Data)
	if format != "png" || im.Type != "image/png" || w != 2000 || h != 1500 || im.W != 2000 || im.H != 1500 {
		t.Fatalf("goes as a %s %s of %d×%d, said %d×%d; want a PNG of 2000×1500", format, im.Type, w, h, im.W, im.H)
	}
	if im.Size != int64(len(im.Data)) || im.Size > imageGoal || im.Hash != sha256Of(im.Data) {
		t.Fatalf("goes as %d bytes, said %d, hash %s; want at most %d and the bytes' hash", len(im.Data), im.Size, im.Hash, imageGoal)
	}
}

// An image the agents take as it is goes as it is, byte for byte.
func TestASmallImageGoesAsItIs(t *testing.T) {
	small := pngOf(t, 120, 80, false)
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, image.NewRGBA(image.Rect(0, 0, 64, 48)), nil); err != nil {
		t.Fatal(err)
	}
	for typ, data := range map[string][]byte{"image/png": small, "image/jpeg": jb.Bytes()} {
		im, _, why := prepImage(data)
		if why != "" || !bytes.Equal(im.Data, data) || im.Type != typ || im.Hash != sha256Of(data) || im.W == 0 || im.H == 0 {
			t.Errorf("a small %s goes as %s, %d bytes of %d, %d×%d, held %q; want it as it is", typ, im.Type, len(im.Data), len(data), im.W, im.H, why)
		}
	}
}

// An image no PNG of 2000 px holds within the size goes as a JPEG.
func TestANoisyImageGoesAsJPEG(t *testing.T) {
	data := pngOf(t, 1600, 1200, true)
	if len(data) <= imageGoal {
		t.Fatalf("the noise is %d bytes as a PNG, within %d", len(data), imageGoal)
	}
	im, _, why := prepImage(data)
	if why != "" {
		t.Fatalf("held: %q", why)
	}
	if format, w, h := sizeOf(t, im.Data); format != "jpeg" || im.Type != "image/jpeg" || w != 1600 || h != 1200 || im.Size > api.MaxImageBytes {
		t.Fatalf("goes as a %s %s of %d×%d, %d bytes; want a JPEG of 1600×1200 within %d", format, im.Type, w, h, im.Size, api.MaxImageBytes)
	}
}

// An image file too big to read stays in the composer, saying why; one
// that doesn't decode goes as its path, as any file, and pasted bytes that
// don't decode stay, saying so.
func TestAnImageThatCantGoIsHeld(t *testing.T) {
	keepTakingImages(t, true)
	dir := t.TempDir()
	bad := filepath.Join(dir, "broken.png")
	if err := os.WriteFile(bad, []byte("not a picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "huge.png")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	// Sparse: no disk taken.
	if err := f.Truncate(maxImageFile + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	th := thread{&client.Env{Name: "laptop", Kind: client.Local, Status: client.Online{}}, &client.Thread{}}
	if at := prepare(fileAttachment(big)); at.held(th) != "Too large to send" || at.img == nil {
		t.Errorf("huge.png is held %q, an image %v; want too large", at.held(th), at.img != nil)
	}
	at := prepare(fileAttachment(bad))
	if at.held(th) != "" || at.img != nil || at.path != bad || at.preparing {
		t.Errorf("broken.png is %+v, held %q; want a file going as its path", at, at.held(th))
	}
	a := &app{attachments: []attachment{at}}
	if a.message(th) != "@"+bad {
		t.Errorf("the message is %q; want broken.png's path", a.message(th))
	}
	pasted := prepare(attachment{name: "Pasted image 1", img: &api.Image{}, raw: []byte("not a picture"), preparing: true})
	if got := pasted.held(th); got != "Can't read this image" || pasted.img == nil {
		t.Errorf("a paste that doesn't decode is held %q", got)
	}
}

// keepTakingImages has every engine take images, as takes says, for the
// test.
func keepTakingImages(t *testing.T, takes bool) {
	was := takesImages
	takesImages = func(*client.Env) bool { return takes }
	t.Cleanup(func() { takesImages = was })
}

// An image waits in the composer for an engine that doesn't take images,
// saying to update it; to one that does, it goes.
func TestAnImageIsHeldForAnEngineWithoutImages(t *testing.T) {
	at := imageAttachment("Pasted image 1", pngOf(t, 10, 10, false))
	th := thread{&client.Env{Name: "devbox", Kind: client.Remote, Status: client.Online{}}, &client.Thread{}}
	keepTakingImages(t, false)
	if got := at.held(th); got != "Update devbox to send images" {
		t.Errorf("held %q for an engine without images", got)
	}
	// Offline, or reconnecting, it can't say yet.
	for _, st := range []client.Status{client.Offline{}, client.Connecting{}} {
		th.env.Status = st
		if got := at.held(th); got != "" {
			t.Errorf("held %q for an engine %T", got, st)
		}
	}
	th.env.Status = client.Online{}
	keepTakingImages(t, true)
	if got := at.held(th); got != "" {
		t.Errorf("held %q for an engine that takes images, on another machine", got)
	}
}

// What goes of the composer's pieces: its images, in the chips' order,
// with their bytes, and the pieces themselves, for the GUIs to show; none
// for plain words.
func TestComposedImagesAndDraft(t *testing.T) {
	keepTakingImages(t, true)
	a := &app{}
	th := thread{&client.Env{Name: "laptop", Kind: client.Local, Status: client.Online{}}, &client.Thread{}}
	a.draft = "  look  "
	if d := a.composedDraft(th); d != nil || len(a.composedImages(th)) != 0 || !a.composed(th) {
		t.Fatalf("plain words make a draft %+v; want none", d)
	}
	one, two := imageAttachment("Pasted image 1", pngOf(t, 10, 10, false)), imageAttachment("b.png", pngOf(t, 20, 10, false))
	a.attachments = []attachment{quoteAttachment("said before"), one, fileAttachment("go.mod"), {name: "Pasted text", detail: "3 lines", text: "a\nb\nc"}, two}
	ims := a.composedImages(th)
	if len(ims) != 2 || ims[0].Hash != one.img.Hash || ims[1].Hash != two.img.Hash || !bytes.Equal(ims[1].Data, two.img.Data) || ims[0].Name != "Pasted image 1" {
		t.Fatalf("images %+v; want the two, in order, with their bytes", ims)
	}
	d := a.composedDraft(th)
	want := []api.DraftAttachment{
		{Name: "Quote", Detail: d.Attachments[0].Detail, Text: "said before", Quote: true},
		{Name: "Pasted image 1", Detail: one.detail, Image: one.img.Hash},
		{Name: "go.mod", Detail: d.Attachments[2].Detail, Path: "go.mod"},
		{Name: "Pasted text", Detail: "3 lines", Text: "a\nb\nc"},
		{Name: "b.png", Detail: two.detail, Image: two.img.Hash},
	}
	if d == nil || d.Words != "look" || !slices.Equal(d.Attachments, want) {
		t.Fatalf("draft %+v; want the words and the chips in order, %+v", d, want)
	}
	// Images alone are something to send; held, they aren't.
	a.draft, a.attachments = "", []attachment{one}
	if !a.composed(th) || a.message(th) != "" {
		t.Fatal("an image alone isn't something to send, or is in the text")
	}
	keepTakingImages(t, false)
	if a.composed(th) || a.composedDraft(th) != nil {
		t.Fatal("a held image alone is something to send")
	}
}

// sentTo is the Starts and Steers ad's agents took.
func sentTo(h *harness, ad *fake.Adapter, n int) []provider.Action {
	h.t.Helper()
	h.until("the agent's message", func() bool { return len(ad.Took()) >= n })
	return ad.Took()
}

// imageFile is a PNG at a path of its own, and its bytes.
func imageFile(t *testing.T, name string, w, h int) (string, []byte) {
	t.Helper()
	data := pngOf(t, w, h, false)
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data
}

// A message with an image, a file and a long paste gives the agent the
// image and the very text a message without images does.
func TestAnImageGoesToTheAgent(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	shot, data := imageFile(t, "shot.png", 40, 30)
	paste := strings.Repeat("x\n", longPaste)
	a.attachFiles([]string{shot, "go.mod"})
	h.prepared()
	if !a.onPaste(paste) {
		t.Fatal("the long paste went in the box")
	}
	a.draft = "look"
	h.tt.Frame()
	h.click("Send")
	text := "look\n\n@go.mod\n\n" + strings.TrimSpace(paste)
	took := sentTo(h, ad, 1)
	s, ok := took[0].(provider.Start)
	if !ok || s.Text != text || len(s.Images) != 1 || !bytes.Equal(s.Images[0].Data, data) || s.Images[0].Type != "image/png" {
		t.Fatalf("the agent took %+v; want the text %q and the image", took[0], text)
	}
	if len(a.attachments) != 0 {
		t.Errorf("%d attachments kept", len(a.attachments))
	}
	es := entriesOf(a.current())
	if len(es) == 0 || es[0].text != text {
		t.Errorf("the timeline shows %q", texts(es))
	}
}

// A message queued with an image while the agent works waits with the
// image's ref and the pieces it was made of.
func TestAQueuedImageWaitsWithItsDraft(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New([]provider.Event{provider.TextDelta{Text: "Working on it"}})
	engine(t, daemon.Config{Dir: dir}, stalled{ad, 1})
	h := start(t, dir)
	a := h.a
	a.draft = "Start"
	h.tt.Frame()
	h.click("Send")
	h.until("the agent at work", func() bool { return a.current().View.Working() && len(ad.Took()) == 1 })
	a.pasteImage(pngOf(t, 30, 20, false))
	h.prepared()
	img := *a.attachments[0].img
	a.draft = "Then this"
	h.tt.Frame()
	h.tt.Key(ui.Cmd, ui.KeyEnter)
	th := a.current()
	h.until("the queued message", func() bool { return th.Transcript != nil && len(th.Transcript.Queue) == 1 })
	u := th.Transcript.Queue[0]
	want := &api.Draft{Words: "Then this", Attachments: []api.DraftAttachment{{Name: "Pasted image 1", Detail: sizeLabel(img.Size), Image: img.Hash}}}
	if u.Text != "Then this" || len(u.Images) != 1 || u.Images[0].Hash != img.Hash || u.Images[0].Data != nil || u.Images[0].Size != img.Size ||
		u.Draft == nil || u.Draft.Words != want.Words || !slices.Equal(u.Draft.Attachments, want.Attachments) {
		t.Fatalf("queued %q with images %+v and draft %+v; want the image's ref and %+v", u.Text, u.Images, u.Draft, want)
	}
	if len(ad.Took()) != 1 {
		t.Errorf("the agent took %d messages; the queued one should wait", len(ad.Took()))
	}
}

// A pasted image alone is something to send: Send shows so, and it
// starts a thread titled Image, its text empty.
func TestAPastedImageAloneGoes(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	a.settings.wind = false
	send := func() color.Color {
		h.tt.Frame()
		h.tt.Advance(time.Second)
		r, ok := h.tt.Find("Send")
		if !ok {
			t.Fatalf("no Send in %q", h.tt.Texts())
		}
		return h.tt.Image().At(int(r.X+3), int(r.Y+r.H/2))
	}
	nothing := send()
	data := pngOf(t, 30, 20, false)
	a.pasteImage(data)
	h.prepared()
	if send() == nothing {
		t.Fatal("with an image Send still looks like nothing to send")
	}
	h.tt.Key(ui.Cmd, ui.KeyEnter)
	th := h.thread("Image")
	s, ok := sentTo(h, ad, 1)[0].(provider.Start)
	if !ok || s.Text != "" || len(s.Images) != 1 || !bytes.Equal(s.Images[0].Data, data) {
		t.Fatalf("the agent took %+v; want the image alone", s)
	}
	if len(a.attachments) != 0 || th.id() != a.selected {
		t.Errorf("%d attachments kept; selected %s, want %s", len(a.attachments), a.selected, th.id())
	}
}

// A message the engine refuses comes back to the composer whole: its
// words, its chips and its image.
func TestARefusedImageComesBack(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	a.draft = "Look around"
	h.tt.Frame()
	h.click("Send")
	h.until("the turn's end", func() bool { return len(ad.Took()) == 1 && !a.current().View.Working() && a.current().id() != api.ID{} })
	shot, data := imageFile(t, "shot.png", 40, 30)
	a.attachFiles([]string{"go.mod", shot})
	h.prepared()
	img := *a.attachments[1].img
	// The engine takes no images with a slash command.
	a.draft = "/review"
	h.tt.Frame()
	h.click("Send")
	h.until("the message back", func() bool { return a.draft == "/review" && len(a.attachments) == 2 })
	if a.attachments[0].path != "go.mod" || a.attachments[1].img == nil || a.attachments[1].img.Hash != img.Hash ||
		!bytes.Equal(a.attachments[1].img.Data, img.Data) || a.attachments[1].name != "shot.png" {
		t.Fatalf("back in the composer: %+v; want go.mod and shot.png with its bytes", a.attachments)
	}
	if !bytes.Equal(img.Data, data) || len(ad.Took()) != 1 || len(a.current().Pending) != 0 {
		t.Fatalf("the agent took %d messages, %d pending", len(ad.Took()), len(a.current().Pending))
	}
	h.until("its thumbnail", func() bool { return a.attachments[1].thumb != nil })
	h.tt.Frame()
	if a.message(a.current()) != "/review\n\n@go.mod" {
		t.Errorf("the composer would send %q", a.message(a.current()))
	}
}

// To an engine that doesn't take images, the image stays in the composer,
// saying so, and the rest of the message goes.
func TestAnImageWaitsForAnEngineThatTakesNone(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	keepTakingImages(t, false)
	a := h.a
	shot, _ := imageFile(t, "shot.png", 40, 30)
	a.attachFiles([]string{shot, "go.mod"})
	h.prepared()
	a.draft = "look"
	h.tt.Frame()
	h.tt.Advance(time.Second)
	if !h.tt.HasText("Update " + h.local().Name + " to send images") {
		t.Fatalf("the image's chip shows %q", h.tt.Texts())
	}
	h.click("Send")
	s, ok := sentTo(h, ad, 1)[0].(provider.Start)
	if !ok || s.Text != "look\n\n@go.mod" || len(s.Images) != 0 {
		t.Fatalf("the agent took %+v; want the words and the file alone", s)
	}
	if len(a.attachments) != 1 || a.attachments[0].img == nil {
		t.Errorf("kept %+v; want the image", a.attachments)
	}
}

// An image is made ready to go off the UI thread: its chip shows at once,
// as any other. A send waits for it, as it was sent: the composer is free
// at once, and the message goes once its image is ready, with it, to the
// thread it was sent in, whatever is typed meanwhile, on whichever thread
// is shown by then. One removed while it's made ready stays gone.
func TestASendWaitsForItsImages(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	d := engine(t, daemon.Config{Dir: dir}, ad)
	seed(t, d, t.TempDir(), "Alpha", "First")
	seed(t, d, t.TempDir(), "Beta", "First")
	h := start(t, dir)
	a := h.a
	alpha, beta := h.thread("Alpha"), h.thread("Beta")
	a.select_(alpha)
	h.tt.Frame()
	shot, data := imageFile(t, "shot.png", 40, 30)
	a.attachFiles([]string{shot})
	if len(a.attachments) != 1 || !a.attachments[0].preparing || !a.composed(alpha) {
		t.Fatalf("attached %+v; want shot.png being made ready, to send", a.attachments)
	}
	a.draft = "look"
	h.tt.Frame()
	if !h.tt.HasText("shot.png") || !h.tt.HasText(sizeLabel(int64(len(data)))) {
		t.Fatalf("the chip being made ready shows %q", h.tt.Texts())
	}
	a.send(alpha)
	if a.draft != "" || len(a.attachments) != 0 || len(alpha.Pending) != 0 || len(a.waiting) != 1 {
		t.Fatalf("after the send: draft %q, %d chips, %d pending, %d waiting; want the composer free and the message waiting", a.draft, len(a.attachments), len(alpha.Pending), len(a.waiting))
	}
	a.select_(beta)
	a.draft = "Beta's words"
	h.tt.Frame()
	took := sentTo(h, ad, 3)
	s, ok := took[2].(provider.Start)
	if !ok || s.Text != "look" || len(s.Images) != 1 || !bytes.Equal(s.Images[0].Data, data) {
		t.Fatalf("the agent took %+v; want the words and the image", took[2])
	}
	said := func(th thread, words string) bool {
		return slices.ContainsFunc(entriesOf(th), func(e entry) bool { return e.kind == entryUser && e.text == words })
	}
	settle(h)
	if said(a.current(), "look") || said(a.current(), "Beta's words") || a.draft != "Beta's words" || a.current().id() != beta.id() {
		t.Fatalf("Beta shows %q, its composer %q; want Beta's words kept, unsent", texts(entriesOf(a.current())), a.draft)
	}
	a.select_(alpha)
	h.until("Alpha's message", func() bool { return said(a.current(), "look") })
	if n := len(ad.Took()); n != 3 || len(a.waiting) != 0 {
		t.Fatalf("the agents took %d messages, %d waiting; want one send, to Alpha", n, len(a.waiting))
	}
	a.draft = ""
	a.attachFiles([]string{shot})
	h.tt.Frame()
	h.click("Remove shot.png")
	h.prepared()
	if len(a.attachments) != 0 {
		t.Errorf("a removed chip came back: %+v", a.attachments)
	}
}

// holdWorkers keeps a's images from being made ready till the func it
// gives back is called: both workers are taken.
func holdWorkers(a *app) func() {
	a.prepSlots = make(chan struct{}, prepWorkers)
	for range prepWorkers {
		a.prepSlots <- struct{}{}
	}
	return func() {
		for range prepWorkers {
			<-a.prepSlots
		}
	}
}

// A chip removed while it was made ready leaves nothing waiting: a send
// goes at once, and words typed after it stay.
func TestARemovedImageLeavesNothingWaiting(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	release := holdWorkers(a)
	shot, _ := imageFile(t, "shot.png", 40, 30)
	a.attachFiles([]string{shot})
	h.tt.Frame()
	h.click("Remove shot.png")
	a.draft = "Words"
	a.send(a.current())
	sentTo(h, ad, 1)
	a.draft = "Half typ"
	release()
	h.prepared()
	settle(h)
	if n := len(ad.Took()); n != 1 || a.draft != "Half typ" || len(a.waiting) != 0 {
		t.Fatalf("the agent took %d messages, the composer holds %q, %d waiting; want one, the words typed kept", n, a.draft, len(a.waiting))
	}
}

// A message waiting for its images to a thread deleted meanwhile goes
// nowhere, and doesn't come back to the composer.
func TestAWaitingSendToADeletedThreadIsDropped(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	d := engine(t, daemon.Config{Dir: dir}, ad)
	seed(t, d, t.TempDir(), "Alpha", "First")
	h := start(t, dir)
	a := h.a
	alpha := h.thread("Alpha")
	a.select_(alpha)
	h.tt.Frame()
	release := holdWorkers(a)
	shot, _ := imageFile(t, "shot.png", 40, 30)
	a.attachFiles([]string{shot})
	a.draft = "look"
	a.send(alpha)
	a.backend.Delete(alpha.env, alpha.id(), false)
	h.until("Alpha gone", func() bool { return alpha.env.Threads[alpha.id()] == nil })
	release()
	h.prepared()
	settle(h)
	if n := len(ad.Took()); n != 1 || len(a.waiting) != 0 || a.draft != "" || len(a.attachments) != 0 {
		t.Fatalf("the agent took %d messages, %d waiting, composer %q with %d chips; want the message dropped", n, len(a.waiting), a.draft, len(a.attachments))
	}
}

// Two quick asks, the first with an image being made ready, each start
// a thread in its own project, the first with the image, once ready,
// leaving the second shown.
func TestQuickAsksWaitingForImagesGoToTheirOwnProjects(t *testing.T) {
	dir, p1, p2 := tempDir(t), t.TempDir(), t.TempDir()
	rememberedState(t, dir, []string{p1, p2}, "")
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	release := holdWorkers(a)
	index := func(ws string) int {
		return slices.IndexFunc(a.localProjects(), func(p *project) bool { return p.key.workspace == ws })
	}
	a.pasteImage(pngOf(t, 30, 20, false))
	a.quick.project, a.quick.query = index(p1), "First ask"
	a.startQuickThread()
	a.quick.project, a.quick.query = index(p2), "Second ask"
	a.startQuickThread()
	second := h.thread("Second ask")
	release()
	h.prepared()
	first := h.thread("First ask")
	if first.View.Workspace != p1 || second.View.Workspace != p2 || a.selected != second.id() {
		t.Fatalf("First ask in %q, Second ask in %q, %s shown; want each in its project, Second ask shown", first.View.Workspace, second.View.Workspace, a.selected)
	}
	images := map[string]int{}
	for _, act := range sentTo(h, ad, 2) {
		if s, ok := act.(provider.Start); ok {
			images[s.Text] = len(s.Images)
		}
	}
	if images["First ask"] != 1 || images["Second ask"] != 0 || len(images) != 2 {
		t.Fatalf("the agents took %v; want the image with the first ask alone", images)
	}
}

// A message waiting for an image that comes out unreadable goes without
// it, and the image comes back to the composer, saying why; one sent to
// the thread after it goes after it.
func TestAWaitingSendGoesInOrderAndGivesBackWhatCantGo(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	a.draft = "Start"
	h.tt.Frame()
	h.click("Send")
	h.until("the first turn's end", func() bool { return len(ad.Took()) == 1 && !a.current().View.Working() })
	th := a.current()
	release := holdWorkers(a)
	pending := len(th.Pending)
	a.pasteImage([]byte("not a picture"))
	a.draft = "one"
	a.send(th)
	a.draft = "two"
	a.send(th)
	a.sendWaiting() // as another image made ready would
	if len(a.waiting) != 2 || len(th.Pending) != pending {
		t.Fatalf("%d waiting, %d pending of %d; want both waiting", len(a.waiting), len(th.Pending), pending)
	}
	release()
	h.prepared()
	var said []string
	h.until("both messages", func() bool {
		said = nil
		for _, act := range ad.Took()[1:] {
			switch m := act.(type) {
			case provider.Start:
				said = append(said, m.Text)
			case provider.Steer:
				said = append(said, m.Text)
			}
		}
		return len(said) == 2
	})
	if s, ok := ad.Took()[1].(provider.Start); !ok || said[0] != "one" || said[1] != "two" || len(s.Images) != 0 {
		t.Fatalf("the agent took %q, the first with %d images; want one, without the image, then two", said, len(s.Images))
	}
	if len(a.attachments) != 1 || a.attachments[0].held(th) != unreadable {
		t.Fatalf("the composer holds %+v; want the image back, saying it can't be read", a.attachments)
	}
}

// At most two images are made ready at once.
func TestAtMostTwoImagesAreMadeReadyAtOnce(t *testing.T) {
	posted := make(chan func(), 3)
	a := &app{post: func(f func()) { posted <- f }}
	var mu sync.Mutex
	running, most := 0, 0
	release := make(chan struct{})
	for range 3 {
		a.offUI(func() func() {
			mu.Lock()
			running++
			most = max(most, running)
			mu.Unlock()
			<-release
			mu.Lock()
			running--
			mu.Unlock()
			return func() {}
		})
	}
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	now := running
	mu.Unlock()
	close(release)
	for range 3 {
		(<-posted)()
	}
	if now != 2 || most != 2 || a.prepping != 0 {
		t.Fatalf("%d ran at once, at most %d, %d left; want 2, then none", now, most, a.prepping)
	}
}

// A CMYK JPEG goes made anew, as not every agent reads one.
func TestACMYKPhotoGoesMadeAnew(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(runtime.GOROOT(), "src", "image", "testdata", "video-001.cmyk.jpeg"))
	if err != nil {
		t.Skip("no CMYK JPEG here:", err)
	}
	im, _, why := prepImage(data)
	if why != "" || bytes.Equal(im.Data, data) {
		t.Fatalf("a CMYK JPEG goes as it is, held %q", why)
	}
	pic, _, err := image.Decode(bytes.NewReader(im.Data))
	if _, cmyk := pic.(*image.CMYK); err != nil || cmyk {
		t.Fatalf("it goes as a %T, %v", pic, err)
	}
}

// A message takes 20 images, of at most 40 MB together, as its chips come:
// those past it stay, and go once others leave room, removed or sent.
func TestTheImagesAMessageTakesAreTheFirstChips(t *testing.T) {
	keepTakingImages(t, true)
	th := thread{&client.Env{Name: "laptop", Kind: client.Local, Status: client.Online{}}, &client.Thread{}}
	a := &app{}
	for i := range api.MaxTurnImages + 1 {
		a.attachments = append(a.attachments, imageAttachment(fmt.Sprintf("%d.png", i), pngOf(t, 4+i, 4, false)))
	}
	why := holds(a.attachments, th, "")
	if len(a.composedImages(th)) != api.MaxTurnImages || why[api.MaxTurnImages] != "Too many for one message" || why[0] != "" {
		t.Fatalf("%d images go, the last held %q; want 20, the 21st held", len(a.composedImages(th)), why[api.MaxTurnImages])
	}
	a.attachments = a.attachments[1:]
	if n := len(a.composedImages(th)); n != api.MaxTurnImages || holds(a.attachments, th, "")[api.MaxTurnImages-1] != "" {
		t.Fatalf("%d images go with one removed; want all 20", n)
	}
	big := func(name string) attachment {
		return attachment{name: name, img: &api.Image{Name: name, Hash: name, Size: 15 << 20}}
	}
	a.attachments = []attachment{big("a"), big("b"), big("c")}
	if why := holds(a.attachments, th, ""); why[0] != "" || why[1] != "" || why[2] != "Too many for one message" {
		t.Fatalf("three images of 15 MB are held %q; want the third", why)
	}
}

// Of 21 images, a send takes 20, and the one kept goes with the next.
func TestTheImageKeptBackGoesNext(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New(fake.Turn(false))
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	for i := range api.MaxTurnImages + 1 {
		a.pasteImage(pngOf(t, 4+i, 4, false))
	}
	h.prepared()
	a.draft = "look"
	h.tt.Frame()
	h.click("Send")
	if s, ok := sentTo(h, ad, 1)[0].(provider.Start); !ok || len(s.Images) != api.MaxTurnImages {
		t.Fatalf("the agent took %d images; want 20", len(s.Images))
	}
	if len(a.attachments) != 1 || holds(a.attachments, a.current(), "")[0] != "" || a.attachments[0].name != "Pasted image 21" {
		t.Fatalf("kept %+v; want the 21st, to go", a.attachments)
	}
}

// A photo whose EXIF turns or flips it goes upright, however small, and
// its chip shows it so.
func TestASidewaysPhotoGoesUpright(t *testing.T) {
	// What shows in each quarter, top left, top right, bottom left and
	// bottom right, of a photo red, green, blue and white in those as
	// written, for each orientation.
	const r, g, b, w = 'r', 'g', 'b', 'w'
	shows := map[int]string{2: "grwb", 3: "wbgr", 4: "bwrg", 5: "rbgw", 6: "brwg", 7: "wgbr", 8: "gwrb"}
	cases := []struct{ o, w, h int }{{6, 4000, 2000}}
	for o := 2; o <= 8; o++ {
		cases = append(cases, struct{ o, w, h int }{o, 40, 20})
	}
	for _, c := range cases {
		data := turnedJPEG(t, c.w, c.h, c.o)
		at := imageAttachment("photo.jpg", data)
		im := at.img
		_, gw, gh := sizeOf(t, im.Data)
		wantW, wantH := c.w, c.h
		if c.o >= 5 {
			wantW, wantH = c.h, c.w
		}
		if m := max(wantW, wantH); m > maxImageEdge {
			wantW, wantH = wantW*maxImageEdge/m, wantH*maxImageEdge/m
		}
		if gw != wantW || gh != wantH || im.W != wantW || im.H != wantH || bytes.Equal(im.Data, data) {
			t.Fatalf("a %d×%d photo of orientation %d goes %d×%d (said %d×%d); want %d×%d, made anew", c.w, c.h, c.o, gw, gh, im.W, im.H, wantW, wantH)
		}
		pic, _, err := image.Decode(bytes.NewReader(im.Data))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, p := range [][2]int{{gw / 4, gh / 4}, {gw * 3 / 4, gh / 4}, {gw / 4, gh * 3 / 4}, {gw * 3 / 4, gh * 3 / 4}} {
			got += string(colorName(pic.At(p[0], p[1])))
		}
		if got != shows[c.o] {
			t.Errorf("a %d×%d photo of orientation %d shows %s; want %s", c.w, c.h, c.o, got, shows[c.o])
		}
		if tw, th := at.thumb.Size(); tw != wantW || th != wantH {
			t.Errorf("its chip shows it %d×%d", tw, th)
		}
	}
}

// colorName is which of red, green, blue and white c is nearest.
func colorName(c color.Color) rune {
	r, g, b, _ := c.RGBA()
	switch {
	case r > 0x8000 && g > 0x8000 && b > 0x8000:
		return 'w'
	case r > g && r > b:
		return 'r'
	case g > b:
		return 'g'
	}
	return 'b'
}

// turnedJPEG is a w×h JPEG, red, green, blue and white in its quarters
// from the top left, whose EXIF says it shows as orientation o.
func turnedJPEG(t *testing.T, w, h, o int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	quarters := [2][2]color.RGBA{{{255, 0, 0, 255}, {0, 255, 0, 255}}, {{0, 0, 255, 255}, {255, 255, 255, 255}}}
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, quarters[y*2/h][x*2/w])
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	tiff := []byte("MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	tiff[19] = byte(o)
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := append([]byte{0xff, 0xe1, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}, payload...)
	out := append([]byte{}, b.Bytes()[:2]...)
	out = append(out, seg...)
	return append(out, b.Bytes()[2:]...)
}

// Retry asks the agent again with the message's images, as refs to the
// bytes its engine keeps.
func TestRetrySendsTheImages(t *testing.T) {
	dir := tempDir(t)
	ad := fake.New([]provider.Event{
		provider.TextDelta{Text: "Half of it is sorted."},
		provider.TurnEnded{Outcome: api.OutcomeFailed, Error: "The agent stopped answering."},
	})
	engine(t, daemon.Config{Dir: dir}, ad)
	h := start(t, dir)
	a := h.a
	data := pngOf(t, 30, 20, false)
	a.pasteImage(data)
	h.prepared()
	a.draft = "look"
	h.tt.Frame()
	h.click("Send")
	h.until("the turn's end", func() bool {
		v := a.current().View
		return len(ad.Took()) == 1 && !v.Working() && v.LastTurn != nil && h.tt.HasText("Half of it is sorted.")
	})
	pointAt(t, h, "Half of it is sorted.")
	h.click("Retry")
	ref := false
	for _, p := range a.current().Pending {
		if m, ok := p.Body.(api.MessageDispatch); ok && len(m.Images) == 1 {
			ref = m.Images[0].Data == nil && m.Draft != nil && m.Draft.Words == "look"
		}
	}
	if !ref {
		t.Errorf("the retry's command %+v; want the image as a ref, and the draft", a.current().Pending)
	}
	s, ok := sentTo(h, ad, 2)[1].(provider.Start)
	if !ok || s.Text != "look" || len(s.Images) != 1 || !bytes.Equal(s.Images[0].Data, data) {
		t.Fatalf("the retry gave the agent %+v; want the words and the image", s)
	}
}

// prepared waits till every attached image is ready to go.
func (h *harness) prepared() {
	h.t.Helper()
	h.until("the images ready", func() bool { return h.a.prepping == 0 })
}

// A long message leaves its images less room: its command, text and
// images both, stays within what the transport takes.
func TestALongMessageLeavesItsImagesLessRoom(t *testing.T) {
	keepTakingImages(t, true)
	th := thread{&client.Env{Name: "laptop", Kind: client.Local, Status: client.Online{}}, &client.Thread{}}
	big := func(name string) attachment {
		return attachment{name: name, img: &api.Image{Name: name, Hash: name, Size: 15 << 20}}
	}
	list := []attachment{big("a"), big("b")}
	if why := holds(list, th, "short"); why[0] != "" || why[1] != "" {
		t.Fatalf("two images of 15 MB with a short message are held %q; want both to go", why)
	}
	if why := holds(list, th, strings.Repeat("a", 30<<20)); why[0] != "" || why[1] != tooMany {
		t.Fatalf("two images of 15 MB with 30 MB of text are held %q; want the second", why)
	}
}

// A message waiting for its images that then can't go, as to no engine,
// comes back to the composer whole: its code blocks
// and its chips, not its text alone.
func TestAWaitingSendThatFailsComesBackWhole(t *testing.T) {
	dir := tempDir(t)
	engine(t, daemon.Config{Dir: dir}, fake.New(fake.Turn(false)))
	a := start(t, dir).a
	shot := imageAttachment("shot.png", pngOf(t, 4, 4, false))
	code := []api.DraftPiece{{Text: "See"}, {Code: true, Tag: "go", Text: "x := 1"}, {Text: ""}}
	a.waiting = []*outgoingSend{{t: thread{nil, &client.Thread{}}, mode: api.SteerActive, text: "See\n\n```go\nx := 1\n```", code: code, atts: []attachment{shot}}}
	a.sendWaiting()
	if len(a.waiting) != 0 || !a.code.on || len(a.code.segs) != 3 || a.code.segs[1].text != "x := 1" || a.code.segs[1].tag != "go" {
		t.Fatalf("waiting %d, code %+v; want the code blocks back in the composer", len(a.waiting), a.code)
	}
	if len(a.attachments) != 1 || a.attachments[0].name != "shot.png" || a.draft != "" {
		t.Fatalf("the composer holds %q and %+v; want the image back", a.draft, a.attachments)
	}
}

// Bytes that say an image is too big to hold, as an engine's may, show
// no picture: they aren't decoded.
func TestAnImageTooBigToHoldIsntDecoded(t *testing.T) {
	// A GIF's header alone, saying 65535 by 65535.
	huge := []byte{'G', 'I', 'F', '8', '9', 'a', 0xff, 0xff, 0xff, 0xff, 0, 0, 0}
	if decodeImage(huge) != nil || pictureOf(huge) != nil || thumbOf(huge) != nil {
		t.Fatal("a 65535 by 65535 image was decoded; want none")
	}
	if pictureOf(pngOf(t, 4, 4, false)) == nil {
		t.Fatal("a 4 by 4 PNG shows no picture; want one")
	}
}
