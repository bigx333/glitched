// Package engine is the pure core of a host: Decide turns a command and the
// thread's state into events and effects, and Apply folds an event into the
// state. Projections are Apply over the log; nothing else writes them.
package engine

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"glitched/internal/api"
)

type RunState string

const (
	// RunIdle is the thread's run slot when no run is live; no run row holds it.
	RunIdle      RunState = "idle"
	RunStarting  RunState = "starting"
	RunRunning   RunState = "running"
	RunWaiting   RunState = "waiting"
	RunStopping  RunState = "stopping"
	RunUncertain RunState = "uncertain"
	RunFinished  RunState = "finished"
)

type QueueState string

const (
	QueueReady      QueueState = "ready"
	QueueHeld       QueueState = "held"
	QueueClaimed    QueueState = "claimed"
	QueueDispatched QueueState = "dispatched"
	QueueCancelled  QueueState = "cancelled"
	QueueUncertain  QueueState = "uncertain"
)

// Thread is the aggregate Decide reads and Apply folds. Runs, Queue and
// Requests only grow, and an element never changes index, so a store can
// diff two states by position.
type Thread struct {
	ID          api.ID
	Workspace   string
	Project     string // the folder a thread in a worktree came from; "" in its own
	Branch      string // the worktree's
	Title       string
	Model       api.ModelRef
	Access      api.Access
	Revision    uint64
	OwnerEpoch  uint64
	Generation  uint64 // of the latest run
	Disposition api.Disposition
	Deleted     bool // the tombstone: nothing reaches the thread again
	UpdatedAt   time.Time
	Parent      api.ID      // the thread that started this one; zero for the user's
	TakenOver   bool        // a child whose last message or stop was the user's
	Tokens      int64       // what the thread's own turns used
	Context     api.Context // how full its context is; zero until an agent says
	Session     string      // the provider's id for the thread's conversation; "" until a run binds one
	Reported    time.Time   // when a child last reported back
	Alerted     time.Time   // when a child last reported it was blocked on the user
	LastReport  *api.Report // never written through; its Cursor has no Log
	Confirmed   api.Confirmed
	Remote      *Remote // set on a remote child's placeholder, which runs nothing here
	Origin      *Origin // set on a thread another machine's link started here
	Role        api.ThreadRole
	Sweep       *api.SweepSchedule
	LastSweep   time.Time
	Runs        []Run
	Queue       []Message
	Requests    []Request
}

type Run struct {
	ID         api.ID // the admitted message's ID
	Generation uint64
	State      RunState
	Signalled  bool        // a stop took: an interrupt reached the agent, or it ended stopping
	Outcome    api.Outcome // set when Finished
	Error      string
	Ended      time.Time // set when Finished
	// Model and Access are the thread's as the run was admitted: a
	// configure since changes the thread's, and leaves the run's.
	Model  api.ModelRef
	Access api.Access
	// Silent marks a background maintenance run, such as idle compaction,
	// that should not mark the thread unread, notify, or bump UpdatedAt.
	Silent bool
	// Limit is the usage limit that ended the run, and ResumeCancelled that
	// the user stopped the engine continuing it once the limit resets.
	Limit           *api.UsageLimit
	ResumeCancelled bool
	// Dropped marks a run a rewind took out of the thread's conversation:
	// it stays in the timeline, and the agent no longer has it.
	Dropped bool
	// Wake is why the engine started the run on its own; NotWake for a
	// turn the user asked for or joined. Woke is when it was admitted,
	// and Prior the thread's UpdatedAt before it. Dismissed is a wake
	// that is quiet, as a Manager's is admitted: the thread shows it as it
	// does a silent run, until something raises it.
	Wake      api.WakeKind
	Woke      time.Time
	Prior     time.Time
	Dismissed bool
}

func (r Run) quiet() bool { return r.Silent || r.Dismissed }

// Remote is a placeholder's: the machine its child was placed on, as
// api.Remote, and where that child stands there, as far as this engine
// knows. Attempted is that its create may have reached the machine, and
// Thread is the child's there once the machine took it. Cursor is how far
// this engine read the child, in the machine's log; Run, Silent and Slot
// are the child's last run there as of Cursor. Reported are the keys of
// the reports delivered of it: the run of a turn's end, the request of
// one it waits on. Lost is why it is lost. Create is the create its first
// try sent, and Taken that the machine's person took the child over
// there: its last message or stop was theirs. Settles counts the
// placeholder's settles here, and Ended is how the child's last run that
// wasn't silent ended there.
type Remote struct {
	Engine    api.ID          `json:"engine"`
	Link      api.ID          `json:"link"`
	State     RemoteState     `json:"state"`
	Attempted bool            `json:"attempted,omitempty"`
	Thread    api.ID          `json:"thread,omitzero"`
	Cursor    api.Cursor      `json:"cursor,omitzero"`
	Run       api.ID          `json:"run,omitzero"`
	Silent    bool            `json:"silent,omitempty"`
	Slot      api.RunState    `json:"slot,omitempty"`
	Pending   []api.ID        `json:"pending,omitempty"`
	Questions []api.ID        `json:"questions,omitempty"`
	Reported  []api.ID        `json:"reported,omitempty"`
	Lost      string          `json:"lost,omitempty"`
	Create    *api.Command    `json:"create,omitempty"`
	Taken     bool            `json:"taken,omitempty"`
	Settles   int             `json:"settles,omitempty"`
	Ended     *api.TurnResult `json:"ended,omitempty"`
	// Model and Access are the child's there, which its next run is
	// admitted with, and Turn its run as admitted.
	Model  api.ModelRef    `json:"model,omitzero"`
	Access api.Access      `json:"access,omitempty"`
	Turn   *api.TurnResult `json:"turn,omitempty"`
	// Held is that the child there holds what waits on it after a stop,
	// as its machine's own view says, which only a resume there starts.
	Held bool `json:"held,omitempty"`
}

// Origin is a link's thread's: where it came from, as api.Origin, its
// link stamped, and whether its worktree is still being made. Until it
// is, the thread has no folder and runs nothing.
type Origin struct {
	api.Origin
	Making bool `json:"making,omitempty"`
	Fence  int  `json:"fence,omitempty"`
}

// tried is whether the placeholder's create may have reached its
// machine.
func (r Remote) tried() bool { return r.Attempted || r.State != RemoteCreating }

type RemoteState string

const (
	// RemoteCreating is a placeholder whose child the machine hasn't
	// confirmed yet.
	RemoteCreating RemoteState = "creating"
	// RemoteBoundState is one whose child the machine took, which this engine
	// follows.
	RemoteBoundState RemoteState = "bound"
	// RemoteLostState is one this engine no longer follows: its machine
	// refused it, deleted it, or failed to answer for it.
	RemoteLostState RemoteState = "lost"
)

type Message struct {
	ID    api.ID
	Text  string
	Mode  api.DispatchMode
	Pos   int64
	State QueueState
	Run   api.ID // set once claimed
	// Images go to the agent with Text, as refs to bytes the store keeps.
	Images []api.Image
}

// Equal is whether m and o are the same, images too.
func (m Message) Equal(o Message) bool {
	return m.ID == o.ID && m.Text == o.Text && m.Mode == o.Mode && m.Pos == o.Pos && m.State == o.State && m.Run == o.Run &&
		slices.EqualFunc(m.Images, o.Images, api.Image.Equal)
}

// waking is whether m is a wake that waits: a child's report the engine
// queued for the thread's next turn. A wake is held in AfterActive, which
// no client's message is: a client's held message is a Defer.
func (m Message) waking() bool { return m.State == QueueHeld && m.Mode == api.AfterActive }

// waiting is whether m is the user's and waits its turn: ready, or held
// by a stop or as a Defer. A wake is the engine's, and one claimed, sent
// or cancelled waits no more.
func (m Message) waiting() bool {
	return m.State == QueueReady || m.State == QueueHeld && m.Mode == api.Defer
}

type Request struct {
	ID         api.ID
	Run        api.ID
	Generation uint64
	Dedup      string
	Kind       string
	Body       json.RawMessage
	Answer     json.RawMessage
	State      api.RequestState
}

func (t Thread) Exists() bool { return !t.ID.IsZero() }

// Live is the run that holds the thread, or nil. At most one run is live and
// it is always the last.
func (t Thread) Live() *Run {
	if n := len(t.Runs); n > 0 && t.Runs[n-1].State != RunFinished {
		return &t.Runs[n-1]
	}
	return nil
}

func (t Thread) lastTurn() (Run, bool) {
	for i := len(t.Runs) - 1; i >= 0; i-- {
		if r := t.Runs[i]; r.State == RunFinished && !r.quiet() {
			return r, true
		}
	}
	return Run{}, false
}

func (t Thread) settled() bool { return t.Disposition.State == api.Settled }

// child is whether the thread is an agent's child: of a parent here, or
// of one on the machine its link came from.
func (t Thread) child() bool { return !t.Parent.IsZero() || t.Origin != nil }

// UserOwned is whether the thread answers to the user: one of theirs, or a
// child (local or linked from another machine) they took over.
func (t Thread) UserOwned() bool { return !t.child() || t.TakenOver }

// stopped is whether the thread's last run was stopped: by the user, or by
// the engine when it couldn't deliver an answer. A stop reached a run that
// completed as it landed too. A silent run since, such as an idle
// compaction, leaves it stopped: the user asked it nothing.
func (t Thread) stopped() bool {
	for i := len(t.Runs) - 1; i >= 0; i-- {
		if r := t.Runs[i]; !r.Silent {
			return r.State == RunFinished && (r.Signalled || r.Outcome == api.OutcomeInterrupted || r.Outcome == api.OutcomeAbandoned)
		}
	}
	return false
}

func (t Thread) slot() RunState {
	if r := t.Live(); r != nil {
		return r.State
	}
	return RunIdle
}

func (t Thread) runAt(id api.ID) int { return index(t.Runs, func(r Run) bool { return r.ID == id }) }

func (t Thread) quietRun(id api.ID) bool {
	i := t.runAt(id)
	return i >= 0 && t.Runs[i].quiet()
}

func (t Thread) messageAt(id api.ID) int {
	return index(t.Queue, func(m Message) bool { return m.ID == id })
}

func (t Thread) requestAt(id api.ID) int {
	return index(t.Requests, func(r Request) bool { return r.ID == id })
}

func (t Thread) Message(id api.ID) (Message, bool) {
	if i := t.messageAt(id); i >= 0 {
		return t.Queue[i], true
	}
	return Message{}, false
}

func (t Thread) Request(id api.ID) (Request, bool) {
	if i := t.requestAt(id); i >= 0 {
		return t.Requests[i], true
	}
	return Request{}, false
}

func index[T any](s []T, match func(T) bool) int {
	for i, v := range s {
		if match(v) {
			return i
		}
	}
	return -1
}

// next is the ready message that starts when the thread is idle.
func (t Thread) next() *Message {
	var best *Message
	for i := range t.Queue {
		if m := &t.Queue[i]; m.State == QueueReady && (best == nil || m.Pos < best.Pos) {
			best = m
		}
	}
	return best
}

// line is the messages of the user's that wait their turn, in the order
// they take it.
func (t Thread) line() []Message {
	var line []Message
	for _, m := range t.Queue {
		if m.waiting() {
			line = append(line, m)
		}
	}
	slices.SortStableFunc(line, func(a, b Message) int { return cmp.Compare(a.Pos, b.Pos) })
	return line
}

// holding is whether a message of the user's is held: by a stop, or sent
// as a Defer.
func (t Thread) holding() bool {
	return index(t.Queue, func(m Message) bool { return m.State == QueueHeld && m.Mode == api.Defer }) >= 0
}

// resumable is whether a resume would start something: the thread is
// idle and holds a message of the user's, or wakes a stop held.
func (t Thread) resumable() bool {
	if t.Live() != nil || t.settled() || t.Deleted {
		return false
	}
	return t.holding() || t.stopped() && index(t.Queue, Message.waking) >= 0
}

func (t Thread) openRequests(run api.ID) bool {
	for _, r := range t.Requests {
		if r.Run == run && r.State == api.RequestPending {
			return true
		}
	}
	return false
}

var wireRun = map[RunState]api.RunState{
	RunIdle:      api.RunIdle,
	RunStarting:  api.RunStarting,
	RunRunning:   api.RunRunning,
	RunWaiting:   api.RunWaiting,
	RunStopping:  api.RunStopping,
	RunUncertain: api.RunUncertain,
}

// View is the projection clients read.
func View(t Thread) api.Thread {
	v := api.Thread{
		ID:          t.ID,
		Workspace:   t.Workspace,
		Project:     t.Project,
		Branch:      t.Branch,
		Title:       t.Title,
		Revision:    t.Revision,
		OwnerEpoch:  t.OwnerEpoch,
		Model:       t.Model,
		Access:      t.Access,
		Run:         wireRun[t.slot()],
		Disposition: t.Disposition,
		UpdatedAt:   t.UpdatedAt,
		Deleted:     t.Deleted,
		Parent:      t.Parent,
		TakenOver:   t.TakenOver || t.Remote != nil && t.Remote.Taken,
		Tokens:      t.Tokens,
		Reported:    t.Reported,
		Confirmed:   t.Confirmed,
		Resumable:   t.resumable(),
		Role:        t.Role,
		Sweep:       cloneSweep(t.Sweep),
		LastSweep:   t.LastSweep,
	}
	if t.Context != (api.Context{}) {
		c := t.Context
		v.Context = &c
	}
	if r := t.Remote; r != nil {
		v.Remote = &api.Placement{Engine: r.Engine, Link: r.Link, Thread: r.Thread, Run: r.Run, Lost: r.Lost}
		v.Remote.Held = r.State == RemoteBoundState && r.Held
		switch {
		case r.State == RemoteBoundState && r.Silent && r.Slot != api.RunUncertain:
			// A silent run there shows nothing, as one here does.
			v.Run = api.RunIdle
		case r.State == RemoteBoundState:
			v.Run = r.Slot
		case r.State == RemoteCreating && !t.settled():
			v.Run = api.RunStarting
		}
		if r.Ended != nil {
			e := *r.Ended
			v.LastTurn = &e
		}
	}
	if t.Origin != nil {
		o := t.Origin.Origin
		v.Origin = &o
	}
	if r := t.Live(); r != nil {
		v.Turn = &api.Turn{Run: r.ID, Model: r.Model, Access: r.Access, Silent: r.quiet(), Dismissed: r.Dismissed}
	}
	if t.LastReport != nil {
		r := *t.LastReport
		v.LastReport = &r
	}
	if r, ok := t.lastTurn(); ok {
		v.LastTurn = &api.TurnResult{Run: r.ID, Model: r.Model, Access: r.Access, Outcome: r.Outcome, Ended: r.Ended, Limit: r.Limit, ResumeCancelled: r.ResumeCancelled}
	}
	for _, r := range t.Requests {
		if r.State == api.RequestPending {
			v.Requests = append(v.Requests, api.Request{
				ID: r.ID, Run: r.Run, Generation: r.Generation, Kind: r.Kind, Body: r.Body, State: r.State,
			})
		}
	}
	for _, m := range t.Queue {
		if m.State == QueueReady || m.State == QueueHeld {
			v.Queued++
		}
	}
	return v
}

func cloneSweep(s *api.SweepSchedule) *api.SweepSchedule {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

// normalizeSweep keeps an off schedule's prompt, so turning sweeps back
// on brings it back.
func normalizeSweep(s *api.SweepSchedule) *api.SweepSchedule {
	if s == nil || s.IntervalSeconds <= 0 && strings.TrimSpace(s.Prompt) == "" {
		return nil
	}
	c := *s
	return &c
}

func sweepEqual(a, b *api.SweepSchedule) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// NextSweepAt is when a Manager's next scheduled sweep is due as of now,
// or false when none is: not a manager, sweeps off, busy, settled,
// deleted, or holding queued work. A usage limit's continue, and a limit a
// dismissed wake hit, each hold the sweep until they pass.
func NextSweepAt(t Thread, now time.Time) (time.Time, bool) {
	if t.Role != api.RoleManager || t.Sweep == nil || t.Sweep.IntervalSeconds <= 0 ||
		t.Deleted || t.settled() || t.Remote != nil || t.Origin != nil {
		return time.Time{}, false
	}
	if t.Live() != nil || t.resumable() || t.next() != nil {
		return time.Time{}, false
	}
	base := t.LastSweep
	if t.UpdatedAt.After(base) {
		base = t.UpdatedAt
	}
	if lt, ok := t.lastTurn(); ok && lt.Ended.After(base) {
		base = lt.Ended
	}
	due := base.Add(time.Duration(t.Sweep.IntervalSeconds) * time.Second)
	if resets, ok := View(t).LimitResume(now); ok {
		if after := resets.Add(api.LimitOverdue + time.Nanosecond); after.After(due) {
			due = after
		}
	}
	if n := len(t.Runs); n > 0 {
		if l := t.Runs[n-1].Limit; l != nil && l.Resets.After(t.Runs[n-1].Ended) && now.Before(l.Resets) && l.Resets.After(due) {
			due = l.Resets
		}
	}
	return due, true
}
