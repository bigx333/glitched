package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"golang.org/x/image/draw"

	"glitched/internal/api"
	"glitched/internal/client"
)

// A message sent with a draft shows its chips again, read-only: under its
// bubble in the transcript, and on its row in the queue. Its images show
// as the engine keeps them, read back by hash.

// sentChip is one of a message's chips: a file, pasted text, a quote, or
// an image, by its hash.
type sentChip struct {
	name, detail string
	path         string
	text         string
	quote        bool
	image        string     // the image's hash, "" for others
	im           *api.Image // the message's image of that hash, nil when it has none
}

// icImage is an image's chip while its picture isn't here.
var icImage = lucide(`<rect width="18" height="18" x="3" y="3" rx="2" ry="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21"/>`)

// sentChips are d's chips, in the composer's order, then each of images
// no chip names, as a message with images but no draft has.
func sentChips(d *api.Draft, images []api.Image) []sentChip {
	var out []sentChip
	named := map[string]bool{}
	if d != nil {
		for _, da := range d.Attachments {
			ch := sentChip{name: da.Name, detail: da.Detail, path: da.Path, text: da.Text, quote: da.Quote, image: da.Image}
			if da.Image != "" {
				named[da.Image] = true
				if i := slices.IndexFunc(images, func(im api.Image) bool { return im.Hash == da.Image }); i >= 0 {
					ch.im = &images[i]
					if ch.detail == "" {
						ch.detail = sizeLabel(images[i].Size)
					}
				}
				if ch.name == "" {
					ch.name = "Image"
				}
			}
			if ch.name == "" && ch.path != "" {
				ch.name = filepath.Base(ch.path)
			}
			if ch.name == "" {
				ch.name = "Pasted text"
				if ch.quote {
					ch.name = "Quote"
				}
			}
			out = append(out, ch)
		}
	}
	for i, im := range images {
		if named[im.Hash] {
			continue
		}
		named[im.Hash] = true
		name := im.Name
		if name == "" {
			name = "Image"
		}
		out = append(out, sentChip{name: name, detail: sizeLabel(im.Size), image: im.Hash, im: &images[i]})
	}
	return out
}

// icon is what a chip without a picture shows.
func (ch sentChip) icon() *ui.SVG {
	switch {
	case ch.image != "":
		return icImage
	case ch.quote:
		return icQuote
	case ch.text != "" && ch.path == "":
		return icMessage
	}
	return icFile
}

// draftWords is what a message's draft says, as the bubble shows it:
// its words, or its runs of words and code blocks, as the composer sent
// them, with none of its chips.
func draftWords(d *api.Draft) string {
	if len(d.Code) == 0 {
		return strings.TrimSpace(d.Words)
	}
	var parts []string
	for i, p := range d.Code {
		s := p.Text
		switch {
		case p.Code:
			s = fenced(p.Tag, s)
		case i == 0:
			s = strings.TrimRight(s, " \t\n")
		default:
			s = strings.TrimSpace(s)
		}
		if strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

// sentWords is what e's bubble says: its draft's words when it has a
// draft, else its text, as before drafts.
func sentWords(e entry) string {
	if e.draft == nil {
		return e.text
	}
	return draftWords(e.draft)
}

// hasChips is whether e shows chips or images under its bubble.
func hasChips(e entry) bool {
	return e.draft != nil && len(e.draft.Attachments) > 0 || len(e.images) > 0
}

// The compact strip's chips: one line, about 20 points high, an icon or
// a tiny picture and the name, no size.
const (
	compactChipH    = 20
	compactChipMaxW = 160
	compactIcon     = 14
	compactPadL     = 3
	compactPadR     = 7
	compactInGap    = 4
	compactGap      = 4
	compactText     = 11.5
	// compactMinW is the least a chip cut short to fit still shows.
	compactMinW = 48
)

// Under a sent bubble, an image is a picture at most sentThumbH high, and
// sentThumbW wide, keeping its shape.
const (
	sentThumbH = 160
	sentThumbW = 320
)

// draftChips shows the chips of a message's draft d and its images, read
// only, about thread t, whose engine keeps the images. Compact, they're
// one line of small chips, as many as fit the room the strip had last
// frame, the first cut short if need be, then "+N" for the rest; the
// strip asks for room for all of them and shrinks to what it's given.
// Otherwise images are pictures, the rest chips as the composer's,
// wrapping, right-aligned, as under a sent bubble.
func (a *app) draftChips(c *ui.Context, t thread, d *api.Draft, images []api.Image, compact bool) {
	chips := sentChips(d, images)
	if len(chips) == 0 {
		return
	}
	if compact {
		a.compactChips(c, t, chips)
		return
	}
	ui.Column(c).Key("sent-chips").AlignItems(ui.End).Gap(6).Children(func() {
		var pics, rest []sentChip
		for _, ch := range chips {
			if ch.im != nil {
				pics = append(pics, ch)
			} else {
				rest = append(rest, ch)
			}
		}
		if len(pics) > 0 {
			ui.Row(c).Key("pictures").Wrap().Justify(ui.End).Gap(6).Children(func() {
				for i, ch := range pics {
					a.sentPicture(c, t, i, ch)
				}
			})
		}
		if len(rest) > 0 {
			ui.Row(c).Key("chips").Wrap().Justify(ui.End).Gap(6).Children(func() {
				for i, ch := range rest {
					chipLook(c, fmt.Sprintf("%d/%s", i, ch.name), ch.icon(), ch.name, ch.detail)
				}
			})
		}
	})
}

// sentChipsUnder is e's chips under a copy that drew its words bare, as
// the built-in Timeline rows does: right-aligned, at most as wide as the
// bubble may be.
func (a *app) sentChipsUnder(c *ui.Context, t thread, e entry) {
	ui.Row(c).Key("sent-chips-under").Margin(6, 0, 0).Children(func() {
		ui.Spacer(c)
		ui.Column(c).AlignItems(ui.End).MaxWidthPercent(80).Children(func() {
			a.draftChips(c, t, e.draft, e.images, false)
		})
	})
}

// chipLook is a chip as the composer's attachmentChips draws one, with no
// remove button: an icon, a name, and its detail.
func chipLook(c *ui.Context, key string, icon *ui.SVG, name, detail string) ui.Element {
	chip := ui.Row(c).Key(key).Gap(7).Padding(4, 8, 4, 4).Radius(9).AlignItems(ui.Center).
		Background(palette.surface.Mix(palette.text, 0.05)).Border(1, palette.border).MaxWidth(240)
	chip.Children(func() {
		ui.Box(c).Size(28, 28).Radius(6).Center().Background(palette.hover).Children(func() {
			ui.Icon(c, icon).FontSize(14).TextColor(palette.muted)
		})
		ui.Column(c).Shrink(1).Gap(1).Children(func() {
			ui.Text(c, name).FontSize(12).FontWeight(500).SingleLine()
			if detail != "" {
				ui.Text(c, detail).FontSize(10.5).TextColor(palette.faint).SingleLine()
			}
		})
	})
	return chip
}

// sentPicture is the image ch under a sent bubble: its picture, a
// placeholder of its shape while it's read, or, once it can't be, a
// quiet chip saying so.
func (a *app) sentPicture(c *ui.Context, t thread, i int, ch sentChip) {
	key := fmt.Sprintf("%d/%s", i, ch.image)
	th := a.sentThumb(t, ch.image)
	if th.bmp == nil && !th.gone.IsZero() {
		chipLook(c, key, icImage, ch.name, "Image unavailable").Opacity(0.8)
		return
	}
	w, h := ch.im.W, ch.im.H
	if th.bmp != nil && (w <= 0 || h <= 0) {
		w, h = th.bmp.Size()
	}
	pw, ph := pictureSize(w, h)
	// No wider than the column, as a narrow window's, keeping its shape.
	if th.bmp == nil {
		ui.Box(c).Key(key).Width(pw).MaxWidthPercent(100).AspectRatio(pw/ph).Radius(12).
			Background(palette.surface.Mix(palette.text, 0.05)).Border(1, palette.border).Label("Loading " + ch.name)
		return
	}
	a.tip(c, ui.Image(c, th.bmp).Key(key).Width(pw).MaxWidthPercent(100).AspectRatio(pw/ph).Radius(12).Fit(ui.Cover).
		Border(1, palette.border).Label(ch.name), ch.name)
}

// pictureSize is how big a picture w×h shows under a sent bubble: within
// sentThumbW×sentThumbH, never bigger than itself, keeping its shape; one
// of no known size, as an old ref's, is a box of the most height.
func pictureSize(w, h int) (float32, float32) {
	if w <= 0 || h <= 0 {
		return sentThumbH * 4 / 3, sentThumbH
	}
	s := min(float32(sentThumbH)/float32(h), float32(sentThumbW)/float32(w), 1)
	return max(1, float32(w)*s), max(1, float32(h)*s)
}

// sentThumb is a sent image's picture, as read back from an engine.
type sentThumb struct {
	bmp  *ui.Bitmap
	busy bool // being read, or decoded
	// gone is when the engine last said it hasn't the image, or can't
	// give it back, or its bytes didn't decode: it shows so. tried is
	// when it was last asked for and didn't come, as from an engine
	// that's away: it shows as being read. Either is asked for again a
	// while after.
	gone, tried time.Time
}

const (
	// sentThumbsKept is how many sent images' pictures are kept.
	sentThumbsKept = 64
	// thumbRetry is how long after an image was gone it's asked for
	// again, and thumbAgain how long after it didn't come.
	thumbRetry = 30 * time.Second
	thumbAgain = 5 * time.Second
)

// due is whether th is to be asked for again.
func (th *sentThumb) due() bool {
	return th.bmp == nil && !th.busy && time.Since(th.gone) >= thumbRetry && time.Since(th.tried) >= thumbAgain
}

// sentThumb is the picture of the image hash, as t's engine keeps it, and
// asks for it when it hasn't it: from the manager's cache, or the engine,
// then decoded off the UI thread.
func (a *app) sentThumb(t thread, hash string) *sentThumb {
	th := a.sentThumbs[hash]
	if th != nil && !th.due() {
		return th
	}
	if th == nil {
		if a.sentThumbs == nil || len(a.sentThumbs) >= sentThumbsKept {
			a.sentThumbs = map[string]*sentThumb{}
		}
		th = &sentThumb{}
		a.sentThumbs[hash] = th
	}
	if t.env == nil || a.backend == nil {
		th.tried = time.Now()
		return th
	}
	th.busy = true
	a.backend.Image(t.env, hash, func(data []byte, _ string, err error) {
		switch {
		case errors.Is(err, api.ErrNotFound) || errors.Is(err, client.ErrTooOld):
			th.busy, th.gone = false, time.Now()
			return
		case err != nil:
			th.busy, th.tried = false, time.Now()
			return
		}
		a.offUI(func() func() {
			bmp := pictureOf(data)
			return func() {
				th.busy, th.bmp = false, bmp
				if bmp == nil {
					th.gone = time.Now()
				}
			}
		})
	})
	return th
}

// compactChips is chips on one line, as many as fit, then "+N".
func (a *app) compactChips(c *ui.Context, t thread, chips []sentChip) {
	widths := make([]float32, len(chips))
	var all float32
	for i, ch := range chips {
		widths[i] = compactChipW(c, ch.name)
		all += widths[i]
	}
	all += compactGap * float32(len(chips)-1)
	strip := ui.Row(c).Key("compact-chips").Gap(compactGap).AlignItems(ui.Center).Basis(all).Shrink(1).MinWidth(0).ClipX()
	shown, cut := compactFit(c, widths, strip.Bounds().W)
	strip.Children(func() {
		for i, ch := range chips[:shown] {
			chip := a.compactChip(c, t, i, ch)
			if i == shown-1 && cut > 0 {
				chip.MaxWidth(cut)
			}
		}
		if rest := len(chips) - shown; rest > 0 {
			var names []string
			for _, ch := range chips[shown:] {
				names = append(names, ch.name)
			}
			more := ui.Row(c).Key("more").Height(compactChipH).Padding(0, 7).Radius(6).AlignItems(ui.Center).Shrink(0).
				Background(palette.surface.Mix(palette.text, 0.05)).Border(1, palette.border)
			a.tip(c, more, strings.Join(names, "\n")).Children(func() {
				ui.Text(c, fmt.Sprintf("+%d", rest)).FontSize(compactText).FontWeight(500).TextColor(palette.muted).SingleLine()
			})
		}
	})
}

// compactChipW is how wide a compact chip named name is.
func compactChipW(c *ui.Context, name string) float32 {
	w, _ := c.MeasureText(0, ui.Span{Text: name, Size: compactText, Weight: 500})
	return min(compactChipMaxW, 2+compactPadL+compactIcon+compactInGap+w+compactPadR)
}

// moreW is how wide the "+N" chip is.
func moreW(c *ui.Context, n int) float32 {
	w, _ := c.MeasureText(0, ui.Span{Text: fmt.Sprintf("+%d", n), Size: compactText, Weight: 500})
	return 2 + 14 + w
}

// compactFit is how many of chips as wide as widths show in room, and
// how wide the last of them is cut to, 0 when it isn't: all of them when
// they fit, or room is unknown yet; else as many whole as fit beside
// "+N", and one more cut short while that leaves it compactMinW.
func compactFit(c *ui.Context, widths []float32, room float32) (shown int, cut float32) {
	n := len(widths)
	var all float32
	for _, w := range widths {
		all += w
	}
	all += compactGap * float32(n-1)
	if room <= 0 || all <= room+0.5 {
		return n, 0
	}
	var used float32
	for shown < n {
		left := room - used - moreW(c, n-shown-1) - compactGap
		if shown == n-1 {
			left = room - used
		}
		if widths[shown] > left {
			break
		}
		used += widths[shown] + compactGap
		shown++
	}
	if shown < n {
		if left := room - used - moreW(c, n-shown-1) - compactGap; left >= compactMinW && shown < n-1 {
			return shown + 1, left
		}
	}
	return shown, 0
}

// compactChip is ch as a compact chip: a tiny picture or an icon, and
// its name.
func (a *app) compactChip(c *ui.Context, t thread, i int, ch sentChip) ui.Element {
	var bmp *ui.Bitmap
	if ch.im != nil {
		bmp = a.sentThumb(t, ch.image).bmp
	}
	chip := a.tip(c, ui.Row(c).Key(fmt.Sprintf("%d/%s", i, ch.name)).Height(compactChipH).Padding(0, compactPadR, 0, compactPadL).
		Gap(compactInGap).Radius(6).AlignItems(ui.Center).MaxWidth(compactChipMaxW).Shrink(0).
		Background(palette.surface.Mix(palette.text, 0.05)).Border(1, palette.border), ch.name)
	chip.Children(func() {
		if bmp != nil {
			ui.Image(c, bmp).Size(compactIcon, compactIcon).Radius(3).Fit(ui.Cover).Shrink(0)
		} else {
			ui.Box(c).Size(compactIcon, compactIcon).Center().Shrink(0).Children(func() {
				ui.Icon(c, ch.icon()).FontSize(12).TextColor(palette.muted)
			})
		}
		ui.Text(c, ch.name).FontSize(compactText).FontWeight(500).SingleLine().Shrink(1)
	})
	return chip
}

// pictureOf is the picture of an image's bytes as a sent bubble shows it,
// scaled down to twice the most it shows at, for a Retina screen, so a
// big image isn't held at its full size; nil for bytes that don't decode.
func pictureOf(data []byte) *ui.Bitmap {
	pic, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	w, h := pic.Bounds().Dx(), pic.Bounds().Dy()
	if s := min(2*sentThumbW/float64(w), 2*sentThumbH/float64(h)); s < 1 {
		scaled := image.NewNRGBA(image.Rect(0, 0, max(1, int(float64(w)*s)), max(1, int(float64(h)*s))))
		draw.BiLinear.Scale(scaled, scaled.Bounds(), pic, pic.Bounds(), draw.Src, nil)
		pic = scaled
	}
	return ui.NewBitmap(pic)
}
