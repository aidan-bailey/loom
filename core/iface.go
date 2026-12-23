package core

import (
	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/feedback"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/buildsweep"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/launch"
	"github.com/aidan-bailey/loom/session/transcript"
)

// Core is the session model as its clients use it: every method the TUI
// calls. It is value-typed: every parameter and result, and every Event,
// is plain data a client could be sent from another process, never the
// model's own objects (TestCoreIsValueTyped). Instances are named by
// InstanceID and seen as InstanceView values, workspaces by WorkspaceID
// and WorkspaceView; the registry and accounts cross as copies, and every
// change is a request. *Loop, the model on its own goroutine, implements
// it in process: every call is a round trip over that goroutine, the
// model runs its own jobs and tick, and Loop.Wakes says when to Sync. The
// core/rpc client implements it over a connection (daemon stage 2). The
// model is booted before any client connects (Model.Boot) and starts its
// background work when its loop does (Loop.Begin): neither is a client's.
//
// The rpc package is generated from this file. A method's line comment
// says how a client serves it:
//   - rpc:local answers from the client's replica of the published state
//     (Snapshot, then the state events);
//   - rpc:cast is sent one way, with no reply, and publishes nothing, so a
//     cast must change no published state: it marks, names or starts what
//     publishes on its own when it lands;
//   - rpc:client never leaves the client (Sync returns the events it
//     received);
//   - every other method is a request, whose reply follows the events it
//     produced.
//
// Parameter names are the wire's field names.
type Core interface {
	// The loop: the TUI drains the model when the loop wakes it and after
	// every message.
	Sync() []Event // rpc:client

	// Workspaces: every one the model serves, by ID, and the requests that
	// open one, save them all, register, unregister, rename or reset one
	// and write the registry. Which of them a client shows (its tabs, or
	// the workspace it shows while none is open) is the client's own
	// state.
	Workspaces() []WorkspaceView                    // rpc:local
	Workspace(id WorkspaceID) (WorkspaceView, bool) // rpc:local
	IsLoaded(id WorkspaceID) bool                   // rpc:local
	Open(id WorkspaceID) (WorkspaceView, error)
	SaveForQuit() error
	Registry() RegistryView // rpc:local
	ReloadRegistry() error
	Register(name, dir string) (WorkspaceView, error)
	Unregister(name string) error
	RenameWorkspace(from, to string) error
	Reset(id WorkspaceID, req ReqID) error
	PersistOpenList(names []string)
	SetLastUsed(name string) error

	// A workspace's settings, UI prefs and help screens.
	SaveSettings(id WorkspaceID, settings config.Settings) error
	SetUIPrefs(id WorkspaceID, prefs config.UIPrefs) error
	SetHelpScreensSeen(id WorkspaceID, seen uint32) error

	// Instances: their views, and every lifecycle action as a request by
	// ID, answered by a Reply when it carries a ReqID.
	Views(id WorkspaceID) []InstanceView     // rpc:local
	View(id InstanceID) (InstanceView, bool) // rpc:local
	Create(id WorkspaceID, spec NewInstance, req ReqID)
	Kill(id InstanceID, req ReqID)
	Pause(id InstanceID, req ReqID)
	Resume(id InstanceID, req ReqID)
	ResumeWith(id InstanceID, opts launch.Options, base string, req ReqID)
	Recover(id InstanceID, req ReqID)
	Merge(target, source InstanceID, req ReqID)
	Push(id InstanceID, req ReqID)
	// Land fast-forwards the session's local base branch to its branch's
	// tip; a non-empty head (the diff's Head) refuses a tip that moved since.
	// An older server may ignore head, and its landing overwrites ignored
	// files in the base's checkout: its callers are the daemon's own web
	// layer, of the same build, and `loom session land`, which sends nothing
	// to a server whose hello doesn't say that it keeps them
	// (rpc.Hello.KeepsWork).
	Land(id InstanceID, head string, req ReqID)
	SendPrompt(id InstanceID, text string, req ReqID)
	Send(id InstanceID, msg Message, req ReqID)
	// Interrupt cuts the session's running turn through its loom mod; the
	// Reply follows the mod's outcome (Reply.Interrupted).
	Interrupt(id InstanceID, req ReqID)
	// Answer answers a dialog the session's Claude holds open (an
	// InstanceView.Asks entry) from the phone; the Reply follows once the
	// session's loom mod took the answer.
	Answer(id InstanceID, ask string, answer AskAnswer, req ReqID)
	// CancelMessage takes a held message (an InstanceView.Undelivered entry
	// with Held) out before it reaches the session's Claude; one no longer
	// held is refused.
	CancelMessage(id InstanceID, msg string, req ReqID)
	FetchIssue(repo string, number int, req ReqID)
	// A session's conversation, its worktree's diff and its brainstorm
	// companion's page, read for the client that asks: the Reply's Turns
	// (transcript.Read), Diff (Instance.ReadPatch, against the base commit
	// or, with git.AgainstHead, the branch's head) and Mockup
	// (mockup.Fetch).
	ReadTurns(id InstanceID, query transcript.Query, req ReqID)
	// A session's chats for a caller that copies them before the session
	// goes: the Reply's Chats lists every conversation and subagent
	// transcript in its Claude project dir (transcript.List), and
	// ExportChats refreshes its chat archive zip and answers where it is,
	// the Reply's ChatArchive (Instance.ExportChat).
	ReadChats(id InstanceID, req ReqID)
	ExportChats(id InstanceID, req ReqID)
	ReadDiff(id InstanceID, against git.DiffAgainst, req ReqID)
	// The slash commands a session's Claude lists, each marked with whether a
	// chat may run it (send's rules): the Reply's Commands.
	ReadCommands(id InstanceID, req ReqID)
	ReadMockup(id InstanceID, req ReqID)
	// A job of session id's output.log, the Reply's JobLog (sched.ReadLog):
	// its tail when after < 0, else the bytes from after.
	ReadJobLog(id InstanceID, job sched.JobID, after int64, req ReqID)
	// EnsureTerminal makes sure session id's worktree shell runs (the tmux
	// session tmux.TerminalSessionName(title), shared with the TUI's terminal
	// pane) and answers with its tmux name in the Reply's Terminal. Refused
	// for a session that is not started and active with a worktree, for a
	// shell another session holds, and when tmux cannot say.
	EnsureTerminal(id InstanceID, req ReqID)
	// A session's flows, read for the client that asks (spec
	// 2026-11-09-flow-visualisation): one flow's board with its cost box,
	// the Reply's Flow; every served session's flows and the host's past
	// runs, the Reply's Flows; one of a flow's documents, the Reply's
	// FlowDoc.
	ReadFlow(id InstanceID, plan string, req ReqID)
	ReadFlows(req ReqID)
	ReadFlowDoc(id InstanceID, plan string, doc string, req ReqID)
	// A parked flow run's question answered as its owner, and a lost engine
	// queued again: each runs this binary's `loom flow run` in the session's
	// worktree (spec 2026-11-25-flow-pipeline §7), and the Reply comes when
	// the command ends, its Err the command's first stderr line.
	AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID)
	ResumeFlow(id InstanceID, run string, req ReqID)
	// SubmitFlow writes the pipeline record for the design session
	// submit.Launch resolves to (spec 2026-11-25-flow-pipeline T2); its
	// Reply's ID is that session's, and every refusal matches ErrRefused.
	SubmitFlow(submit FlowSubmit, req ReqID)
	// A message about a parked question to the manager: `loom flow run
	// discuss`, whose Reply comes once the turn is queued; the reply shows
	// on the card (FlowCard.Thread).
	DiscussFlow(id InstanceID, run string, key string, text string, req ReqID)
	// Delete idle and paused sessions' unused Rust executables now, or
	// with DryRun list them: the Reply's Sweep (buildsweep.Report).
	SweepBuilds(opts buildsweep.Options, req ReqID)
	// The build sweep's setting, the global config's threshold (0 for
	// off), and the request that sets it whichever workspace asks.
	BuildSweep() BuildSweepView // rpc:local
	// The archives' health: how many archive bases fail to be written, and
	// the one failing longest (zero while every base is healthy).
	ArchiveHealth() ArchiveView // rpc:local
	ConfigureBuildSweep(afterHours int) error

	// Claude status and the tick: what the TUI's pane events tell the
	// model, and the selected row the model's health tick favours.
	SetSelected(id InstanceID)     // rpc:cast
	MarkOutput(sessionName string) // rpc:cast
	PaneOutput(id InstanceID)      // rpc:cast
	PaneQuiet(id InstanceID)       // rpc:cast
	VerifyDead(id InstanceID)      // rpc:cast

	// The default account's remote-control auth, which sessions launch
	// with.
	RCAuth() session.RemoteControlAuth // rpc:local

	// GitHub: the poll's results, a poll sooner, and a repository the
	// poll covers from now on.
	GitHubSnapshot(repo string) (github.Snapshot, bool) // rpc:local
	GitHubErr(repo string) error                        // rpc:local
	GitHubUnavailable() bool                            // rpc:local
	GitHubUnavailableReason() string                    // rpc:local
	ExpediteGitHub()                                    // rpc:cast
	WatchGitHub(repo string)                            // rpc:cast

	// Accounts: the registry, each account's auth, sync, usage and env,
	// and the account requests.
	AccountNames() AccountNames                         // rpc:local
	AccountsLoaded() bool                               // rpc:local
	HasExtraAccounts() bool                             // rpc:local
	Account(name string) (account.Account, bool)        // rpc:local
	RCAuthFor(acct string) session.RemoteControlAuth    // rpc:local
	AccountLoggedOut(acct string) bool                  // rpc:local
	AccountSync(name string) (account.SyncReport, bool) // rpc:local
	AccountUsage(name string) (account.Usage, error)    // rpc:local
	AccountEnv(name string) ([]string, error)           // rpc:local
	ClaudeProgram() string                              // rpc:local
	CredentialOverride() string                         // rpc:local
	RunningAsAccount() string                           // rpc:local
	ReloadAccounts()
	RequestAccountsRefresh(withDefault bool) // rpc:cast
	RequestUsageProbe()                      // rpc:cast
	AddAccount(name string) (string, error)
	RemoveAccount(name string, force bool) error
	SetDefaultAccount(name string) error

	// The web layer (internal/web): its settings and the devices paired to
	// it, and the requests that change them. Web answers from the replica
	// (the view travels in ModelView, so no event of its own); a pairing
	// code, the one secret a request returns, lives in the model's memory
	// only.
	Web() WebView // rpc:local
	ConfigureWeb(listen, origin string) error
	PairDevice(name string) (Pairing, error)
	RevokeDevice(name string) error
	// ConfigureIntegration sets where the integration API listens (any IP
	// literal and port; "" turns it off, keeping the tokens) and writes
	// web.json. Every success bumps WebView.Integration.Rev, which makes the
	// web layer rebind.
	ConfigureIntegration(listen string) error
	// AddIntegrationToken mints a token for the integration API under name
	// and returns it once: the unpadded base64url of 32 random bytes, of
	// which the model keeps only the SHA-256.
	AddIntegrationToken(name string) (string, error)
	// RevokeIntegrationToken drops the token called name, so its bearer is
	// refused from then on.
	RevokeIntegrationToken(name string) error
	// ConnectWeaver stores Weaver's origin (no path) and a `wvk_` Loom Agent
	// key in weaver.json and starts memory sync with them; a value that does
	// not parse is refused (ErrRefused) with a text that quotes neither. The
	// key is never published: IntegrationView carries only the URL.
	ConnectWeaver(url string, apiKey string) error
	// DisconnectWeaver forgets the Weaver connection and stops memory sync.
	DisconnectWeaver() error
	// ReportMemoryWrite says the session launched as launch wrote the memory
	// file path in dir (agent "" is Claude's main thread); the syncer pushes
	// it to Weaver. It changes no published state.
	ReportMemoryWrite(launch string, dir string, path string, agent string) // rpc:cast
	// SetWebTerminal turns the web terminal on or off and writes web.json.
	// It never bumps WebView.Rev, so the layer neither rebinds nor ends its
	// streams; the layer follows WebView.Terminal.
	SetWebTerminal(on bool) error
	// EnrollWorker makes a single-use token for a remote job worker the owner
	// starts by hand and answers with it in the Reply's Enrollment: the token,
	// when it expires, and the web origin the worker dials. The token is
	// the one secret the reply carries; the model keeps only its hash. Refused
	// (ErrRefused) while the web has no origin, while MaxPendingEnrollments
	// tokens wait, and while MaxWorkers workers are enrolled. The ReqID must
	// be set: nobody else could receive the token.
	EnrollWorker(req ReqID)
	// SetWorkspaceRemote sets the remote-jobs setting of the registered
	// workspace called name, whole (set replaces what was kept), and writes
	// remote.json; the Reply's WorkspaceRemote is what is stored. Refused
	// (ErrRefused) for an unknown name, more than sched.MaxRemoteEnv env
	// names or remote.MaxPatterns patterns, a name sched.ValidEnvName
	// refuses, a pattern remote.ValidPattern refuses, and while remote.json is
	// left alone.
	SetWorkspaceRemote(name string, set WorkspaceRemote, req ReqID)
	// GetWorkspaceRemote answers with the setting of the registered
	// workspace called name in the Reply's WorkspaceRemote: the zero one (off,
	// no lists) when none is kept. Refused for an unknown name and while
	// remote.json is left alone.
	GetWorkspaceRemote(name string, req ReqID)
	// WorkerConnected is the web layer reporting that a remote job worker's
	// connection, numbered conn (the layer's serial, unique within a daemon
	// run), has said hello. The Reply's WorkerFrames are what the layer sends
	// the worker next, in order: the welcome, a drain when the worker's build
	// is not the daemon's, then the worker's assignment again (an ack for the
	// job it holds, the offer for one it has not started, a cancel for one it
	// holds that the daemon does not). Refused (ErrRefused) for a worker that
	// is not enrolled, whose credential has expired, or whose current
	// connection is newer than conn: the older one changes nothing.
	WorkerConnected(worker string, conn uint64, hello wire.Hello, req ReqID)
	// WorkerReport hands the model a frame the worker sent after its hello on
	// connection conn; the Reply's WorkerFrames answer it. A frame that names
	// a job and attempt the worker does not run now changes nothing and is
	// answered with a cancel for that attempt. Refused for a worker that said
	// no hello, a conn older than the worker's current connection (it changes
	// nothing), a frame that is invalid or no report, and an exit the model
	// could not record.
	WorkerReport(worker string, conn uint64, frame wire.Frame, req ReqID)
	// WorkerDisconnected reports that connection conn of the worker has ended.
	// It starts the worker's grace period, unless conn is no longer the
	// worker's current connection: a newer one replaced it. It changes no
	// published state.
	WorkerDisconnected(worker string, conn uint64) // rpc:cast

	// The work queue (package sched, owned by the model): its published
	// state, which a replica answers, and the requests that change it. Each
	// request is answered at once, with its refusal when it is refused.
	// SubmitJob's Reply carries the new job's ID (Job) and, in Notice, the
	// warning for a submission from a launch no served session holds.
	Queue() QueueView // rpc:local
	SubmitJob(spec sched.Submit, req ReqID)
	CancelJob(id sched.JobID, from CancelFrom, req ReqID)
	MoveJobToFront(id sched.JobID, req ReqID)
	// ControlJob starts a queued job now, parks or unparks a waiting one,
	// or pauses or resumes a running one (job controls spec).
	ControlJob(control JobControl, req ReqID)
	NotifyJob(id sched.JobID, req ReqID)
	SetSchedulerCaps(s config.SchedulerSettings, req ReqID)
	// Turn job borrowing (scheduler.borrow) on or off in the global
	// config.json, whichever workspace asks (borrow setting spec).
	ConfigureBorrow(on bool) error
	// The work queue's beliefs (smart scheduler spec §7): the Reply's
	// Beliefs holds the beliefs q selects and the advisor's track record;
	// ForgetBelief drops one.
	ReadBeliefs(q sched.BeliefQuery, req ReqID)
	ForgetBelief(id sched.SignatureID, req ReqID)
	// The agent's state and its last limit calls, newest first: the
	// Reply's Agent (smart scheduler spec §16).
	ReadAgent(limit int, req ReqID)

	// Feedback from sessions (session feedback spec): the inbox, which a
	// replica answers, and the requests that change it. FileFeedback's
	// Reply carries the new note (Note); FixThread's Reply and Started are
	// a Create's. FixThread's model and effort ("" for the workspace's
	// own) are the launch's, as `loom session new` takes them.
	// CloseThread's reason ("" for none, else one line of at most
	// feedback.MaxCloseReason bytes) is stored with the closed thread.
	// PublishThread's issue is an issue URL or <owner>/<name>#<N>; it links
	// the thread to that issue and marks it published.
	Feedback() FeedbackView // rpc:local
	FileFeedback(note FeedbackNote, req ReqID)
	PublishThread(thread feedback.ThreadID, issue string, through feedback.NoteID, req ReqID)
	CloseThread(thread feedback.ThreadID, reason string, req ReqID)
	FixThread(thread feedback.ThreadID, workspace, model, effort string, req ReqID)

	// The issue watcher (spec 2026-11-13-issue-watcher): the workspace's
	// switch, written to its own config.json, and a read of its state,
	// the Reply's Watch (a WatchView). With dryRun the read is the
	// actions the next tick would take, none taken.
	SetWatch(id WorkspaceID, on bool, req ReqID)
	ReadWatch(id WorkspaceID, dryRun bool, req ReqID)

	// The land queue (spec 2026-12-15-land-queue): the workspace's switch,
	// a read of the queue, and an entry added, retried or cancelled. Each
	// answers with the Reply's LandQueue.
	SetLandQueue(id WorkspaceID, on bool, req ReqID)
	ReadLandQueue(id WorkspaceID, req ReqID)
	AddLandQueue(id WorkspaceID, add landq.Add, req ReqID)
	RetryLandQueue(id WorkspaceID, entry int64, req ReqID)
	CancelLandQueue(id WorkspaceID, entry int64, req ReqID)
}

var _ Core = (*Loop)(nil)
