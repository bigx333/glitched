package engine_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"glitched/internal/api"
	"glitched/internal/engine"
)

// picture is a ref to an image the store holds: no bytes, a good hash.
func picture(n int) api.Image {
	sum := sha256.Sum256(fmt.Appendf(nil, "image %d", n))
	return api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Name: fmt.Sprintf("%d.png", n), Size: 100}
}

func pictures(n int) []api.Image {
	var out []api.Image
	for i := range n {
		out = append(out, picture(i))
	}
	return out
}

// decided decides body on f and folds what it records, returning both.
func (f *thread) decided(body api.Intent) ([]engine.Event, []engine.Effect) {
	f.t.Helper()
	evs, effects, err := engine.Decide(f.th, api.Command{ID: api.NewID(), Target: f.th.ID, Body: body}, now)
	if err != nil {
		f.t.Fatalf("%s: %v", api.IntentType(body), err)
	}
	f.fold(evs)
	return evs, effects
}

func queuedOf(evs []engine.Event) (api.MessageQueued, bool) {
	for _, e := range evs {
		if q, ok := e.Body.(api.MessageQueued); ok {
			return q, true
		}
	}
	return api.MessageQueued{}, false
}

func steeredOf(effects []engine.Effect) (engine.SteerTurn, bool) {
	for _, e := range effects {
		if s, ok := e.(engine.SteerTurn); ok {
			return s, true
		}
	}
	return engine.SteerTurn{}, false
}

// A message's images and draft go on its queued event; the images stay
// with the message, the draft only with the event.
func TestADispatchCarriesItsImagesAndDraft(t *testing.T) {
	f, _ := running(t)
	imgs, draft := pictures(2), &api.Draft{Words: "look", Attachments: []api.DraftAttachment{{Name: "0.png", Image: picture(0).Hash}}}
	evs, _ := f.decided(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: imgs, Draft: draft})
	q, ok := queuedOf(evs)
	if !ok || !reflect.DeepEqual(q.Images, imgs) || q.Draft != draft {
		t.Fatalf("the queued event %+v, want the images %+v and the draft", q, imgs)
	}
	if m, _ := f.th.Message(q.Message); !reflect.DeepEqual(m.Images, imgs) {
		t.Fatalf("the message keeps %+v, want its images", m.Images)
	}
}

// A steer into the live run, sent so or from the queue, takes its images
// with it.
func TestASteerCarriesItsImages(t *testing.T) {
	f, _ := running(t)
	imgs := pictures(3)
	_, effects := f.decided(api.MessageDispatch{Text: "this", Mode: api.SteerActive, Images: imgs})
	if s, ok := steeredOf(effects); !ok || !reflect.DeepEqual(s.Images, imgs) {
		t.Fatalf("the steer %+v, want its images", s)
	}
	waits := f.must(api.MessageDispatch{Text: "then this", Mode: api.AfterActive, Images: imgs[:1]})
	_, effects = f.decided(api.QueueSteer{Message: waits})
	if s, ok := steeredOf(effects); !ok || !reflect.DeepEqual(s.Images, imgs[:1]) {
		t.Fatalf("the queue's steer %+v, want its images", s)
	}
}

// A turn starts with its message's images, at once or when its turn
// comes; an image-only message starts one too.
func TestATurnStartsWithItsImages(t *testing.T) {
	f := newThread(t)
	imgs := pictures(2)
	_, effects := f.decided(api.MessageDispatch{Text: "now", Mode: api.StartNow, Images: imgs})
	s, ok := started(effects)
	if !ok || !reflect.DeepEqual(s.Images, imgs) {
		t.Fatalf("the turn %+v, want its images", s)
	}
	f.observe(engine.Started{Run: s.Run})
	f.must(api.MessageDispatch{Text: "", Mode: api.AfterActive, Images: imgs[1:]})
	next, ok := started(f.see(engine.Ended{Run: s.Run, Outcome: api.OutcomeCompleted}))
	if !ok || next.Text != "" || !reflect.DeepEqual(next.Images, imgs[1:]) {
		t.Fatalf("the next turn %+v, want the image-only message's", next)
	}
}

// A turn with wakes gives the agent the images of what it claims in the
// order it gives their words: a wake's report has none.
func TestATurnWithWakesKeepsItsMessagesImages(t *testing.T) {
	f, run := running(t)
	f.see(report(api.ReportDone, "child", "done"))
	imgs := pictures(1)
	f.must(api.MessageDispatch{Text: "and look", Mode: api.AfterActive, Images: imgs})
	s, ok := started(f.see(engine.Ended{Run: run, Outcome: api.OutcomeCompleted}))
	if !ok || !strings.HasSuffix(s.Text, "and look") || !reflect.DeepEqual(s.Images, imgs) {
		t.Fatalf("the turn %+v, want the wake's words, then the message's, with its image", s)
	}
}

// An edit keeps the message's images when it names none, takes the list
// it gives, an empty one taking them out, and needs words or an image.
// One that changes nothing and sends no draft records nothing; a draft
// alone is a change, for the clients that show it.
func TestAnEditKeepsReplacesOrRemovesImages(t *testing.T) {
	f, _ := running(t)
	imgs := pictures(3)
	id := f.must(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: imgs[:2]})
	images := func() []api.Image { m, _ := f.th.Message(id); return m.Images }

	evs, _ := f.decided(api.QueueEdit{Message: id, Text: "look again"})
	if e, ok := evs[0].Body.(api.MessageEdited); !ok || !reflect.DeepEqual(e.Images, imgs[:2]) || !reflect.DeepEqual(images(), imgs[:2]) {
		t.Fatalf("an edit naming no images: %+v, message %+v; want them kept", evs[0].Body, images())
	}
	f.decided(api.QueueEdit{Message: id, Text: "look again", Images: &[]api.Image{imgs[2]}})
	if !reflect.DeepEqual(images(), imgs[2:]) {
		t.Fatalf("an edit giving images: %+v, want them", images())
	}
	f.decided(api.QueueEdit{Message: id, Text: "", Images: &[]api.Image{imgs[0]}})
	if m, _ := f.th.Message(id); m.Text != "" || !reflect.DeepEqual(m.Images, imgs[:1]) {
		t.Fatalf("an image-only edit: %+v, want no words and the image", m)
	}
	f.rejects(api.QueueEdit{Message: id, Text: " ", Images: &[]api.Image{}}, "with no words and no images")
	f.decided(api.QueueEdit{Message: id, Text: "words", Images: &[]api.Image{}})
	if images() != nil {
		t.Fatalf("an edit taking the images out left %+v", images())
	}
	f.rejects(api.QueueEdit{Message: id, Text: "\n"}, "with no words, on a message with no images")

	f.decided(api.QueueEdit{Message: id, Text: "words", Images: &[]api.Image{imgs[1]}})
	for name, b := range map[string]api.QueueEdit{
		"naming no images": {Message: id, Text: "words"},
		"naming the same":  {Message: id, Text: "words", Images: &[]api.Image{imgs[1]}},
	} {
		if evs, _ := f.decided(b); len(evs) != 0 {
			t.Fatalf("an edit changing nothing, %s: %+v; want nothing recorded", name, evs)
		}
	}
	draft := &api.Draft{Words: "words"}
	evs, _ = f.decided(api.QueueEdit{Message: id, Text: "words", Draft: draft})
	if len(evs) != 1 || evs[0].Body.(api.MessageEdited).Draft != draft || !reflect.DeepEqual(evs[0].Body.(api.MessageEdited).Images, imgs[1:2]) {
		t.Fatalf("an edit with only a draft: %+v; want it recorded with the images kept", evs)
	}
}

// Images don't go with a slash command, which the agent takes as a
// command and not a prompt: a send or an edit with them is refused.
func TestImagesWithASlashCommandAreRefused(t *testing.T) {
	f, _ := running(t)
	_, _, err := f.submit(api.MessageDispatch{Text: "/compact now", Mode: api.AfterActive, Images: pictures(1)})
	if rej := (*api.RejectedError)(nil); !errors.As(err, &rej) || rej.Reason != "images can't go with /compact" {
		t.Fatalf("a slash command with an image: %v; want it refused", err)
	}
	id := f.must(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: pictures(1)})
	f.rejects(api.QueueEdit{Message: id, Text: "/review"}, "to a slash command, keeping its image")
	f.must(api.MessageDispatch{Text: "/usr/bin/env is here", Mode: api.AfterActive, Images: pictures(1)})
	f.must(api.MessageDispatch{Text: "/compact", Mode: api.AfterActive})
}

// An image the engine can't vouch for is refused, as are more than a
// turn takes: a hash that isn't sha256 hex, a type no agent reads, a size
// out of bounds, or bytes the store should have kept.
func TestBadImagesAreRefused(t *testing.T) {
	f, _ := running(t)
	good := picture(0)
	bad := func(edit func(*api.Image)) []api.Image { im := good; edit(&im); return []api.Image{im} }
	for name, imgs := range map[string][]api.Image{
		"short hash":     bad(func(im *api.Image) { im.Hash = im.Hash[:10] }),
		"upper hash":     bad(func(im *api.Image) { im.Hash = strings.ToUpper(im.Hash) }),
		"not hex":        bad(func(im *api.Image) { im.Hash = strings.Repeat("zz", 32) }),
		"path":           bad(func(im *api.Image) { im.Hash = "../" + im.Hash[3:] }),
		"type":           bad(func(im *api.Image) { im.Type = "image/svg+xml" }),
		"empty":          bad(func(im *api.Image) { im.Size = 0 }),
		"too big":        bad(func(im *api.Image) { im.Size = api.MaxImageBytes + 1 }),
		"bytes":          bad(func(im *api.Image) { im.Data = []byte{1} }),
		"too many":       pictures(api.MaxTurnImages + 1),
		"too many bytes": overCap(),
		"long name":      bad(func(im *api.Image) { im.Name = strings.Repeat("n", 256) }),
		"negative w":     bad(func(im *api.Image) { im.W = -1 }),
		"negative h":     bad(func(im *api.Image) { im.H = -1 }),
	} {
		f.rejects(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: imgs}, name)
		f.rejects(api.MessageDispatch{Text: "look", Mode: api.SteerActive, Images: imgs}, name+", steered")
	}
	f.must(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: pictures(api.MaxTurnImages)})
	f.must(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: atCap()})
	named := bad(func(im *api.Image) { im.Name, im.W, im.H = strings.Repeat("n", 255), 0, 0 })
	f.must(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: named})
	id := f.must(api.MessageDispatch{Text: "look", Mode: api.AfterActive})
	many := pictures(api.MaxTurnImages + 1)
	f.rejects(api.QueueEdit{Message: id, Text: "look", Images: &many}, "with too many images")
	f.rejects(api.QueueEdit{Message: id, Text: "look", Images: &[]api.Image{{Hash: "x", Type: "image/png", Size: 1}}}, "with a bad hash")
	over := overCap()
	f.rejects(api.QueueEdit{Message: id, Text: "look", Images: &over}, "with too many bytes")
	_, _, err := f.submit(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: over})
	if rej := (*api.RejectedError)(nil); !errors.As(err, &rej) || rej.Reason != "a message's images can't pass 40 MB together" {
		t.Fatalf("a message over the bytes cap: %v", err)
	}
}

// atCap is images of every byte a message may have, each at its own cap.
func atCap() []api.Image {
	var out []api.Image
	for i, left := 0, int64(api.MaxMessageImageBytes); left > 0; i, left = i+1, left-api.MaxImageBytes {
		im := picture(i)
		im.Size = min(left, api.MaxImageBytes)
		out = append(out, im)
	}
	return out
}

// overCap is atCap and one byte more.
func overCap() []api.Image {
	im := picture(99)
	im.Size = 1
	return append(atCap(), im)
}

// A message to a remote child sends its images there as refs, for the
// runtime to fill in, and its draft.
func TestAMessageToARemoteChildSendsItsImagesThere(t *testing.T) {
	th := placeholder(t)
	imgs := pictures(2)
	draft := &api.Draft{Words: "look"}
	_, effs, err := decide(t, th, api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: imgs, Draft: draft}, nil)
	if err != nil || len(effs) != 1 {
		t.Fatalf("a message: %v %v; want one send", effs, err)
	}
	b := effs[0].(engine.RemoteSend).Command.Body.(api.MessageDispatch)
	if !reflect.DeepEqual(b.Images, imgs) || b.Draft != draft {
		t.Fatalf("the send there %+v, want its images and its draft", b)
	}
	if _, _, err := decide(t, th, api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: overCap()}, nil); err == nil {
		t.Fatal("images over the bytes cap went to a remote child")
	}
	if _, _, err := decide(t, th, api.MessageDispatch{Text: "/compact", Mode: api.AfterActive, Images: imgs}, nil); err == nil {
		t.Fatal("a slash command with images went to a remote child")
	}
	if _, _, err := decide(t, th, api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: pictures(api.MaxTurnImages + 1)}, nil); err == nil {
		t.Fatal("too many images went to a remote child")
	}
}

// Applying the log gives each message the images its last event gave it.
func TestAppliedImagesFollowTheLog(t *testing.T) {
	f := newThread(t)
	id, imgs := api.NewID(), pictures(2)
	f.fold([]engine.Event{{Thread: f.th.ID, Body: api.MessageQueued{Message: id, Text: "a", Mode: api.Defer, Held: true, Images: imgs}}})
	if m, _ := f.th.Message(id); !reflect.DeepEqual(m.Images, imgs) {
		t.Fatalf("queued: %+v", m)
	}
	f.fold([]engine.Event{{Thread: f.th.ID, Body: api.MessageEdited{Message: id, Text: "b", Images: imgs[1:]}}})
	if m, _ := f.th.Message(id); m.Text != "b" || !reflect.DeepEqual(m.Images, imgs[1:]) {
		t.Fatalf("edited: %+v", m)
	}
	f.fold([]engine.Event{{Thread: f.th.ID, Body: api.MessageEdited{Message: id, Text: "c"}}})
	if m, _ := f.th.Message(id); m.Images != nil {
		t.Fatalf("an edit with no images left %+v", m.Images)
	}
	a, b := engine.Message{ID: id, Images: imgs}, engine.Message{ID: id, Images: pictures(2)}
	if !a.Equal(b) || a.Equal(engine.Message{ID: id, Images: imgs[:1]}) || a.Equal(engine.Message{ID: id}) {
		t.Fatal("Message.Equal doesn't compare images")
	}
}

// A draft is kept on the log, so one longer than a command may carry
// with the most images is refused, on a send, an edit, or a send to a
// remote child.
func TestADraftOverItsCapIsRefused(t *testing.T) {
	f, _ := running(t)
	long := &api.Draft{Words: strings.Repeat("w", api.MaxDraftBytes-len(`{"words":""}`)+1)}
	_, _, err := f.submit(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Draft: long})
	if rej := (*api.RejectedError)(nil); !errors.As(err, &rej) || rej.Reason != "a draft this long can't be kept; send it as text" {
		t.Fatalf("a send with a draft too long: %v", err)
	}
	fits := &api.Draft{Words: strings.Repeat("w", api.MaxDraftBytes-len(`{"words":""}`))}
	id := f.must(api.MessageDispatch{Text: "look", Mode: api.AfterActive, Draft: fits})
	f.rejects(api.QueueEdit{Message: id, Text: "look", Draft: long}, "with a draft too long")
	f.must(api.QueueEdit{Message: id, Text: "look", Draft: fits})
	if _, _, err := decide(t, placeholder(t), api.MessageDispatch{Text: "look", Mode: api.AfterActive, Draft: long}, nil); err == nil {
		t.Fatal("a draft too long went to a remote child")
	}
}

// An empty image and one over the cap are told apart, and one at the
// cap is taken.
func TestAnImagesSizeIsCheckedEachWay(t *testing.T) {
	at := picture(0)
	at.Size = api.MaxImageBytes
	if err := engine.CheckImage(at); err != nil {
		t.Errorf("an image at the cap: %v", err)
	}
	for size, want := range map[int64]string{0: "an image is empty", api.MaxImageBytes + 1: "an image is over 3.75 MB"} {
		im := picture(0)
		im.Size = size
		if rej := (*api.RejectedError)(nil); !errors.As(engine.CheckImage(im), &rej) || rej.Reason != want {
			t.Errorf("an image of %d bytes: %v, want %q", size, engine.CheckImage(im), want)
		}
	}
}
