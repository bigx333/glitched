package client

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"glitched/internal/api"
)

// fakeEngine is an engine reached over a session the test makes: it says
// what its Info says, keeps how long each submit had left, and answers
// image.get from images, each call held until release has room.
type fakeEngine struct {
	api.Endpoint
	env api.Environment

	mu        sync.Mutex
	left      []time.Duration
	gets      map[string]int
	now, most int
	images    map[string]api.ImageBytes
	release   chan struct{}
}

func (f *fakeEngine) Info(context.Context) (api.Environment, error) { return f.env, nil }

func (f *fakeEngine) Submit(ctx context.Context, c api.Command) (api.Receipt, error) {
	dl, _ := ctx.Deadline()
	f.mu.Lock()
	f.left = append(f.left, time.Until(dl))
	f.mu.Unlock()
	return api.Receipt{Command: c.ID}, nil
}

func (f *fakeEngine) Image(ctx context.Context, hash string) (api.ImageBytes, error) {
	f.mu.Lock()
	f.gets[hash]++
	f.now++
	f.most = max(f.most, f.now)
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.now--; f.mu.Unlock() }()
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return api.ImageBytes{}, ctx.Err()
		}
	}
	im, ok := f.images[hash]
	if !ok {
		return api.ImageBytes{}, api.ErrNotFound
	}
	return im, nil
}

// fakeEnv is an env online on f, as serve makes one from f's Info, with
// a thread.
func fakeEnv(t *testing.T, m *Manager, f *fakeEngine) (*Env, api.ID) {
	t.Helper()
	if f.gets == nil {
		f.gets = map[string]int{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	info, _ := f.Info(ctx)
	id := api.NewID()
	sctx, scancel := context.WithCancel(ctx)
	s := newSession(sctx, f, info)
	sessionCancels.Store(s, scancel)
	e := &Env{Name: "old box", ID: api.NewID(), Threads: map[api.ID]*Thread{id: {}}, ctx: ctx, slots: make(chan struct{}, submitsAtOnce), session: s}
	return e, id
}

// sessionCancels ends each session fakeEnv made, by the session.
var sessionCancels sync.Map

func cancelSession(s *session) {
	if c, ok := sessionCancels.Load(s); ok {
		c.(context.CancelFunc)()
	}
}

func pending(e *Env, thread api.ID) Pending {
	p := e.Threads[thread].Pending
	return p[len(p)-1]
}

// A message with images to an engine whose Info doesn't say it takes
// them, as one from before images, is refused here, before any submit,
// saying to update it; one without images goes, and so does one to an
// engine that takes them.
func TestImagesToAnEngineThatTakesNoneAreRefusedHere(t *testing.T) {
	m, g := manager(t, stateDir(t))
	old := &fakeEngine{}
	e, id := fakeEnv(t, m, old)
	if e.TakesImages() {
		t.Fatal("an engine whose Info says nothing of images takes them")
	}
	im := pngImage("a.png", "a")
	for _, send := range []func() api.ID{
		func() api.ID { return m.SendWith(e, id, "look", api.AfterActive, nil, []api.Image{im}) },
		func() api.ID { return m.EditQueued(e, id, api.NewID(), "look", nil, &[]api.Image{im}) },
		func() api.ID {
			e.Threads[id].View.Turn = &api.Turn{Run: api.NewID()}
			return m.Replace(e, id, "look", nil, []api.Image{im})
		},
	} {
		send()
		var rej *api.RejectedError
		if p := pending(e, id); !errors.As(p.Err, &rej) || rej.Reason != "update old box to send images" {
			t.Fatalf("the row of a send with images: %+v; want it refused saying to update old box", p)
		}
	}
	m.SendWith(e, id, "words", api.AfterActive, nil, nil)
	g.until(t, "the words sent", func() bool { old.mu.Lock(); defer old.mu.Unlock(); return len(old.left) == 1 })

	now := &fakeEngine{env: api.Environment{Images: true}}
	e2, id2 := fakeEnv(t, m, now)
	if !e2.TakesImages() {
		t.Fatal("an engine whose Info says it takes images doesn't")
	}
	m.EditQueued(e2, id2, api.NewID(), "look", nil, &[]api.Image{{Data: make([]byte, 1<<20)}})
	g.until(t, "the edit sent", func() bool { now.mu.Lock(); defer now.mu.Unlock(); return len(now.left) == 1 })
	// The send path takes submitDeadline: 10s and 4 for 1 MiB.
	if left := now.left[0]; left < 13*time.Second || left > submitTimeout+4*time.Second {
		t.Fatalf("the submit had %v; want submitDeadline's 14s", left)
	}
}

// Many reads of one image at once ask its engine once, and each is
// answered; an image the engine doesn't have is asked for once for a
// while, not on every read; an env reads at most two images at once.
func TestImageReadsAreShared(t *testing.T) {
	m, g := manager(t, stateDir(t))
	im := pngImage("a.png", "shared")
	f := &fakeEngine{env: api.Environment{Images: true}, images: map[string]api.ImageBytes{im.Hash: {Type: "image/png", Data: im.Data}}, release: make(chan struct{})}
	e, _ := fakeEnv(t, m, f)
	answered := 0
	for range 10 {
		m.Image(e, im.Hash, func(d []byte, _ string, err error) {
			if err == nil && len(d) == len(im.Data) {
				answered++
			}
		})
	}
	others := 0
	for i := range 3 {
		m.Image(e, pngImage("", fmt.Sprint("other ", i)).Hash, func([]byte, string, error) { others++ })
	}
	g.until(t, "two reads in flight", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.now == 2 })
	close(f.release)
	g.until(t, "every read answered", func() bool { return answered == 10 && others == 3 })
	if f.gets[im.Hash] != 1 || f.most != 2 {
		t.Fatalf("the engine was asked %d times for the image, at most %d at once; want once, and 2", f.gets[im.Hash], f.most)
	}

	missing := pngImage("", "missing").Hash
	notFound := 0
	for range 5 {
		m.Image(e, missing, func(_ []byte, _ string, err error) {
			if errors.Is(err, api.ErrNotFound) {
				notFound++
			}
		})
		g.until(t, "the read answered", func() bool { return notFound > 0 })
	}
	g.until(t, "every read of the missing image answered", func() bool { return notFound == 5 })
	if f.gets[missing] != 1 {
		t.Fatalf("an image the engine doesn't have was asked for %d times; want once", f.gets[missing])
	}
}

// A message its child's machine refused, cancelled on the placeholder,
// takes its row out of the thread's pending ones.
func TestARefusedMessagesRowSettles(t *testing.T) {
	id := api.NewID()
	th := &Thread{open: true, Pending: []Pending{{Command: id, Body: api.MessageDispatch{Text: "look"}, sent: true}},
		Transcript: play(api.MessageQueued{Message: id, Text: "look", Mode: api.AfterActive}, api.MessageCancelled{Message: id, Reason: "update laptop to send images"})}
	th.shown()
	if len(th.Pending) != 0 {
		t.Fatalf("the row stays: %+v", th.Pending)
	}
	if u := th.Transcript.message(id); u == nil || u.State != Cancelled || u.Reason != "update laptop to send images" {
		t.Fatalf("the entry %+v; want it cancelled saying why", u)
	}
}

// A message with images waiting on the thread's submit before it, sent
// on a session to an engine that takes them, isn't submitted on the one
// that takes over from it to an engine that doesn't: it is refused,
// saying to update it.
func TestImagesAreRefusedOnASessionThatTakesNone(t *testing.T) {
	m, g := manager(t, stateDir(t))
	now := &fakeEngine{env: api.Environment{Images: true}}
	e, id := fakeEnv(t, m, now)
	held := make(chan struct{})
	e.Threads[id].last = held
	m.SendWith(e, id, "look", api.AfterActive, nil, []api.Image{pngImage("a.png", "swap")})
	old := &fakeEngine{gets: map[string]int{}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	was := e.session
	e.session = newSession(ctx, old, api.Environment{})
	cancelSession(was)
	close(held)
	var rej *api.RejectedError
	g.until(t, "the submit's end", func() bool {
		p := e.Threads[id].Pending
		return len(p) == 0 || errors.As(p[len(p)-1].Err, &rej)
	})
	if rej == nil {
		t.Fatalf("the row went after %d and %d submits; want it refused", len(now.left), len(old.left))
	}
	if rej.Reason != "update old box to send images" || len(now.left) != 0 || len(old.left) != 0 {
		t.Fatalf("refused %q after %d and %d submits; want refused before any", rej.Reason, len(now.left), len(old.left))
	}
}

// An insert into the not-found marks drops those past missingFor.
func TestOldNotFoundMarksAreDropped(t *testing.T) {
	m, g := manager(t, stateDir(t))
	f := &fakeEngine{env: api.Environment{Images: true}}
	e, _ := fakeEnv(t, m, f)
	stale := fetchKey{e, "stale"}
	m.missing = map[fetchKey]time.Time{stale: time.Now().Add(-2 * missingFor)}
	m.fetching = map[fetchKey][]func([]byte, string, error){}
	done := false
	m.Image(e, pngImage("", "gone").Hash, func([]byte, string, error) { done = true })
	g.until(t, "the read", func() bool { return done })
	if _, ok := m.missing[stale]; ok || len(m.missing) != 1 {
		t.Fatalf("the not-found marks are %v; want the new one alone", m.missing)
	}
}
