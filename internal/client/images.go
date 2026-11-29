package client

import (
	clist "container/list"
	"context"
	"errors"
	"maps"
	"net/http"
	"time"

	"glitched/internal/api"
)

// imageCacheBytes is the most bytes of images the manager keeps, the
// least recently read going first.
const imageCacheBytes = 64 << 20

// imageTimeout bounds a read of one image, which at api.MaxImageBytes
// takes a while over a slow link.
const imageTimeout = 30 * time.Second

// imager is an engine that gives back the images it keeps.
type imager interface {
	Image(ctx context.Context, hash string) (api.ImageBytes, error)
}

// imagesAtOnce is how many images one env reads at once, so a timeline
// of many doesn't hold every one of its engine's connections.
const imagesAtOnce = 2

// missingFor is how long an image an engine said it doesn't have is taken
// as missing there, so a frame that draws it doesn't ask again each time.
const missingFor = 30 * time.Second

// fetchKey is an image read from an env.
type fetchKey struct {
	env  *Env
	hash string
}

// Image gives done the bytes and type of the image hash names, from those
// read before, or kept by Keep, or else from e's engine; on the Post
// thread, at once when they are here. An image is named by its bytes, so
// one read from any engine is the same on every other. Reads of one image
// at once share one call, and one e's engine said it doesn't have is
// api.ErrNotFound at once for a while after. done is never called for a
// read e's removal, or the manager's close, cut off.
func (m *Manager) Image(e *Env, hash string, done func(data []byte, typ string, err error)) {
	if im, ok := m.imageCache().get(hash); ok {
		done(im.data, im.typ, nil)
		return
	}
	k := fetchKey{e, hash}
	if at, ok := m.missing[k]; ok && time.Since(at) < missingFor {
		done(nil, "", api.ErrNotFound)
		return
	}
	s := e.session
	if s == nil {
		done(nil, "", errNoEngine)
		return
	}
	ep, ok := s.ep.(imager)
	if !ok {
		done(nil, "", ErrTooOld)
		return
	}
	if waiting, ok := m.fetching[k]; ok {
		m.fetching[k] = append(waiting, done)
		return
	}
	if m.fetching == nil {
		m.fetching, m.missing = map[fetchKey][]func([]byte, string, error){}, map[fetchKey]time.Time{}
	}
	m.fetching[k] = []func([]byte, string, error){done}
	if e.imageSlots == nil {
		e.imageSlots = make(chan struct{}, imagesAtOnce)
	}
	ectx, slots := e.ctx, e.imageSlots
	m.wg.Go(func() {
		select {
		case slots <- struct{}{}:
		case <-ectx.Done():
			return
		}
		defer func() { <-slots }()
		ctx, cancel := context.WithTimeout(ectx, imageTimeout)
		defer cancel()
		im, err := ep.Image(ctx, hash)
		if !errors.Is(err, api.ErrNotFound) {
			err = tooOld(err)
		}
		m.post(ectx, func() {
			switch {
			case err == nil:
				m.imageCache().put(hash, im.Type, im.Data)
			case errors.Is(err, api.ErrNotFound):
				now := time.Now()
				maps.DeleteFunc(m.missing, func(_ fetchKey, at time.Time) bool { return now.Sub(at) >= missingFor })
				m.missing[k] = now
			}
			waiting := m.fetching[k]
			delete(m.fetching, k)
			for _, done := range waiting {
				done(im.Data, im.Type, err)
			}
		})
	})
}

// Keep holds data as the image hash names, as the GUI's own paste, so
// reading it back asks no engine. No bytes, as a chip's whose bytes are
// still on their way, hold nothing: held, they would stand for the image.
func (m *Manager) Keep(hash string, data []byte) {
	if len(data) == 0 {
		return
	}
	m.imageCache().put(hash, http.DetectContentType(data), data)
}

func (m *Manager) imageCache() *imageCache {
	if m.images == nil {
		m.images = newImageCache(imageCacheBytes)
	}
	return m.images
}

// imageCache is images by hash, at most max bytes of them, the least
// recently read at the back.
type imageCache struct {
	max, size int
	order     *clist.List // of *cachedImage, the most recently read first
	byHash    map[string]*clist.Element
}

type cachedImage struct {
	hash, typ string
	data      []byte
}

func newImageCache(max int) *imageCache {
	return &imageCache{max: max, order: clist.New(), byHash: map[string]*clist.Element{}}
}

func (c *imageCache) get(hash string) (*cachedImage, bool) {
	el, ok := c.byHash[hash]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*cachedImage), true
}

// put holds data under hash, dropping the least recently read until it
// fits. One bigger than the cache isn't held.
func (c *imageCache) put(hash, typ string, data []byte) {
	if len(data) > c.max {
		return
	}
	if el, ok := c.byHash[hash]; ok {
		c.order.MoveToFront(el)
		return
	}
	for c.size+len(data) > c.max {
		last := c.order.Back()
		im := last.Value.(*cachedImage)
		c.order.Remove(last)
		delete(c.byHash, im.hash)
		c.size -= len(im.data)
	}
	c.byHash[hash] = c.order.PushFront(&cachedImage{hash: hash, typ: typ, data: data})
	c.size += len(data)
}
