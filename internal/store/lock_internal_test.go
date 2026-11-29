package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched/internal/api"
)

// An image's bytes are checked and written before the commit takes the
// writer's lock, so a large one holds no other commit up.
func TestImagesAreWrittenBeforeTheWritersLock(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "engine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	thread := api.NewID()
	if _, err := s.Submit(ctx, api.Command{ID: api.NewID(), Target: thread, Body: api.ThreadCreate{Workspace: "w", Title: "t", Model: api.ModelRef{Provider: "fake"}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, api.MaxImageBytes)
	copy(data, "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	sum := sha256.Sum256(data)
	img := api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Size: int64(len(data)), Data: data}

	s.mu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := s.Submit(ctx, api.Command{ID: api.NewID(), Target: thread, Body: api.MessageDispatch{Text: "look", Mode: api.Defer, Images: []api.Image{img}}}, time.Now())
		done <- err
	}()
	path := filepath.Join(s.images, img.Hash)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			s.mu.Unlock()
			t.Fatal("the image wasn't written while another writer held the lock")
		}
	}
	s.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// An image whose file a day-old prune would take is made young again by
// the send that names it, before that send waits on the lock: a prune
// that runs between the two leaves it for the send's commit.
func TestASendKeepsItsOldImageFromAPruneBeforeItsCommit(t *testing.T) {
	ctx := context.Background()
	for _, refOnly := range []bool{false, true} {
		s, thread := lockStore(t)
		data := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR old bytes")
		sum := sha256.Sum256(data)
		img := api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Size: int64(len(data)), Data: data}
		path := filepath.Join(s.images, img.Hash)
		old := time.Now().Add(-48 * time.Hour)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		if refOnly {
			img = img.Ref()
		}
		s.mu.Lock()
		done := make(chan error, 1)
		go func() {
			_, err := s.Submit(ctx, api.Command{ID: api.NewID(), Target: thread, Body: api.MessageDispatch{Text: "look", Mode: api.Defer, Images: []api.Image{img}}}, time.Now())
			done <- err
		}()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if info, err := os.Stat(path); err == nil && info.ModTime().After(old.Add(time.Hour)) {
				break
			}
		}
		_, err := s.prune(ctx, time.Now())
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("a send of an old image (ref only %v) a prune ran before: %v", refOnly, err)
		}
	}
}

// Maintain checkpoints the WAL even when it can't prune the images, and
// says why it couldn't.
func TestMaintainCheckpointsWhenItCantPruneImages(t *testing.T) {
	s, _ := lockStore(t)
	if err := os.Chmod(s.images, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(s.images, 0o700) })
	res, err := s.Maintain(context.Background(), MaintainOptions{})
	if !errors.Is(err, fs.ErrPermission) || res.WALLog <= 0 {
		t.Fatalf("Maintain with an unreadable images folder: %+v, %v; want the WAL checkpointed and the folder's error", res, err)
	}
}

// A rename that fails because another writer put the same image there
// first is that image kept; one that fails with nothing there is an error.
func TestARenameAnotherWriterBeatIsKept(t *testing.T) {
	dir := t.TempDir()
	tmp, path := filepath.Join(dir, ".tmp-1"), filepath.Join(dir, "hash")
	for _, beaten := range []bool{true, false} {
		if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Remove(path)
		err := place(tmp, path, func(string, string) error {
			if beaten {
				os.WriteFile(path, []byte("x"), 0o600)
			}
			return fs.ErrExist
		})
		if _, terr := os.Stat(tmp); (err == nil) != beaten || !errors.Is(terr, fs.ErrNotExist) {
			t.Fatalf("a rename beaten %v: %v, temp file left %v; want it kept only when beaten, the temp file gone", beaten, err, terr == nil)
		}
	}
}

func lockStore(t *testing.T) (*Store, api.ID) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "engine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	thread := api.NewID()
	if _, err := s.Submit(context.Background(), api.Command{ID: api.NewID(), Target: thread, Body: api.ThreadCreate{Workspace: "w", Title: "t", Model: api.ModelRef{Provider: "fake"}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return s, thread
}

// oldImage is an image's bytes kept two days ago and named by nothing,
// which a prune takes but for a send in flight that names it.
func oldImage(t *testing.T, s *Store, n int) api.Image {
	t.Helper()
	data := fmt.Appendf([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), "in flight %d", n)
	sum := sha256.Sum256(data)
	img := api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Size: int64(len(data)), Data: data}
	path := filepath.Join(s.images, img.Hash)
	old := time.Now().Add(-48 * time.Hour)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return img
}

// A prune leaves an image a send in flight names, whichever of the two
// looks at the file first: a prune that saw it old before the send took
// it, and one that runs after the send took it but before it made it
// young.
func TestAPruneLeavesTheImagesASendInFlightNames(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { keepHook, pruneHook = nil, nil })

	s, thread := lockStore(t)
	img := oldImage(t, s, 1)
	sent := make(chan error, 1)
	pruneHook = func(name string) {
		if name != img.Hash {
			return
		}
		pruneHook = nil
		go func() {
			_, err := s.Submit(ctx, api.Command{ID: api.NewID(), Target: thread, Body: api.MessageDispatch{Text: "look", Mode: api.Defer, Images: []api.Image{img}}}, time.Now())
			sent <- err
		}()
		for deadline := time.Now().Add(5 * time.Second); !s.flying(img.Hash) && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		}
		time.Sleep(20 * time.Millisecond) // the send's keep makes it young and finds it there
	}
	if _, err := s.PruneImages(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err != nil {
		t.Fatalf("a send a prune saw the image of first: %v", err)
	}

	s, thread = lockStore(t)
	img = oldImage(t, s, 2)
	keepHook = func() {
		keepHook = nil
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, err := s.prune(ctx, time.Now()); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.Submit(ctx, api.Command{ID: api.NewID(), Target: thread, Body: api.MessageDispatch{Text: "look", Mode: api.Defer, Images: []api.Image{img.Ref()}}}, time.Now()); err != nil {
		t.Fatalf("a send a prune ran in the middle of: %v", err)
	}
	if s.flying(img.Hash) {
		t.Fatal("the send's image is still in flight after its commit")
	}
}
