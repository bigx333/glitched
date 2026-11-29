package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"glitched/internal/api"
	"glitched/internal/engine"
	"glitched/internal/store"
)

// pngOf is an image whose bytes sniff as a PNG, different for each n,
// with its bytes.
func pngOf(n int) api.Image {
	data := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), fmt.Sprintf("pixels %d", n)...)
	sum := sha256.Sum256(data)
	return api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Name: fmt.Sprintf("%d.png", n), Size: int64(len(data)), W: 1, H: 1, Data: data}
}

// imageStore opens a store in a folder of its own, with a thread, and
// returns where it keeps images.
func imageStore(t *testing.T) (*store.Store, string, api.ID, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "engine.db")
	s := open(t, path)
	thread := api.NewID()
	if _, err := s.Submit(context.Background(), create(thread), time.Now()); err != nil {
		t.Fatal(err)
	}
	return s, path, thread, filepath.Join(dir, "images")
}

func send(thread api.ID, text string, mode api.DispatchMode, imgs ...api.Image) api.Command {
	return api.Command{ID: api.NewID(), Target: thread, Body: api.MessageDispatch{Text: text, Mode: mode, Images: imgs}}
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// An image sent with its bytes is kept as a file named by its hash, and
// the log, the queue and the outbox hold only its ref.
func TestASentImageIsKeptAsAFileAndLoggedAsARef(t *testing.T) {
	ctx := context.Background()
	s, path, thread, images := imageStore(t)
	img := pngOf(1)
	if _, err := s.Submit(ctx, send(thread, "look", api.StartNow, img), time.Now()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(images, img.Hash)); err != nil || string(b) != string(img.Data) {
		t.Fatalf("the image's file holds %q (%v), want its bytes", b, err)
	}
	if b, err := s.Image(ctx, img.Hash); err != nil || string(b) != string(img.Data) {
		t.Fatalf("Image gives %q (%v), want its bytes", b, err)
	}
	if _, err := s.Image(ctx, pngOf(2).Hash); !errors.Is(err, api.ErrNotFound) {
		t.Fatalf("Image of one never sent: %v, want not found", err)
	}
	if _, err := s.Image(ctx, "../engine.db"); err == nil {
		t.Fatal("Image read a path that is no hash")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var queued, row, effect string
	if err := db.QueryRow(`SELECT CAST(payload AS TEXT) FROM events WHERE type = 'message.queued'`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT images FROM messages`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT CAST(payload AS TEXT) FROM effects WHERE kind = ?`, engine.EffectKind(engine.StartTurn{})).Scan(&effect); err != nil {
		t.Fatal(err)
	}
	for name, stored := range map[string]string{"the queued event": queued, "the message's row": row, "the turn's start": effect} {
		if !strings.Contains(stored, img.Hash) || strings.Contains(stored, `"data"`) {
			t.Errorf("%s holds %s, want the image's ref and not its bytes", name, stored)
		}
	}
	if m := threadOf(t, s, thread).Queue[0]; !reflect.DeepEqual(m.Images, []api.Image{img.Ref()}) {
		t.Fatalf("the message has %+v, want the image's ref", m.Images)
	}
}

// An image whose bytes aren't what it says is refused, and nothing of its
// message is kept: no event, no receipt, no file, not even of a good image
// sent with it.
func TestABadImageIsRefusedWithNothingKept(t *testing.T) {
	ctx := context.Background()
	s, _, thread, images := imageStore(t)
	big := make([]byte, api.MaxImageBytes+1)
	copy(big, pngOf(0).Data)
	sum := sha256.Sum256(big)
	jpeg := pngOf(3)
	jpeg.Type = "image/jpeg"
	for name, img := range map[string]api.Image{
		"a hash not its bytes'": func() api.Image { im := pngOf(1); im.Hash = pngOf(2).Hash; return im }(),
		"another type's bytes":  jpeg,
		"over the size cap":     {Hash: hex.EncodeToString(sum[:]), Type: "image/png", Size: int64(len(big)), Data: big},
		"a size not its bytes'": func() api.Image { im := pngOf(4); im.Size++; return im }(),
		"no image's bytes": func() api.Image {
			im := pngOf(5)
			im.Data = []byte("plain text")
			s := sha256.Sum256(im.Data)
			im.Hash, im.Size = hex.EncodeToString(s[:]), 10
			return im
		}(),
	} {
		_, head, err := s.Since(ctx, thread, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		c := send(thread, "look", api.AfterActive, pngOf(9), img)
		_, err = s.Submit(ctx, c, time.Now())
		if rej := (*api.RejectedError)(nil); !errors.As(err, &rej) {
			t.Fatalf("%s: %v, want it refused", name, err)
		}
		_, after, _ := s.Since(ctx, thread, 0, 0)
		done, _ := s.Committed(ctx, c.ID)
		if after != head || done || len(files(t, images)) != 0 {
			t.Fatalf("%s: head %d→%d, committed %v, files %v; want nothing kept", name, head, after, done, files(t, images))
		}
	}
}

// An image sent as a ref alone is taken only once the engine holds its
// bytes, as a retry or another message of the same image has it.
func TestARefOnlyImageNeedsItsBytesHere(t *testing.T) {
	ctx := context.Background()
	s, _, thread, _ := imageStore(t)
	img := pngOf(1)
	_, err := s.Submit(ctx, send(thread, "look", api.Defer, img.Ref()), time.Now())
	if rej := (*api.RejectedError)(nil); !errors.As(err, &rej) || rej.Reason != "an image (1.png) didn't reach this engine" {
		t.Fatalf("a ref to bytes never sent: %v, want it refused", err)
	}
	if _, err := s.Submit(ctx, send(thread, "look", api.Defer, img), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(ctx, send(thread, "again", api.Defer, img.Ref()), time.Now()); err != nil {
		t.Fatalf("a ref to bytes held: %v", err)
	}
}

// A message's images, as sent or edited, outlive a reopen.
func TestImagesOutliveAReopen(t *testing.T) {
	ctx := context.Background()
	s, path, thread, _ := imageStore(t)
	held := send(thread, "look", api.Defer, pngOf(1), pngOf(2))
	if _, err := s.Submit(ctx, held, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(ctx, send(thread, "plain", api.Defer), time.Now()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	q := threadOf(t, s, thread).Queue
	if want := []api.Image{pngOf(1).Ref(), pngOf(2).Ref()}; !reflect.DeepEqual(q[0].Images, want) || q[1].Images != nil {
		t.Fatalf("after a reopen the messages have %+v and %+v, want %+v and none", q[0].Images, q[1].Images, want)
	}
	edit := api.Command{ID: api.NewID(), Target: thread, Body: api.QueueEdit{Message: held.ID, Text: "look", Images: &[]api.Image{pngOf(3)}}}
	if _, err := s.Submit(ctx, edit, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	if got := threadOf(t, s, thread).Queue[0].Images; !reflect.DeepEqual(got, []api.Image{pngOf(3).Ref()}) {
		t.Fatalf("after an edit and a reopen the message has %+v", got)
	}
	if _, err := s.Read(ctx, api.Query{}); err != nil {
		t.Fatalf("the thread list: %v", err)
	}
}

// A command sent before images hashes as it did, so its retry gets the
// receipt it took then; and one with an image's bytes gets its receipt
// again, its image kept once.
func TestACommandWithoutImagesHashesAsBefore(t *testing.T) {
	ctx := context.Background()
	s, path, thread, images := imageStore(t)
	c := send(thread, "hi", api.AfterActive)
	first, err := s.Submit(ctx, c, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hash []byte
	if err := db.QueryRow(`SELECT hash FROM commands WHERE id = ?`, c.ID[:]).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	wire := fmt.Sprintf(`{"id":"%s","target":"%s","type":"message.dispatch","body":{"text":"hi","mode":1}}`, c.ID, thread)
	if sum := sha256.Sum256([]byte(wire)); string(hash) != string(sum[:]) {
		t.Fatalf("the receipt's hash isn't the one of %s", wire)
	}
	if again, err := s.Submit(ctx, c, time.Now()); err != nil || again != first {
		t.Fatalf("the retry: %+v, %v; want %+v", again, err, first)
	}
	withImage := send(thread, "look", api.AfterActive, pngOf(1))
	first, err = s.Submit(ctx, withImage, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Submit(ctx, withImage, time.Now()); err != nil || again != first || len(files(t, images)) != 1 {
		t.Fatalf("the retry with an image: %+v, %v, files %v; want %+v and one file", again, err, files(t, images), first)
	}
}

// The upgrade to version 24 gives every message no images.
func TestAVersion23DatabaseUpgradesWithMessageImages(t *testing.T) {
	ctx := context.Background()
	s, path, thread, _ := imageStore(t)
	if _, err := s.Submit(ctx, send(thread, "before", api.Defer), time.Now()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	downgrade(t, path, "", 23)

	s = open(t, path)
	if q := threadOf(t, s, thread).Queue; len(q) != 1 || q[0].Text != "before" || q[0].Images != nil {
		t.Fatalf("the upgraded queue %+v, want its message with no images", q)
	}
	if _, err := s.Submit(ctx, send(thread, "after", api.Defer, pngOf(1)), time.Now()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	fresh := filepath.Join(t.TempDir(), "host.db")
	open(t, fresh).Close()
	if got, want := tableOf(t, path, "messages"), tableOf(t, fresh, "messages"); !reflect.DeepEqual(got, want) {
		t.Errorf("the messages table\n%+v\nwant a new database's\n%+v", got, want)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 24 {
		t.Fatalf("user_version = %d (%v), want 24", version, err)
	}
}

// Pruning keeps the images a message or an unfinished effect names, and
// any made in the last day, and removes the rest.
func TestPruneImagesKeepsWhatIsNamedOrYoung(t *testing.T) {
	ctx := context.Background()
	s, path, thread, images := imageStore(t)
	queued, edited := pngOf(1), pngOf(2)
	c := send(thread, "look", api.Defer, queued, edited)
	if _, err := s.Submit(ctx, c, time.Now()); err != nil {
		t.Fatal(err)
	}
	edit := api.Command{ID: api.NewID(), Target: thread, Body: api.QueueEdit{Message: c.ID, Text: "look", Images: &[]api.Image{queued.Ref()}}}
	if _, err := s.Submit(ctx, edit, time.Now()); err != nil {
		t.Fatal(err)
	}
	pending, done, young := pngOf(3), pngOf(4), pngOf(5)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, e := range []struct {
		img   api.Image
		state string
	}{{pending, "leased"}, {done, "done"}} {
		payload := fmt.Sprintf(`{"Run":"%s","Command":{"body":{"images":[{"hash":"%s","type":"image/png","size":1}]}}}`, api.NewID(), e.img.Hash)
		if _, err := db.Exec(`INSERT INTO effects (thread, kind, payload, state) VALUES (?, 'remote.send', ?, ?)`, thread[:], []byte(payload), e.state); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	for _, img := range []api.Image{pending, done, young} {
		if err := os.WriteFile(filepath.Join(images, img.Hash), img.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(images, ".tmp-left"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{queued.Hash, edited.Hash, pending.Hash, done.Hash, ".tmp-left"} {
		if err := os.Chtimes(filepath.Join(images, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PruneImages(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{queued.Hash, pending.Hash, young.Hash}
	got := files(t, images)
	if n != 3 || len(got) != len(want) {
		t.Fatalf("pruned %d, left %v; want 3 pruned and %v left", n, got, want)
	}
	for _, h := range want {
		if _, err := os.Stat(filepath.Join(images, h)); err != nil {
			t.Errorf("pruned %s, which is named or young", h)
		}
	}
	if err := os.Chtimes(filepath.Join(images, young.Hash), old, old); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Maintain(ctx, store.MaintainOptions{}); err != nil || res.PrunedImages != 1 {
		t.Fatalf("Maintain pruned %+v (%v), want the image gone old", res, err)
	}
}

// Images over a message's bytes cap together are refused before any is
// written, each within its own cap.
func TestImagesOverTheMessageCapAreRefusedWithNothingKept(t *testing.T) {
	ctx := context.Background()
	s, _, thread, images := imageStore(t)
	var imgs []api.Image
	for i := range api.MaxMessageImageBytes/api.MaxImageBytes + 1 {
		data := make([]byte, api.MaxImageBytes)
		copy(data, pngOf(i).Data)
		sum := sha256.Sum256(data)
		imgs = append(imgs, api.Image{Hash: hex.EncodeToString(sum[:]), Type: "image/png", Size: int64(len(data)), Data: data})
	}
	c := send(thread, "look", api.Defer, append(imgs, pngOf(99))...)
	_, err := s.Submit(ctx, c, time.Now())
	if rej := (*api.RejectedError)(nil); !errors.As(err, &rej) || rej.Reason != "a message's images can't pass 40 MB together" {
		t.Fatalf("images over the cap: %v, want them refused", err)
	}
	if done, _ := s.Committed(ctx, c.ID); done || len(files(t, images)) != 0 {
		t.Fatalf("committed %v, files %v; want nothing kept", done, files(t, images))
	}
}

// A ref alone takes its type and size from the bytes the engine holds,
// whatever it says, and is refused when those are no image's.
func TestARefTakesItsTypeAndSizeFromTheBytesHeld(t *testing.T) {
	ctx := context.Background()
	s, _, thread, images := imageStore(t)
	img := pngOf(1)
	if _, err := s.Submit(ctx, send(thread, "first", api.Defer, img), time.Now()); err != nil {
		t.Fatal(err)
	}
	claim := img.Ref()
	claim.Type, claim.Size = "image/gif", api.MaxImageBytes
	if _, err := s.Submit(ctx, send(thread, "again", api.Defer, claim), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := threadOf(t, s, thread).Queue[1].Images[0]; got.Type != "image/png" || got.Size != img.Size {
		t.Fatalf("the ref is kept as %+v, want the held bytes' type and size, image/png and %d", got, img.Size)
	}
	text := []byte("plain words, no image")
	sum := sha256.Sum256(text)
	hash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(images, hash), text, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Submit(ctx, send(thread, "words", api.Defer, api.Image{Hash: hash, Type: "image/png", Size: int64(len(text))}), time.Now())
	if rej := (*api.RejectedError)(nil); !errors.As(err, &rej) {
		t.Fatalf("a ref to bytes that are no image: %v, want it refused", err)
	}
}

// The images folder taken away while the engine runs is made again for
// the next image, and is nothing to prune meanwhile.
func TestAMissingImagesFolder(t *testing.T) {
	ctx := context.Background()
	s, _, thread, images := imageStore(t)
	if err := os.RemoveAll(images); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneImages(ctx, time.Now()); n != 0 || err != nil {
		t.Fatalf("pruning no folder: %d, %v; want nothing", n, err)
	}
	if _, err := s.Maintain(ctx, store.MaintainOptions{}); err != nil {
		t.Fatalf("Maintain with no folder: %v", err)
	}
	if _, err := s.Submit(ctx, send(thread, "look", api.Defer, pngOf(1)), time.Now()); err != nil {
		t.Fatalf("an image with no folder: %v", err)
	}
	if got := files(t, images); len(got) != 1 {
		t.Fatalf("the folder holds %v, want the image", got)
	}
}

// A ref alone needn't say its type or size: the bytes held say them.
func TestARefNeedNotSayItsTypeOrSize(t *testing.T) {
	ctx := context.Background()
	s, _, thread, _ := imageStore(t)
	img := pngOf(1)
	if _, err := s.Submit(ctx, send(thread, "first", api.Defer, img), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(ctx, send(thread, "again", api.Defer, api.Image{Hash: img.Hash, Name: "1.png"}), time.Now()); err != nil {
		t.Fatalf("a bare ref to bytes held: %v", err)
	}
	if got := threadOf(t, s, thread).Queue[1].Images[0]; got.Type != "image/png" || got.Size != img.Size {
		t.Fatalf("the bare ref is kept as %+v, want image/png and %d", got, img.Size)
	}
}

// A folder in images and an unfinished effect whose payload isn't JSON
// stop no pruning: what nothing names still goes.
func TestPruningGoesOnPastAFolderAndAPayloadThatIsntJSON(t *testing.T) {
	ctx := context.Background()
	s, path, thread, images := imageStore(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO effects (thread, kind, payload, state) VALUES (?, 'remote.send', ?, 'pending')`, thread[:], []byte("notjson")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.MkdirAll(filepath.Join(images, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(images, "sub", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stray := pngOf(7)
	if err := os.WriteFile(filepath.Join(images, stray.Hash), stray.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sub", stray.Hash} {
		if err := os.Chtimes(filepath.Join(images, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PruneImages(ctx, time.Now())
	if err != nil || n != 1 {
		t.Fatalf("pruned %d (%v), want the stray image gone and no error", n, err)
	}
	if _, err := os.Stat(filepath.Join(images, stray.Hash)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stray image is still there (%v)", err)
	}
}
