package core

import (
	"fmt"

	"github.com/aidan-bailey/loom/feedback"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/buildsweep"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/mockup"
	"github.com/aidan-bailey/loom/session/transcript"
)

// Event is something the TUI must apply to its view after a model call.
// The TUI applies them in order (app.applyCoreEvent).
type Event interface{ coreEvent() }

// Notice is a line for the error bar: Err as an error (shown longer the
// longer it is, and logged), or else Info as an info line. Req names the
// request whose job it reports on (a failed job, a stash it forgot), 0 for
// one the model raised on its own: a server sends a request's notices to
// the client that made it alone.
type Notice struct {
	Err  error
	Info string
	Req  ReqID
}

func (Notice) coreEvent() {}

// InstancesChanged reports that instances were added, removed or replaced,
// or that a lifecycle operation moved their status. The TUI repoints its
// panes and menu at the selection (instanceChanged); with Relayout it also
// asks for the window size again (tea.RequestWindowSize), as the old
// completion did.
type InstancesChanged struct{ Relayout bool }

func (InstancesChanged) coreEvent() {}

// ClientsStale reports that instances stopped being active (killed,
// paused, reverted): the TUI releases the pane clients no active instance
// needs (prunePanes).
type ClientsStale struct{}

func (ClientsStale) coreEvent() {}

// SessionLaunched reports that the tmux session of the instance ID was
// (re)launched or reattached while a loaded workspace holds it, so any
// pane client from before watched the session it replaced: the TUI gives
// it a fresh one (replacePane).
type SessionLaunched struct {
	ID InstanceID
}

func (SessionLaunched) coreEvent() {}

// Reactivated reports that a failed operation put the instance ID back to
// its previous status. A tick may have pruned its client while it was
// Deleting or Loading, so the TUI ensures one (ensurePane, a no-op unless
// the instance is active).
type Reactivated struct {
	ID InstanceID
}

func (Reactivated) coreEvent() {}

// Started reports a start that succeeded. Owner names the workspace that
// holds the instance (0 when unknown); the TUI attaches its client, and
// selects it or says where it started. ID and Title are the instance's.
// Req is the request that started it (a Create), 0 for none: only the
// client that asked selects the row and attaches inline, while every
// client attaches its pane.
type Started struct {
	Req   ReqID
	ID    InstanceID
	Title string
	Owner WorkspaceID
	// OwnerLabel names the owner in notices ("global" when unknown).
	OwnerLabel string
	// PromptNotSent is the start's first prompt when it was not sent: its
	// trust prompt stayed open (sendInitialPrompt). The session runs, and
	// the person must send the prompt; it rides on Started rather than a
	// notice of its own, which a client could read too late or overwrite.
	PromptNotSent string
}

func (Started) coreEvent() {}

// PromptNotSentNotice is what a client tells the person when the start's
// first prompt was not sent (PromptNotSent), "" when it was.
func (s Started) PromptNotSentNotice() string {
	if s.PromptNotSent == "" {
		return ""
	}
	return fmt.Sprintf("the first prompt for %s was not sent: its trust prompt is still open. Answer it, then send the prompt yourself: %s", s.Title, s.PromptNotSent)
}

// Recovered reports an orphan adopted into its placeholder's row. Req,
// Owner, ID and Title are as for Started. Paused is set when adoption
// could only mark the record Paused (its session and worktree were gone).
type Recovered struct {
	Req    ReqID
	ID     InstanceID
	Title  string
	Owner  WorkspaceID
	Paused bool
	// OwnerLabel is as for Started.
	OwnerLabel string
}

func (Recovered) coreEvent() {}

// StatusesChanged reports that instance statuses may have moved (a probe,
// a hook scan, a roster answer): the TUI refreshes its tab statuses and
// peer sections (updateTabBarStatuses).
type StatusesChanged struct{}

func (StatusesChanged) coreEvent() {}

// Alive lists the IDs of instances whose tmux session a probe found
// alive. The TUI re-attaches the client of any whose client is not
// attached (a reattach failed after a full-screen attach, or the client's
// pump hit EOF on a session since relaunched under its name), unless a
// full-screen attach owns it. Source names the probe for the TUI's log
// ("tick", "dead_event").
type Alive struct {
	IDs    []InstanceID
	Source string
}

func (Alive) coreEvent() {}

// HealthChecked reports that a health tick's probe landed and was
// applied. The loop arms the next tick then, so probes never overlap; the
// TUI refreshes the workbench's diff tab.
type HealthChecked struct{}

func (HealthChecked) coreEvent() {}

// GitHubChanged carries the GitHub poll's state whenever a poll lands
// (and on the first Sync): the TUI refreshes an open issue picker, and a
// replica answers the GitHub queries from it.
type GitHubChanged struct {
	View GitHubView
}

func (GitHubChanged) coreEvent() {}

// QueueChanged carries the work queue whenever it changed (a job submitted,
// started, settled or cancelled, the caps edited, the running jobs' usage
// sampled) and on the first Sync: the TUI keeps it for the work view
// (home.queue), and a replica answers Queue from it. The view holds no job's
// environment.
type QueueChanged struct {
	View QueueView
}

func (QueueChanged) coreEvent() {}

// FeedbackChanged carries the feedback inbox whenever it changed (a note
// filed or grouped, a thread closed or fixed, the grouper's state) and on
// the first Sync: the TUI keeps it for the feedback view (home.feedback),
// and a replica answers Feedback from it.
type FeedbackChanged struct {
	View FeedbackView
}

func (FeedbackChanged) coreEvent() {}

// AccountsChanged carries the account state whenever the registry, an
// account's auth, sync report or usage, or the Claude program changed
// (and on the first Sync): the TUI refreshes every view showing accounts
// (refreshAccountViews) and whether account UI shows at all
// (ui.SetShowAccounts), and a replica answers the account queries from
// it.
type AccountsChanged struct {
	View AccountsView
}

// ModelChanged carries the model's own state (the default account's
// remote-control auth, the workspace registry, the web settings and the
// build sweep's setting) whenever it changed, and on the first Sync. A
// replica answers those queries from it; the TUI refreshes an open
// settings overlay's Build Sweep row.
type ModelChanged struct {
	View ModelView
}

func (ModelChanged) coreEvent() {}

func (AccountsChanged) coreEvent() {}

// WorkspacesChanged carries every served workspace's view, in serve order,
// whenever any of them (or the served set) changed since the last Sync.
// Sync puts it first, ahead of ViewsChanged, so the appliers of everything
// after it see the new workspace views. Which of them a client shows is
// its own state.
type WorkspacesChanged struct {
	Views []WorkspaceView
}

func (WorkspacesChanged) coreEvent() {}

// ViewsChanged carries a served workspace's instance views, in display
// order, whenever any of them changed since the last Sync. The TUI replaces
// its store for that workspace with Views, when it shows the workspace. Sync puts these first in the
// events it returns, so the appliers of the events that follow see the new
// views.
type ViewsChanged struct {
	// WS names the workspace: the TUI's slot for it.
	WS    WorkspaceID
	Views []InstanceView
}

func (ViewsChanged) coreEvent() {}

// JobRoute is where a submission's result goes, as the submitter reads it:
// "" from a daemon that doesn't say, or when no message was asked for.
type JobRoute string

// The routes of a job's result.
const (
	RouteAgent   JobRoute = "agent"   // back to the subagent in the view's Agent
	RouteMain    JobRoute = "main"    // to the main conversation, which submitted it
	RouteUnknown JobRoute = "unknown" // to the main conversation, since loom can't tell who did, or its mod can't send to the subagent
	RouteNone    JobRoute = "none"    // nowhere: the submitter takes no messages
	RouteNoMod   JobRoute = "no-mod"  // nowhere now: the session's mod isn't connected
)

// Reply answers a request made with a ReqID: at once when the request is
// refused, when it finishes for a long operation. ID names the instance it
// concerns (for Create the new one, for Recover the adopted one). Err is
// the failure. Notice is what a success must still show (a stash it could
// not drop). Issue is FetchIssue's result, Turns ReadTurns' page, Diff
// ReadDiff's patch, Mockup ReadMockup's page, JobLog ReadJobLog's read and
// Sweep SweepBuilds' report, Terminal EnsureTerminal's shell (its tmux
// name), Landing Land's result, Interrupted Interrupt's outcome. Job is
// SubmitJob's new job (0 for every other request), whose Notice is the owner
// warning. The notices the TUI shows for an operation are emitted as usual;
// the Reply is for the requester that waits on it.
type Reply struct {
	Req    ReqID
	ID     InstanceID
	Err    error
	Notice error
	Issue  github.Issue
	Turns  transcript.Page
	Diff   git.Patch
	Mockup mockup.Page
	JobLog sched.LogRead
	Sweep  buildsweep.Report
	Job    sched.JobID
	// Route is where SubmitJob's job sends its result; empty on every other
	// reply and on a refusal.
	Route   JobRoute
	Beliefs sched.BeliefsPage
	Agent   AgentPage
	// Note is the note FileFeedback filed.
	Note feedback.NoteID
	// Message is Send's answer: the ID of the message it delivered (held, or
	// handed to Claude), which names it to the undelivered list and its
	// requests; empty on every other reply and on a refusal.
	Message string
	// Flow, Flows and FlowDoc are ReadFlow's, ReadFlows' and ReadFlowDoc's
	// answers.
	Flow    FlowView
	Flows   FlowsView
	FlowDoc FlowDocView
	// Watch is ReadWatch's answer.
	Watch WatchView
	// LandQueue is the land queue requests' answer: ReadLandQueue's view, and
	// with Entry and Existed an add's, retry's or cancel's.
	LandQueue LandQueueView
	// Terminal is EnsureTerminal's answer: the tmux name of the session's
	// shell, tmux.ToLoomTmuxName(tmux.TerminalSessionName(title)); empty on
	// every other reply and on a refusal.
	Terminal string
	// Enrollment is EnrollWorker's answer: the single-use token, when it
	// expires and the origin the worker dials; zero on every other reply and
	// on a refusal.
	Enrollment WorkerEnrollment
	// WorkspaceRemote is SetWorkspaceRemote's and GetWorkspaceRemote's
	// answer: the workspace's setting as kept; zero on every other reply and
	// on a refusal.
	WorkspaceRemote WorkspaceRemote
	// WorkerFrames is WorkerConnected's and WorkerReport's answer: the frames
	// the web layer sends the worker after the request, in order; empty on
	// every other reply and on a refusal.
	WorkerFrames []wire.Frame
	// Chats is ReadChats' answer: every conversation and subagent transcript
	// of the session's Claude project dir; zero on every other reply and on a
	// refusal.
	Chats transcript.Index
	// ChatArchive is ExportChats' answer: the session's chat archive zip as
	// the export left it; zero on every other reply and on a refusal.
	ChatArchive session.ChatArchive
	// Landing is Land's answer: the base branch, its tip after landing and
	// whether the branch was already on it; zero on every other reply and on a
	// refusal.
	Landing git.Landing
	// Pushed is Push's answer: the branch and the full SHA pushed to origin;
	// zero on every other reply, on a refusal and on a failed push.
	Pushed git.Pushed
	// Commands is ReadCommands' answer: the slash commands the session's
	// Claude lists, each marked with whether a chat may run it; zero on every
	// other reply and on a refusal.
	Commands CommandsView
	// Interrupted is Interrupt's answer: true when the session's loom mod cut
	// a running turn; false on every other reply, on a refusal, and when no
	// turn was running.
	Interrupted bool
}

// FlowDocView is one of a flow's documents (flowview.ReadDoc): its path,
// its text, and whether the text was cut at flowview.DocLimit.
type FlowDocView struct {
	Path string
	Text string
	Cut  bool
}

func (Reply) coreEvent() {}

// Answered is the end of the turn a message sent with Wait opened (Send):
// Claude's answer and why the turn ended ("answer", "aborted", "error",
// "refusal"). Req names the Send; a server sends it to that client alone.
// Messages Claude merged into one turn each get one, with the same answer.
type Answered struct {
	Req    ReqID
	ID     InstanceID
	Text   string
	Reason string
}

func (Answered) coreEvent() {}

// WorkerOrder is an order for a remote job worker: Frame (an offer, a cancel,
// a drain or an ack) is to be sent on Worker's connection. The model
// publishes it for the web layer, which holds the connections; a server
// enqueues it only to a web connection, so no TUI or CLI command is sent an
// offer's argv and environment. It names no request, is never coalesced, and
// has no TUI applier. Each order is idempotent, keyed by its job and attempt:
// the model sends the assignment again at every connect.
type WorkerOrder struct {
	Worker string
	Frame  wire.Frame
}

func (WorkerOrder) coreEvent() {}

// EventTypes returns a zero value of every concrete Event type: what a
// codec decodes events into, by type name. TestAllEventsListsEveryEvent
// keeps it complete.
func EventTypes() []Event {
	return []Event{
		AccountsChanged{}, Alive{}, Answered{}, ClientsStale{}, GitHubChanged{},
		HealthChecked{}, InstancesChanged{}, ModelChanged{}, Notice{},
		QueueChanged{}, FeedbackChanged{}, Reactivated{}, Recovered{}, Reply{}, SessionLaunched{}, Started{},
		StatusesChanged{}, ViewsChanged{}, WorkerOrder{}, WorkspacesChanged{},
	}
}
