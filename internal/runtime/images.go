package runtime

import (
	"context"
	"errors"
	"net/http"

	"glitched/internal/api"
	"glitched/internal/provider"
)

// errImageGone is an image a message names whose bytes the engine no
// longer has, as when its file was removed by hand.
var errImageGone = errors.New("an image with this message is gone from this engine")

// Image is the image the engine keeps under hash, of the type its bytes
// are, or api.ErrNotFound.
func (h *Host) Image(ctx context.Context, hash string) (api.ImageBytes, error) {
	b, err := h.store.Image(ctx, hash)
	if err != nil {
		return api.ImageBytes{}, err
	}
	return api.ImageBytes{Type: http.DetectContentType(b), Data: b}, nil
}

// loadImages reads the bytes of refs, in order, for the agent.
func (h *Host) loadImages(ctx context.Context, refs []api.Image) ([]provider.Image, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	out := make([]provider.Image, len(refs))
	for i, im := range refs {
		b, err := h.store.Image(ctx, im.Hash)
		if errors.Is(err, api.ErrNotFound) {
			return nil, errImageGone
		}
		if err != nil {
			return nil, err
		}
		out[i] = provider.Image{Type: im.Type, Data: b}
	}
	return out, nil
}

// withImageBytes is c with the bytes of its message's images, read from
// this engine's store, for another machine's engine, which keeps none of
// them: the same bytes on every try, so a retry's receipt is the first's.
func (h *Host) withImageBytes(ctx context.Context, c api.Command) (api.Command, error) {
	b, ok := c.Body.(api.MessageDispatch)
	if !ok || len(b.Images) == 0 {
		return c, nil
	}
	images := make([]api.Image, len(b.Images))
	for i, im := range b.Images {
		data, err := h.store.Image(ctx, im.Hash)
		if errors.Is(err, api.ErrNotFound) {
			return c, errImageGone
		}
		if err != nil {
			return c, err
		}
		im.Data = data
		images[i] = im
	}
	b.Images = images
	c.Body = b
	return c, nil
}
