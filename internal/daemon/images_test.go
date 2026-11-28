package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"glitched/internal/api"
	"glitched/internal/transport"
)

// The engine's socket gives back the images it keeps, and the engine says
// it takes images to its own callers and to a link's, which keeps only
// what it names of the engine.
func TestTheEngineGivesBackItsImagesAndSaysItTakesThem(t *testing.T) {
	dir := stateDir(t)
	d := start(t, Config{Dir: dir, Epoch: 1})
	ep := transport.NewEndpointClient(Socket(dir), api.ID{})
	defer ep.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	data := append([]byte("\x89PNG\r\n\x1a\n"), "daemon"...)
	sum := sha256.Sum256(data)
	im := api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Name: "a.png", Size: int64(len(data)), Data: data}
	thread := api.NewID()
	for _, body := range []api.Intent{
		api.ThreadCreate{Workspace: t.TempDir(), Title: "t", Model: api.ModelRef{Provider: "fake", Model: "fake"}},
		api.MessageDispatch{Text: "later", Mode: api.Defer, Images: []api.Image{im}},
	} {
		if _, err := ep.Submit(ctx, api.Command{ID: api.NewID(), Target: thread, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ep.Image(ctx, im.Hash)
	if err != nil || got.Type != "image/png" || !bytes.Equal(got.Data, data) {
		t.Fatalf("image.get gave %q %q, %v; want the image's bytes", got.Type, got.Data, err)
	}
	if env, err := ep.Info(ctx); err != nil || !env.Images {
		t.Fatalf("the socket's info %+v, %v; want Images", env, err)
	}
	link := api.Link{ID: api.NewID(), Label: "a"}
	if env, err := (endpoint{d.host, d, true}).Info(api.WithLink(ctx, link)); err != nil || !env.Images || env.Link != link.ID {
		t.Fatalf("a link's info %+v, %v; want Images and the link", env, err)
	}
}
