package claude_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"glitched/internal/api"
	"glitched/internal/provider"
	"glitched/internal/provider/claude/transcript"
)

// pictures are a PNG's and a JPEG's first bytes, whose base64 has a
// slash and padding in it.
var pictures = []provider.Image{
	{Type: "image/png", Data: []byte("\x89PNG\r\n\x1a\n\xfb\xff")},
	{Type: "image/jpeg", Data: []byte("\xff\xd8\xff\xe0\x00\x10JFIF")},
}

const (
	png64  = `{"source":{"data":"iVBORw0KGgr7/w==","media_type":"image/png","type":"base64"},"type":"image"}`
	jpeg64 = `{"source":{"data":"/9j/4AAQSkZJRg==","media_type":"image/jpeg","type":"base64"},"type":"image"}`
)

// steered runs the steer transcript's turn with start and steer, and
// returns the user messages Claude Code got, each uuid as "U".
func steered(t *testing.T, start provider.Start, steer provider.Steer) []string {
	t.Helper()
	replay(t, "steer", "")
	file := filepath.Join(t.TempDir(), "stdin")
	t.Setenv(transcript.EnvStdin, file)
	ag := open(t)
	do := func(a provider.Action) {
		if err := ag.Do(ctx, a); err != nil {
			t.Fatalf("%T: %v", a, err)
		}
	}
	do(start)
	do(steer)
	for {
		e := within(t, turnWait, "the turn", func() provider.Event { e, _ := ag.Next(ctx); return e })
		if _, ok := e.(provider.TurnEnded); ok {
			break
		}
		if e == nil {
			t.Fatal("the run ended before its turn did")
		}
	}
	ag.Close(ctx)
	uuid := regexp.MustCompile(`"uuid":"[^"]*"`)
	var users []string
	data, _ := os.ReadFile(file)
	for _, l := range bytes.Split(data, []byte("\n")) {
		if kind(l) == "user" {
			users = append(users, string(uuid.ReplaceAll(l, []byte(`"uuid":"U"`))))
		}
	}
	return users
}

// With no images, Claude Code gets each message's text as the string it
// always has, byte for byte.
func TestAMessageWithoutImagesGoesAsAString(t *testing.T) {
	got := steered(t, provider.Start{Text: "Run ./slow.sh with the Bash tool. Then tell me what it printed."},
		provider.Steer{Text: "Also, after that, say the word BANANA."})
	want := []string{
		`{"message":{"content":"Run ./slow.sh with the Bash tool. Then tell me what it printed.","role":"user"},"parent_tool_use_id":null,"session_id":"","type":"user","uuid":"U"}`,
		`{"message":{"content":"Also, after that, say the word BANANA.","role":"user"},"parent_tool_use_id":null,"session_id":"","type":"user","uuid":"U"}`,
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Claude Code got\n%q\nwant\n%q", got, want)
	}
}

// A message's images go to Claude Code as base64 image blocks, in order,
// ahead of its text, on the turn's prompt and on a steer.
func TestAMessagesImagesGoAheadOfItsText(t *testing.T) {
	got := steered(t, provider.Start{Text: "Run ./slow.sh with the Bash tool. Then tell me what it printed.", Images: pictures},
		provider.Steer{Text: "Also, after that, say the word BANANA.", Images: pictures[1:]})
	want := []string{
		`{"message":{"content":[` + png64 + `,` + jpeg64 + `,{"text":"Run ./slow.sh with the Bash tool. Then tell me what it printed.","type":"text"}],"role":"user"},"parent_tool_use_id":null,"session_id":"","type":"user","uuid":"U"}`,
		`{"message":{"content":[` + jpeg64 + `,{"text":"Also, after that, say the word BANANA.","type":"text"}],"role":"user"},"parent_tool_use_id":null,"session_id":"","type":"user","uuid":"U"}`,
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Claude Code got\n%q\nwant\n%q", got, want)
	}
}

// A message of images alone goes as their blocks alone, with no empty
// text block after them.
func TestAMessageOfImagesAloneHasNoTextBlock(t *testing.T) {
	got := steered(t, provider.Start{Images: pictures}, provider.Steer{Images: pictures[1:]})
	want := []string{
		`{"message":{"content":[` + png64 + `,` + jpeg64 + `],"role":"user"},"parent_tool_use_id":null,"session_id":"","type":"user","uuid":"U"}`,
		`{"message":{"content":[` + jpeg64 + `],"role":"user"},"parent_tool_use_id":null,"session_id":"","type":"user","uuid":"U"}`,
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Claude Code got\n%q\nwant\n%q", got, want)
	}
}

// The largest image an engine takes is, in base64, within the 5 MiB the
// Messages API takes of one image's base64, which Claude Code checks.
func TestTheLargestImageIsWithinTheAPIsLimit(t *testing.T) {
	data := make([]byte, api.MaxImageBytes)
	copy(data, pictures[0].Data)
	got := steered(t, provider.Start{Text: "look", Images: []provider.Image{{Type: "image/png", Data: data}}},
		provider.Steer{Text: "Also, after that, say the word BANANA."})
	var m struct {
		Message struct {
			Content []struct {
				Source struct{ Data string }
			}
		}
	}
	if len(got) == 0 || json.Unmarshal([]byte(got[0]), &m) != nil || len(m.Message.Content) != 2 {
		t.Fatalf("Claude Code got %.200q", got)
	}
	sent := m.Message.Content[0].Source.Data
	if b, _ := base64.StdEncoding.DecodeString(sent); !bytes.Equal(b, data) {
		t.Fatal("the image's base64 isn't its bytes")
	}
	if len(sent) > 5<<20 {
		t.Fatalf("the largest image is %d bytes of base64, over the API's %d", len(sent), 5<<20)
	}
}
