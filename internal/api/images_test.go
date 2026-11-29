package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// A message without images or a draft has the wire form it had before
// either: the receipts of commands sent then hash the same.
func TestAMessageWithoutImagesKeepsItsWireForm(t *testing.T) {
	id := ID{1, 2, 3}
	for _, tc := range []struct {
		v    any
		wire string
	}{
		{MessageDispatch{Text: "hi", Mode: AfterActive}, `{"text":"hi","mode":1}`},
		{QueueEdit{Message: id, Text: "new"}, `{"message":"01081G00000000000000000000","text":"new"}`},
		{MessageQueued{Message: id, Text: "hi", Mode: AfterActive, Pos: 2}, `{"message":"01081G00000000000000000000","text":"hi","mode":1,"pos":2}`},
		{MessageEdited{Message: id, Text: "new"}, `{"message":"01081G00000000000000000000","text":"new"}`},
		{Environment{ID: id, Name: "m", Protocol: 23, Log: id}, `{"id":"01081G00000000000000000000","name":"m","protocol":23,"log":"01081G00000000000000000000"}`},
		{Command{ID: id, Target: id, Body: MessageDispatch{Text: "hi", Mode: StartNow}}, `{"id":"01081G00000000000000000000","target":"01081G00000000000000000000","type":"message.dispatch","body":{"text":"hi","mode":0}}`},
	} {
		b, err := json.Marshal(tc.v)
		if err != nil || string(b) != tc.wire {
			t.Errorf("%T marshals %s (%v), want %s", tc.v, b, err, tc.wire)
		}
	}
}

// Images and a draft go through the wire and back; an image's bytes go
// only while it has them, and an edit tells keeping its images, nil, from
// taking them all out, an empty list.
func TestImagesAndADraftRoundTrip(t *testing.T) {
	png := Image{Hash: strings.Repeat("ab", 32), Type: "image/png", Name: "shot.png", Size: 4, W: 2, H: 1, Data: []byte{1, 2, 3, 4}}
	draft := &Draft{Words: "look", Code: []DraftPiece{{Code: true, Tag: "go", Text: "x := 1"}},
		Attachments: []DraftAttachment{{Name: "a.go", Detail: "src", Path: "/p/a.go"}, {Name: "shot.png", Image: png.Hash}, {Text: "quoted", Quote: true}}}
	none := []Image{}
	for _, body := range []Intent{
		MessageDispatch{Text: "look", Mode: AfterActive, Images: []Image{png, png.Ref()}, Draft: draft},
		QueueEdit{Message: NewID(), Text: "look", Images: &[]Image{png}, Draft: draft},
		QueueEdit{Message: NewID(), Text: "look", Images: &none},
		QueueEdit{Message: NewID(), Text: "look"},
	} {
		in := Command{ID: NewID(), Target: NewID(), Body: body}
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var out Command
		if err := json.Unmarshal(b, &out); err != nil || !reflect.DeepEqual(out.Body, in.Body) {
			t.Fatalf("%s reads as %+v (%v), want %+v", b, out.Body, err, in.Body)
		}
	}
	for _, e := range []EventBody{
		MessageQueued{Message: NewID(), Text: "look", Images: []Image{png.Ref()}, Draft: draft},
		MessageEdited{Message: NewID(), Text: "look", Images: []Image{png.Ref()}, Draft: draft},
	} {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		back := reflect.New(reflect.TypeOf(e))
		if err := json.Unmarshal(b, back.Interface()); err != nil || !reflect.DeepEqual(back.Elem().Interface(), e) {
			t.Fatalf("%s reads as %+v (%v)", b, back.Elem().Interface(), err)
		}
	}
	b, err := json.Marshal(png.Ref())
	if err != nil || strings.Contains(string(b), "data") || png.Data == nil {
		t.Fatalf("a ref marshals %s (%v), want no data and the image's own bytes kept", b, err)
	}
	if b, _ := json.Marshal(QueueEdit{Text: "x", Images: &none}); !strings.Contains(string(b), `"images":[]`) {
		t.Fatalf("an edit taking every image out marshals %s, want an empty images list", b)
	}
}

// A slash command is a slash and a name with no slash in it, which a path
// isn't.
func TestSlashCommand(t *testing.T) {
	for text, want := range map[string]string{
		"/compact":          "/compact",
		"  /review:pr now":  "/review:pr",
		"/status\nmore":     "/status",
		"/usr/bin/env":      "",
		"say /compact":      "",
		"/":                 "",
		"":                  "",
		"/a/b please":       "",
		"\t/model opus 5.5": "/model",
	} {
		if got := SlashCommand(text); got != want {
			t.Errorf("SlashCommand(%q) = %q, want %q", text, got, want)
		}
	}
}

// A message with the most image bytes it may have, at the cap of each,
// and the longest draft, still fits in one transport message: 64 MiB, internal/transport's
// maxMessage, which this package can't import.
func TestTheLargestMessageFitsTheTransport(t *testing.T) {
	const transportMax = 64 << 20
	var imgs []Image
	for left := int64(MaxMessageImageBytes); left > 0; left -= MaxImageBytes {
		size := min(left, MaxImageBytes)
		imgs = append(imgs, Image{Hash: strings.Repeat("ab", 32), Type: "image/png", Name: strings.Repeat("n", 255), Size: size, Data: make([]byte, size)})
	}
	text := strings.Repeat("words ", 1<<20)
	draft := &Draft{Words: strings.Repeat("w", MaxDraftBytes-len(`{"words":""}`))}
	if b, _ := json.Marshal(draft); len(b) != MaxDraftBytes {
		t.Fatalf("the draft marshals to %d bytes, want %d", len(b), MaxDraftBytes)
	}
	b, err := json.Marshal(Command{ID: NewID(), Target: NewID(), Body: MessageDispatch{Text: text, Mode: AfterActive, Images: imgs, Draft: draft}})
	t.Logf("the largest message marshals to %d bytes, of %d", len(b), transportMax)
	if err != nil || len(b) >= transportMax {
		t.Fatalf("the largest message marshals to %d bytes (%v), want under %d", len(b), err, transportMax)
	}
}

// A message's images have their whole room with short text, less with
// long, and none with text that fills the request; text's room is never
// less than it marshals to.
func TestImageRoomLeavesRoomForText(t *testing.T) {
	if got := ImageRoom("hi"); got != MaxMessageImageBytes {
		t.Fatalf("room with short text is %d; want %d", got, MaxMessageImageBytes)
	}
	if got := ImageRoom(strings.Repeat("a", 30<<20)); got >= MaxMessageImageBytes || got <= 0 {
		t.Fatalf("room with 30 MB of text is %d; want less than %d, more than none", got, MaxMessageImageBytes)
	}
	if got := ImageRoom(strings.Repeat("a", MaxRequestBytes)); got != 0 {
		t.Fatalf("room with text that fills a request is %d; want 0", got)
	}
	for _, s := range []string{"", "plain", "<a href=\"x\">&</a>\n\t\x01", "héllo   世界", "bad \xff\xfe"} {
		b, _ := json.Marshal(s)
		if jsonLen(s) < len(b) {
			t.Errorf("jsonLen(%q) = %d; it marshals to %d", s, jsonLen(s), len(b))
		}
	}
}
