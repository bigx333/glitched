package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched/internal/api"
	"glitched/internal/client"
	"glitched/internal/plugins"
	"glitched/internal/plugins/widget"
)

// The queue over the composer lists the messages of yours that wait their
// turn, first first, the order they go in: each a row with what can be
// done with it, Send now, Edit, Move up, Move down and Remove, as T3 Code
// and Zeron give a queued row: icons but for Send now, which keeps its
// label while the messages have room for it. A row is a copy of
// composer.queue, which the built-in Queue draws from its natives.
// Glitched keeps the queue's card, its order and where it sits.

// waiting is the messages of the user's that wait their turn in t, in the
// order they take it: queued, or held by a stop or as a Defer. One on its
// way into the run waits no more.
func waiting(t thread) []*client.UserEntry {
	if t.Transcript == nil {
		return nil
	}
	var q []*client.UserEntry
	for _, u := range t.Transcript.Queue {
		if waits(u) {
			q = append(q, u)
		}
	}
	return q
}

// queueRow is the context of composer.queue: which message a copy is,
// where it is in the queue of count, whether a stop or a Defer holds it,
// and whether it's being edited. Never what it says.
type queueRow struct {
	Key     string `json:"key"`
	Index   int    `json:"index"`
	Count   int    `json:"count"`
	Held    bool   `json:"held,omitempty"`
	Editing bool   `json:"editing,omitempty"`
}

// queueRowNode is the built-in Queue's drawing of the row r, as its
// main.ts draws it: the message, then its actions.
func queueRowNode(queueRow) *widget.Node {
	return &widget.Node{Type: "row", Gap: queueActionGap, Align: "center", Grow: true, Children: []*widget.Node{
		{Type: "native", ID: "text", Name: "queue.text", Grow: true},
		{Type: "native", ID: "steer", Name: "queue.steer"},
		{Type: "native", ID: "edit", Name: "queue.edit"},
		{Type: "native", ID: "up", Name: "queue.up"},
		{Type: "native", ID: "down", Name: "queue.down"},
		{Type: "native", ID: "remove", Name: "queue.remove"},
	}}
}

// canSteer is whether Send now has somewhere to send to: the agent's turn,
// which takes a message while it starts, runs or waits on the user, or
// the thread's next turn while none runs.
func canSteer(v api.Thread) bool {
	if !v.Live() {
		return v.Disposition.State != api.Settled
	}
	return (!v.Silent() || v.Turn != nil && v.Turn.Dismissed) && (v.Run == api.RunStarting || v.Run == api.RunRunning || v.Run == api.RunWaiting)
}

// queueGap is the room between the queue and the composer card under it;
// queueMaxH the most it grows to, its rows scrolling past it.
const (
	queueGap  = 8
	queueMaxH = 168
)

// The queue's border and padding, a row's padding at its sides, the gap
// between a row's state and its message, and between its actions, the
// size of its messages' text, and an action's width as its icon alone.
const (
	queueBorder    = 1
	queuePad       = 4
	queueRowPadL   = 10
	queueRowPadR   = 2
	queueTextGap   = 8
	queueActionGap = 2
	queueTextSize  = 12
	queueIconW     = 2*actionPadX + actionSize
)

// queueRoom is the room the queue takes over t's composer, as high as its
// card is in this frame, growing or folding, for the timeline to leave
// under its end; a thread whose queue isn't shown, as one the chat
// leaves, as its card was last laid out.
func (a *app) queueRoom(t thread) float32 {
	if queueKey(t) != a.queueFor {
		if len(waiting(t)) == 0 {
			return 0
		}
		return a.queueH + queueGap
	}
	if !a.queueShowing(t) {
		return 0
	}
	return a.queueH + queueGap
}

// The queue's card grows up out of the composer as messages come in, its
// edge moving, its bottom on the composer, and folds back down as they
// go; a row fades in where it settles, there to click from its first
// frame, and one that went fades out where it was. Shown on another
// thread, at first, as the window is resized, with less motion asked for,
// or moved by the keyboard, it's there at once, as it settles.

// queueMotion is how the card grows and folds, and its rows fade.
var queueMotion = ui.Animation{Duration: 200 * time.Millisecond, Ease: easeOut}

// queueGhosts is the most rows that went the queue fades out at once:
// more go at once.
const queueGhosts = 3

// queueRowGuess is a row's height before one was laid out.
const queueRowGuess = 28

// queueShownRow is a row of the queue as drawn: a message that waits, or
// one that went, fading where it was.
type queueShownRow struct {
	u     *client.UserEntry
	ghost bool
}

// queueKey names t's queue, its card and its motion.
func queueKey(t thread) string { return fmt.Sprintf("%p/%s", t.env, composerKey(t)) }

// queueShowing is whether t's queue's card shows in this frame, holding
// messages or folding.
func (a *app) queueShowing(t thread) bool {
	return queueKey(t) == a.queueFor && (a.queueH > 0.5 || len(waiting(t)) > 0)
}

// queueMorph moves t's queue on host for the frame: the rows it draws,
// how far in each is, and how high its card is, from the rows' heights
// as last laid out.
func (a *app) queueMorph(host ui.Element, t thread) {
	key, q := queueKey(t), waiting(t)
	instant := key != a.queueFor || a.chatWidth != a.queueAtW
	a.queueFor, a.queueAtW = key, a.chatWidth
	live := map[api.ID]bool{}
	for _, u := range q {
		live[u.Message] = true
	}
	was := map[api.ID]bool{}
	for _, r := range a.queueShown {
		was[r.u.Message] = !r.ghost
	}
	fade := map[api.ID]float32{}
	heights := map[api.ID]float32{}
	shown := make([]queueShownRow, 0, len(q))
	var target float32
	for i, u := range q {
		k := "queue-row:" + u.Message.String()
		if !was[u.Message] {
			from := float32(0)
			if instant {
				from = 1
			}
			host.Jump(k, from)
		}
		fade[u.Message] = host.AnimateTo(k, 1, queueMotion)
		shown = append(shown, queueShownRow{u: u})
		h, ok := a.queueRowHs[u.Message]
		if !ok {
			h = cmp.Or(a.queueRowH, queueRowGuess)
		}
		heights[u.Message] = h
		target += h
		if i > 0 {
			target += 2
		}
	}
	if !instant {
		type ghost struct {
			at int
			r  queueShownRow
		}
		var gs []ghost
		for i, r := range a.queueShown {
			if live[r.u.Message] {
				continue
			}
			op := host.AnimateTo("queue-row:"+r.u.Message.String(), 0, queueMotion)
			if op <= 0.01 {
				continue
			}
			fade[r.u.Message] = op
			gs = append(gs, ghost{i, queueShownRow{u: r.u, ghost: true}})
		}
		if len(gs) > queueGhosts {
			gs = gs[len(gs)-queueGhosts:]
		}
		for _, g := range gs {
			shown = slices.Insert(shown, min(g.at, len(shown)), g.r)
		}
	}
	a.queueShown, a.queueFade, a.queueRowHs = shown, fade, heights
	if len(q) > 0 {
		target = 2*(queueBorder+queuePad) + min(queueMaxH, target)
	}
	a.queueTarget = target
	if hk := "queue-h:" + key; instant {
		a.queueH = host.Jump(hk, target)
	} else {
		a.queueH = host.AnimateTo(hk, target, queueMotion)
	}
}

// queueStrip draws the messages that wait their turn in t over the
// composer, and those that went, fading, in the card as high as it is in
// this frame, its bottom on the composer.
func (a *app) queueStrip(c *ui.Context, t thread) {
	if !a.queueShowing(t) {
		return
	}
	q := waiting(t)
	ids := make([]api.ID, len(q))
	for i, u := range q {
		ids[i] = u.Message
	}
	moved := !slices.Equal(ids, a.queueOrder)
	a.queueOrder = ids
	stateW := float32(0)
	for _, s := range []string{"Queued", "Held", "Editing"} {
		w, _ := c.MeasureText(0, ui.Span{Text: s, Size: actionSize})
		stateW = max(stateW, w)
	}
	compact := a.queueCompact(c, q, stateW)
	// Keyed by its thread: another thread's rows don't fade in. The rows
	// are laid out as they settle, held to the card's bottom, its edge
	// clipping them.
	box := ui.Column(c).Key("queue:"+a.queueFor).Radius(14).Border(queueBorder, palette.border).Margin(0, 0, queueGap).
		Label("Queued messages").Height(a.queueH).ClipY()
	a.frosted(c, box).Children(func() {
		ui.Column(c).Key("in").Absolute().Left(0).Right(0).Bottom(0).Padding(queuePad).Children(func() {
			ui.Scroll(c).Key("rows").Gap(2).MinHeight(0).MaxHeight(queueMaxH).Children(func() {
				for _, r := range a.queueShown {
					i := slices.Index(q, r.u)
					if r.ghost {
						i = len(q)
					}
					a.queueRow(c, t, q, i, r.u, moved, stateW, compact, r.ghost)
				}
			})
		})
	})
}

// queueRow is the copy of composer.queue for q[i]. With the focus in it,
// it scrolls into view as the queue's order moved; its state, Queued or
// Held, takes stateW, so that the messages line up; compact draws its
// Send now as its icon.
// A row that went, a ghost, fades out where it was, taking no presses.
func (a *app) queueRow(c *ui.Context, t thread, q []*client.UserEntry, i int, u *client.UserEntry, moved bool, stateW float32, compact, ghost bool) {
	editing := a.queueEditing.message == u.Message
	r := queueRow{Key: u.Message.String(), Index: i, Count: len(q), Held: u.State == client.Held, Editing: editing}
	move := func(before api.ID) { a.backend.MoveQueued(t.env, t.id(), u.Message, before) }
	a.pluginComponent(c, "composer.queue", &t, componentCopy{
		key: r.Key,
		box: func() ui.Element {
			e := ui.Row(c).Key(r.Key).AlignItems(ui.Center).Padding(2, queueRowPadR, 2, queueRowPadL).MinWidth(0)
			fade, ok := a.queueFade[u.Message]
			switch {
			case ghost:
				e.Opacity(min(1, fade/disabledOpacity)).Disabled(true).AccessHidden(true)
				return e
			case ok && fade < 1:
				e.Opacity(fade)
			default:
				// As the card grows for a row coming in, the rows there
				// already rise with its edge, where the rows laid out as
				// they settle would be out of sight under it.
				if off := a.queueTarget - a.queueH; off > 0.5 {
					e.Translate(0, off)
				}
			}
			if h := e.Bounds().H; h > 0 {
				a.queueRowHs[u.Message], a.queueRowH = h, h
			}
			if moved && e.FocusWithin() {
				e.ScrollIntoView()
			}
			if a.findOpen && a.findThread == t.id() && a.findQueueSeq != 0 && a.findQueueSeq == u.Seq {
				e.ScrollIntoView()
				a.findQueueSeq = 0
			}
			return e
		},
		context: func(plugins.ThreadRecord) any { return r },
		action: func(n *widget.Node) {
			switch n.Name {
			case "queue.text":
				a.queueText(c, t, u, r, stateW)
			case "queue.steer":
				steer := action
				if compact {
					steer = a.queueIcon
				}
				if steer(c, "steer", icArrowUp, "Send now", !canSteer(t.View)).Clicked() {
					a.backend.SteerQueued(t.env, t.id(), u.Message)
				}
			case "queue.edit":
				if editing {
					if a.queueTextButton(c, "cancel", "Cancel").Clicked() {
						a.cancelQueueEdit()
					}
					break
				}
				edit := a.queueIcon(c, "edit", icPencil, "Edit", false)
				if a.queueRefocus == u.Message {
					edit.Bind(&a.queueEditButton)
					a.queueEditButton.Focus()
					a.queueRefocus = api.ID{}
				}
				if edit.Clicked() {
					a.beginEdit(t, u)
				}
			case "queue.up":
				if i == 0 {
					queueSlot(c, "up", icChevronUp)
				} else if a.queueIcon(c, "up", icChevronUp, "Move up", false).Clicked() {
					move(q[i-1].Message)
				}
			case "queue.down":
				if i == len(q)-1 {
					queueSlot(c, "down", icChevronD)
				} else if a.queueIcon(c, "down", icChevronD, "Move down", false).Clicked() {
					var before api.ID
					if i+2 < len(q) {
						before = q[i+2].Message
					}
					move(before)
				}
			case "queue.remove":
				if a.queueIcon(c, "remove", icX, "Remove", false).Clicked() {
					a.backend.CancelQueued(t.env, t.id(), u.Message)
				}
			}
		},
		absent: func(n *widget.Node) bool {
			return editing && n.Name != "queue.text" && n.Name != "queue.edit"
		},
		builtin: func() *widget.Node { return queueRowNode(r) },
	})
}

// queueText is a queued message as it was made, on a line, after whether
// a stop holds it, or it's being edited in the composer: its words, then
// its chips and images, small, as many as fit, and how many more. Being
// edited, its chips are in the composer: it's its words alone.
func (a *app) queueText(c *ui.Context, t thread, u *client.UserEntry, r queueRow, stateW float32) {
	ui.Row(c).Key("text").Gap(queueTextGap).AlignItems(ui.Center).Grow(1).Shrink(1).MinWidth(0).Children(func() {
		state, color := "Queued", palette.faint
		switch {
		case r.Editing:
			state, color = "Editing", palette.accent
		case r.Held:
			state = "Held"
		}
		ui.Text(c, state).FontSize(actionSize).TextColor(color).Shrink(0).MinWidth(stateW)
		if words := queuedWords(u); words != "" {
			ui.Text(c, words).FontSize(queueTextSize).TextColor(palette.text).SingleLine().Shrink(1).MinWidth(0)
		}
		if !r.Editing {
			a.draftChips(c, t, u.Draft, u.Images, true)
		}
	})
}

// queuedWords is what a queued message's row says of it, on a line: the
// words, or words and code, it was made of, without its chips; its text,
// sent with no pieces.
func queuedWords(u *client.UserEntry) string {
	if u.Draft == nil {
		return oneLine(u.Text)
	}
	return oneLine(draftWords(u.Draft))
}

// queuedChipsW is how wide the chips of u's row are, all of them shown,
// and the gap before them: 0 for none.
func queuedChipsW(c *ui.Context, u *client.UserEntry) float32 {
	chips := sentChips(u.Draft, u.Images)
	if len(chips) == 0 {
		return 0
	}
	w := queueTextGap + compactGap*float32(len(chips)-1)
	for _, ch := range chips {
		w += compactChipW(c, ch.name)
	}
	return w
}

// oneLine is a queued message's words as its row shows them, on a line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// queueIcon is one of a row's actions drawn as its icon alone, named
// label for assistive technology and in its tooltip.
func (a *app) queueIcon(c *ui.Context, key any, icon *ui.SVG, label string, disabled bool) ui.Element {
	return a.tip(c, ghost(c, key, false).Padding(actionPadY, actionPadX).Gap(0).Label(label).Disabled(disabled), label).Children(func() {
		ui.Icon(c, icon).FontSize(actionSize)
		actionLine(c)
	})
}

// actionLine is an unseen line of a row action's text, no wide, so that
// an action drawn as its icon is as tall as one with its label, and a
// row as tall either way.
func actionLine(c *ui.Context) {
	ui.Text(c, "Send now").FontSize(actionSize).SingleLine().Width(0).MinWidth(0).Invisible()
}

// queueSlot keeps the room of a row's Move up or Move down where it has
// nowhere to move to, so that the actions line up across the rows.
func queueSlot(c *ui.Context, key any, icon *ui.SVG) {
	ui.Row(c.Key(key)).AlignItems(ui.Center).Padding(actionPadY, actionPadX).Children(func() {
		ui.Icon(c, icon).FontSize(actionSize).Opacity(0)
		actionLine(c)
	})
}

// queueTextButton is a row's action drawn as its label alone, as Cancel
// in the Edit of the row being edited.
func (a *app) queueTextButton(c *ui.Context, key any, label string) ui.Element {
	return ghost(c, key, false).Padding(actionPadY, actionPadX).Label(label).Children(func() {
		ui.Text(c, label).FontSize(actionSize)
	})
}
