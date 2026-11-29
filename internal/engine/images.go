package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"glitched/internal/api"
)

// CheckImage checks what im says of itself, bytes aside: a hash that is
// sha256 hex, so a name the store can keep it under, a type the agents
// read, a size within api.MaxImageBytes, a name of at most 255 bytes on
// one line, and no negative width or height.
func CheckImage(im api.Image) error {
	if !ImageHash(im.Hash) {
		return rejected("an image's hash isn't a sha256 in lowercase hex")
	}
	if !slices.Contains(api.ImageTypes, im.Type) {
		return rejected(fmt.Sprintf("an image of type %q isn't one the agents read", im.Type))
	}
	if im.Size <= 0 {
		return rejected("an image is empty")
	}
	if im.Size > api.MaxImageBytes {
		return rejected(fmt.Sprintf("an image is over %s MB", strconv.FormatFloat(float64(api.MaxImageBytes)/(1<<20), 'f', 2, 64)))
	}
	if len(im.Name) > 255 || im.W < 0 || im.H < 0 {
		return rejected("an image's name is over 255 bytes, or its size in pixels is negative")
	}
	if strings.ContainsFunc(im.Name, unicode.IsControl) {
		return rejected("an image's name has a control character in it")
	}
	return nil
}

// CheckMessageImages checks a message's n images of size bytes together:
// as many as a turn takes, of at most api.MaxMessageImageBytes, so the
// command that carries their bytes fits the transport.
func CheckMessageImages(n int, size int64) error {
	if n > api.MaxTurnImages {
		return rejected(fmt.Sprintf("a message takes at most %d images", api.MaxTurnImages))
	}
	if size > api.MaxMessageImageBytes {
		return rejected(fmt.Sprintf("a message's images can't pass %d MB together", api.MaxMessageImageBytes>>20))
	}
	return nil
}

// ImageHash is whether h is a sha256 in lowercase hex.
func ImageHash(h string) bool {
	if len(h) != 64 {
		return false
	}
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// checkImages checks the images of a message, which the store took the
// bytes of: within CheckMessageImages, each a ref.
func checkImages(list []api.Image) error {
	var size int64
	for _, im := range list {
		size += im.Size
	}
	if err := CheckMessageImages(len(list), size); err != nil {
		return err
	}
	for _, im := range list {
		if err := CheckImage(im); err != nil {
			return err
		}
		if im.Data != nil {
			return rejected("an image came with its bytes, which the engine keeps apart")
		}
	}
	return nil
}

// checkSend checks a message's text, images and draft: a slash command is
// the agent's to run, and takes no images, and a draft goes on the log
// and in the command, within api.MaxDraftBytes.
func checkSend(text string, images []api.Image, draft *api.Draft) error {
	if err := checkImages(images); err != nil {
		return err
	}
	if cmd := api.SlashCommand(text); cmd != "" && len(images) > 0 {
		return rejected("images can't go with " + cmd)
	}
	if draft != nil {
		if b, err := json.Marshal(draft); err != nil || len(b) > api.MaxDraftBytes {
			return rejected("a draft this long can't be kept; send it as text")
		}
	}
	return nil
}
