package core

import (
	"context"
	"errors"
	"fmt"
	"os"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/launch"
)

// ReqID names a request so its Reply can find the requester. The client
// chooses it; 0 asks for no Reply.
type ReqID uint64

// ErrRefused marks every refusal: a request the model would not start (its
// session gone, its precondition failed, its transition refused). A
// Reply's Err matches it (errors.Is) exactly when the request was refused,
// which the model reports nowhere but in that Reply; a failure of the
// request's job does not match it, and the model has already shown that
// one in a Notice.
var ErrRefused = errors.New("request refused")

// refusedError is a refusal's error: its own message, matching ErrRefused
// and whatever it wraps.
type refusedError struct{ error }

func (e refusedError) Is(target error) bool { return target == ErrRefused }
func (e refusedError) Unwrap() error        { return e.error }

// ErrNoSession refuses a request naming an ID no loaded workspace holds:
// the session was removed, or its workspace closed, after the client last
// saw it. It matches ErrRefused.
var ErrNoSession error = refusedError{errors.New("no such session")}

// ErrUnavailable refuses a request the model cannot take: the daemon is
// stopping, or the client has lost it. It matches ErrRefused, so the TUI's
// refusal path shows it.
var ErrUnavailable error = refusedError{errors.New("the loom daemon is unavailable")}

// tracked carries a request's job result back to Deliver together with the
// request it answers.
type tracked struct {
	req    ReqID
	id     InstanceID
	result any
}

// issueResult is FetchIssue's job result.
type issueResult struct {
	issue github.Issue
	err   error
}

// track wraps job so its result reaches Deliver as a tracked result; nil
// for a nil job.
func (m *Model) track(req ReqID, id InstanceID, job Job) Job {
	if job == nil {
		return nil
	}
	return func() any { return tracked{req: req, id: id, result: job()} }
}

// deliverTracked handles a request's result as if it had arrived on its
// own, then answers the request (when it asked for a Reply).
func (m *Model) deliverTracked(t tracked) {
	if res, ok := t.result.(terminalResult); ok {
		t.result = m.recheckTerminal(t.req, t.id, res)
	}
	if res, ok := t.result.(flowSubmitResult); ok {
		t.result = m.recheckSubmit(res)
	}
	m.causedBy(t.req, func() { m.Deliver(t.result) })
	if t.req == 0 {
		return
	}
	r := Reply{Req: t.req, ID: t.id}
	r.Err, r.Notice = outcome(t.result)
	switch res := t.result.(type) {
	case RecoverResult:
		if res.Err == nil && res.Recovered != nil {
			r.ID = m.idOf(res.Recovered)
		}
	case issueResult:
		r.Issue = res.issue
	case turnsResult:
		r.Turns = res.page
	case chatsResult:
		r.Chats = res.index
	case chatArchiveResult:
		r.ChatArchive = res.archive
	case diffResult:
		r.Diff = res.patch
	case commandsResult:
		r.Commands = res.view
	case landResult:
		r.Landing = res.landing
	case mockupResult:
		r.Mockup = res.page
	case jobLogResult:
		r.JobLog = res.read
	case flowReadResult:
		r.Flow = res.view
	case flowsResult:
		r.Flows = res.view
	case flowDocResult:
		r.FlowDoc = FlowDocView{Path: res.doc.Path, Text: res.doc.Text, Cut: res.doc.Cut}
	case buildSweepResult:
		r.Sweep = res.report
	case terminalResult:
		r.Terminal = res.name
	}
	m.emit(r)
}

// outcome reads an operation's failure and notice out of its result.
func outcome(result any) (err, notice error) {
	switch r := result.(type) {
	case OpFailed:
		return r.Err, nil
	case KillResult:
		return nil, r.Notice
	case PauseResult:
		return nil, r.Notice
	case ResumeResult:
		return nil, r.Notice
	case RecoverResult:
		return r.Err, nil
	case MergeResult:
		return r.Err, nil
	case landResult:
		return r.err, nil
	case promptFailed:
		return r.err, nil
	case issueResult:
		return r.err, nil
	case turnsResult:
		return r.err, nil
	case chatsResult:
		return r.err, nil
	case chatArchiveResult:
		return r.err, nil
	case diffResult:
		return r.err, nil
	case commandsResult:
		return r.err, nil
	case mockupResult:
		return r.err, nil
	case jobLogResult:
		return r.err, nil
	case flowReadResult:
		return r.err, nil
	case flowsResult:
		return r.err, nil
	case flowDocResult:
		return r.err, nil
	case flowActResult:
		return r.err, nil
	case flowSubmitResult:
		return r.err, nil
	case *gateResult:
		return r.err, nil
	case buildSweepResult:
		return r.err, nil
	case terminalResult:
		return r.err, nil
	case resumeSkipped:
		return r.err, nil
	case resetResult:
		return r.err, nil
	}
	return nil, nil
}

// refuse answers a request the model won't start: with a Reply when one was
// asked for, else only in the log (as the TUI's own paths have always
// logged a refused transition). The Reply's Err matches ErrRefused.
func (m *Model) refuse(req ReqID, id InstanceID, err error) {
	if !errors.Is(err, ErrRefused) {
		err = refusedError{err}
	}
	if req == 0 {
		log.For("core").Info("request.refused", "id", uint64(id), "err", err)
		return
	}
	m.emit(Reply{Req: req, ID: id, Err: err})
}

// requestOp names an ID request for its precondition and its refusals
// ("kill x: …").
type requestOp string

const (
	opKill         requestOp = "kill"
	opPause        requestOp = "pause"
	opPush         requestOp = "push"
	opLand         requestOp = "land"
	opResume       requestOp = "resume"
	opRestart      requestOp = "restart"
	opRecover      requestOp = "recover"
	opMergeInto    requestOp = "merge into"
	opMergeFrom    requestOp = "merge from"
	opSend         requestOp = "send a prompt to"
	opInterrupt    requestOp = "interrupt"
	opReadTurns    requestOp = "read the conversation of"
	opReadChats    requestOp = "read the chats of"
	opExportChats  requestOp = "export the chats of"
	opReadDiff     requestOp = "read the diff of"
	opReadCommands requestOp = "list the commands of"
	opReadMockup   requestOp = "read the mockup of"
	opReadJobLog   requestOp = "read a job log of"
	opReadFlow     requestOp = "read a flow of"
	opReadFlows    requestOp = "read the flows"
	opReadFlowDoc  requestOp = "read a flow document of"
	opAnswer       requestOp = "answer"
	opCancelMsg    requestOp = "cancel a message to"
	opTerminal     requestOp = "open a terminal of"
	opAnswerFlow   requestOp = "answer a flow of"
	opResumeFlow   requestOp = "resume a flow of"
	opDiscussFlow  requestOp = "discuss a flow of"
)

// precondition checks inst against the gate the TUI puts on op today, and
// returns the refusal naming op, the session and why, or nil. Requests
// must check it before they change anything: TransitionTo is no guard,
// since every status may move to Loading, and some jobs assume what the
// gates ensure (a kill, push or merge needs a worktree, which a workspace
// terminal has none of). So the model refuses exactly what no key can do
// now. The gates are app/intents.go's:
//
//   - kill, pause, push and the merge target: selectedNotBusyNotWorkspace
//     (not a workspace terminal, not Loading or Deleting). That admits a
//     Paused session, and a Recoverable one, which a kill discards. A
//     merge target must also have started: runMergeSelected refuses one
//     whose worktree it can't get (GetGitWorktree), which an unstarted
//     one has none of.
//   - the merge source: mergeSourceRows (the same rule, per instance).
//   - resume: selectedResumable for a Paused session, a workspace terminal
//     included (the TUI routes a Recoverable one to recover).
//   - restart (ResumeWith): selectedPausedNotWorkspace, Paused and not a
//     workspace terminal.
//   - recover: selectedResumable for a Recoverable one.
//   - send: the prompt overlay's, quick input's and review's send-time
//     check, not Paused and its tmux session alive, here as started and
//     not Paused. Liveness is a tmux subprocess, which the model's
//     goroutine must not run: a send to a dead session fails in its job
//     and replies with that error. Answer and interrupt share the gate (no
//     key asks for either); cancelling a held message has no key either,
//     and takes send's gate.
//   - open a terminal: no key asks for one; the TUI's terminal pane makes its
//     shell for a started, active row with a worktree (ensureSessionLocked),
//     and a workspace terminal is not a session's shell.
//   - answer a flow and resume a flow: refused for a workspace terminal, as
//     the flow reads are; the request itself refuses what a flow command
//     needs and the session lacks (flowCommand).
//   - read the conversation and read the diff: no key reads them, so their
//     gates are the model's own. A conversation is read for a Claude session
//     that is not a workspace terminal; a diff or a land for a started
//     worktree session neither busy nor Paused or Recoverable, whose tree
//     may be gutted (an older loom's pause removed it), where git answers
//     for the enclosing repository.
//   - list the commands: send's, for a Claude session that is not a workspace
//     terminal, started, and neither busy nor Paused or Recoverable: only a
//     running Claude has a list to give, and the diff's refusals say why not.
func precondition(op requestOp, inst *session.Instance) error {
	st := inst.GetStatus()
	why := ""
	switch op {
	case opKill, opPause, opPush, opMergeInto, opMergeFrom:
		switch {
		case inst.IsWorkspaceTerminal:
			why = "not allowed on a workspace terminal"
		case st == session.Loading || st == session.Deleting:
			why = fmt.Sprintf("the session is busy (%s)", st)
		case op == opPause && (st == session.Paused || st == session.Recoverable):
			why = fmt.Sprintf("the session is not running (%s)", st)
		case op == opMergeInto && !inst.Started():
			why = "the session has not started"
		}
	case opResume, opRestart:
		switch {
		case op == opRestart && inst.IsWorkspaceTerminal:
			why = "not allowed on a workspace terminal"
		case st != session.Paused:
			why = fmt.Sprintf("the session is not paused (%s)", st)
		}
	case opRecover:
		switch {
		case inst.IsWorkspaceTerminal:
			why = "not allowed on a workspace terminal"
		case st != session.Recoverable:
			why = fmt.Sprintf("the session is not recoverable (%s)", st)
		}
	case opSend, opAnswer, opInterrupt, opCancelMsg:
		switch {
		case !inst.Started():
			why = "the session has not started"
		case st == session.Paused:
			why = "the session is paused"
		}
	case opReadTurns, opReadChats, opExportChats:
		switch {
		case inst.IsWorkspaceTerminal:
			why = "not allowed on a workspace terminal"
		case !session.IsClaudeProgram(inst.Program()):
			why = "the session does not run Claude"
		}
	case opReadCommands:
		switch {
		case inst.IsWorkspaceTerminal:
			why = "not allowed on a workspace terminal"
		case !session.IsClaudeProgram(inst.Program()):
			why = "the session does not run Claude"
		case st == session.Loading || st == session.Deleting:
			why = fmt.Sprintf("the session is busy (%s)", st)
		case st == session.Paused || st == session.Recoverable:
			why = fmt.Sprintf("the session is not running (%s)", st)
		case !inst.Started():
			why = "the session has not started"
		}
	case opReadMockup, opReadJobLog, opReadFlow, opReadFlowDoc, opAnswerFlow, opResumeFlow, opDiscussFlow:
		// A companion, a job and a flow's files can outlive any status of
		// its session.
		if inst.IsWorkspaceTerminal {
			why = "not allowed on a workspace terminal"
		}
	case opReadDiff, opLand:
		switch {
		case inst.IsWorkspaceTerminal:
			why = "not allowed on a workspace terminal"
		case st == session.Loading || st == session.Deleting:
			why = fmt.Sprintf("the session is busy (%s)", st)
		case st == session.Paused || st == session.Recoverable:
			why = fmt.Sprintf("the session is not running (%s)", st)
		case !inst.Started():
			why = "the session has not started"
		}
	case opTerminal:
		switch {
		case inst.IsWorkspaceTerminal:
			why = "not allowed on a workspace terminal"
		case st == session.Loading || st == session.Deleting:
			why = fmt.Sprintf("the session is busy (%s)", st)
		case st == session.Paused:
			why = "the session is paused"
		case st == session.Recoverable:
			why = fmt.Sprintf("the session is not running (%s)", st)
		case !inst.Started():
			why = "the session has not started"
		case inst.GetWorktreePath() == "":
			why = "the session has no worktree"
		}
	default:
		why = "unknown request"
	}
	if why == "" {
		return nil
	}
	return fmt.Errorf("%s %s: %s", op, inst.Title, why)
}

// admit resolves id for op: the instance and the loaded workspace holding
// it, once op's precondition holds. Otherwise it refuses the request
// (ErrNoSession for an id no loaded workspace holds) and ok is false.
func (m *Model) admit(op requestOp, id InstanceID, req ReqID) (inst *session.Instance, ws *Workspace, ok bool) {
	inst, ws = m.lookup(id)
	if inst == nil {
		m.refuse(req, id, ErrNoSession)
		return nil, nil, false
	}
	if err := precondition(op, inst); err != nil {
		m.refuse(req, id, err)
		return nil, nil, false
	}
	return inst, ws, true
}

// reply answers a request that finished at once.
func (m *Model) reply(req ReqID, r Reply) {
	if req == 0 {
		return
	}
	r.Req = req
	m.emit(r)
}

// Kill kills the session id: its pre-step moves it to Deleting at once (the
// spinner shows), and its job checks, kills and deletes the record
// (killInst), answering with a KillResult or OpFailed. A Recoverable
// session is discarded. Refused for a workspace terminal and a busy
// session (precondition), so a second Kill of the same session is refused
// while the first runs.
func (m *Model) Kill(id InstanceID, req ReqID) {
	inst, ws, ok := m.admit(opKill, id, req)
	if !ok {
		return
	}
	// The session's work-queue jobs go first, without waiting for them to
	// exit: the kill removes the worktree they run in.
	m.cancelOwnerJobs(map[InstanceID]bool{id: true}, "because the session was killed", false)
	pre, job := m.killInst(ws, inst)
	pre()
	m.spawn(m.track(req, id, job))
}

// Pause pauses the session id: it moves to Loading at once (a refused
// transition is logged and the pause runs anyway, as the TUI's path always
// did), then the job stops the agent and keeps its worktree (pauseInst,
// Instance.Pause). pauseInst is called before the transition, as the TUI's
// path does, so a failed pause reverts to the status the session had, not
// to Loading. Refused for a workspace terminal and a busy session
// (precondition).
func (m *Model) Pause(id InstanceID, req ReqID) {
	inst, ws, ok := m.admit(opPause, id, req)
	if !ok {
		return
	}
	// The session's work-queue jobs go first, without waiting for them to
	// exit: a paused agent can't take a result.
	m.cancelOwnerJobs(map[InstanceID]bool{id: true}, "because the session was paused", true)
	job := m.pauseInst(ws, inst)
	if err := inst.TransitionTo(session.Loading); err != nil {
		log.For("core").Warn("pause.preaction_transition_failed", "err", err)
	}
	m.spawn(m.track(req, id, job))
}

// Resume resumes the session id, which must be Paused (precondition; a
// Recoverable one is Recover's): it moves to Loading at once and the job
// resumes it (resumeIfLoadingInst), answering with a ResumeResult, or an
// OpFailed reverting to Paused. A workspace terminal is relaunched in its
// repository (session.Instance.Resume), the one way to bring back a terminal
// whose relaunch failed at its workspace's first open. The transition
// can't be refused from Paused; if it were, the request would be refused
// too.
func (m *Model) Resume(id InstanceID, req ReqID) {
	inst, ws, ok := m.admit(opResume, id, req)
	if !ok {
		return
	}
	if err := inst.TransitionTo(session.Loading); err != nil {
		log.For("core").Warn("resume.skipped", "err", err)
		m.refuse(req, id, fmt.Errorf("resume %s: %w", inst.Title, err))
		return
	}
	m.spawn(m.track(req, id, m.resumeIfLoadingInst(ws, inst)))
}

// ResumeWith resumes the session id with new launch options (the R flow):
// the program recomposed from base (applyLaunch), then as Resume. Its
// precondition is Resume's, but refuses a workspace terminal, whose launch
// follows its workspace's config; it is checked before the options are
// applied, so a refused request changes nothing.
func (m *Model) ResumeWith(id InstanceID, opts launch.Options, base string, req ReqID) {
	inst, ws, ok := m.admit(opRestart, id, req)
	if !ok {
		return
	}
	m.applyLaunch(inst, opts, base)
	if err := inst.TransitionTo(session.Loading); err != nil {
		log.For("core").Warn("resume.skipped", "err", err)
		m.refuse(req, id, fmt.Errorf("resume %s: %w", inst.Title, err))
		return
	}
	m.spawn(m.track(req, id, m.resumeIfLoadingInst(ws, inst)))
}

// Recover adopts the orphan id, which must be Recoverable (precondition):
// recoverInst moves it to Loading and its job adopts the worktree,
// answering with a RecoverResult. Its Reply names the adopted instance,
// which replaces id's row.
func (m *Model) Recover(id InstanceID, req ReqID) {
	inst, ws, ok := m.admit(opRecover, id, req)
	if !ok {
		return
	}
	job := m.recoverInst(ws, inst)
	if job == nil {
		m.refuse(req, id, fmt.Errorf("recover %s: its transition was refused", inst.Title))
		return
	}
	m.spawn(m.track(req, id, job))
}

// Merge merges source's branch into target's worktree (mergeInst). Each
// must pass its precondition, and they must differ, as the merge picker
// lists neither a busy session nor the target among the sources. The
// Reply names target.
func (m *Model) Merge(target, source InstanceID, req ReqID) {
	t, _, ok := m.admit(opMergeInto, target, req)
	if !ok {
		return
	}
	s, _ := m.lookup(source)
	if s == nil {
		m.refuse(req, target, ErrNoSession)
		return
	}
	if s == t {
		m.refuse(req, target, fmt.Errorf("merge %s: a session can't be merged into itself", t.Title))
		return
	}
	if err := precondition(opMergeFrom, s); err != nil {
		m.refuse(req, target, err)
		return
	}
	m.spawn(m.track(req, target, m.mergeInst(t, s)))
}

// Land lands the session id's branch on its local base branch (landInst),
// answering with the Reply's Landing. A non-empty head is the full SHA the
// requester reviewed (the diff's Head): the landing refuses a branch whose
// tip is another commit. Refused as the diff read is (precondition): a
// gutted tree would answer for the enclosing repository.
func (m *Model) Land(id InstanceID, head string, req ReqID) {
	inst, _, ok := m.admit(opLand, id, req)
	if !ok {
		return
	}
	m.spawn(m.track(req, id, m.landInst(inst, head)))
}

// SendPrompt types text into the session id's pane and presses Enter
// (sendPromptInst). A failure is a notice, and the Reply's Err; a success
// replies with none. Refused for a session not started or Paused
// (precondition).
func (m *Model) SendPrompt(id InstanceID, text string, req ReqID) {
	inst, _, ok := m.admit(opSend, id, req)
	if !ok {
		return
	}
	m.spawn(m.track(req, id, m.sendPromptInst(inst, text)))
}

// NewInstance describes an instance to create (Create).
type NewInstance struct {
	Title   string
	Path    string // the repository it works in
	Program string // the base program; Launch is composed onto it
	Prompt  string // sent once it has started
	Branch  string // the branch picker's choice; "" for a new branch
	Issue   int    // the GitHub issue it was made from, 0 for none
	BaseRef string // a full commit SHA to cut the new branch from; "" for the base branch's tip. Excludes Branch
	// CreatedBy is the integration token that makes the session, "" for
	// every other creator; recorded whether or not Start is set.
	CreatedBy string
	// MCPServers are the MCP servers of the session's Claude config, written
	// to a file at create (session/mcp_config.go). Their values are secrets,
	// never logged; nil for no file.
	MCPServers map[string]session.MCPServer
	// Instructions is text put in the session's system prompt at every
	// launch (session/instructions.go), written to a file at create; "" for
	// none. Never logged, and no refusal quotes it.
	Instructions string
	// Launch is the Session Launch Options choice. Its account and branch
	// prefix are recorded on the instance; the rest is composed onto
	// Program with the account's remote-control auth (applyLaunch). Only
	// with Start.
	Launch launch.Options
	// Start starts it at once (the creation flows). Without it the
	// instance is added unstarted (a script's ctx:new_instance).
	Start bool
}

// createWS builds an instance in ws from spec, adds it, and (with Start)
// configures and starts it: the owner is stamped now, and the start's
// completion is a StartResult as before. The Reply comes at once and names
// the new instance. A ws the model does not serve (an unknown ID) is
// refused, and so is one being reset, whose job removes every worktree, and
// a title ws already holds. It returns the new instance's ID, false when it
// refused.
func (m *Model) createWS(ws *Workspace, spec NewInstance, req ReqID) (InstanceID, bool) {
	if !m.isLoadedWS(ws) {
		m.refuse(req, 0, fmt.Errorf("create %s: its workspace is not served", spec.Title))
		return 0, false
	}
	if ws.resetting {
		m.refuse(req, 0, fmt.Errorf("create %s: its workspace is being reset", spec.Title))
		return 0, false
	}
	// Here, on the loop, and not only in a client: two creates can both pass
	// a client's check of its views before either lands, and two sessions
	// under one title share a tmux session name. Before the MCP check, so a
	// second create of a title never touches the first's config file.
	if ws.byTitle(spec.Title) != nil {
		m.refuse(req, 0, fmt.Errorf("%s already has a session titled %q", ws.Label(), spec.Title))
		return 0, false
	}
	cfgDir := ""
	if ws.ctx != nil {
		cfgDir = ws.ctx.ConfigDir
	}
	if len(spec.MCPServers) > 0 {
		if err := m.mcpCreateRefusal(ws, cfgDir, spec); err != nil {
			m.refuse(req, 0, err)
			return 0, false
		}
	}
	if spec.Instructions != "" {
		if err := m.instructionsCreateRefusal(ws, cfgDir, spec); err != nil {
			m.refuse(req, 0, err)
			return 0, false
		}
	}
	inst, err := session.NewInstance(session.InstanceOptions{
		Title:     spec.Title,
		Path:      spec.Path,
		Program:   spec.Program,
		Prompt:    spec.Prompt,
		Branch:    spec.Branch,
		ConfigDir: cfgDir,
		BaseRef:   spec.BaseRef,
	})
	if err != nil {
		m.refuse(req, 0, err)
		return 0, false
	}
	if spec.Issue != 0 {
		inst.SetIssue(spec.Issue)
	}
	inst.SetCreatedBy(spec.CreatedBy)
	// Before ws.add, so no save can record a Program naming a missing file.
	mcpPath := ""
	if len(spec.MCPServers) > 0 {
		var err error
		mcpPath, err = session.WriteMCPConfig(cfgDir, inst.Title, spec.MCPServers)
		if err != nil {
			// The error names the step and the path, never a value.
			log.For("core").Warn("create.mcp_write_failed", "title", spec.Title, "err", err)
			m.refuse(req, 0, errMCPWrite)
			return 0, false
		}
	}
	if spec.Start {
		m.applyLaunch(inst, spec.Launch, spec.Program)
		// Always recorded, edited or not, so branch composition has a single
		// source of truth instead of a re-read of config.json in git.
		inst.SetBranchPrefix(spec.Launch.BranchPrefix)
		if err := inst.TransitionTo(session.Loading); err != nil {
			log.For("core").Warn("create.transition_failed", "title", spec.Title, "err", err)
		}
	}
	if mcpPath != "" {
		// After applyLaunch: SetLaunchOptions rebuilds Program from its base
		// and would drop the flag.
		program := inst.Program()
		inst.SetProgram(session.BuildMCPConfigCommand(program, mcpPath))
		if inst.Program() == program {
			if err := os.Remove(mcpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.For("core").Warn("create.mcp_remove_failed", "title", spec.Title, "err", err)
			}
			m.refuse(req, 0, errMCPWrite)
			return 0, false
		}
	}
	if spec.Instructions != "" {
		// Last of the writes, so a refusal above leaves no file, and before
		// ws.add, so no save records the field without its file.
		if err := session.WriteInstructions(cfgDir, inst.Title, spec.Instructions); err != nil {
			// The error names the step and the path, never the text.
			log.For("core").Warn("create.instructions_write_failed", "title", spec.Title, "err", err)
			if mcpPath != "" {
				if err := os.Remove(mcpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					log.For("core").Warn("create.mcp_remove_failed", "title", spec.Title, "err", err)
				}
			}
			m.refuse(req, 0, errInstructionsWrite)
			return 0, false
		}
		inst.SetInstructions(true)
	}
	ws.add(inst)
	if spec.Issue != 0 {
		m.applyGitHubState()
	}
	id := m.idOf(inst)
	m.reply(req, Reply{ID: id})
	if spec.Start {
		m.causedBy(req, func() { m.spawn(m.startInst(inst, ws)) })
	}
	return id, true
}

// errMCPWrite is the refusal when a create's MCP config file could not be
// written or named: fixed text, since the real error may sit near a secret.
var errMCPWrite = errors.New("mcp_servers: the config file could not be written")

// mcpCreateRefusal is the refusal of a create that carries MCP servers, decided
// from the spec before any file is written: invalid servers, a program that is
// not Claude, a workspace with no config dir or whose load failed, or a title whose config path
// another record (started, paused, starting or preserved) or a failed start's
// unfinished removal holds. Texts are fixed and name no value.
func (m *Model) mcpCreateRefusal(ws *Workspace, cfgDir string, spec NewInstance) error {
	if err := session.ValidateMCPServers(spec.MCPServers); err != nil {
		return err
	}
	if !session.IsClaudeProgram(spec.Program) {
		return errors.New("mcp_servers: the workspace's program is not Claude")
	}
	return m.titleFilesRefusal(ws, cfgDir, spec.Title, errMCPWrite, errMCPClash)
}

// titleFilesRefusal is the refusal of a create that writes files named after
// its title (its MCP config, its instructions), decided before any is
// written: writeErr for a workspace with no config dir or whose load failed,
// clashErr for a title whose file names another record (started, paused,
// starting or preserved) or a failed start's unfinished removal holds. Two
// titles share their files exactly when they share an MCP config path, so
// that path is the key for both kinds (Model.mcpHeld).
func (m *Model) titleFilesRefusal(ws *Workspace, cfgDir, title string, writeErr, clashErr error) error {
	if cfgDir == "" {
		return writeErr
	}
	// The clash check below reads the titles the storage holds, which a
	// failed load leaves out: the file written could be an unreadable
	// record's, so a latched workspace takes no such create.
	if ws.loadErr != nil || (ws.storage != nil && ws.storage.WritesRefused()) {
		return writeErr
	}
	path := session.MCPConfigPath(cfgDir, title)
	if m.mcpHeld[path] > 0 {
		return clashErr
	}
	titles := make(map[string]bool)
	claimTitles(titles, ws)
	for held := range titles {
		if session.MCPConfigPath(cfgDir, held) == path {
			return clashErr
		}
	}
	return nil
}

var errMCPClash = errors.New("mcp_servers: another session of the workspace holds this session's name")

// errInstructionsWrite and errInstructionsClash are a create's refusals for
// its instructions, as errMCPWrite and errMCPClash are for its MCP servers:
// fixed text, since the real error may sit near the text.
var (
	errInstructionsWrite = errors.New("instructions: the file could not be written")
	errInstructionsClash = errors.New("instructions: another session of the workspace holds this session's name")
)

// instructionsCreateRefusal is the refusal of a create that carries
// instructions, decided from the spec before any file is written: a text
// session.ValidateInstructions refuses, a program that is not Claude or
// that names a system-prompt file of its own (Claude reads only one), or
// titleFilesRefusal's.
func (m *Model) instructionsCreateRefusal(ws *Workspace, cfgDir string, spec NewInstance) error {
	if err := session.ValidateInstructions(spec.Instructions); err != nil {
		return err
	}
	if !session.IsClaudeProgram(spec.Program) {
		return errors.New("instructions: the workspace's program is not Claude")
	}
	if session.HasPromptFileFlag(spec.Program) {
		return errors.New("instructions: the workspace's program names its own system-prompt file")
	}
	return m.titleFilesRefusal(ws, cfgDir, spec.Title, errInstructionsWrite, errInstructionsClash)
}

// applyLaunch records chosen launch options on inst: the program composed
// from base with the chosen account's remote-control auth, the env toggles,
// and the account. Moved from app's applyChosenLaunch (deleted in stage 1C
// package C).
func (m *Model) applyLaunch(inst *session.Instance, opts launch.Options, base string) {
	inst.SetLaunchOptions(launch.Compose(opts, m.RCAuthFor(opts.Account), base, inst.Title), opts.HeadroomProxy, opts.CacheTTL1h)
	inst.SetAccount(opts.Account)
}

// FetchIssue reads issue n of repo through gh (github.View) in a job and
// answers with the Reply's Issue (or Err).
func (m *Model) FetchIssue(repo string, n int, req ReqID) {
	var r internalexec.Executor = internalexec.Default{}
	if m.ghExec != nil {
		r = m.ghExec
	}
	m.spawn(m.track(req, 0, fetchIssueJob(repo, n, r)))
}

// fetchIssueJob is FetchIssue's job, with its executor injectable for tests.
func fetchIssueJob(repo string, n int, r internalexec.Executor) Job {
	return func() any {
		is, err := github.View(context.Background(), repo, n, r)
		return issueResult{issue: is, err: err}
	}
}
