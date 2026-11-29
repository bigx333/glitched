package transport

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"glitched/internal/api"
)

// images keeps one image.
type images struct {
	hash string
	im   api.ImageBytes
}

func (i images) Image(_ context.Context, hash string) (api.ImageBytes, error) {
	if hash != i.hash {
		return api.ImageBytes{}, api.ErrNotFound
	}
	return i.im, nil
}

// An image the engine keeps comes back over the socket as its bytes and
// type; one it doesn't is not found; an engine that keeps none doesn't
// know the call.
func TestAnImageOverASocket(t *testing.T) {
	data := []byte("\x89PNG\r\n\x1a\nbytes")
	c := NewEndpointClient(start(t, "unix", &Server{Images: images{"h", api.ImageBytes{Type: "image/png", Data: data}}}), api.ID{})
	defer c.Close()
	ctx := timeout(t)
	got, err := c.Image(ctx, "h")
	if err != nil || got.Type != "image/png" || !bytes.Equal(got.Data, data) {
		t.Fatalf("image.get gave %q %q, %v; want the image", got.Type, got.Data, err)
	}
	if _, err := c.Image(ctx, "other"); !errors.Is(err, api.ErrNotFound) {
		t.Fatalf("an image the engine doesn't keep: %v, want api.ErrNotFound", err)
	}
	none := NewEndpointClient(start(t, "unix", &Server{Endpoint: &fakeEndpoint{}}), api.ID{})
	defer none.Close()
	if _, err := none.Image(ctx, "h"); !errors.Is(err, ErrUnknownMethod) {
		t.Fatalf("an engine without images: %v, want ErrUnknownMethod", err)
	}
}
