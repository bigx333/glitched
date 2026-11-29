package api

import (
	"bytes"
	"regexp"
	"strings"
	"time"
)

// Image is a picture a message gives the agent, named by the sha256 of
// its bytes. Data rides only on the way in, in a dispatch or an edit: the
// engine keeps the bytes by hash and strips them before it decides, so its
// log, queue and outbox hold refs.
type Image struct {
	Hash string `json:"hash"` // lowercase hex sha256 of the bytes
	Type string `json:"type"` // image/png, image/jpeg, image/gif or image/webp
	Name string `json:"name,omitempty"`
	Size int64  `json:"size"`
	W    int    `json:"w,omitempty"`
	H    int    `json:"h,omitempty"`
	Data []byte `json:"data,omitempty"`
}

const (
	// MaxImageBytes is the most bytes one image may have: just under
	// 3.75 MiB, whose base64 stays under the 5 MiB the Messages API takes
	// of one image, as Claude Code checks before it sends one.
	MaxImageBytes = 3_932_157 // base64: 5,242,876 bytes, under 5 MiB
	// MaxTurnImages is the most images one message, and one turn, takes.
	MaxTurnImages = 20
	// MaxMessageImageBytes is the most bytes one message's images have
	// together, less as its text is long (ImageRoom).
	MaxMessageImageBytes = 40 << 20
	// MaxDraftBytes is the most a message's draft may marshal to.
	MaxDraftBytes = 1 << 20
	// MaxRequestBytes is the most one request to an engine may be, as
	// the transport takes it.
	MaxRequestBytes = 64 << 20
)

// ImageRoom is how many bytes of images a message saying text may carry:
// MaxMessageImageBytes, or less, so its command, the images in base64 and
// text as JSON, with its draft and a MiB to spare, is within
// MaxRequestBytes.
func ImageRoom(text string) int64 {
	room := (MaxRequestBytes - MaxDraftBytes - 1<<20 - int64(jsonLen(text))) * 3 / 4
	return max(0, min(MaxMessageImageBytes, room))
}

// jsonLen is the most bytes text may marshal to as a JSON string, each
// byte escaped as encoding/json escapes it at worst.
func jsonLen(text string) int {
	n := 2
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\n' || c == '\r' || c == '\t' || c == '"' || c == '\\':
			n += 2
		case c < 0x20 || c == '<' || c == '>' || c == '&':
			n += 6
		case c >= 0x80: // a bad byte is \ufffd; U+2028 and U+2029 escaped
			n += 3
		default:
			n++
		}
	}
	return n
}

// ImageTypes are the types an image may be: what the agents read.
var ImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// ImageBytes is an image an engine keeps, as a client reads it back.
type ImageBytes struct {
	Type string `json:"type"`
	Data []byte `json:"data"`
}

// CarriedImageBytes is how many bytes of images body carries itself: a
// dispatch's or an edit's, refs aside.
func CarriedImageBytes(body Intent) int {
	var list []Image
	switch b := body.(type) {
	case MessageDispatch:
		list = b.Images
	case QueueEdit:
		if b.Images != nil {
			list = *b.Images
		}
	}
	n := 0
	for _, im := range list {
		n += len(im.Data)
	}
	return n
}

// SubmitDeadline is how long a submit of body may take: base, and a
// second more for each 256 KiB of image bytes it carries, or part of one,
// which the engine hashes and writes before it commits.
func SubmitDeadline(base time.Duration, body Intent) time.Duration {
	const chunk = 256 << 10
	return base + time.Duration((CarriedImageBytes(body)+chunk-1)/chunk)*time.Second
}

// Ref is im without its bytes.
func (im Image) Ref() Image {
	im.Data = nil
	return im
}

func (im Image) Equal(o Image) bool {
	return im.Hash == o.Hash && im.Type == o.Type && im.Name == o.Name && im.Size == o.Size &&
		im.W == o.W && im.H == o.H && bytes.Equal(im.Data, o.Data)
}

// Draft is the composer's pieces a message was made from, which only
// GUIs read: the agent gets the message's text. The engine keeps none; it
// gives a dispatch's or an edit's draft to the event it records.
type Draft struct {
	Words       string            `json:"words,omitempty"`
	Code        []DraftPiece      `json:"code,omitempty"`
	Attachments []DraftAttachment `json:"attachments,omitempty"`
}

// DraftPiece is a run of the composer's text: words, or with Code a code
// block in the language Tag.
type DraftPiece struct {
	Code bool   `json:"code,omitempty"`
	Tag  string `json:"tag,omitempty"`
	Text string `json:"text,omitempty"`
}

// DraftAttachment is a chip of the composer's: a file by Path on the
// machine the message was sent on, pasted Text, a Quote, or an Image, by
// its hash.
type DraftAttachment struct {
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
	Path   string `json:"path,omitempty"`
	Text   string `json:"text,omitempty"`
	Quote  bool   `json:"quote,omitempty"`
	Image  string `json:"image,omitempty"`
}

// slashWord is a slash command's first word: a slash, then a name with no
// slash in it, as /status or /review:pr, not a path.
var slashWord = regexp.MustCompile(`^/[^/\s]+(\s|$)`)

// SlashCommand is the command text is, as /compact, when it is one of the
// agent's, and "" when it is words.
func SlashCommand(text string) string {
	return strings.TrimSpace(slashWord.FindString(strings.TrimSpace(text)))
}
