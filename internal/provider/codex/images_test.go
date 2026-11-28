package codex

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"glitched/internal/provider"
)

// pictures are a PNG's and a JPEG's first bytes, whose base64 has a
// slash and padding in it.
var pictures = []provider.Image{
	{Type: "image/png", Data: []byte("\x89PNG\r\n\x1a\n\xfb\xff")},
	{Type: "image/jpeg", Data: []byte("\xff\xd8\xff\xe0\x00\x10JFIF")},
}

const (
	pngURL  = "data:image/png;base64,iVBORw0KGgr7/w=="
	jpegURL = "data:image/jpeg;base64,/9j/4AAQSkZJRg=="
)

// steered runs a turn of the steer scenario with start and steer, and
// returns the params of its turn/start and turn/steer, the thread's id as
// "T", and the image urls the fake read from them.
func steered(t *testing.T, start provider.Start, steer provider.Steer) (string, string, []string) {
	t.Helper()
	a, log := fake(t, "steer")
	g := open(t, a, spec(t))
	do(t, g, start)
	until[provider.TextDelta](t, g)
	do(t, g, steer)
	turn(t, g)
	closeRun(t, g)
	thread := regexp.MustCompile(`"threadId":"[^"]*"`)
	one := func(method string) string {
		got := sent(t, log, method)
		if len(got) != 1 {
			t.Fatalf("%d %s", len(got), method)
		}
		return thread.ReplaceAllString(string(got[0]), `"threadId":"T"`)
	}
	var urls []string
	for _, p := range sent(t, log, "image") {
		var url string
		json.Unmarshal(p, &url)
		urls = append(urls, url)
	}
	return one("turn/start"), one("turn/steer"), urls
}

// With no images, turn/start and turn/steer carry the text alone, byte
// for byte as they always have.
func TestAMessageWithoutImagesGoesAsText(t *testing.T) {
	start, steer, urls := steered(t, provider.Start{Text: "go"}, provider.Steer{Text: "and more"})
	if want := `{"approvalPolicy":"on-request","approvalsReviewer":"user","effort":"low","input":[{"text":"go","type":"text"}],"model":"gpt-6-luna","sandboxPolicy":{"networkAccess":false,"type":"readOnly"},"serviceTier":null,"summary":"auto","threadId":"T"}`; start != want {
		t.Errorf("turn/start\n%s\nwant\n%s", start, want)
	}
	if want := `{"expectedTurnId":"turn-1","input":[{"text":"and more","type":"text"}],"threadId":"T"}`; steer != want {
		t.Errorf("turn/steer\n%s\nwant\n%s", steer, want)
	}
	if len(urls) != 0 {
		t.Errorf("Codex got images %q", urls)
	}
}

// A message's images go after its text as image inputs, each a data url
// of its base64, in order, on turn/start and on turn/steer.
func TestAMessagesImagesGoAsDataURLs(t *testing.T) {
	start, steer, urls := steered(t, provider.Start{Text: "go", Images: pictures}, provider.Steer{Text: "and more", Images: pictures[1:]})
	if want := `{"approvalPolicy":"on-request","approvalsReviewer":"user","effort":"low","input":[{"text":"go","type":"text"},{"type":"image","url":"` + pngURL + `"},{"type":"image","url":"` + jpegURL + `"}],"model":"gpt-6-luna","sandboxPolicy":{"networkAccess":false,"type":"readOnly"},"serviceTier":null,"summary":"auto","threadId":"T"}`; start != want {
		t.Errorf("turn/start\n%s\nwant\n%s", start, want)
	}
	if want := `{"expectedTurnId":"turn-1","input":[{"text":"and more","type":"text"},{"type":"image","url":"` + jpegURL + `"}],"threadId":"T"}`; steer != want {
		t.Errorf("turn/steer\n%s\nwant\n%s", steer, want)
	}
	if want := []string{pngURL, jpegURL, jpegURL}; !slices.Equal(urls, want) {
		t.Errorf("Codex read images %q, want %q", urls, want)
	}
}

// A message of images alone goes as its image inputs alone, with no
// empty text item.
func TestAMessageOfImagesAloneHasNoTextItem(t *testing.T) {
	start, steer, _ := steered(t, provider.Start{Images: pictures}, provider.Steer{Images: pictures[1:]})
	if want := `{"approvalPolicy":"on-request","approvalsReviewer":"user","effort":"low","input":[{"type":"image","url":"` + pngURL + `"},{"type":"image","url":"` + jpegURL + `"}],"model":"gpt-6-luna","sandboxPolicy":{"networkAccess":false,"type":"readOnly"},"serviceTier":null,"summary":"auto","threadId":"T"}`; start != want {
		t.Errorf("turn/start\n%s\nwant\n%s", start, want)
	}
	if want := `{"expectedTurnId":"turn-1","input":[{"type":"image","url":"` + jpegURL + `"}],"threadId":"T"}`; steer != want {
		t.Errorf("turn/steer\n%s\nwant\n%s", steer, want)
	}
}

// A message of no text and no images still goes as its one text item, as
// it always has.
func TestAnEmptyMessageKeepsItsTextItem(t *testing.T) {
	if b, _ := json.Marshal(input("", nil)); string(b) != `[{"text":"","type":"text"}]` {
		t.Fatalf("input %s", b)
	}
}
