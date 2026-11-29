package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"glitched/internal/api"
	"glitched/internal/client"
)

// Attachments go with the next message: files dropped on the composer or
// picked with its paperclip, images pasted into it, and text pasted too
// long to read in the box, as chips above the draft. Sending takes them
// along, under the message's bubble.

type attachment struct {
	name, detail string
	path         string     // a file's, "" for what was pasted
	thumb        *ui.Bitmap // an image's, nil for others
	text         string     // pasted text, or what a quote quotes
	quote        bool       // a quote of a reply (quote.go)
	// img is an image as it goes to the agent, its bytes and all, nil for
	// others; unsent is why one can't go at all, as too large.
	img    *api.Image
	unsent string
	// preparing is an image being made ready to go, off the UI thread,
	// from raw, or from the file at path (prepare); prep names it, and a
	// thumbnail made for it.
	preparing bool
	raw       []byte
	prep      int
	// on is the machine a file chip's path is on, and an image's bytes
	// while the chip has none: zero for this one, else the engine's of
	// the thread whose message it came from, named onName.
	on     api.ID
	onName string
}

// held is why the attachment stays when a message in t is sent, "" when
// it goes with it: an image that can't go, or goes to an engine that, as
// it says once connected, is from before images, which would drop it; a
// file on this machine, which a server's agent can't read, or one on a
// server, from its thread's message, which goes to that server's threads
// alone; and an image of such a message, until its bytes are read back.
// An image goes as its bytes, to any machine; one being made ready, once
// it is.
func (at attachment) held(t thread) string {
	switch {
	case at.img != nil && at.unsent != "":
		return at.unsent
	case at.img != nil && t.env != nil && online(t.env) && !takesImages(t.env):
		return "Update " + t.env.Name + " to send images"
	case at.img != nil && at.img.Data == nil && !at.preparing && at.elsewhere(t):
		return at.notOn(t)
	case at.img != nil:
		return ""
	case at.path != "" && at.elsewhere(t):
		return at.notOn(t)
	}
	return ""
}

// elsewhere is whether what at names is on another machine than t's
// engine: a remote's not yet reached is no machine at is known to be on.
func (at attachment) elsewhere(t thread) bool {
	if t.local() {
		return !at.on.IsZero()
	}
	return at.on.IsZero() || at.on != t.env.ID
}

// notOn is why at, elsewhere, stays: what's on this machine isn't on t's,
// and what's on another is only there.
func (at attachment) notOn(t thread) string {
	if at.on.IsZero() {
		return "Not on " + t.env.Name
	}
	return "Only on " + at.onName
}

// machineOf is the machine t's engine is on, as a chip's on names it.
func machineOf(t thread) api.ID {
	if t.local() {
		return api.ID{}
	}
	return t.env.ID
}

// takesImages is whether e's engine takes a message's images; a test has
// it say otherwise.
var takesImages = (*client.Env).TakesImages

// tooMany is why an image past what one message takes stays.
const tooMany = "Too many for one message"

// holds is why each of list's attachments stays when a message in t is
// sent, as held says, and for an image past what one message takes, in
// the chips' order, in number or in bytes, tooMany: the engine would
// refuse the message, and its command, saying text, could outgrow what
// the transport takes. One removed or sent leaves room for the next.
func holds(list []attachment, t thread, text string) []string {
	why := make([]string, len(list))
	n, size, room := 0, int64(0), api.ImageRoom(text)
	for i, at := range list {
		if why[i] = at.held(t); why[i] != "" || at.img == nil {
			continue
		}
		if n+1 > api.MaxTurnImages || size+at.img.Size > room {
			why[i] = tooMany
			continue
		}
		n, size = n+1, size+at.img.Size
	}
	return why
}

// longPaste is how long a paste is, in characters, before it becomes an
// attachment rather than text in the box.
const longPaste = 2000

// fileAttachment is the chip of the file at path: an image goes as
// itself, from any machine, once prepare made it ready, and the rest as
// its path.
func fileAttachment(path string) attachment {
	at := attachment{name: filepath.Base(path), path: path}
	fi, err := os.Stat(path)
	switch {
	case err != nil:
	case fi.IsDir():
		at.detail = "Folder"
	case slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".webp"}, strings.ToLower(filepath.Ext(path))):
		at.detail, at.img, at.preparing = sizeLabel(fi.Size()), &api.Image{Name: at.name}, true
	default:
		at.detail = sizeLabel(fi.Size())
	}
	return at
}

// prepare is the image at is being made ready as it goes: read, if it's a
// file's, and made to go by prepImage, on any goroutine. A file too big
// to read can't go; one that can't be read, or isn't an image, goes as
// its path, as any other file.
func prepare(at attachment) attachment {
	asFile := attachment{name: at.name, detail: at.detail, path: at.path, prep: at.prep}
	data := at.raw
	if data == nil {
		fi, err := os.Stat(at.path)
		switch {
		case err != nil:
			return asFile
		case fi.Size() > maxImageFile:
			at.preparing, at.unsent = false, "Too large to send"
			return at
		}
		if data, err = os.ReadFile(at.path); err != nil {
			return asFile
		}
	}
	ready := imageAttachment(at.name, data)
	if ready.unsent == unreadable && at.raw == nil {
		return asFile
	}
	ready.prep = at.prep
	return ready
}

// unreadable is why an image pasted that doesn't decode stays.
const unreadable = "Can't read this image"

// imageAttachment is the chip of an image, named name, made of data as
// prepImage makes it go.
func imageAttachment(name string, data []byte) attachment {
	im, pic, why := prepImage(data)
	im.Name = name
	at := attachment{name: name, detail: sizeLabel(im.Size), img: &im, unsent: why}
	if why != "" {
		at.detail = sizeLabel(int64(len(data)))
	}
	if pic != nil {
		at.thumb = ui.NewBitmap(pic)
	}
	return at
}

const (
	// maxImageEdge is the most pixels an image goes with on its long
	// edge, and imageGoal the most bytes it goes with when it can: more
	// is more than the agents look at, and slower to send.
	maxImageEdge = 2000
	imageGoal    = 7 << 19 // 3.5 MB
	// maxImageFile is the biggest image file read at all, and
	// maxImagePixels the most pixels one is decoded at.
	maxImageFile   = 64 << 20
	maxImagePixels = 100_000_000
)

// jpegQualities are the qualities an image too big as a PNG is tried at
// as a JPEG, in turn, until one is within imageGoal.
var jpegQualities = []int{85, 75, 60}

// prepImage is data as an image goes to the agent, and as decoded,
// upright: as it is when it's of a type the agents read, upright, within
// maxImageEdge and imageGoal; else scaled down to maxImageEdge, as a PNG, or as a JPEG
// when no PNG is within imageGoal. why is why it can't go: data isn't an
// image, or no JPEG is within api.MaxImageBytes.
func prepImage(data []byte) (im api.Image, pic image.Image, why string) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return api.Image{}, nil, unreadable
	}
	if cfg.Width*cfg.Height > maxImagePixels {
		return api.Image{}, nil, "Too large to send"
	}
	pic, _, err = image.Decode(bytes.NewReader(data))
	if err != nil {
		return api.Image{}, nil, unreadable
	}
	// A photo turned by its EXIF goes turned, made anew: an agent may not
	// read the tag. So does a CMYK JPEG, which not every agent reads.
	o := exifOrientation(data)
	_, cmyk := pic.(*image.CMYK)
	typ := http.DetectContentType(data)
	w, h := pic.Bounds().Dx(), pic.Bounds().Dy()
	if o <= 1 && !cmyk && max(w, h) <= maxImageEdge && len(data) <= imageGoal && slices.Contains(api.ImageTypes, typ) {
		return imageOf(data, typ, w, h), pic, ""
	}
	// Scaled first, then turned, so a big photo is never held twice at
	// its full size.
	if max(w, h) > maxImageEdge {
		sw, sh := max(1, w*maxImageEdge/max(w, h)), max(1, h*maxImageEdge/max(w, h))
		scaled := image.NewNRGBA(image.Rect(0, 0, sw, sh))
		draw.BiLinear.Scale(scaled, scaled.Bounds(), pic, pic.Bounds(), draw.Src, nil)
		pic = scaled
	}
	pic = upright(pic, o)
	w, h = pic.Bounds().Dx(), pic.Bounds().Dy()
	var b bytes.Buffer
	if err := png.Encode(&b, pic); err == nil && b.Len() <= imageGoal {
		return imageOf(b.Bytes(), "image/png", w, h), pic, ""
	}
	// A JPEG has no transparency: what shows through is white.
	flat := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(flat, flat.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), pic, pic.Bounds().Min, draw.Over)
	for i, q := range jpegQualities {
		b.Reset()
		if err := jpeg.Encode(&b, flat, &jpeg.Options{Quality: q}); err != nil {
			break
		}
		if b.Len() <= imageGoal || i == len(jpegQualities)-1 && b.Len() <= api.MaxImageBytes {
			return imageOf(b.Bytes(), "image/jpeg", w, h), pic, ""
		}
	}
	return api.Image{}, nil, "Too large to send"
}

// imageOf is the image data is, of typ, w×h, named by its hash.
func imageOf(data []byte, typ string, w, h int) api.Image {
	sum := sha256.Sum256(data)
	return api.Image{Hash: hex.EncodeToString(sum[:]), Type: typ, Size: int64(len(data)), W: w, H: h, Data: data}
}

func sizeLabel(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}

func (a *app) attachFiles(paths []string) {
	for _, p := range paths {
		a.attach(fileAttachment(p))
	}
}

// attach adds at to the draft's attachments. An image is made ready off
// the UI thread, which decoding and encoding a big one would hold up for
// a while: its chip shows at once, and a send waits for it (sendDraft).
func (a *app) attach(at attachment) {
	if at.preparing {
		at.prep = a.nextPrep()
		a.offUI(func() func() {
			ready := prepare(at)
			return func() { a.fill(ready) }
		})
	}
	a.attachments = append(a.attachments, at)
}

func (a *app) nextPrep() int {
	a.prepSeq++
	return a.prepSeq
}

// prepIndex is where the attachment prep names is, or -1.
func (a *app) prepIndex(prep int) int {
	return slices.IndexFunc(a.attachments, func(o attachment) bool { return o.prep == prep })
}

// prepWorkers is how many images are made ready at once, so many pasted
// together don't take every core.
const prepWorkers = 2

// offUI runs work off the UI thread, at most prepWorkers at once, then
// what it gives back on it; then a send that waited for images goes, once
// they're ready.
func (a *app) offUI(work func() func()) {
	if a.prepSlots == nil {
		a.prepSlots = make(chan struct{}, prepWorkers)
	}
	slots := a.prepSlots
	a.prepping++
	go func() {
		slots <- struct{}{}
		done := work()
		<-slots
		a.post(func() {
			a.prepping--
			done()
			a.sendWaiting()
		})
	}()
}

// onPaste takes what the box shouldn't: an image, which it reads from the
// clipboard itself, and a very long text.
func (a *app) onPaste(text string) bool { return a.paste(text, unclosedFence(a.draft), nil) }

// onPasteIn is onPaste for a piece of a draft holding code blocks.
func (a *app) onPasteIn(s *segment) func(string) bool {
	return func(text string) bool {
		if s.code {
			return a.paste(text, true, &s.tag)
		}
		return a.paste(text, unclosedFence(s.text), nil)
	}
}

// paste is onPaste into code, or not: a block's, with its tag, or a fence
// typed by hand.
func (a *app) paste(text string, code bool, tag *string) bool {
	if text == "" {
		data := mygo.Clipboard.ReadImage()
		if data == nil {
			return false
		}
		a.pasteImage(data)
		return true
	}
	// In a code block, or a fence typed by hand, a long paste is the code
	// and goes in it as typed, unless it's too long to edit: then it's an
	// attachment, fenced with the block's language.
	if len(text) > longPaste && (!code || len(text) > longCodePaste) {
		if tag != nil {
			text = fenced(*tag, text)
		}
		lines := strings.Count(text, "\n") + 1
		a.attachments = append(a.attachments, attachment{name: "Pasted text", detail: fmt.Sprintf("%d lines", lines), text: text})
		return true
	}
	return false
}

// pasteImage attaches an image pasted, as the clipboard's PNG, data.
func (a *app) pasteImage(data []byte) {
	a.pastes++
	name := fmt.Sprintf("Pasted image %d", a.pastes)
	a.attach(attachment{name: name, detail: sizeLabel(int64(len(data))), img: &api.Image{Name: name}, raw: data, preparing: true})
}

// pickFiles opens the system's file picker, off the main thread, which it
// would block, and attaches what was picked.
func (a *app) pickFiles() {
	if a.win == nil {
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "Attach files", Multiple: true})
		if err != nil || len(paths) == 0 {
			return
		}
		a.win.Update(func() { a.attachFiles(paths) })
	}()
}

// dropZone makes the composer card take files dragged onto it, attaching
// those dropped, and reports whether some are over it.
func (a *app) dropZone(card ui.Element) bool {
	if files := card.DroppedFiles(); files != nil {
		a.attachFiles(files)
	}
	return card.FileDragOver()
}

// dropRing is drawn over the composer's content while files are over it.
func dropRing(c *ui.Context) {
	ui.Column(c).Key("drop").Absolute().Top(0).Left(0).Right(0).Bottom(0).Radius(20).PassThrough().
		Border(2, palette.accent).BorderStyle(ui.BorderDashed).Background(palette.accent.Alpha(0.1)).Center().Gap(4).Children(func() {
		ui.Icon(c, icPaperclip).FontSize(18).TextColor(palette.accent)
		ui.Text(c, "Drop files to attach").FontWeight(600).TextColor(palette.accent)
	})
}

// attachmentChips shows the draft's attachments, each with a button
// removing it, and why it stays when a message in t is sent.
func (a *app) attachmentChips(c *ui.Context, list []attachment, t thread, remove func(i int)) {
	why := holds(list, t, a.message(t))
	ui.Row(c).Wrap().Gap(6).Children(func() {
		for i, at := range list {
			ui.Row(c).Key(fmt.Sprintf("%d/%s", i, at.name)).Gap(7).Padding(4, 6, 4, 4).Radius(9).AlignItems(ui.Center).
				Background(palette.surface.Mix(palette.text, 0.05)).Border(1, palette.border).MaxWidth(240).Transition(riseIn).Children(func() {
				if at.thumb != nil {
					ui.Image(c, at.thumb).Size(28, 28).Radius(6).Fit(ui.Cover)
				} else {
					icon := icFile
					switch {
					case at.quote:
						icon = icQuote
					case at.text != "":
						icon = icMessage
					}
					ui.Box(c).Size(28, 28).Radius(6).Center().Background(palette.hover).Children(func() {
						ui.Icon(c, icon).FontSize(14).TextColor(palette.muted)
					})
				}
				ui.Column(c).Shrink(1).Gap(1).Children(func() {
					ui.Text(c, at.name).FontSize(12).FontWeight(500).SingleLine()
					if why[i] != "" {
						ui.Text(c, why[i]).FontSize(10.5).TextColor(palette.amber).SingleLine()
					} else if at.detail != "" {
						ui.Text(c, at.detail).FontSize(10.5).TextColor(palette.faint).SingleLine()
					}
				})
				if a.iconButton(c, "remove", icX, "Remove "+at.name, false).Padding(2).Clicked() {
					remove(i)
				}
			})
		}
	})
}
