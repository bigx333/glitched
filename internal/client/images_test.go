package client

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"
	"time"

	"glitched/internal/api"
)

func pngImage(name, body string) api.Image {
	data := append([]byte("\x89PNG\r\n\x1a\n"), body...)
	sum := sha256.Sum256(data)
	return api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Name: name, Size: int64(len(data)), Data: data}
}

// A message's images and draft go to the engine with it, and come back in
// its entry as refs and the draft; an edit's replace both, and one that
// sends no images keeps the message's.
func TestAMessagesImagesAndDraftReachItsEntry(t *testing.T) {
	m, g := manager(t, stateDir(t))
	env := m.Envs()[0]
	online(t, g, env)
	id := m.Create(env, "/work", "hello", fakeModel, api.AccessAsk, nil)
	m.OpenThread(env, id)
	a, b := pngImage("a.png", "a"), pngImage("b.png", "b")
	draft := &api.Draft{Words: "look", Attachments: []api.DraftAttachment{{Name: "a.png", Image: a.Hash}}}
	msg := m.SendWith(env, id, "look", api.Defer, draft, []api.Image{a})
	th := env.Threads[id]
	if p, _ := th.Pending[len(th.Pending)-1].Body.(api.MessageDispatch); p.Text != "look" || p.Draft != draft || len(p.Images) != 1 || !p.Images[0].Equal(a) {
		t.Fatalf("right after SendWith the pending body is %+v; want the text, draft and image with its bytes", p)
	}
	entry := func() *UserEntry {
		for _, u := range env.Threads[id].Transcript.Queue {
			if u.Message == msg {
				return u
			}
		}
		return nil
	}
	g.until(t, "the queued message", func() bool { return entry() != nil && len(env.Threads[id].Pending) == 0 })
	if u := entry(); !reflect.DeepEqual(u.Images, []api.Image{a.Ref()}) || !reflect.DeepEqual(u.Draft, draft) {
		t.Fatalf("the entry has images %+v and draft %+v; want the image's ref and the draft", u.Images, u.Draft)
	}

	m.EditQueued(env, id, msg, "look again", nil, &[]api.Image{b})
	if p, _ := th.Pending[len(th.Pending)-1].Body.(api.QueueEdit); p.Images == nil || len(*p.Images) != 1 || !(*p.Images)[0].Equal(b) || p.Draft != nil {
		t.Fatalf("right after EditQueued the pending body is %+v; want the new image", p)
	}
	g.until(t, "the edit", func() bool { return entry().Text == "look again" })
	if u := entry(); !reflect.DeepEqual(u.Images, []api.Image{b.Ref()}) || u.Draft != nil {
		t.Fatalf("after the edit the entry has images %+v and draft %+v; want the new image's ref and no draft", u.Images, u.Draft)
	}
	again := &api.Draft{Words: "words only"}
	m.EditQueued(env, id, msg, "words only", again, nil)
	g.until(t, "the second edit", func() bool { return entry().Text == "words only" })
	if u := entry(); !reflect.DeepEqual(u.Images, []api.Image{b.Ref()}) || !reflect.DeepEqual(u.Draft, again) {
		t.Fatalf("after an edit of words alone the entry has images %+v and draft %+v; want the image kept and the new draft", u.Images, u.Draft)
	}

	// Replace sends them as SendWith does.
	th.View.Turn = &api.Turn{Run: api.NewID()}
	m.Replace(env, id, "instead", draft, []api.Image{a})
	if p, _ := th.Pending[len(th.Pending)-1].Body.(api.MessageDispatch); p.Mode != api.RestartActive || p.Draft != draft || len(p.Images) != 1 || !p.Images[0].Equal(a) {
		t.Fatalf("right after Replace the pending body is %+v; want the draft and image", p)
	}
}

// A submit's deadline grows a second for each 256 KiB of image bytes it
// carries; refs carry none.
func TestASubmitsDeadlineGrowsWithItsImages(t *testing.T) {
	big := api.Image{Data: make([]byte, 1<<20)}
	small := api.Image{Data: make([]byte, 1)}
	for _, tc := range []struct {
		body api.Intent
		want time.Duration
	}{
		{api.MessageDispatch{Text: "hi"}, submitTimeout},
		{api.MessageDispatch{Images: []api.Image{big.Ref()}}, submitTimeout},
		{api.MessageDispatch{Images: []api.Image{big}}, submitTimeout + 4*time.Second},
		{api.MessageDispatch{Images: []api.Image{big, big, small}}, submitTimeout + 9*time.Second},
		{api.QueueEdit{Images: &[]api.Image{big}}, submitTimeout + 4*time.Second},
		{api.QueueEdit{}, submitTimeout},
		{api.TurnInterrupt{}, submitTimeout},
	} {
		if got := submitDeadline(tc.body); got != tc.want {
			t.Errorf("the deadline of %T with %d image bytes is %v, want %v", tc.body, api.CarriedImageBytes(tc.body), got, tc.want)
		}
	}
}

// Manager.Image reads an image from the engine once, then from what it
// holds; one the GUI kept is there without asking any engine.
func TestImagesAreReadOnceAndKept(t *testing.T) {
	m, g := manager(t, stateDir(t))
	env := m.Envs()[0]
	online(t, g, env)
	id := m.Create(env, "/work", "hello", fakeModel, api.AccessAsk, nil)
	im := pngImage("a.png", "fetched")
	m.SendWith(env, id, "later", api.Defer, nil, []api.Image{im})
	g.until(t, "the message", func() bool { return len(env.Threads[id].Pending) == 0 })

	var got []byte
	var typ string
	var err error
	called := false
	m.Image(env, im.Hash, func(d []byte, t string, e error) { got, typ, err, called = d, t, e, true })
	if called {
		t.Fatal("an image never read was given at once; want it read from the engine")
	}
	g.until(t, "the image", func() bool { return called })
	if err != nil || typ != "image/png" || !bytes.Equal(got, im.Data) {
		t.Fatalf("Image gave %q %q, %v; want the image", typ, got, err)
	}
	called = false
	m.Image(env, im.Hash, func(d []byte, t string, e error) { got, called = d, true })
	if !called || !bytes.Equal(got, im.Data) {
		t.Fatal("an image read before wasn't given at once")
	}

	kept := pngImage("pasted.png", "kept")
	m.Keep(kept.Hash, kept.Data)
	called = false
	m.Image(&Env{Name: "offline"}, kept.Hash, func(d []byte, t string, e error) { got, typ, err, called = d, t, e, true })
	if !called || err != nil || typ != "image/png" || !bytes.Equal(got, kept.Data) {
		t.Fatalf("a kept image gave %q %q, %v (at once %v); want it at once, asking no engine", typ, got, err, called)
	}
	m.Image(&Env{Name: "offline"}, pngImage("", "never").Hash, func(d []byte, t string, e error) { err = e })
	if err == nil {
		t.Fatal("an image neither kept nor on a connected engine was given")
	}
}

// The cache holds at most its bytes, the least recently read going
// first, and never an image bigger than all of them.
func TestTheImageCacheDropsTheLeastRecentlyRead(t *testing.T) {
	c := newImageCache(10)
	c.put("a", "", make([]byte, 6))
	c.put("b", "", make([]byte, 4))
	if _, ok := c.get("a"); !ok {
		t.Fatal("a is gone before the cache is full")
	}
	c.put("c", "", make([]byte, 3))
	if _, ok := c.get("b"); ok {
		t.Fatal("b, the least recently read, is still held")
	}
	for _, h := range []string{"a", "c"} {
		if _, ok := c.get(h); !ok {
			t.Fatalf("%s is gone; want it held", h)
		}
	}
	c.put("huge", "", make([]byte, 11))
	if _, ok := c.get("huge"); ok || c.size != 9 {
		t.Fatalf("an image over the cap is held, or took others with it: size %d", c.size)
	}
	c.put("a", "", make([]byte, 6))
	if c.size != 9 {
		t.Fatalf("one put twice counts %d bytes, want 9", c.size)
	}
}

// An entry's images and draft fold from its message's queueing, and each
// edit replaces both.
func TestAnEntrysImagesAndDraftFold(t *testing.T) {
	msg := api.NewID()
	a, b := pngImage("a.png", "a").Ref(), pngImage("b.png", "b").Ref()
	draft := &api.Draft{Words: "w"}
	tr := play(
		api.MessageQueued{Message: msg, Text: "t", Mode: api.Defer, Held: true, Images: []api.Image{a}, Draft: draft},
	)
	if u := tr.Queue[0]; !reflect.DeepEqual(u.Images, []api.Image{a}) || !reflect.DeepEqual(u.Draft, draft) {
		t.Fatalf("queued: images %+v, draft %+v", u.Images, u.Draft)
	}
	tr = play(
		api.MessageQueued{Message: msg, Text: "t", Mode: api.Defer, Held: true, Images: []api.Image{a}, Draft: draft},
		api.MessageEdited{Message: msg, Text: "t2", Images: []api.Image{a, b}},
	)
	if u := tr.Queue[0]; u.Text != "t2" || !reflect.DeepEqual(u.Images, []api.Image{a, b}) || u.Draft != nil {
		t.Fatalf("edited: text %q, images %+v, draft %+v; want the edit's", u.Text, u.Images, u.Draft)
	}
	tr = play(
		api.MessageQueued{Message: msg, Text: "t", Mode: api.Defer, Held: true, Images: []api.Image{a}, Draft: draft},
		api.MessageEdited{Message: msg, Text: "t3", Draft: &api.Draft{Words: "new"}},
	)
	if u := tr.Queue[0]; u.Images != nil || u.Draft.Words != "new" {
		t.Fatalf("edited to no images: images %+v, draft %+v; want none and the edit's", u.Images, u.Draft)
	}
}
