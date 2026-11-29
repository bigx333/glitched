package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"

	"glitched/internal/provider"
)

// pictures are a PNG's and a JPEG's first bytes, whose base64 has a
// slash and padding in it.
var pictures = []provider.Image{
	{Type: "image/png", Data: []byte("\x89PNG\r\n\x1a\n\xfb\xff")},
	{Type: "image/jpeg", Data: []byte("\xff\xd8\xff\xe0\x00\x10JFIF")},
}

// imagePrompted runs a turn of scenario with start, and returns the
// session/prompt line the agent got on its stdin, the session's id as
// "S" and the request's id as 0, and the prompt as the agent read it.
func imagePrompted(t *testing.T, scenario string, start provider.Start) (string, acpsdk.PromptRequest) {
	t.Helper()
	return promptedIn(t, scenario, spec(t), start)
}

// promptedIn is imagePrompted, of a run of s.
func promptedIn(t *testing.T, scenario string, s provider.SessionSpec, start provider.Start) (string, acpsdk.PromptRequest) {
	t.Helper()
	a, log := fake(t, scenario)
	var mu sync.Mutex
	var prompts []string
	s.Tap = func(_ provider.Protocol, pipe provider.Pipe, line []byte, _ int) {
		if pipe == provider.Stdin && strings.Contains(string(line), `"method":"session/prompt"`) {
			mu.Lock()
			prompts = append(prompts, string(line))
			mu.Unlock()
		}
	}
	g := open(t, a, s)
	do(t, g, start)
	turn(t, g)
	closeRun(t, g)
	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 1 {
		t.Fatalf("%d session/prompt", len(prompts))
	}
	var took acpsdk.PromptRequest
	if got := find(t, wire(t, log), "session/prompt"); len(got) == 1 {
		json.Unmarshal(got[0].Params, &took)
	}
	got := regexp.MustCompile(`"sessionId":"[^"]*"`).ReplaceAllString(prompts[0], `"sessionId":"S"`)
	return regexp.MustCompile(`"id":\d+`).ReplaceAllString(got, `"id":0`), took
}

const briefed = `{"text":"\u003cinstructions\u003e\nUse delegate_task.\n\u003c/instructions\u003e\n\nSay hi.","type":"text"}`

// With no images, the prompt is its text alone, byte for byte as it
// always was.
func TestAPromptWithoutImagesIsItsText(t *testing.T) {
	got, _ := imagePrompted(t, "hi", provider.Start{Text: "Say hi."})
	if want := `{"jsonrpc":"2.0","id":0,"method":"session/prompt","params":{"prompt":[` + briefed + `],"sessionId":"S"}}`; got != want {
		t.Fatalf("session/prompt\n%s\nwant\n%s", got, want)
	}
}

// An agent that takes images gets a message's images after its text, as
// base64 image blocks, in order.
func TestAnAgentThatTakesImagesGetsThemAfterTheText(t *testing.T) {
	got, took := imagePrompted(t, "images", provider.Start{Text: "Say hi.", Images: pictures})
	want := `{"jsonrpc":"2.0","id":0,"method":"session/prompt","params":{"prompt":[` + briefed +
		`,{"data":"iVBORw0KGgr7/w==","mimeType":"image/png","type":"image"},{"data":"/9j/4AAQSkZJRg==","mimeType":"image/jpeg","type":"image"}],"sessionId":"S"}}`
	if got != want {
		t.Fatalf("session/prompt\n%s\nwant\n%s", got, want)
	}
	var read []string
	for _, b := range took.Prompt[1:] {
		if b.Image != nil {
			data, _ := base64.StdEncoding.DecodeString(b.Image.Data)
			read = append(read, b.Image.MimeType+" "+string(data))
		}
	}
	if want := []string{"image/png " + string(pictures[0].Data), "image/jpeg " + string(pictures[1].Data)}; !slices.Equal(read, want) {
		t.Fatalf("the agent read images %q, want %q", read, want)
	}
}

// An agent that doesn't say it takes images is never sent the message:
// the turn fails, saying so.
func TestAnAgentThatTakesNoImagesFailsTheTurn(t *testing.T) {
	a, log := fake(t, "hi")
	g := open(t, a, spec(t))
	err := g.Do(context.Background(), provider.Start{Text: "Say hi.", Images: pictures})
	if err == nil || err.Error() != "Antigravity doesn't take images" {
		t.Fatalf("start: %v", err)
	}
	closeRun(t, g)
	if got := find(t, wire(t, log), "session/prompt"); len(got) != 0 {
		t.Fatalf("the agent got %d prompts", len(got))
	}
}

const (
	png64  = `{"data":"iVBORw0KGgr7/w==","mimeType":"image/png","type":"image"}`
	jpeg64 = `{"data":"/9j/4AAQSkZJRg==","mimeType":"image/jpeg","type":"image"}`
)

// A prompt of images alone is their blocks alone, with no empty text
// block, where nothing goes in front of it.
func TestAPromptOfImagesAloneHasNoTextBlock(t *testing.T) {
	s := spec(t)
	s.MCP[0].Instructions = ""
	got, _ := promptedIn(t, "images", s, provider.Start{Images: pictures})
	if want := `{"jsonrpc":"2.0","id":0,"method":"session/prompt","params":{"prompt":[` + png64 + `,` + jpeg64 + `],"sessionId":"S"}}`; got != want {
		t.Fatalf("session/prompt\n%s\nwant\n%s", got, want)
	}
}

// The session's first prompt of images alone keeps its text block, which
// holds what goes in front of the user's words.
func TestAFirstPromptOfImagesAloneKeepsItsBriefing(t *testing.T) {
	got, _ := imagePrompted(t, "images", provider.Start{Images: pictures})
	brief := `{"text":"\u003cinstructions\u003e\nUse delegate_task.\n\u003c/instructions\u003e\n\n","type":"text"}`
	if want := `{"jsonrpc":"2.0","id":0,"method":"session/prompt","params":{"prompt":[` + brief + `,` + png64 + `,` + jpeg64 + `],"sessionId":"S"}}`; got != want {
		t.Fatalf("session/prompt\n%s\nwant\n%s", got, want)
	}
}

// A steer's images go after its text in the prompt that follows the
// cancel, on the same session.
func TestASteerWithImagesSendsThemInTheNextPrompt(t *testing.T) {
	a, log := fake(t, "steer-images")
	g := open(t, a, spec(t))
	do(t, g, provider.Start{Text: "Work. [hold]"})
	upTo(t, g, saying("Working."))
	do(t, g, provider.Steer{Text: "Use tabs.", Images: pictures})
	turn(t, g)
	quiet(t, g)
	closeRun(t, g)
	prompts := find(t, wire(t, log), "session/prompt")
	if len(prompts) != 2 {
		t.Fatalf("%d session/prompt; want the turn's and the steer's", len(prompts))
	}
	var p acpsdk.PromptRequest
	if err := json.Unmarshal(prompts[1].Params, &p); err != nil {
		t.Fatal(err)
	}
	var read []string
	for _, b := range p.Prompt {
		switch {
		case b.Text != nil:
			read = append(read, b.Text.Text)
		case b.Image != nil:
			data, _ := base64.StdEncoding.DecodeString(b.Image.Data)
			read = append(read, b.Image.MimeType+" "+string(data))
		}
	}
	if want := []string{"Use tabs.", "image/png " + string(pictures[0].Data), "image/jpeg " + string(pictures[1].Data)}; !slices.Equal(read, want) {
		t.Fatalf("the steer's prompt read %q, want %q", read, want)
	}
}

// An agent that takes no images refuses a steer with some before the
// turn is cancelled: the turn runs on, and the agent hears nothing.
func TestAnAgentThatTakesNoImagesRefusesTheSteer(t *testing.T) {
	a, log := fake(t, "steer")
	g := open(t, a, spec(t))
	do(t, g, provider.Start{Text: "Work. [hold]"})
	upTo(t, g, saying("Working."))
	if err := g.Do(context.Background(), provider.Steer{Text: "Use tabs.", Images: pictures}); err == nil || err.Error() != "Antigravity doesn't take images" {
		t.Fatalf("steer: %v", err)
	}
	if got := find(t, wire(t, log), "session/cancel"); len(got) != 0 {
		t.Fatalf("the agent got %d cancels; want the turn left running", len(got))
	}
	closeRun(t, g)
}
