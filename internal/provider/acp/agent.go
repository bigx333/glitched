package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"glitched/internal/api"
	"glitched/internal/provider"
)

// Agent is one run on an agent process. The SDK's handlers queue its
// events; Next hands them out in order.
type Agent struct {
	p    *proc
	spec provider.SessionSpec
	keep func(*proc) // parks p for the thread's next run
	once sync.Once
	kept bool

	// prompt ends the turn's session/prompts; only Close calls it.
	prompt context.Context
	cancel context.CancelFunc

	steerMu sync.Mutex // one steer at a time

	mu          sync.Mutex
	more        chan struct{} // has a value while out has news for Next
	out         []provider.Event
	started     bool
	interrupted bool
	active      *promptCall // the turn's last session/prompt
	steering    bool        // a steer waits for active's end, which ends no turn
	tokens      int64       // what the turn's answered prompts used
	ended       bool        // TurnEnded is queued; nothing is queued after it
	cancelled   bool        // the turn ended interrupted, so its agent is not kept
	failed      error       // the turn's prompt failed
	cancelling  bool        // a session/cancel went for active, and its grace runs
	deadline    *time.Timer
	steps       map[acpsdk.ToolCallId]*step
	order       []acpsdk.ToolCallId
	asks        map[string]*ask
	asked       int
	granted     *provider.Granted // the last sent
	ran         *provider.Ran     // the last sent
	command     bool              // the run is /compact
	spoke       bool              // the agent answered /compact with text
	compacted   bool              // the agent said it compacted
	uncompacted bool              // the agent said its compaction failed or was cancelled
}

var (
	_ provider.Agent       = (*Agent)(nil)
	_ provider.Sessioned   = (*Agent)(nil)
	_ provider.SteerMarker = (*Agent)(nil)
)

// MarksSteer is that each steer that went sends provider.Steered.
func (g *Agent) MarksSteer() bool { return true }

// ask is a request the agent waits on: a permission request, or a
// question it asks with a form. It gets one reply: the first answer, in the
// agent's shape, or nil once the agent or the turn stops waiting.
type ask struct {
	options []acpsdk.PermissionOption // a permission request's
	form    *form                     // a question's
	state   askState
	reply   chan any // takes the one reply
}

type askState int

const (
	asking askState = iota
	answered
	gone
)

var errNoAsk = errors.New("acp: the agent made no such request")

// promptCall is one session/prompt of the turn's. A turn sends one, and
// one more for each message steered into it.
type promptCall struct {
	sent chan struct{} // closes once the prompt is written
	done chan struct{} // closes once the agent answered it
	resp acpsdk.PromptResponse
	err  error // with resp, set before done closes
}

func newAgent(spec provider.SessionSpec, p *proc, keep func(*proc)) *Agent {
	g := &Agent{p: p, spec: spec, keep: keep, more: make(chan struct{}, 1),
		steps: map[acpsdk.ToolCallId]*step{}, asks: map[string]*ask{}}
	g.prompt, g.cancel = context.WithCancel(context.Background())
	p.attach(g)
	return g
}

// report sends what the session runs at, as the agent last said, where
// that changed since the run last sent it, while its turn is on.
func (g *Agent) report() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started && !g.ended {
		g.reportLocked()
	}
}

// reportLocked sends what report does. What the agent never said is not
// sent. g.mu is held.
func (g *Agent) reportLocked() {
	g.p.mu.Lock()
	mode, refused, options := g.p.mode, g.p.refused, g.p.options
	g.p.mu.Unlock()
	if e, ok := g.grantedAt(mode, refused); ok && (g.granted == nil || *g.granted != e) {
		g.granted = &e
		g.queueLocked(e)
	}
	if e, ok := g.runs(options); ok && (g.ran == nil || *g.ran != e) {
		g.ran = &e
		g.queueLocked(e)
	}
}

func (g *Agent) grantedAt(mode, refused string) (provider.Granted, bool) {
	grants, asked := g.p.profile.Access, g.spec.Access
	if grants[asked].ByProcess() {
		return provider.Granted{Access: asked, Mode: mode}, true
	}
	if mode == "" {
		return provider.Granted{}, false
	}
	out := provider.Granted{Access: api.AccessAsk, Mode: mode, Why: g.p.profile.Name + " runs in its " + mode + " mode"}
	levels := slices.Sorted(maps.Keys(grants))
	if i := slices.IndexFunc(levels, func(a api.Access) bool { return grants[a].Mode == mode }); i >= 0 {
		out.Access = levels[i]
	} else if i := slices.IndexFunc(levels, func(a api.Access) bool { return grants[a].Else == mode }); i >= 0 {
		out.Access = levels[i]
	} else {
		return out, true
	}
	switch {
	case mode == grants[asked].Mode || out.Access > asked:
		out.Why = ""
	case mode == grants[asked].Else && refused != "":
		out.Why = refused
	}
	return out, true
}

// runs is the model and effort the session's options show, by the ids
// the run's ModelRef names them by, which are the options' own.
func (g *Agent) runs(options []acpsdk.SessionConfigOption) (provider.Ran, bool) {
	m, ok := option(options, acpsdk.SessionConfigOptionCategoryModel)
	if !ok || m.CurrentValue == "" {
		return provider.Ran{}, false
	}
	out := provider.Ran{Model: string(m.CurrentValue)}
	level, leveled := option(options, acpsdk.SessionConfigOptionCategoryThoughtLevel)
	if leveled {
		out.Effort = string(level.CurrentValue)
	}
	name, want := g.p.profile.Name, g.spec.Model
	switch {
	case want.Model != "" && out.Model != want.Model:
		out.Why = name + " runs " + out.Model
	case want.Effort != "" && !leveled:
		out.Why = name + " offers no effort level for " + out.Model
	case want.Effort != "" && out.Effort != want.Effort:
		out.Why = name + " runs " + out.Model + " at " + out.Effort
	}
	return out, true
}

// notice tells the user, as a finished step of the turn's, what the agent
// can't.
func (g *Agent) notice(text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queueLocked(provider.Work{Item: "glitched-notice", Kind: "tool", Title: text, Status: api.WorkCompleted})
}

// Session is the agent's id for the thread's conversation.
func (g *Agent) Session() string { return g.p.sessionID() }

// queueLocked adds events for Next. g.mu is held.
func (g *Agent) queueLocked(events ...provider.Event) {
	if len(events) == 0 {
		return
	}
	g.out = append(g.out, events...)
	select {
	case g.more <- struct{}{}:
	default:
	}
}

func (g *Agent) Do(ctx context.Context, act provider.Action) error {
	switch a := act.(type) {
	case provider.Start:
		if len(a.Images) > 0 && !g.p.caps.image {
			return fmt.Errorf("%s doesn't take images", g.p.profile.Name)
		}
		if err := g.compactable(ctx, a.Text); err != nil {
			return err
		}
		call, err := g.start(a.Text, a.Images)
		if err != nil {
			return err
		}
		return g.waitSent(ctx, call)
	case provider.Interrupt:
		return g.interrupt(ctx)
	case provider.Respond:
		return g.respond(a)
	case provider.Steer:
		return g.steer(ctx, a.Text, a.Images)
	}
	return provider.ErrUnsupported
}

// compactable is nil unless text is /compact and the session doesn't
// offer it.
func (g *Agent) compactable(ctx context.Context, text string) error {
	if !isCompact(text) {
		return nil
	}
	ok, err := g.p.offers(ctx, "compact")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s does not offer /compact in this session", g.p.profile.Name)
	}
	return nil
}

// waitSent returns once call's prompt is written, or once the call ended
// without writing it. ctx bounds the write, as Claude's: an agent that
// stopped reading would hold it for good, and a stop or a delete with it.
// The deadline is the file's, so any write it meets may be cut: the agent
// takes no other run. A pipe that takes none, as on Windows, is ended by
// stopping the agent.
func (g *Agent) waitSent(ctx context.Context, call *promptCall) error {
	ran := make(chan struct{})
	expire := context.AfterFunc(ctx, func() {
		g.p.cut.Store(true)
		if err := g.p.stdin.SetWriteDeadline(time.Now()); err != nil {
			g.p.halt()
		}
		close(ran)
	})
	select {
	case <-call.sent:
	case <-call.done:
	}
	if !expire() {
		<-ran
		g.p.stdin.SetWriteDeadline(time.Time{})
	}
	select {
	case <-call.sent:
		return nil
	default:
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s never took the prompt: %w", g.p.profile.Name, err)
	}
	return fmt.Errorf("%s never got the prompt", g.p.profile.Name)
}

// start sends the turn's prompt. Its answer, at the turn's end, is the
// run's TurnEnded.
func (g *Agent) start(text string, images []provider.Image) (*promptCall, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started {
		return nil, errors.New("acp: the run already started")
	}
	g.started = true
	g.reportLocked()
	return g.promptLocked(text, images), nil
}

// promptLocked sends text, and images after it, as the turn's next
// session/prompt, on a call of its own. The answer to the active one,
// unless a steer waits for it, ends the turn. The session's first prompt
// carries the instructions of the run's MCP servers in front, and the list
// of Glitched's skills, as ACP has no other place for them. g.mu is held.
func (g *Agent) promptLocked(text string, images []provider.Image) *promptCall {
	g.command = isCompact(text)
	g.spoke, g.compacted, g.uncompacted, g.cancelling = false, false, false, false
	// The command goes as it is, or the agent would read it as text.
	if !g.p.briefed && !g.command {
		g.p.briefed = true
		if s := skillList(g.spec.Skills); s != "" {
			text = s + "\n\n" + text
		}
		for i := len(g.spec.MCP) - 1; i >= 0; i-- {
			if s := g.spec.MCP[i].Instructions; s != "" {
				text = "<instructions>\n" + s + "\n</instructions>\n\n" + text
			}
		}
	}
	var prompt []acpsdk.ContentBlock
	if text != "" || len(images) == 0 {
		prompt = append(prompt, acpsdk.TextBlock(text))
	}
	for _, im := range images {
		prompt = append(prompt, acpsdk.ImageBlock(base64.StdEncoding.EncodeToString(im.Data), im.Type))
	}
	req := acpsdk.PromptRequest{SessionId: g.p.session, Prompt: prompt}
	call := &promptCall{sent: make(chan struct{}), done: make(chan struct{})}
	g.active = call
	g.p.expectPrompt(call.sent)
	go func() {
		r, err := g.p.conn.Prompt(g.prompt, req)
		g.mu.Lock()
		defer g.mu.Unlock()
		call.resp, call.err = r, err
		close(call.done)
		if g.active == call && !g.steering {
			g.finishLocked(r, err)
		}
	}()
	return call
}

// steer sends text into the turn, as ACP has a client do: it cancels the
// active prompt and, once the agent ended it, sends text as the next on
// the same session, after provider.Steered. Requests still open are
// withdrawn, and one the agent makes meanwhile is answered cancelled. An
// agent that has not ended the prompt after interruptGrace is stopped. A
// turn that ends some other way first, by a stop or a failure, takes no
// message, and a steer whose call already ended changes nothing. Images go
// after text, to an agent that takes them; one that doesn't refuses the
// steer before the turn is cancelled.
func (g *Agent) steer(ctx context.Context, text string, images []provider.Image) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(images) > 0 && !g.p.caps.image {
		return fmt.Errorf("%s doesn't take images", g.p.profile.Name)
	}
	if err := g.compactable(ctx, text); err != nil {
		return err
	}
	g.steerMu.Lock()
	defer g.steerMu.Unlock()
	g.mu.Lock()
	switch {
	case !g.started:
		g.mu.Unlock()
		return errors.New("acp: the run has no turn to steer yet")
	case g.interrupted:
		g.mu.Unlock()
		return errors.New("acp: the turn was stopped")
	case g.ended:
		g.mu.Unlock()
		return errors.New("acp: the turn already ended")
	}
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return err
	}
	prev := g.active
	g.steering = true
	g.withdrawLocked("The turn was steered.")
	// A cancel already sent keeps the grace it started with.
	if g.deadline == nil {
		g.deadline = time.AfterFunc(interruptGrace, g.p.halt)
	}
	g.mu.Unlock()
	// A cancel that reached the agent ahead of its prompt would cancel
	// nothing, and the turn would run on.
	select {
	case <-prev.sent:
	case <-prev.done:
	case <-ctx.Done():
		g.abortSteer(prev)
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		g.abortSteer(prev)
		return err
	}
	select {
	case <-prev.done:
	default:
		g.mu.Lock()
		was := g.cancelling
		g.cancelling = true
		g.mu.Unlock()
		if err := g.p.conn.Cancel(ctx, acpsdk.CancelNotification{SessionId: g.p.session}); err != nil {
			if ctx.Err() != nil {
				g.mu.Lock()
				g.cancelling = was
				g.mu.Unlock()
				g.abortSteer(prev)
				return ctx.Err()
			}
			slog.Warn("acp: the agent didn't take the cancel, so it is stopped", "agent", g.p.profile.Name, "err", err)
			g.p.halt()
		}
	}
	select {
	case <-prev.done:
	case <-ctx.Done():
		g.abortSteer(prev)
		return ctx.Err()
	}
	g.mu.Lock()
	g.steering = false
	if g.interrupted || ctx.Err() != nil {
		g.finishLocked(prev.resp, prev.err)
		interrupted := g.interrupted
		g.mu.Unlock()
		if interrupted {
			return errors.New("acp: the turn was stopped")
		}
		return ctx.Err()
	}
	// The agent ended the prompt, cancelled or done before the cancel came:
	// its steps end with it, and the message goes as the turn's next. One
	// that failed it, or a /compact it did not do, ends the turn failed.
	if end := g.endLocked(prev.resp, prev.err); end.Outcome == api.OutcomeFailed {
		g.finishLocked(prev.resp, prev.err)
		g.mu.Unlock()
		if prev.err != nil {
			return g.p.failure("steer the turn", prev.err)
		}
		return errors.New(end.Error)
	}
	if g.deadline != nil {
		g.deadline.Stop()
		g.deadline = nil
	}
	g.countLocked(prev.resp)
	g.closeStepsLocked(prev.resp.StopReason == acpsdk.StopReasonEndTurn)
	g.queueLocked(provider.Steered{})
	next := g.promptLocked(text, images)
	g.mu.Unlock()
	return g.waitSent(ctx, next)
}

// abortSteer gives up a steer whose call ended before it sent its message.
// The turn ends as prev's answer says, now or once it comes; an agent
// already asked to cancel still has its grace.
func (g *Agent) abortSteer(prev *promptCall) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.steering = false
	if !g.cancelling && !g.interrupted && g.deadline != nil {
		g.deadline.Stop()
		g.deadline = nil
	}
	select {
	case <-prev.done:
		g.finishLocked(prev.resp, prev.err)
	default:
	}
}

// skillList is Glitched's skills as the agent reads them, by the paths
// of their SKILL.md files, which it reads itself; "" for none.
func skillList(s provider.Skills) string {
	if len(s.List) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<glitched-skills>\nGlitched gives you these skills. When a task matches one, read its SKILL.md and follow it.\n")
	for _, sk := range s.List {
		fmt.Fprintf(&b, "- %s: %s (SKILL.md: %s)\n", sk.Name, strings.Join(strings.Fields(sk.Description), " "), sk.Path)
	}
	b.WriteString("</glitched-skills>")
	return b.String()
}

// countLocked adds what the prompt r answers used to the turn's tokens.
// g.mu is held.
func (g *Agent) countLocked(r acpsdk.PromptResponse) {
	if r.Usage != nil && g.p.profile.TurnUsage {
		g.tokens += r.Usage.TotalTokens
	}
}

// closeStepsLocked ends the steps still open, done or failed. g.mu is
// held.
func (g *Agent) closeStepsLocked(done bool) {
	for _, id := range g.order {
		if s := g.steps[id]; s.open() {
			s.status = map[bool]acpsdk.ToolCallStatus{true: acpsdk.ToolCallStatusCompleted, false: acpsdk.ToolCallStatusFailed}[done]
			g.queueLocked(s.work(g.spec.Workspace))
		}
	}
}

// finishLocked ends the turn with the last prompt's answer. The SDK
// handles every update the agent sent before it first, so nothing of the
// turn follows. Requests still open are withdrawn: the agent no longer
// waits on them. g.mu is held.
func (g *Agent) finishLocked(r acpsdk.PromptResponse, err error) {
	if g.ended {
		return
	}
	g.withdrawLocked("The turn ended before the answer reached " + g.p.profile.Name + ".")
	end := g.endLocked(r, err)
	if err == nil {
		g.countLocked(r)
	}
	end.Tokens = g.tokens
	g.closeStepsLocked(end.Outcome == api.OutcomeCompleted)
	g.ended, g.cancelled, g.cancelling = true, end.Outcome == api.OutcomeInterrupted, false
	if g.deadline != nil {
		g.deadline.Stop()
		g.deadline = nil
	}
	g.queueLocked(end)
}

// endLocked is how a prompt's answer r, or its failure err, ends the
// turn. A /compact that ended done compacted, as agy says nothing when
// it does, and reports that once. g.mu is held.
func (g *Agent) endLocked(r acpsdk.PromptResponse, err error) provider.TurnEnded {
	end := provider.TurnEnded{Outcome: api.OutcomeCompleted}
	name := g.p.profile.Name
	switch {
	case g.interrupted:
		end.Outcome = api.OutcomeInterrupted
	case err != nil:
		g.failed = err
		end.Outcome, end.Error = api.OutcomeFailed, g.p.failure("finish the turn", err).Error()
	case r.StopReason == acpsdk.StopReasonCancelled:
		end.Outcome = api.OutcomeInterrupted
	case r.StopReason == acpsdk.StopReasonMaxTokens:
		end.Outcome, end.Error = api.OutcomeFailed, name+" stopped: the reply reached its length limit."
	case r.StopReason == acpsdk.StopReasonMaxTurnRequests:
		end.Outcome, end.Error = api.OutcomeFailed, name+" stopped: the turn reached its limit of model requests."
	case r.StopReason == acpsdk.StopReasonRefusal:
		end.Outcome, end.Error = api.OutcomeFailed, name+" refused to go on."
	case r.StopReason != acpsdk.StopReasonEndTurn:
		g.failed = fmt.Errorf("stop reason %q", r.StopReason)
		end.Outcome, end.Error = api.OutcomeFailed, fmt.Sprintf("%s ended the turn for a reason Glitched doesn't know: %q.", name, r.StopReason)
	}
	// agy compacts on /compact and says nothing: a command that ends its
	// turn with no answer did its work, and one it answered did none.
	if g.command && end.Outcome == api.OutcomeCompleted && !g.compacted {
		switch {
		case g.uncompacted:
			end.Outcome, end.Error = api.OutcomeFailed, name+" could not compact the conversation."
		case g.spoke:
			end.Outcome, end.Error = api.OutcomeFailed, name+" answered /compact instead of compacting."
		default:
			g.compacted = true
			g.queueLocked(provider.Context{Compacted: true})
		}
	}
	return end
}

// interrupt cancels the turn. The agent ends it with stopReason cancelled,
// once it hears every request it waits on answered cancelled; one that
// has not ended it after interruptGrace is stopped.
func (g *Agent) interrupt(ctx context.Context) error {
	g.mu.Lock()
	if !g.started || g.interrupted || g.ended {
		g.mu.Unlock()
		return nil
	}
	g.interrupted, g.cancelling = true, true
	g.withdrawLocked("The turn was stopped.")
	if g.deadline != nil {
		g.deadline.Stop()
	}
	g.deadline = time.AfterFunc(interruptGrace, g.p.halt)
	active := g.active
	g.mu.Unlock()
	// A cancel that reached the agent ahead of its prompt would cancel
	// nothing, and the turn would run on.
	select {
	case <-active.sent:
	case <-active.done:
		return nil
	case <-ctx.Done():
		g.p.halt()
		return nil
	}
	if err := g.p.conn.Cancel(ctx, acpsdk.CancelNotification{SessionId: g.p.session}); err != nil {
		slog.Warn("acp: the agent didn't take the cancel, so it is stopped", "agent", g.p.profile.Name, "err", err)
		g.p.halt()
	}
	return nil
}

// withdrawLocked answers every open request cancelled, and tells the user
// why. g.mu is held.
func (g *Agent) withdrawLocked(reason string) {
	for i := 1; i <= g.asked; i++ {
		id := askID(i)
		if a := g.asks[id]; a != nil && a.state == asking {
			a.state = gone
			a.reply <- nil
			g.queueLocked(provider.RequestWithdrawn{ID: id, Reason: reason})
		}
	}
}

func askID(n int) string { return "acp-" + strconv.Itoa(n) }

// permission is the answer to a request of the agent's: allow once for a
// tool of a trusted server's, whose engine decides each call itself, else
// the user's, from Glitched's own card. The SDK runs each request on its
// own goroutine, so this one waits for the answer.
func (g *Agent) permission(ctx context.Context, r acpsdk.RequestPermissionRequest) acpsdk.RequestPermissionOutcome {
	g.mu.Lock()
	if g.ended || g.interrupted || g.steering {
		g.mu.Unlock()
		return acpsdk.NewRequestPermissionOutcomeCancelled()
	}
	if g.trusted(r.ToolCall) {
		if id, ok := pick(r.Options, acpsdk.PermissionOptionKindAllowOnce); ok {
			g.mu.Unlock()
			return acpsdk.NewRequestPermissionOutcomeSelected(id)
		}
	}
	g.asked++
	id := askID(g.asked)
	s := g.steps[r.ToolCall.ToolCallId]
	if s == nil {
		s = &step{id: r.ToolCall.ToolCallId}
	}
	merged := *s
	merged.apply(r.ToolCall)
	_, once := pick(r.Options, acpsdk.PermissionOptionKindAllowOnce)
	_, always := pick(r.Options, acpsdk.PermissionOptionKindAllowAlways)
	g.queueLocked(provider.RequestOpened{ID: id, Kind: api.KindApproval, Body: merged.approval(g.spec.Workspace, g.p.profile.Name, once && always)})
	// Glitched allows a call only once unless the user says always. A
	// request that can't be allowed once is declined, and the card says
	// why, so the turn goes on.
	if !once {
		g.queueLocked(provider.RequestWithdrawn{ID: id, Reason: fmt.Sprintf("%s offers no way to allow this only once, so Glitched declined it. Allow it in %s itself to let it run.", g.p.profile.Name, g.p.profile.Name)})
		g.mu.Unlock()
		if reject, ok := pick(r.Options, acpsdk.PermissionOptionKindRejectOnce); ok {
			return acpsdk.NewRequestPermissionOutcomeSelected(reject)
		}
		return acpsdk.NewRequestPermissionOutcomeCancelled()
	}
	if o, ok := g.await(ctx, id, &ask{options: r.Options}).(acpsdk.RequestPermissionOutcome); ok {
		return o
	}
	return acpsdk.NewRequestPermissionOutcomeCancelled()
}

// question is the answer to a question the agent asks with a form, as agy
// does for its ask_question tool: Glitched's own question card, its
// options the form's, and the user's picks and words sent back in the
// form's fields. A form the card can't show is cancelled.
func (g *Agent) question(ctx context.Context, f acpsdk.CreateElicitationForm) acpsdk.CreateElicitationResponse {
	cancelled := acpsdk.CreateElicitationResponse{Cancel: &acpsdk.CreateElicitationCancel{Action: "cancel"}}
	fm, body, err := parseForm(f)
	if err != nil {
		slog.Warn("acp: a question Glitched's card can't show, so it is cancelled", "agent", g.p.profile.Name, "err", err)
		return cancelled
	}
	g.mu.Lock()
	if !g.started || g.ended || g.interrupted || g.steering {
		g.mu.Unlock()
		return cancelled
	}
	g.asked++
	id := askID(g.asked)
	g.queueLocked(provider.RequestOpened{ID: id, Kind: api.KindQuestion, Body: body})
	if r, ok := g.await(ctx, id, &ask{form: fm}).(acpsdk.CreateElicitationResponse); ok {
		return r
	}
	return cancelled
}

// await opens a and waits for its reply, which is nil when the agent
// withdrew the request or the connection ended. A reply respond took as
// ctx ended is the one sent, as respond told its caller it was. g.mu is
// held, and released.
func (g *Agent) await(ctx context.Context, id string, a *ask) any {
	a.reply = make(chan any, 1)
	g.asks[id] = a
	g.mu.Unlock()
	select {
	case o := <-a.reply:
		return o
	case <-ctx.Done():
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch a.state {
	case answered:
		return <-a.reply
	case asking:
		a.state = gone
		g.queueLocked(provider.RequestWithdrawn{ID: id, Reason: g.p.profile.Name + " no longer asks."})
	}
	return nil
}

// trusted is whether call is a tool of one of the run's trusted MCP
// servers, by the server the agent names in its input.
func (g *Agent) trusted(call acpsdk.ToolCallUpdate) bool {
	raw, ok := call.RawInput.Value()
	if !ok {
		return false
	}
	var in struct{ ServerName, Server string }
	json.Unmarshal(raw, &in)
	for _, s := range g.spec.MCP {
		if s.Trusted && (in.ServerName == s.Name || in.Server == s.Name) {
			return true
		}
	}
	return false
}

func pick(options []acpsdk.PermissionOption, kind acpsdk.PermissionOptionKind) (acpsdk.PermissionOptionId, bool) {
	for _, o := range options {
		if o.Kind == kind {
			return o.OptionId, true
		}
	}
	return "", false
}

// respond sends a request's one reply: a question's answers in its form's
// fields, or for a permission request, allow picks the agent's allow-once
// option, or its allow-always one where the user chose Always allow, and
// deny its reject-once one: Glitched never picks an option that lasts
// past the call on its own. A request already answered takes nothing
// more, and one the agent stopped waiting on takes no answer.
func (g *Agent) respond(r provider.Respond) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.asks[r.Request]
	switch {
	case !ok:
		return errNoAsk
	case a.state == answered:
		return nil
	case a.state == gone:
		return provider.ErrWithdrawn
	}
	var reply any
	var err error
	if a.form != nil {
		reply, err = a.form.answer(r.Answer)
	} else {
		reply, err = g.allow(a, r.Answer)
	}
	if err != nil {
		return err
	}
	a.state = answered
	a.reply <- reply
	return nil
}

// allow is the outcome of a permission request the answer gives.
func (g *Agent) allow(a *ask, raw json.RawMessage) (acpsdk.RequestPermissionOutcome, error) {
	var answer struct {
		Allow   bool `json:"allow"`
		Always  bool `json:"always"`
		Session bool `json:"session"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("acp: an answer the agent can't take: %w", err)
	}
	if answer.Session {
		return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("%s offers no way to allow this for the session. Allow it once, or deny it.", g.p.profile.Name)
	}
	if !answer.Allow {
		if id, ok := pick(a.options, acpsdk.PermissionOptionKindRejectOnce); ok {
			return acpsdk.NewRequestPermissionOutcomeSelected(id), nil
		}
		return acpsdk.NewRequestPermissionOutcomeCancelled(), nil
	}
	if answer.Always {
		id, ok := pick(a.options, acpsdk.PermissionOptionKindAllowAlways)
		if !ok {
			return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("%s offers no way to always allow this. Allow it once, or deny it.", g.p.profile.Name)
		}
		return acpsdk.NewRequestPermissionOutcomeSelected(id), nil
	}
	id, ok := pick(a.options, acpsdk.PermissionOptionKindAllowOnce)
	if !ok {
		return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("%s offers no way to allow this only once. Deny it, or allow it in %s itself.", g.p.profile.Name, g.p.profile.Name)
	}
	return acpsdk.NewRequestPermissionOutcomeSelected(id), nil
}

// update is what one of the turn's updates means for the run: text, or a
// step of the agent's.
func (g *Agent) update(u acpsdk.SessionUpdate) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.started || g.ended {
		g.p.retire(kindOf(u))
		return
	}
	switch {
	case u.AgentMessageChunk != nil:
		if t := u.AgentMessageChunk.Content.Text; t != nil && t.Text != "" {
			g.spoke = g.spoke || g.command
			g.queueLocked(provider.TextDelta{Text: t.Text})
		}
	case u.ToolCall != nil:
		c := u.ToolCall
		s := &step{id: c.ToolCallId, title: c.Title, kind: c.Kind, status: c.Status, locations: c.Locations, input: c.RawInput, content: c.Content, output: c.RawOutput}
		if _, seen := g.steps[c.ToolCallId]; !seen {
			g.order = append(g.order, c.ToolCallId)
		}
		g.steps[c.ToolCallId] = s
		if s.shown() {
			g.queueLocked(s.work(g.spec.Workspace))
		}
	case u.Plan != nil:
		// The whole plan, each time.
		p := provider.Plan{Steps: make([]api.PlanStep, len(u.Plan.Entries))}
		for i, e := range u.Plan.Entries {
			p.Steps[i] = api.PlanStep{Text: e.Content, Status: provider.PlanStatus(string(e.Status))}
		}
		g.queueLocked(p)
	case u.ToolCallUpdate != nil:
		c := u.ToolCallUpdate
		s := g.steps[c.ToolCallId]
		if s == nil {
			s = &step{id: c.ToolCallId}
			g.steps[c.ToolCallId] = s
			g.order = append(g.order, c.ToolCallId)
		}
		s.apply(acpsdk.ToolCallUpdate{Content: c.Content, Kind: c.Kind, Locations: c.Locations, RawInput: c.RawInput,
			RawOutput: c.RawOutput, Status: c.Status, Title: c.Title, ToolCallId: c.ToolCallId})
		if s.shown() {
			g.queueLocked(s.work(g.spec.Workspace))
		}
	}
}

// usage is how full the session's context is, which the run reports
// while its turn is on. A session not yet sent anything holds nothing the
// model read.
func (g *Agent) usage(u acpsdk.SessionUsageUpdate) {
	g.mu.Lock()
	defer g.mu.Unlock()
	// A compaction's reading is of the request that summarized the
	// session, not of what the session holds after it.
	if g.started && !g.ended && u.Used > 0 && !g.command {
		g.queueLocked(provider.Context{Used: u.Used, Window: u.Size})
	}
}

// compaction notes when the ACP agent finished compacting the session's
// context.
func (g *Agent) compaction(u acpsdk.SessionCompactionUpdate) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started && !g.ended && (u.Status == acpsdk.CompactionStatusFailed || u.Status == acpsdk.CompactionStatusCancelled) {
		g.uncompacted = true
	}
	if g.started && !g.ended && !g.compacted && u.Status == acpsdk.CompactionStatusCompleted {
		g.compacted = true
		g.queueLocked(provider.Context{Compacted: true})
	}
}

func (g *Agent) Next(ctx context.Context) (provider.Event, error) {
	for {
		g.mu.Lock()
		if len(g.out) > 0 {
			e := g.out[0]
			g.out = g.out[1:]
			g.mu.Unlock()
			return e, nil
		}
		started := g.started
		g.mu.Unlock()
		var gone <-chan struct{}
		if !started {
			gone = g.p.reaped
		}
		select {
		case <-g.more:
		case <-gone:
			return nil, g.p.exited()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Close is the run's end. An agent whose turn ended on its own is parked
// for the thread's next run. Any other is stopped, with all it started:
// one the user stopped may still be at work on the turn.
func (g *Agent) Close(ctx context.Context) error {
	g.once.Do(func() {
		g.mu.Lock()
		over := g.started && g.ended && !g.interrupted && !g.cancelled && g.failed == nil
		g.mu.Unlock()
		g.cancel()
		if !over || g.keep == nil || g.p.halted.Load() || g.p.cut.Load() {
			g.p.attach(nil)
			return
		}
		select {
		case <-g.p.reaped:
			g.p.attach(nil)
			return
		case <-g.p.conn.Done():
			g.p.attach(nil)
			return
		default:
		}
		g.p.park()
		g.keep(g.p)
		g.kept = true
	})
	if g.kept {
		return nil
	}
	return g.p.Close(ctx)
}

// isCompact is whether text is the /compact command, the one command a
// run sends as it is.
func isCompact(text string) bool { return strings.EqualFold(strings.TrimSpace(text), "/compact") }
