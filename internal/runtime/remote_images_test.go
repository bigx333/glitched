package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched/internal/api"
	"glitched/internal/engine"
	"glitched/internal/store"
)

// imageMachine is another machine's engine, which takes images when its
// info says so. Its first submit fails, as a dropped connection does; it
// keeps each it was sent as its wire form.
type imageMachine struct {
	api.Endpoint
	env    api.Environment
	sent   [][]byte
	left   []time.Duration       // how long each submit had left of its deadline
	refuse string                // a refusal of every message, when set
	first  func(m *imageMachine) // runs as the first submit fails
}

func (m *imageMachine) Info(context.Context) (api.Environment, error) { return m.env, nil }
func (m *imageMachine) Close() error                                  { return nil }
func (m *imageMachine) ChildReply(context.Context, api.ChildReplyQuery) (api.ChildReply, error) {
	return api.ChildReply{}, api.ErrNotFound
}
func (m *imageMachine) Submit(ctx context.Context, c api.Command) (api.Receipt, error) {
	if m.refuse != "" {
		return api.Receipt{}, &api.RejectedError{Reason: m.refuse}
	}
	b, err := json.Marshal(c)
	if err != nil {
		return api.Receipt{}, err
	}
	dl, _ := ctx.Deadline()
	m.sent, m.left = append(m.sent, b), append(m.left, time.Until(dl))
	if len(m.sent) == 1 {
		if m.first != nil {
			m.first(m)
		}
		return api.Receipt{}, errors.New("connection reset")
	}
	return api.Receipt{Command: c.ID}, nil
}

// logged keeps what slog says while a test runs.
type logged struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func logs(t *testing.T) *logged {
	l := &logged{}
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
	t.Cleanup(func() { slog.SetDefault(was) })
	return l
}

// A message with images for a remote child goes to its machine with their
// bytes, read from this engine's store, the same on every try, so the
// machine's receipt of a retry is the first's, and with time to send them.
// A machine that says it takes no images is sent nothing, as is one whose
// image is gone here; each refusal, as a machine's own, is logged and
// recorded as the message cancelled here, saying why.
func TestARemoteMessageCarriesItsImagesBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	data := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 600<<10)...)
	sum := sha256.Sum256(data)
	im := api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Name: "shot.png", Size: int64(len(data)), Data: data}
	// The message's own engine holds the bytes, as its client sent them.
	thread := api.NewID()
	for _, c := range []api.Command{
		{ID: api.NewID(), Target: thread, Body: api.ThreadCreate{Workspace: "/src/app", Title: "t", Model: api.ModelRef{Provider: "fake", Model: "fake"}}},
		{ID: api.NewID(), Target: thread, Body: api.MessageDispatch{Text: "hold", Mode: api.Defer, Images: []api.Image{im}}},
	} {
		if _, err := st.Submit(context.Background(), c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	at := api.Remote{Engine: api.NewID(), Link: api.NewID()}
	host := func(m *imageMachine) *Host {
		return &Host{ctx: context.Background(), store: st, backoff: func(int) time.Duration { return 0 }, reaching: map[api.ID]context.CancelFunc{},
			dial: func(api.Remote) (string, Machine, error) { return "laptop", m, nil }}
	}
	msg := api.NewID()
	send := func(im api.Image) (store.Effect, api.Command) {
		c := api.Command{ID: api.NewID(), Target: api.NewID(), Body: api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: []api.Image{im.Ref()}}}
		return store.Effect{Thread: thread, Body: engine.RemoteSend{Engine: at.Engine, Link: at.Link, Message: msg, Command: c}}, c
	}

	t.Run("to a machine that takes images", func(t *testing.T) {
		defer SetCallTimeout(time.Second)()
		m := &imageMachine{env: api.Environment{ID: at.Engine, Link: at.Link, Images: true}}
		e, c := send(im)
		for range 2 {
			if o, ok := host(m).remoteCommand(e, "message", at, nil, c, nil); !ok || o != nil {
				t.Fatalf("the message: observed %+v, ok %v; want it taken", o, ok)
			}
		}
		if len(m.sent) != 3 || !bytes.Equal(m.sent[0], m.sent[1]) || !bytes.Equal(m.sent[1], m.sent[2]) {
			t.Fatalf("the machine was sent %d tries; want 3, each the same", len(m.sent))
		}
		var got api.Command
		if err := json.Unmarshal(m.sent[0], &got); err != nil {
			t.Fatal(err)
		}
		if b := got.Body.(api.MessageDispatch); len(b.Images) != 1 || !b.Images[0].Equal(im) {
			t.Fatalf("the machine got images %+v; want the image with its bytes", b.Images)
		}
		if c.Body.(api.MessageDispatch).Images[0].Data != nil {
			t.Fatal("the effect's command was given the bytes; it keeps refs")
		}
		// A second, and three for 600 KiB of bytes.
		if left := m.left[0]; left < 3500*time.Millisecond {
			t.Fatalf("the submit had %v to send 600 KiB of images; want the call's second and 3 more", left)
		}
	})

	for name, tc := range map[string]struct {
		images bool
		im     api.Image
		refuse string
		reason string
	}{
		"to a machine that takes none": {false, im, "", "update laptop to send images"},
		"whose image is gone here":     {true, api.Image{Hash: strings.Repeat("ab", 32), Type: "image/png", Size: 3}, "", "an image with this message is gone from this engine"},
		"that the machine refuses":     {true, im, "the child there is settled", "laptop refused the message: the child there is settled"},
	} {
		t.Run(name, func(t *testing.T) {
			l := logs(t)
			m := &imageMachine{env: api.Environment{ID: at.Engine, Link: at.Link, Images: tc.images}, refuse: tc.refuse}
			e, c := send(tc.im)
			o, ok := host(m).remoteCommand(e, "message", at, nil, c, nil)
			want := engine.RemoteRefused{Message: msg, Send: c.Body.(api.MessageDispatch), Reason: tc.reason}
			if r, _ := o.(engine.RemoteRefused); !ok || r.Message != want.Message || r.Reason != want.Reason || r.Send.Text != "look" || len(r.Send.Images) != 1 || r.Send.Images[0].Data != nil {
				t.Fatalf("observed %+v, ok %v; want %+v", o, ok, want)
			}
			if len(m.sent) != 0 {
				t.Fatalf("the machine took %d commands; want none", len(m.sent))
			}
			if s := l.String(); !strings.Contains(s, "refused this machine's message") {
				t.Fatalf("logged %q; want the refusal", s)
			}
		})
	}
}

// A message whose first try may have reached the child, its answer lost,
// goes again as it went, whatever the machine says of images by then and
// whether this engine still holds their bytes: the child may hold it, so
// it isn't cancelled here.
func TestARetriedRemoteMessageGoesAsItsFirstTry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	data := append([]byte("\x89PNG\r\n\x1a\n"), "retried"...)
	sum := sha256.Sum256(data)
	im := api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Name: "r.png", Size: int64(len(data)), Data: data}
	thread := api.NewID()
	for _, c := range []api.Command{
		{ID: api.NewID(), Target: thread, Body: api.ThreadCreate{Workspace: "/src/app", Title: "t", Model: api.ModelRef{Provider: "fake", Model: "fake"}}},
		{ID: api.NewID(), Target: thread, Body: api.MessageDispatch{Text: "hold", Mode: api.Defer, Images: []api.Image{im}}},
	} {
		if _, err := st.Submit(context.Background(), c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	at := api.Remote{Engine: api.NewID(), Link: api.NewID()}
	m := &imageMachine{env: api.Environment{ID: at.Engine, Link: at.Link, Images: true}, first: func(m *imageMachine) {
		// The machine went back to a build from before images, and the
		// bytes went from here.
		m.env.Images = false
		if err := os.Remove(filepath.Join(filepath.Dir(path), "images", im.Hash)); err != nil {
			t.Error(err)
		}
	}}
	h := &Host{ctx: context.Background(), store: st, backoff: func(int) time.Duration { return 0 }, reaching: map[api.ID]context.CancelFunc{},
		dial: func(api.Remote) (string, Machine, error) { return "laptop", m, nil }}
	c := api.Command{ID: api.NewID(), Target: api.NewID(), Body: api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: []api.Image{im.Ref()}}}
	e := store.Effect{Thread: thread, Body: engine.RemoteSend{Engine: at.Engine, Link: at.Link, Message: api.NewID(), Command: c}}
	if o, ok := h.remoteCommand(e, "message", at, nil, c, nil); !ok || o != nil {
		t.Fatalf("observed %+v, ok %v; want the message taken on its second try", o, ok)
	}
	if len(m.sent) != 2 || !bytes.Equal(m.sent[0], m.sent[1]) {
		t.Fatalf("the machine was sent %d tries; want 2, the same", len(m.sent))
	}
}

// A handoff in words names a message's images on lines after its words,
// and only them for a message of images alone.
func TestAHandoffNamesAMessagesImages(t *testing.T) {
	for _, tc := range []struct {
		m    engine.Message
		want string
	}{
		{engine.Message{Text: "look"}, "look"},
		{engine.Message{Text: "look", Images: []api.Image{{Name: "a.png"}, {}}}, "look\n[image: a.png]\n[image: image]"},
		{engine.Message{Images: []api.Image{{Name: "a.png"}}}, "[image: a.png]"},
	} {
		if got := inWords(tc.m); got != tc.want {
			t.Errorf("inWords(%+v) = %q, want %q", tc.m, got, tc.want)
		}
	}
}
