package core

import (
	"time"

	"github.com/aidan-bailey/loom/attention"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/costs"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/subagent"
)

// InstanceID names one record: a hash of its workspace's canonical config
// dir, its title and its creation time (idOf), so every daemon over one
// disk gives it the same ID and a client that rejoins another daemon keeps
// naming the same sessions. A request naming an ID can't reach another
// instance: a same-titled one in another workspace differs by config dir,
// and one created under the title of an instance killed meanwhile by
// creation time (a collision between two live records probes to the next
// free value). 0 is never assigned; the TUI uses it for a draft row.
type InstanceID uint64

// PushView is a session's push state (core/push.go). Auto is whether its
// workspace has push_on_commit on, so a reader can tell "off" from "not
// pushed yet". Head is the full SHA last pushed to origin and At when, ""
// and zero before the first push since the daemon started; Head changes
// only after a push succeeded. Err is the latest attempt's error, "" once a
// push succeeds, and ErrAt when it happened.
type PushView struct {
	Auto  bool
	Head  string
	At    time.Time
	Err   string
	ErrAt time.Time
}

// InstanceView is an instance as a client sees it: a value copied out of the
// model (viewOf) carrying everything the TUI renders or gates a key on, and
// nothing that acts. Clients change an instance only through requests that
// name its ID. The model publishes each workspace's views when they change
// (Sync, ViewsChanged).
type InstanceView struct {
	ID    InstanceID
	Title string
	// CreatedAt is when the record was made (Instance.CreatedAt), which its
	// ID hashes with its title and workspace.
	CreatedAt time.Time
	// RepoPath is the repository the session works in (Instance.Path).
	RepoPath     string
	WorktreePath string
	// WorktreeRepoPath is the repository root its worktree belongs to, as
	// git resolved it when the worktree was made (GitWorktree.GetRepoPath):
	// RepoPath through symlinks, or the root above a subdirectory. "" until
	// the instance has started, and for a workspace terminal. Lua's
	// worktree handle is built on it.
	WorktreeRepoPath string
	Branch           string
	// TmuxSession is the agent's tmux session name ("" before it has one);
	// pane clients attach by it. SessionProgram is the program that session
	// was launched with, which picks the client's adapter (its
	// pending-prompt pattern); Program can already name a new one after R.
	TmuxSession    string
	SessionProgram string
	Program        string
	Status         session.Status
	// StatusSince is when Status was entered (zero: not this process).
	StatusSince time.Time
	// StatusReported is set when Claude's hooks or roster have an opinion
	// on the status (Instance.ClaudeStatus). Without one the TUI may show its
	// own pane-scraped status instead (its ladder overlay).
	StatusReported bool
	WaitReason     string
	// WaitDetail is what the permission request behind a Prompting session
	// asks to do, in one line (Instance.WaitDetail): a Bash command's first
	// line, a file path or a URL. Empty for any other wait.
	WaitDetail string
	// Asks are the dialogs the session's Claude holds open that the phone
	// can answer (core/asks.go), oldest first; nil for none.
	Asks []AskView
	// Undelivered are the web and CLI messages the session's Claude has not
	// read yet, held, queued or failed (core/sends.go), oldest first; nil
	// for none.
	Undelivered []UndeliveredView
	// Mockup is the session's brainstorm companion as the model last found
	// it (core/mockup.go); Screen "" means none.
	Mockup MockupView
	// Flows are the flows of the session's worktree as the model last
	// found them (core/flows.go), newest first; nil for none.
	Flows []FlowSummary
	// Usage is the session's cost at API list prices, its tokens and its
	// estimated share of its account's plan windows, as the last cost pass
	// found them (core/session_costs.go). nil for a session that is not
	// Claude or is a workspace terminal, has no chat dir or transcript yet,
	// had a file fail to read in the last pass, or before the first pass.
	Usage *costs.SessionUsage
	// Interrupted is when loom last cut this session's running turn
	// (Interrupt), zero for none. In memory only: zero after a stop, a
	// relaunch or a daemon restart, and never in state.json.
	Interrupted time.Time
	// RemoteSession is the ID in the session's Remote Control link,
	// https://claude.ai/code/<RemoteSession>. The model takes it from the
	// roster's entry for the worktree (session.RosterEntry.RemoteSession),
	// so it is empty whenever the roster has none and clears when the roster
	// does, as the roster's status does.
	RemoteSession  string
	LastMessage    string
	HasLastMessage bool
	// Verdict is the stop classifier's verdict on the turn LastMessage
	// ended (attention.NeedsYou, Done, Waiting or Stopped), "" for none;
	// VerdictGist is its one line. VerdictPending is set while a call for
	// that turn waits or runs, and VerdictStop names the turn (its Stop's
	// time), so a client acts once per turn. All are zero unless
	// HasLastMessage.
	Verdict        string
	VerdictGist    string
	VerdictPending bool
	VerdictStop    time.Time
	Subagents      []subagent.View
	// Diff is the latest diff stats, valid when HasDiff.
	Diff          git.DiffStats
	HasDiff       bool
	GitHub        github.State
	Ahead, Behind int
	ParityKnown   bool
	Issue         int
	Account       string
	CreatedBy     string // the integration token that created the session, "" for every other
	// Head is the full SHA of the session branch's tip
	// (Instance.UpdateHead), "" while unknown: read on every health tick
	// while the session runs, and once by the tick after it pauses.
	Head string
	// Push is the session's push state (core/push.go): what was last
	// pushed to origin and the latest attempt's error. In memory only, so
	// zero after a daemon restart until the first push.
	Push PushView
	// Conversation is Claude's ID of the session's conversation and
	// TranscriptPath the file Claude writes it to, both from the launch's
	// latest SessionStart and "" before one.
	Conversation        string
	TranscriptPath      string
	HeadroomProxy       bool
	CacheTTL1h          bool
	IsWorkspaceTerminal bool
	Started             bool
	// Bell is the TUI's own overlay (a bell rang in the pane since it was
	// last focused). The model never sets it.
	Bell bool
}

// FlowSummary is one of a session's flows (flowview.Summary) with what
// only the model knows: Lost when its run says it runs while its engine
// job has ended or left the queue, Spent, the run's last priced total
// (valid when Priced), and Card, the owner's card while the run waits for
// an answer (core/flow_cards.go), nil for none. Summary.Kind says whether the
// engine behind Run (and Lost, Spent and Card) is a run's or a draft's.
type FlowSummary struct {
	flowview.Summary
	Lost   bool
	Spent  float64
	Priced bool
	Card   *FlowCard
}

// FlowCard is a flow run's question for the owner (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md §7): a parked
// run's open question, or, as FlowCardEngineLost, a lost engine the daemon
// could not resume. Key names the question, so an answer lands only on the
// one its sender saw; Ask, Reading and Recommend are the manager's words
// when it handed the question over (Text is the question itself); Words and
// FreeText are the answer's form (flowrun.AnswerForm), and Paths and Words
// may be nil. A pipeline's card (the FlowCardGate… kinds,
// FlowCardPipelineEnded and FlowCardPipelineUnreadable) has the pipeline's id
// as its Run, the file's stem for an unreadable record.
//
// What the owner answers from (card discussion spec
// docs/superpowers/specs/2026-12-02-manager-card-discussion-design.md §1):
// Context is the manager's account of what went wrong, Options its fixes in
// the answer's form (the one Recommend names marked), Meanings what each of
// Words does (the engine's own line, flowcore.WordMeaning), and Thread the
// owner's discussion with the manager so far. Discuss says a message can be
// sent (a spec and turns left), Replying that the last turn still replies.
type FlowCard struct {
	// Run is the id of the run or draft that asks.
	Run       string
	Key       string
	Kind      string
	Story     string
	Text      string
	Ask       string
	Reading   string
	Recommend string
	Paths     []string
	Words     []string
	FreeText  bool
	Context   string
	Options   []FlowOption
	Meanings  map[string]string
	Thread    []FlowTurn
	// Earlier is how many older entries of the discussion Thread leaves out:
	// a view carries only the newest within flowThreadMax.
	Earlier  int
	Discuss  bool
	Replying bool
}

// FlowOption is one answer a card offers: Answer is what is sent as the
// answer, Note what it does with its pro and con. Redo marks the draft's
// ready redo of a manager step that failed on form, Recommended the one the
// manager would pick.
type FlowOption struct {
	Answer      string
	Note        string
	Redo        bool
	Recommended bool
}

// FlowTurn is one entry of a card's discussion: the owner's message (Owner),
// or the manager's reply, with the options it proposes, Replying while its
// turn runs, or Failed with why its turn ended without one.
type FlowTurn struct {
	Owner    bool
	Text     string
	Options  []FlowOption
	Replying bool
	Failed   string
}

// FlowCardEngineLost is the Kind of the card for a run whose engine is lost
// and whose automatic resume failed or was refused: its Key is
// "engine:<engine job id>", its Paths the engine job's log, its only word
// "resume", and its Text how the engine ended.
const FlowCardEngineLost = "engine-lost"

// The Kinds of a pipeline's cards (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md T6), each shown
// ahead of the engine's own card.
const (
	// FlowCardGateDraft is the first gate: the record is submitted. Its Key is
	// "gate:<id>:submitted", its words approve and cancel, its Text the
	// skeleton, and it takes free text (the send-back note).
	FlowCardGateDraft = "gate-draft"
	// FlowCardGateRun is the second gate: the record is drafted. Its Key is
	// "gate:<id>:drafted", its words start and cancel.
	FlowCardGateRun = "gate-run"
	// FlowCardPipelineEnded shows an ended, undismissed record whose plan
	// still shows the pipeline's own engine: its Key is "ended:<id>", its only
	// word done, its Text the outcome, the cost and the next part.
	FlowCardPipelineEnded = "pipeline-ended"
	// FlowCardPipelineUnreadable shows a record that can't be used (it fails to
	// load, or its engine state is gone): its Key is "pipeline:<path>", it has
	// no words, and nothing moves until it is fixed by hand.
	FlowCardPipelineUnreadable = "pipeline-unreadable"
)

// FlowView is ReadFlow's answer: a flow's board, its cost box, and the
// times of its steps' jobs that the queue still holds.
type FlowView struct {
	Detail flowview.FlowDetail
	Costs  flowview.Costs
	Times  map[sched.JobID]JobTimes
}

// JobTimes is a job's start and end, zero until each happens, and why it
// waits while it is queued or held (the queue view's JobView.Waiting), so a
// waiting step can say why (usage-limit hold spec §2).
type JobTimes struct {
	Started time.Time
	Ended   time.Time
	Waiting string
}

// FlowsView is ReadFlows' answer: every served session's flows and the
// host's past runs, newest first.
type FlowsView struct {
	Live    []LiveFlow
	History []flowview.PastRun
}

// LiveFlow is one session's flow, with the session it belongs to.
type LiveFlow struct {
	Instance InstanceID
	Title    string
	Flow     FlowSummary
}

// MockupView is the screen a session's brainstorm companion serves and its
// mtime. Fresh: the screen changed at or after the start of the session's
// latest turn (Instance.TurnStart), so a new turn leaves it behind; never
// fresh when this process has seen no turn start.
type MockupView struct {
	Screen  string
	Changed time.Time
	Fresh   bool
}

// Paused reports whether the view's status is Paused.
func (v InstanceView) Paused() bool { return v.Status == session.Paused }

// StatusAge is how long the instance has been in its status, 0 when no
// transition was observed this process (as Instance.StatusAge).
func (v InstanceView) StatusAge() time.Duration {
	if v.StatusSince.IsZero() {
		return 0
	}
	return time.Since(v.StatusSince)
}

// Active reports whether the instance is running for the purposes of the
// background jobs and the TUI's pane clients: started, and not Paused,
// Deleting, Recoverable or Loading. It is activeInstance's and
// statusEligible's rule, for a view.
func (v InstanceView) Active() bool {
	switch v.Status {
	case session.Paused, session.Deleting, session.Recoverable, session.Loading:
		return false
	}
	return v.Started
}

// NeedsYou reports whether v waits on the person: a dialog Claude holds
// open (Prompting), a stopped turn whose last message asks for them (the
// stop classifier's needs_you), or a flow run parked on a question for them
// (HasFlowCard; a pipeline's card counts, as every card does), whatever the
// session is doing but being killed. The TUI's
// attention, the overview's jump, the tab bar, the PWA's group and its pushes
// all read it.
func (v InstanceView) NeedsYou() bool {
	return v.Status == session.Prompting || (v.Status == session.Ready && v.Verdict == attention.NeedsYou) ||
		(v.Status != session.Deleting && v.HasFlowCard())
}

// HasFlowCard reports whether any of v's flows has a card for the owner: an
// engine's question or a pipeline's gate, end or unreadable record alike.
func (v InstanceView) HasFlowCard() bool {
	for _, f := range v.Flows {
		if f.Card != nil {
			return true
		}
	}
	return false
}
