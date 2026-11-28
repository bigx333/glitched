package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"glitched/internal/api"
	"glitched/internal/engine"
)

// keepHook and pruneHook are tests' seams: keepHook runs once a submit's
// images are in flight, before they are kept, and pruneHook once a prune
// read the age of the file it names.
var (
	keepHook  func()
	pruneHook func(name string)
)

// imageHashes are the hashes of the images body's message names.
func imageHashes(body api.Intent) []string {
	var list []api.Image
	switch b := body.(type) {
	case api.MessageDispatch:
		list = b.Images
	case api.QueueEdit:
		if b.Images != nil {
			list = *b.Images
		}
	}
	hashes := make([]string, len(list))
	for i, im := range list {
		hashes[i] = im.Hash
	}
	return hashes
}

// fly has a prune leave hashes until land.
func (s *Store) fly(hashes []string) {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	if s.flight == nil {
		s.flight = map[string]int{}
	}
	for _, h := range hashes {
		s.flight[h]++
	}
}

func (s *Store) land(hashes []string) {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	for _, h := range hashes {
		if s.flight[h]--; s.flight[h] <= 0 {
			delete(s.flight, h)
		}
	}
}

// flying is whether a submit between keeping hash and its commit's end
// names it.
func (s *Store) flying(hash string) bool {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	return s.flight[hash] > 0
}

// imageGrace is how long an image no message or unfinished effect names
// is kept: one a command wrote and the commit after hasn't named yet.
const imageGrace = 24 * time.Hour

// keepImages writes the bytes of the images body's message comes with
// into the store's folder, each under its hash, and returns body with
// their refs, which the engine decides on and logs. It runs before the
// commit takes the writer's lock: the files are named by their bytes, so
// writing one twice, or one a refused command leaves for the prune, does
// no harm. Every image with bytes is checked before any is written.
func (s *Store) keepImages(body api.Intent) (api.Intent, error) {
	return eachImages(body, s.keep)
}

// heldImages gives each ref of body's message the type and size of the
// bytes the store holds for it, whatever it says, in the commit: an image
// without them didn't reach this engine.
func (s *Store) heldImages(body api.Intent) (api.Intent, error) {
	return eachImages(body, s.held)
}

// eachImages is body with its message's images through f.
func eachImages(body api.Intent, f func([]api.Image) ([]api.Image, error)) (api.Intent, error) {
	switch b := body.(type) {
	case api.MessageDispatch:
		if len(b.Images) == 0 {
			return body, nil
		}
		list, err := f(b.Images)
		if err != nil {
			return nil, err
		}
		b.Images = list
		return b, nil
	case api.QueueEdit:
		if b.Images == nil || len(*b.Images) == 0 {
			return body, nil
		}
		list, err := f(*b.Images)
		if err != nil {
			return nil, err
		}
		b.Images = &list
		return b, nil
	}
	return body, nil
}

func (s *Store) keep(list []api.Image) ([]api.Image, error) {
	var size int64
	for _, im := range list {
		if im.Data == nil {
			if !engine.ImageHash(im.Hash) {
				return nil, &api.RejectedError{Reason: "an image's hash isn't a sha256 in lowercase hex"}
			}
			// One not here is refused in the commit.
			young(filepath.Join(s.images, im.Hash))
			continue
		}
		if err := engine.CheckImage(im); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(im.Data)
		switch {
		case int64(len(im.Data)) != im.Size:
			return nil, &api.RejectedError{Reason: "an image's size isn't that of its bytes"}
		case hex.EncodeToString(sum[:]) != im.Hash:
			return nil, &api.RejectedError{Reason: "an image's bytes aren't those its hash names"}
		case http.DetectContentType(im.Data) != im.Type:
			return nil, &api.RejectedError{Reason: fmt.Sprintf("an image's bytes aren't the %s it says", im.Type)}
		}
		size += im.Size
	}
	// The refs' sizes are the held bytes', which the engine checks with
	// the rest.
	if err := engine.CheckMessageImages(len(list), size); err != nil {
		return nil, err
	}
	refs := make([]api.Image, len(list))
	for i, im := range list {
		if im.Data != nil {
			if err := s.writeImage(im); err != nil {
				return nil, err
			}
		}
		refs[i] = im.Ref()
	}
	return refs, nil
}

func (s *Store) held(list []api.Image) ([]api.Image, error) {
	list = slices.Clone(list)
	for i, im := range list {
		f, err := os.Open(filepath.Join(s.images, im.Hash))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &api.RejectedError{Reason: fmt.Sprintf("an image (%s) didn't reach this engine", cmp.Or(im.Name, im.Hash[:12]))}
		} else if err != nil {
			return nil, err
		}
		head := make([]byte, 512)
		n, err := io.ReadFull(f, head)
		info, serr := f.Stat()
		f.Close()
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if serr != nil {
			return nil, serr
		}
		list[i].Type, list[i].Size = http.DetectContentType(head[:n]), info.Size()
		if err := engine.CheckImage(list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// writeImage keeps im's bytes under its hash, through a temporary file,
// so the name holds all of them or isn't there.
func (s *Store) writeImage(im api.Image) error {
	path := filepath.Join(s.images, im.Hash)
	if err := young(path); err == nil {
		return s.syncImages()
	}
	if err := os.MkdirAll(s.images, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.images, ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(im.Data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := place(f.Name(), path, os.Rename); err != nil {
		return err
	}
	return s.syncImages()
}

// place renames tmp to path with rename. A rename that fails once another
// writer put the same image there is that image kept.
func place(tmp, path string, rename func(string, string) error) error {
	err := rename(tmp, path)
	if err == nil {
		return nil
	}
	os.Remove(tmp)
	if _, serr := os.Stat(path); serr == nil {
		return nil
	}
	return err
}

// young makes the image at path as new as now, so a prune before the
// commit that names it leaves it; an error is that it isn't there.
func young(path string) error {
	now := time.Now()
	err := os.Chtimes(path, now, now)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("store: an image couldn't be made young; a prune may take it before its commit", "path", path, "err", err)
	}
	return err
}

// syncImages puts the images folder's names on disk: a rename lasts once
// the folder that names it does.
func (s *Store) syncImages() error {
	dir, err := os.Open(s.images)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Image is the bytes of the image hash names, or api.ErrNotFound.
func (s *Store) Image(ctx context.Context, hash string) ([]byte, error) {
	if !engine.ImageHash(hash) {
		return nil, &api.RejectedError{Reason: "an image's hash is a sha256 in lowercase hex"}
	}
	b, err := os.ReadFile(filepath.Join(s.images, hash))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, api.ErrNotFound
	}
	return b, err
}

// PruneImages removes the images no message and no unfinished effect
// names, but for those written within imageGrace of now, and says how
// many it removed.
func (s *Store) PruneImages(ctx context.Context, now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prune(ctx, now)
}

// prune is PruneImages with s.mu held.
func (s *Store) prune(ctx context.Context, now time.Time) (int, error) {
	named := map[string]bool{}
	rows, err := s.db.QueryContext(ctx, `SELECT json_extract(j.value, '$.hash') FROM messages, json_each(messages.images) j
		UNION SELECT j.value FROM effects e, json_tree(CAST(e.payload AS TEXT)) j WHERE e.state <> 'done' AND json_valid(CAST(e.payload AS TEXT)) AND j.key = 'hash' AND j.type = 'text'`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var hash sql.NullString
		if err := rows.Scan(&hash); err != nil {
			rows.Close()
			return 0, err
		}
		named[hash.String] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(s.images)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var n int
	for _, e := range entries {
		if named[e.Name()] || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return n, err
		}
		if now.Sub(info.ModTime()) < imageGrace {
			continue
		}
		if pruneHook != nil {
			pruneHook(e.Name())
		}
		if s.flying(e.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(s.images, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, err
		}
		n++
	}
	return n, nil
}
