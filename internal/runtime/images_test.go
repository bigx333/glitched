package runtime_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched/internal/api"
	"glitched/internal/provider"
	"glitched/internal/provider/fake"
	"glitched/internal/runtime"
	"glitched/internal/store"
)

// png is an image with its bytes: a PNG's signature, then body, which
// makes each one's hash its own.
func png(name, body string) api.Image {
	data := append([]byte("\x89PNG\r\n\x1a\n"), body...)
	sum := sha256.Sum256(data)
	return api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Name: name, Size: int64(len(data)), Data: data}
}

// starts are the Starts ad's agents took, and steers the Steers.
func took(ad *fake.Adapter) (starts []provider.Start, steers []provider.Steer) {
	for _, a := range ad.Took() {
		switch a := a.(type) {
		case provider.Start:
			starts = append(starts, a)
		case provider.Steer:
			steers = append(steers, a)
		}
	}
	return starts, steers
}

// sameImages is whether got are want's bytes and types, in order.
func sameImages(got []provider.Image, want ...api.Image) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Type != want[i].Type || !bytes.Equal(got[i].Data, want[i].Data) {
			return false
		}
	}
	return true
}

func turnError(t *testing.T, ep api.Endpoint, thread, run api.ID) (api.TurnEnded, bool) {
	t.Helper()
	for _, e := range events(t, ep, thread) {
		if b, _ := e.Decode(); b != nil {
			if te, ok := b.(api.TurnEnded); ok && te.Run == run {
				return te, true
			}
		}
	}
	return api.TurnEnded{}, false
}

// A message's images reach its agent as the bytes the client sent, of
// their type, in their order, with the message's text.
func TestAMessagesImagesReachItsAgent(t *testing.T) {
	ad := fake.New(nil)
	n := start(t, dbPath(t), ad)
	thread := newThread(t, n.h)
	a, b := png("a.png", "one"), png("", "two")
	run := submit(t, n.h, thread, api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: []api.Image{a, b}}).Command
	until(t, n.h, thread, "the turn's end", func(th api.Thread) bool { return idle(th) && ended(t, n.h, thread, run) })
	starts, _ := took(ad)
	if len(starts) != 1 || starts[0].Text != "look" || !sameImages(starts[0].Images, a, b) {
		t.Fatalf("the agent took %+v; want one start of \"look\" with both images", starts)
	}
	if te, _ := turnError(t, n.h, thread, run); te.Outcome != api.OutcomeCompleted {
		t.Fatalf("the turn ended %+v, want completed", te)
	}
	assertReplay(t, n.st)
}

// A message steered into a live turn takes its images into it.
func TestASteerTakesItsImages(t *testing.T) {
	ad := fake.New(fake.Turn(true))
	n := start(t, dbPath(t), ad)
	thread := newThread(t, n.h)
	submit(t, n.h, thread, dispatch("go", api.StartNow))
	th := until(t, n.h, thread, "approval", waiting)
	im := png("shot.png", "steer")
	submit(t, n.h, thread, api.MessageDispatch{Text: "this one", Mode: api.SteerActive, Images: []api.Image{im}})
	until(t, n.h, thread, "the steer", func(api.Thread) bool { _, steers := took(ad); return len(steers) == 1 })
	respond(t, n.h, thread, th.Requests[0])
	until(t, n.h, thread, "turn end", idle)
	if _, steers := took(ad); steers[0].Text != "this one" || !sameImages(steers[0].Images, im) {
		t.Fatalf("the agent was steered with %+v; want the message's text and image", steers[0])
	}
	assertReplay(t, n.st)
}

// imagePath is where the store at path keeps im's bytes.
func imagePath(path string, im api.Image) string {
	return filepath.Join(filepath.Dir(path), "images", im.Hash)
}

// A turn whose image's bytes are gone by its start fails, saying so, and
// opens no agent; a message steered with such an image is refused the
// steer, saying so too.
func TestAnImageGoneBeforeItsTurnFailsTheTurn(t *testing.T) {
	path, ad := dbPath(t), fake.New(fake.Turn(true))
	n := start(t, path, ad)
	thread := newThread(t, n.h)
	submit(t, n.h, thread, dispatch("go", api.StartNow))
	th := until(t, n.h, thread, "approval", waiting)
	queued, steered := png("q.png", "queued"), png("s.png", "steered")
	run := submit(t, n.h, thread, api.MessageDispatch{Text: "next", Mode: api.AfterActive, Images: []api.Image{queued}}).Command
	steer := submit(t, n.h, thread, api.MessageDispatch{Text: "now", Mode: api.AfterActive, Images: []api.Image{steered}}).Command
	for _, im := range []api.Image{queued, steered} {
		if err := os.Remove(imagePath(path, im)); err != nil {
			t.Fatal(err)
		}
	}
	submit(t, n.h, thread, api.QueueSteer{Message: steer})
	until(t, n.h, thread, "the steer refused", func(api.Thread) bool { return steerFailed(t, n.h, thread, steer) })
	respond(t, n.h, thread, th.Requests[0])
	until(t, n.h, thread, "the next turn's end", func(th api.Thread) bool { return idle(th) && ended(t, n.h, thread, run) })
	te, _ := turnError(t, n.h, thread, run)
	if te.Outcome != api.OutcomeFailed || !strings.Contains(te.Error, "gone from this engine") {
		t.Fatalf("the turn whose image is gone ended %+v; want failed, saying the image is gone", te)
	}
	if starts, steers := took(ad); len(starts) != 1 || len(steers) != 0 {
		t.Fatalf("the agents took %d starts and %d steers; want the first turn's start alone", len(starts), len(steers))
	}
	assertReplay(t, n.st)
}

// steerFailed is whether the log says message's steer failed.
func steerFailed(t *testing.T, ep api.Endpoint, thread, message api.ID) bool {
	t.Helper()
	for _, e := range events(t, ep, thread) {
		if b, _ := e.Decode(); b != nil {
			if c, ok := b.(api.MessageCancelled); ok && c.Message == message && strings.Contains(c.Reason, "gone from this engine") {
				return true
			}
		}
	}
	return false
}

// A start that waits in the outbox as the engine stops gives its images
// to the agent the next engine starts: their bytes and refs are on disk.
func TestAStartWaitingAcrossARestartKeepsItsImages(t *testing.T) {
	path := dbPath(t)
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	thread, run := api.NewID(), api.NewID()
	im := png("kept.png", "restart")
	for _, c := range []api.Command{
		{ID: api.NewID(), Target: thread, Body: api.ThreadCreate{Workspace: "/src/app", Title: "fix it", Model: api.ModelRef{Provider: "fake", Model: "fake"}}},
		{ID: run, Target: thread, Body: api.MessageDispatch{Text: "after the restart", Mode: api.AfterActive, Images: []api.Image{im}}},
	} {
		if _, err := st.Submit(ctx, c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	ad := fake.New(nil)
	n := start(t, path, ad)
	until(t, n.h, thread, "the turn's end", func(th api.Thread) bool { return idle(th) && ended(t, n.h, thread, run) })
	if starts, _ := took(ad); len(starts) != 1 || !sameImages(starts[0].Images, im) {
		t.Fatalf("after the restart the agent took %+v; want the image", starts)
	}
	assertReplay(t, n.st)
}

// The engine says it gives the agents a message's images.
func TestTheEngineSaysItTakesImages(t *testing.T) {
	n := start(t, dbPath(t), fake.New(nil))
	if env, err := n.h.Info(ctx); err != nil || !env.Images {
		t.Fatalf("info %+v, %v; want Images", env, err)
	}
	im := png("got.png", "back")
	thread := newThread(t, n.h)
	submit(t, n.h, thread, api.MessageDispatch{Text: "keep", Mode: api.Defer, Images: []api.Image{im}})
	got, err := n.h.Image(ctx, im.Hash)
	if err != nil || got.Type != "image/png" || !bytes.Equal(got.Data, im.Data) {
		t.Fatalf("the image read back as %q %q, %v; want its bytes", got.Type, got.Data, err)
	}
	if _, err := n.h.Image(ctx, png("", "never").Hash); err != api.ErrNotFound {
		t.Fatalf("an image the engine never had: %v, want api.ErrNotFound", err)
	}
}

// A fork handed its source's turns as text names the images they had,
// which the text can't carry.
func TestAForkHandedTheTurnsNamesTheirImages(t *testing.T) {
	other := newForkAdapter(provider.ConversationFork{}, nil, false)
	st, err := store.Open(dbPath(t))
	if err != nil {
		t.Fatal(err)
	}
	h, err := runtime.New(ctx, st, provider.Mux{"fake": fake.New(nil), "other": other})
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	n := node{st, h}
	t.Cleanup(n.kill)
	thread := newThread(t, h)
	run := submit(t, h, thread, api.MessageDispatch{Text: "what is this", Mode: api.StartNow, Images: []api.Image{png("shot.png", "fork"), png("", "unnamed")}}).Command
	until(t, h, thread, "the turn's end", func(th api.Thread) bool { return idle(th) && ended(t, h, thread, run) })
	fork := api.NewID()
	submit(t, h, fork, api.ThreadCreate{Workspace: "/src/app", Title: "fork", Model: api.ModelRef{Provider: "other", Model: "other"}, Text: "go on",
		Fork: &api.Fork{Thread: thread, Run: run}})
	until(t, h, fork, "the fork's turn", func(th api.Thread) bool { return idle(th) && len(runsOf(t, h, fork)) == 1 })
	_, _, sent := other.seen()
	if len(sent) != 1 || !strings.Contains(sent[0], "<user>\nwhat is this\n[image: shot.png]\n[image: image]\n</user>") {
		t.Fatalf("the fork sent %q; want the turn's images named after its text", sent)
	}
}

// oldLaptop is laptop's engine from before images: it takes every
// command, and its child's stream says nothing.
type oldLaptop struct{ api.Endpoint }

func (oldLaptop) Info(context.Context) (api.Environment, error) {
	return api.Environment{ID: laptop.Engine, Link: laptop.Link, Protocol: api.Protocol}, nil
}
func (oldLaptop) Submit(_ context.Context, c api.Command) (api.Receipt, error) {
	return api.Receipt{Command: c.ID}, nil
}
func (oldLaptop) Open(context.Context, api.Subscription) (api.Stream, error) { return quiet{}, nil }
func (oldLaptop) ChildReply(context.Context, api.ChildReplyQuery) (api.ChildReply, error) {
	return api.ChildReply{}, api.ErrNotFound
}
func (oldLaptop) Close() error { return nil }

type quiet struct{}

func (quiet) Next(ctx context.Context) (api.StreamItem, error) {
	<-ctx.Done()
	return api.StreamItem{}, ctx.Err()
}
func (quiet) Close() error { return nil }

// A message with images to a remote child on a machine that takes none
// is cancelled on the placeholder, saying to update the machine.
func TestAMessageWithImagesToAnOldMachineIsCancelledHere(t *testing.T) {
	n, ad := remoteHost(t, runtime.WithRemotes(func(api.Remote) (string, runtime.Machine, error) { return "laptop", oldLaptop{}, nil }))
	parent := repoThread(t, n.h)
	ids, errs := placed(t, n.h, ad, parent, fake.Child{Title: "there", Task: "go", Remote: "laptop"})
	if errs[0] != nil {
		t.Fatal(errs[0])
	}
	kid := ids[0]
	msg := submit(t, n.h, kid, api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: []api.Image{png("a.png", "old")}}).Command
	until(t, n.h, kid, "the message cancelled", func(api.Thread) bool {
		for _, e := range events(t, n.h, kid) {
			if b, _ := e.Decode(); b != nil {
				if c, ok := b.(api.MessageCancelled); ok && c.Message == msg {
					if c.Reason != "update laptop to send images" {
						t.Fatalf("the message was cancelled saying %q", c.Reason)
					}
					return true
				}
			}
		}
		return false
	})
	assertReplay(t, n.st)
}
