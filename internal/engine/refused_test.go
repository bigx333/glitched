package engine_test

import (
	"testing"
	"time"

	"glitched/internal/api"
	"glitched/internal/engine"
)

// A message its child's machine refused is recorded on the placeholder
// as queued and cancelled, with the refusal as the reason, so the client
// that sent it sees it went nowhere; once, however often it is observed.
func TestAMessageItsChildsMachineRefusedIsCancelledHere(t *testing.T) {
	th := placeholder(t)
	id := api.NewID()
	draft := &api.Draft{Words: "look"}
	body := api.MessageDispatch{Text: "look", Mode: api.AfterActive, Images: pictures(1), Draft: draft}
	_, effs, err := engine.Decide(th, api.Command{ID: id, Target: th.ID, Body: body}, time.Now())
	if err != nil || len(effs) != 1 {
		t.Fatalf("the message: %v %v; want one send", effs, err)
	}
	send := effs[0].(engine.RemoteSend)
	if send.Message != id {
		t.Fatalf("the send names message %v, want %v", send.Message, id)
	}
	o := engine.RemoteRefused{Message: id, Send: send.Command.Body.(api.MessageDispatch), Reason: "update laptop to send images"}
	th, evs, _, err := observe(t, th, o)
	if err != nil || len(evs) != 2 {
		t.Fatalf("the refusal: %v %v; want the message queued and cancelled", evs, err)
	}
	q, ok := evs[0].Body.(api.MessageQueued)
	c, ok2 := evs[1].Body.(api.MessageCancelled)
	if !ok || !ok2 || q.Message != id || q.Text != "look" || len(q.Images) != 1 || q.Draft != draft || c.Message != id || c.Reason != o.Reason {
		t.Fatalf("the refusal recorded %+v then %+v", evs[0].Body, evs[1].Body)
	}
	if m, _ := th.Message(id); m.State != engine.QueueCancelled {
		t.Fatalf("the message is %v, want cancelled", m.State)
	}
	if _, evs, _, err := observe(t, th, o); err != nil || len(evs) != 0 {
		t.Fatalf("the refusal again: %v %v; want nothing", evs, err)
	}
	if !th.TakenOver {
		t.Fatalf("the user's refused message left the child %+v; want it the user's", th)
	}
}

// A message of the parent's agent that the child's machine refused is
// recorded as the agent's: the user didn't take the child over.
func TestAnAgentsMessageItsChildsMachineRefusedStaysTheAgents(t *testing.T) {
	th := placeholder(t)
	id := api.NewID()
	c := api.Command{ID: id, Target: th.ID, Caller: &api.Caller{Thread: th.Parent}, Body: api.MessageDispatch{Text: "look", Mode: api.AfterActive}}
	_, effs, err := engine.Decide(th, c, time.Now())
	if err != nil || len(effs) != 1 {
		t.Fatalf("the message: %v %v; want one send", effs, err)
	}
	send := effs[0].(engine.RemoteSend)
	if send.By != th.Parent {
		t.Fatalf("the send is by %v, want the parent %v", send.By, th.Parent)
	}
	th, evs, _, err := observe(t, th, engine.RemoteRefused{Message: id, By: send.By, Send: send.Command.Body.(api.MessageDispatch), Reason: "no"})
	if err != nil || len(evs) != 2 {
		t.Fatalf("the refusal: %v %v", evs, err)
	}
	if q := evs[0].Body.(api.MessageQueued); q.By != th.Parent || th.TakenOver {
		t.Fatalf("the refusal recorded %+v and taken over %v; want the parent's message, not taken over", q, th.TakenOver)
	}
}

// An image's name goes on one line: one with a control character in it
// is refused.
func TestAnImagesNameHasNoControlCharacters(t *testing.T) {
	for _, name := range []string{"a\nb.png", "tab\there", "nul\x00", "del\x7f"} {
		im := picture(1)
		im.Name = name
		if err := engine.CheckImage(im); err == nil {
			t.Errorf("an image named %q was taken", name)
		}
	}
	im := picture(1)
	im.Name = "screen shot é.png"
	if err := engine.CheckImage(im); err != nil {
		t.Fatalf("an image named %q: %v", im.Name, err)
	}
}
