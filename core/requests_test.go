package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/launch"
	"github.com/aidan-bailey/loom/session/transcript"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// run executes the jobs of out and delivers their results, returning what
// the model produced after them.
func run(m *Model, out Out) Out {
	for _, j := range out.Jobs {
		m.Deliver(j())
	}
	return m.Drain()
}

func replies(out Out) []Reply {
	var rs []Reply
	for _, ev := range out.Events {
		if r, ok := ev.(Reply); ok {
			rs = append(rs, r)
		}
	}
	return rs
}

func TestRequests_AnUnknownIDIsRefused(t *testing.T) {
	m := NewForTest(Options{})
	m.Kill(99, 5)
	assert.Equal(t, []Reply{{Req: 5, ID: 99, Err: ErrNoSession}}, replies(m.Drain()))
	m.Kill(99, 0) // no reply wanted
	assert.Empty(t, replies(m.Drain()))
}

// TestRequests_RefusalsMatchErrRefused: every refusal's Err matches
// ErrRefused, its own message kept (a gone session, a failed precondition);
// a failure of the request's job does not, since the model already
// reported it in a Notice.
func TestRequests_RefusalsMatchErrRefused(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	busy, failing := newInst(t, "busy"), unkillableInst(t, "failing")
	require.NoError(t, busy.TransitionTo(session.Loading))
	ws.add(busy)
	ws.add(failing)
	m.SetWorkspacesForTest(ws)

	m.Kill(99, 1)
	m.Kill(m.idOf(busy), 2)
	rs := replies(m.Drain())
	require.Len(t, rs, 2)
	assert.ErrorIs(t, rs[0].Err, ErrRefused, "a gone session is a refusal")
	assert.ErrorIs(t, rs[0].Err, ErrNoSession)
	assert.ErrorIs(t, rs[1].Err, ErrRefused, "so is a failed precondition")
	assert.EqualError(t, rs[1].Err, "kill busy: the session is busy (Loading)", "its message is kept")
	assert.NotErrorIs(t, rs[1].Err, ErrNoSession)

	m.CancelMessage(99, "0123456789abcdef", 4)
	m.CancelMessage(m.idOf(busy), "0123456789abcdef", 5)
	rs = replies(m.Drain())
	require.Len(t, rs, 2)
	assert.ErrorIs(t, rs[0].Err, ErrRefused, "a cancel to a gone session is a refusal")
	assert.ErrorIs(t, rs[0].Err, ErrNoSession)
	assert.ErrorIs(t, rs[1].Err, ErrRefused, "so is a cancel failing send's precondition")
	assert.EqualError(t, rs[1].Err, "cancel a message to busy: the session has not started")

	m.Kill(m.idOf(failing), 3) // admitted; its job fails (its branch is checked out)
	out := run(m, m.Drain())
	rs = replies(out)
	require.Len(t, rs, 1)
	require.Error(t, rs[0].Err)
	assert.NotErrorIs(t, rs[0].Err, ErrRefused, "a job's failure is no refusal")
	assert.Contains(t, out.Events, Event(Notice{Err: rs[0].Err, Req: 3}), "the model reported it itself, naming the request")
}

// TestKill_RepliesWhenItFinishes: the Reply comes when the kill job's result
// lands, not when the request is made (here an unstarted instance, which
// the job removes).
func TestKill_RepliesWhenItFinishes(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(inst)

	m.Kill(id, 7)
	out := m.Drain()
	assert.Empty(t, replies(out), "no reply before the job finishes")
	assert.Equal(t, session.Deleting, inst.GetStatus(), "the pre-step ran")
	require.Len(t, out.Jobs, 1)

	rs := replies(run(m, out))
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(7), rs[0].Req)
	assert.Equal(t, id, rs[0].ID)
	assert.NoError(t, rs[0].Err)
}

// TestPause_AFailedPauseRevertsToTheStatusItHad: Pause takes the job (and
// with it the status a failure reverts to) before it moves the session to
// Loading, as the TUI's path does, so a failed pause does not leave the
// session stuck in Loading.
func TestPause_AFailedPauseRevertsToTheStatusItHad(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x") // unstarted: Instance.Pause refuses it
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(inst)

	m.Pause(id, 6)
	out := m.Drain()
	assert.Equal(t, session.Loading, inst.GetStatus(), "the spinner shows at once")
	assert.Empty(t, replies(out))
	require.Len(t, out.Jobs, 1)

	rs := replies(run(m, out))
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(6), rs[0].Req)
	assert.Error(t, rs[0].Err)
	assert.Equal(t, session.Ready, inst.GetStatus(), "reverted to the status it had, not to Loading")
}

// TestPause_AFailedFinalSaveFinishesThePause: Instance.Pause reports a
// final save that failed after the agent was stopped as a Notice. The
// pause is done: the reply carries no error, the session stays Paused (a
// revert showed a dead agent as Running and gave the TUI a client for it),
// and the save's failure is shown.
func TestPause_AFailedFinalSaveFinishesThePause(t *testing.T) {
	rec := &recordingInstanceStorage{failOn: 2, failErr: errors.New("no space left on device")}
	storage, err := session.NewStorage(rec, t.TempDir())
	require.NoError(t, err)
	ws := NewWorkspace(WorkspaceParts{Storage: storage})
	inst := startedInst(t, "p", "claude")
	ws.add(inst)
	m := NewForTest(Options{})
	m.SetWorkspacesForTest(ws)

	m.Pause(m.idOf(inst), 6)
	out := run(m, m.Drain())

	rs := replies(out)
	require.Len(t, rs, 1)
	assert.NoError(t, rs[0].Err)
	assert.Equal(t, session.Paused, inst.GetStatus())
	assert.NotContains(t, out.Events, Event(Reactivated{ID: m.idOf(inst)}))
	assert.True(t, slices.ContainsFunc(out.Events, func(e Event) bool {
		n, ok := e.(Notice)
		return ok && n.Err != nil && strings.Contains(n.Err.Error(), "no space left on device")
	}), "the failed save is shown")
}

// TestPauseAndResume_KeepASessionCreatedWhileTheyRan: a pause's or resume's
// job saves seconds after the request (Pause archives Claude's temp dir and
// chats in between). It used to save the workspace's list as it stood at
// the request, dropping from state.json a session created meanwhile, until
// the next save; a daemon stopped first lost its record. Each saves only
// its own record now.
func TestPauseAndResume_KeepASessionCreatedWhileTheyRan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		inst  func(t *testing.T) *session.Instance
		begin func(m *Model, id InstanceID)
	}{
		{"pause", func(t *testing.T) *session.Instance { return startedInst(t, "a", "claude") }, func(m *Model, id InstanceID) { m.Pause(id, 1) }},
		{"resume", func(t *testing.T) *session.Instance {
			inst := startedInst(t, "a", "claude")
			require.NoError(t, inst.Pause(nil))
			return inst
		}, func(m *Model, id InstanceID) { m.Resume(id, 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := storedWorkspace(t, "w")
			a := tc.inst(t)
			ws.add(a)
			m := NewForTest(Options{})
			m.SetWorkspacesForTest(ws)
			require.NoError(t, m.saveWS(ws))

			tc.begin(m, m.idOf(a))
			out := m.Drain()
			b := startedInst(t, "b", "claude")
			ws.add(b)
			require.NoError(t, m.saveWS(ws), "as the new session's start saves")
			rs := replies(run(m, out))
			require.Len(t, rs, 1)
			require.NoError(t, rs[0].Err, "fixture: the %s succeeds", tc.name)

			assert.Contains(t, string(ws.state.(*config.State).GetInstances()), `"title":"b"`, "the session created meanwhile is still on disk")
		})
	}
}

// TestResume_ShowsTheSpinnerAndRepliesOnlyWhenItFinishes: Resume moves the
// session to Loading at once and queues the resume; the Reply waits for it.
func TestResume_ShowsTheSpinnerAndRepliesOnlyWhenItFinishes(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := pausedInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	m.Resume(m.idOf(inst), 8)
	out := m.Drain()
	assert.Equal(t, session.Loading, inst.GetStatus())
	assert.Len(t, out.Jobs, 1)
	assert.Empty(t, replies(out), "no reply before the resume finishes")
}

// TestRecover_RepliesWithTheAdoptedInstance: a Recover's Reply names the
// instance that replaced the placeholder. It is the placeholder's record
// rebuilt, so it answers to the placeholder's ID.
func TestRecover_RepliesWithTheAdoptedInstance(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	placeholder, adopted := pausedInst(t, "x"), pausedInst(t, "x")
	ws.add(placeholder)
	m.SetWorkspacesForTest(ws)
	pid := m.idOf(placeholder)

	m.spawn(m.track(4, pid, func() any {
		return RecoverResult{Placeholder: placeholder, Owner: ws, OldTitle: "x", Recovered: adopted}
	}))
	out := run(m, m.Drain())
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(4), rs[0].Req)
	assert.NoError(t, rs[0].Err)
	assert.Equal(t, m.idOf(adopted), rs[0].ID)
	var rec []Recovered
	for _, ev := range out.Events {
		if r, ok := ev.(Recovered); ok {
			rec = append(rec, r)
		}
	}
	require.Len(t, rec, 1)
	assert.Equal(t, ReqID(4), rec[0].Req, "Recovered names the request, for the client that made it")
	assert.Equal(t, pid, rs[0].ID, "the same record, so the same ID")
	assert.Same(t, adopted, ws.instances()[0], "the adoption was applied before the reply")
}

func TestCreate_RepliesWithTheNewIDAndStarts(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)

	m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: "claude", Prompt: "hi", Start: true,
		Launch: launch.Options{BranchPrefix: "me/"}}, 3)
	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	require.NotZero(t, rs[0].ID)
	v, ok := m.View(rs[0].ID)
	require.True(t, ok)
	assert.Equal(t, "new", v.Title)
	assert.Equal(t, session.Loading, v.Status)
	assert.Len(t, out.Jobs, 1, "the start job")
}

func TestCreate_WithoutStartLeavesItUnstarted(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)

	m.createWS(ws, NewInstance{Title: "s", Path: t.TempDir(), Program: "claude"}, 4)
	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	v, _ := m.View(rs[0].ID)
	assert.False(t, v.Started)
	assert.Equal(t, session.Ready, v.Status)
	assert.Empty(t, out.Jobs)
}

func TestCreate_AWorkspaceNoLongerLoadedIsRefused(t *testing.T) {
	m := NewForTest(Options{})
	ws, closed := storedWorkspace(t, "a"), storedWorkspace(t, "b")
	m.SetWorkspacesForTest(ws)

	m.createWS(closed, NewInstance{Title: "s", Path: t.TempDir(), Program: "claude", Start: true}, 2)
	out := m.Drain()
	assert.Empty(t, out.Jobs)
	assert.Empty(t, closed.instances())
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Zero(t, rs[0].ID)
	assert.ErrorContains(t, rs[0].Err, "not served")
}

// TestCreate_ATakenTitleIsRefused pins the model's own title check: two
// creates that each passed a client's check (the web layer reads the views
// before it sends) reach the model one after the other, and only the first
// makes a session, whatever state it is in by then. A free title, and the
// same title in another workspace, still create.
func TestCreate_ATakenTitleIsRefused(t *testing.T) {
	m := NewForTest(Options{})
	ws, other := storedWorkspace(t, "a"), storedWorkspace(t, "b")
	m.SetWorkspacesForTest(ws, other)
	spec := func(title string) NewInstance {
		return NewInstance{Title: title, Path: t.TempDir(), Program: "claude", Prompt: "hi", Start: true,
			Launch: launch.Options{BranchPrefix: "me/"}, CreatedBy: "weaver"}
	}

	m.Create(m.wsIDOf(ws), spec("fix"), 3)
	m.Create(m.wsIDOf(ws), spec("fix"), 4)
	out := m.Drain()

	rs := replies(out)
	require.Len(t, rs, 2)
	require.NoError(t, rs[0].Err)
	assert.Zero(t, rs[1].ID)
	assert.ErrorIs(t, rs[1].Err, ErrRefused)
	assert.EqualError(t, rs[1].Err, `a already has a session titled "fix"`)
	require.Len(t, ws.instances(), 1)
	assert.Len(t, out.Jobs, 1, "the first create's start alone")
	first := ws.instances()[0]

	held := map[string]func(){
		"loading": func() {},
		"paused":  func() { require.NoError(t, first.TransitionTo(session.Paused)) },
	}
	for name, set := range held {
		t.Run(name, func(t *testing.T) {
			set()
			m.Create(m.wsIDOf(ws), spec("fix"), 5)
			rs := replies(m.Drain())
			require.Len(t, rs, 1)
			assert.EqualError(t, rs[0].Err, `a already has a session titled "fix"`)
			assert.Equal(t, []*session.Instance{first}, ws.instances())
		})
	}

	m.Create(m.wsIDOf(ws), spec("fix 2"), 6)
	m.Create(m.wsIDOf(other), spec("fix"), 7)
	rs = replies(m.Drain())
	require.Len(t, rs, 2)
	assert.NoError(t, rs[0].Err, "a free title")
	assert.NoError(t, rs[1].Err, "the title in another workspace")
	assert.Len(t, ws.instances(), 2)
	assert.Len(t, other.instances(), 1)
}

func TestResumeWith_AppliesTheLaunchOptions(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := pausedInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	m.ResumeWith(m.idOf(inst), launch.Options{Model: "sonnet", Account: "default"}, "claude", 0)
	assert.Contains(t, inst.Program(), "sonnet")
	assert.Equal(t, session.Loading, inst.GetStatus())
	assert.Len(t, m.Drain().Jobs, 1)
}

func TestFetchIssue_RepliesWithTheIssue(t *testing.T) {
	r := cmd_test.MockCmdExec{
		OutputFunc: func(c *exec.Cmd) ([]byte, error) {
			if strings.Contains(c.String(), "issue view") {
				return []byte(`{"number":12,"title":"Fix it","body":"do","url":"u","state":"OPEN","labels":[]}`), nil
			}
			return nil, errors.New("unexpected " + c.String())
		},
	}
	m := NewForTest(Options{})
	m.spawn(m.track(9, 0, fetchIssueJob("/repo", 12, r)))
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	assert.NoError(t, rs[0].Err)
	assert.Equal(t, 12, rs[0].Issue.Number)
	assert.Equal(t, "Fix it", rs[0].Issue.Title)
}

// TestIDTriggers_IgnoreAnUnknownID: the ID versions of the pane and tick
// triggers do nothing for an ID no loaded workspace holds (Tick still
// ticks, with no selection).
func TestIDTriggers_IgnoreAnUnknownID(t *testing.T) {
	m := NewForTest(Options{})
	m.PaneOutput(42)
	m.PaneQuiet(42)
	m.VerifyDead(42)
	assert.True(t, m.Drain().Empty())
	m.SetSelected(42)
	m.Tick()
	assert.NotEmpty(t, m.Drain().Jobs, "the probe is queued with no selection")
}

// statusInst builds a started instance titled title in status st (a
// reconciled record moved on, no tmux contacted): Paused or Recoverable
// as restored, anything else reached from Paused.
func statusInst(t *testing.T, title string, st session.Status) *session.Instance {
	t.Helper()
	from := session.Paused
	if st == session.Recoverable {
		from = session.Recoverable
	}
	inst, err := session.FromInstanceData(session.InstanceData{Title: title, Status: from, Program: "claude"}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(st))
	return inst
}

// runningTerminal builds a started, Running workspace terminal: it has no
// worktree (GetGitWorktree answers nil, nil).
func runningTerminal(t *testing.T, title string) *session.Instance {
	t.Helper()
	inst, err := session.FromInstanceData(session.InstanceData{Title: title, Status: session.Paused, Program: "claude", IsWorkspaceTerminal: true}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	require.True(t, inst.Started(), "fixture precondition")
	return inst
}

// programInst builds a started, Running session of program.
func programInst(t *testing.T, title, program string) *session.Instance {
	t.Helper()
	inst, err := session.FromInstanceData(session.InstanceData{Title: title, Status: session.Paused, Program: program}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	return inst
}

// TestRequests_RefuseWhatTheTUIRefuses: each ID request refuses, before it
// changes anything, what the TUI's gate for the same action refuses
// (precondition), with a Reply naming the operation, the session and why.
func TestRequests_RefuseWhatTheTUIRefuses(t *testing.T) {
	type fixture struct {
		m  *Model
		id map[string]InstanceID
	}
	for _, tc := range []struct {
		name string
		do   func(f fixture)
		want string
	}{
		{"kill a terminal", func(f fixture) { f.m.Kill(f.id["term"], 1) }, "kill term: not allowed on a workspace terminal"},
		{"kill a loading session", func(f fixture) { f.m.Kill(f.id["loading"], 1) }, "kill loading: the session is busy (Loading)"},
		{"kill a deleting session", func(f fixture) { f.m.Kill(f.id["deleting"], 1) }, "kill deleting: the session is busy (Deleting)"},
		{"pause a terminal", func(f fixture) { f.m.Pause(f.id["term"], 1) }, "pause term: not allowed on a workspace terminal"},
		{"pause a loading session", func(f fixture) { f.m.Pause(f.id["loading"], 1) }, "pause loading: the session is busy (Loading)"},
		{"pause a paused session", func(f fixture) { f.m.Pause(f.id["paused"], 1) }, "pause paused: the session is not running (Paused)"},
		{"pause a recoverable session", func(f fixture) { f.m.Pause(f.id["orphan"], 1) }, "pause orphan: the session is not running (Recoverable)"},
		{"push a terminal", func(f fixture) { f.m.Push(f.id["term"], 1) }, "push term: not allowed on a workspace terminal"},
		{"push a deleting session", func(f fixture) { f.m.Push(f.id["deleting"], 1) }, "push deleting: the session is busy (Deleting)"},
		{"resume a running terminal", func(f fixture) { f.m.Resume(f.id["term"], 1) }, "resume term: the session is not paused (Running)"},
		{"resume a running session", func(f fixture) { f.m.Resume(f.id["running"], 1) }, "resume running: the session is not paused (Running)"},
		{"resume a recoverable session", func(f fixture) { f.m.Resume(f.id["orphan"], 1) }, "resume orphan: the session is not paused (Recoverable)"},
		{"restart a running session", func(f fixture) {
			f.m.ResumeWith(f.id["running"], launch.Options{Model: "sonnet"}, "claude", 1)
		}, "restart running: the session is not paused (Running)"},
		{"restart a paused terminal", func(f fixture) {
			f.m.ResumeWith(f.id["pausedTerm"], launch.Options{Model: "sonnet"}, "claude", 1)
		}, "restart pausedTerm: not allowed on a workspace terminal"},
		{"recover a running session", func(f fixture) { f.m.Recover(f.id["running"], 1) }, "recover running: the session is not recoverable (Running)"},
		{"recover a paused session", func(f fixture) { f.m.Recover(f.id["paused"], 1) }, "recover paused: the session is not recoverable (Paused)"},
		{"merge into a terminal", func(f fixture) { f.m.Merge(f.id["term"], f.id["paused"], 1) }, "merge into term: not allowed on a workspace terminal"},
		{"merge into a loading session", func(f fixture) { f.m.Merge(f.id["loading"], f.id["paused"], 1) }, "merge into loading: the session is busy (Loading)"},
		{"merge into an unstarted session", func(f fixture) { f.m.Merge(f.id["new"], f.id["paused"], 1) }, "merge into new: the session has not started"},
		{"merge from a terminal", func(f fixture) { f.m.Merge(f.id["paused"], f.id["term"], 1) }, "merge from term: not allowed on a workspace terminal"},
		{"merge from a deleting session", func(f fixture) { f.m.Merge(f.id["paused"], f.id["deleting"], 1) }, "merge from deleting: the session is busy (Deleting)"},
		{"merge into itself", func(f fixture) { f.m.Merge(f.id["paused"], f.id["paused"], 1) }, "merge paused: a session can't be merged into itself"},
		{"send to an unstarted session", func(f fixture) { f.m.SendPrompt(f.id["new"], "hi", 1) }, "send a prompt to new: the session has not started"},
		{"send to a paused session", func(f fixture) { f.m.SendPrompt(f.id["paused"], "hi", 1) }, "send a prompt to paused: the session is paused"},
		{"send through the mod to an unstarted session", func(f fixture) { f.m.Send(f.id["new"], Message{Text: "hi", Origin: OriginCLI}, 1) }, "send a prompt to new: the session has not started"},
		{"send through the mod to a paused session", func(f fixture) { f.m.Send(f.id["paused"], Message{Text: "hi", Origin: OriginCLI}, 1) }, "send a prompt to paused: the session is paused"},
		{"interrupt an unstarted session", func(f fixture) { f.m.Interrupt(f.id["new"], 1) }, "interrupt new: the session has not started"},
		{"interrupt a paused session", func(f fixture) { f.m.Interrupt(f.id["paused"], 1) }, "interrupt paused: the session is paused"},
		{"answer an unstarted session", func(f fixture) { f.m.Answer(f.id["new"], "a", AskAnswer{Allow: true}, 1) }, "answer new: the session has not started"},
		{"answer a paused session", func(f fixture) { f.m.Answer(f.id["paused"], "a", AskAnswer{Allow: true}, 1) }, "answer paused: the session is paused"},
		{"cancel a message to an unknown session", func(f fixture) { f.m.CancelMessage(99, "0123456789abcdef", 1) }, "no such session"},
		{"cancel a message to an unstarted session", func(f fixture) { f.m.CancelMessage(f.id["new"], "0123456789abcdef", 1) }, "cancel a message to new: the session has not started"},
		{"cancel a message to a paused session", func(f fixture) { f.m.CancelMessage(f.id["paused"], "0123456789abcdef", 1) }, "cancel a message to paused: the session is paused"},
		{"send through the mod to a loading session", func(f fixture) { f.m.Send(f.id["loading"], Message{Text: "hi", Origin: OriginScript}, 1) }, "send a prompt to loading: the session is busy (starting, resuming or pausing): send again once it runs"},
		// The reads have no key in the TUI; their gates are the model's own.
		{"read the conversation of a terminal", func(f fixture) { f.m.ReadTurns(f.id["term"], transcript.Query{}, 1) }, "read the conversation of term: not allowed on a workspace terminal"},
		{"read the conversation of another agent", func(f fixture) { f.m.ReadTurns(f.id["aider"], transcript.Query{}, 1) }, "read the conversation of aider: the session does not run Claude"},
		{"read the chats of a terminal", func(f fixture) { f.m.ReadChats(f.id["term"], 1) }, "read the chats of term: not allowed on a workspace terminal"},
		{"read the chats of another agent", func(f fixture) { f.m.ReadChats(f.id["aider"], 1) }, "read the chats of aider: the session does not run Claude"},
		{"export the chats of a terminal", func(f fixture) { f.m.ExportChats(f.id["term"], 1) }, "export the chats of term: not allowed on a workspace terminal"},
		{"export the chats of another agent", func(f fixture) { f.m.ExportChats(f.id["aider"], 1) }, "export the chats of aider: the session does not run Claude"},
		{"read the diff of a terminal", func(f fixture) { f.m.ReadDiff(f.id["term"], "", 1) }, "read the diff of term: not allowed on a workspace terminal"},
		{"read the mockup of a terminal", func(f fixture) { f.m.ReadMockup(f.id["term"], 1) }, "read the mockup of term: not allowed on a workspace terminal"},
		{"read a job log of a terminal", func(f fixture) { f.m.ReadJobLog(f.id["term"], 1, -1, 1) }, "read a job log of term: not allowed on a workspace terminal"},
		{"read a flow of a terminal", func(f fixture) { f.m.ReadFlow(f.id["term"], "p.md", 1) }, "read a flow of term: not allowed on a workspace terminal"},
		{"read a flow document of a terminal", func(f fixture) { f.m.ReadFlowDoc(f.id["term"], "p.md", "spec", 1) }, "read a flow document of term: not allowed on a workspace terminal"},
		{"answer a flow of a terminal", func(f fixture) { f.m.AnswerFlow(f.id["term"], "r", "k", "a", 1) }, "answer a flow of term: not allowed on a workspace terminal"},
		{"resume a flow of a terminal", func(f fixture) { f.m.ResumeFlow(f.id["term"], "r", 1) }, "resume a flow of term: not allowed on a workspace terminal"},
		{"answer a flow of an unstarted session", func(f fixture) { f.m.AnswerFlow(f.id["new"], "r", "k", "a", 1) }, "answer a flow of new: the session has no worktree to read its flows from"},
		{"resume a flow of an unstarted session", func(f fixture) { f.m.ResumeFlow(f.id["new"], "r", 1) }, "resume a flow of new: the session has no worktree to read its flows from"},
		{"discuss a flow of a terminal", func(f fixture) { f.m.DiscussFlow(f.id["term"], "r", "k", "a", 1) }, "discuss a flow of term: not allowed on a workspace terminal"},
		{"discuss a flow of an unstarted session", func(f fixture) { f.m.DiscussFlow(f.id["new"], "r", "k", "a", 1) }, "discuss a flow of new: the session has no worktree to read its flows from"},
		{"read the diff of a loading session", func(f fixture) { f.m.ReadDiff(f.id["loading"], "", 1) }, "read the diff of loading: the session is busy (Loading)"},
		{"read the diff of a deleting session", func(f fixture) { f.m.ReadDiff(f.id["deleting"], "", 1) }, "read the diff of deleting: the session is busy (Deleting)"},
		{"read the diff of a paused session", func(f fixture) { f.m.ReadDiff(f.id["paused"], "", 1) }, "read the diff of paused: the session is not running (Paused)"},
		{"read the diff of a recoverable session", func(f fixture) { f.m.ReadDiff(f.id["orphan"], "", 1) }, "read the diff of orphan: the session is not running (Recoverable)"},
		{"read the diff of an unstarted session", func(f fixture) { f.m.ReadDiff(f.id["new"], "", 1) }, "read the diff of new: the session has not started"},
		// The command list has no TUI key: its gate is send's, for Claude.
		{"list the commands of a terminal", func(f fixture) { f.m.ReadCommands(f.id["term"], 1) }, "list the commands of term: not allowed on a workspace terminal"},
		{"list the commands of another agent", func(f fixture) { f.m.ReadCommands(f.id["aider"], 1) }, "list the commands of aider: the session does not run Claude"},
		{"list the commands of a loading session", func(f fixture) { f.m.ReadCommands(f.id["loading"], 1) }, "list the commands of loading: the session is busy (Loading)"},
		{"list the commands of a paused session", func(f fixture) { f.m.ReadCommands(f.id["paused"], 1) }, "list the commands of paused: the session is not running (Paused)"},
		{"list the commands of a recoverable session", func(f fixture) { f.m.ReadCommands(f.id["orphan"], 1) }, "list the commands of orphan: the session is not running (Recoverable)"},
		{"list the commands of an unstarted session", func(f fixture) { f.m.ReadCommands(f.id["new"], 1) }, "list the commands of new: the session has not started"},
		// Landing has no TUI key: its gate is the diff read's.
		{"land a terminal", func(f fixture) { f.m.Land(f.id["term"], "", 1) }, "land term: not allowed on a workspace terminal"},
		{"land a loading session", func(f fixture) { f.m.Land(f.id["loading"], "", 1) }, "land loading: the session is busy (Loading)"},
		{"land a deleting session", func(f fixture) { f.m.Land(f.id["deleting"], "", 1) }, "land deleting: the session is busy (Deleting)"},
		{"land a paused session", func(f fixture) { f.m.Land(f.id["paused"], "", 1) }, "land paused: the session is not running (Paused)"},
		{"land a recoverable session", func(f fixture) { f.m.Land(f.id["orphan"], "", 1) }, "land orphan: the session is not running (Recoverable)"},
		{"land an unstarted session", func(f fixture) { f.m.Land(f.id["new"], "", 1) }, "land new: the session has not started"},
		// A terminal has no key of its own in the TUI: its gate is
		// ensureSessionLocked's, a started, active row with a worktree.
		{"open a terminal of a workspace terminal", func(f fixture) { f.m.EnsureTerminal(f.id["term"], 1) }, "open a terminal of term: not allowed on a workspace terminal"},
		{"open a terminal of a loading session", func(f fixture) { f.m.EnsureTerminal(f.id["loading"], 1) }, "open a terminal of loading: the session is busy (Loading)"},
		{"open a terminal of a deleting session", func(f fixture) { f.m.EnsureTerminal(f.id["deleting"], 1) }, "open a terminal of deleting: the session is busy (Deleting)"},
		{"open a terminal of a paused session", func(f fixture) { f.m.EnsureTerminal(f.id["paused"], 1) }, "open a terminal of paused: the session is paused"},
		{"open a terminal of a recoverable session", func(f fixture) { f.m.EnsureTerminal(f.id["orphan"], 1) }, "open a terminal of orphan: the session is not running (Recoverable)"},
		{"open a terminal of an unstarted session", func(f fixture) { f.m.EnsureTerminal(f.id["new"], 1) }, "open a terminal of new: the session has not started"},
		{"open a terminal of a session with no worktree", func(f fixture) { f.m.EnsureTerminal(f.id["running"], 1) }, "open a terminal of running: the session has no worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewForTest(Options{})
			ws := storedWorkspace(t, "a")
			insts := map[string]*session.Instance{
				"term":       runningTerminal(t, "term"),
				"pausedTerm": pausedTerminal(t, "pausedTerm", t.TempDir()),
				"running":    statusInst(t, "running", session.Running),
				"paused":     statusInst(t, "paused", session.Paused),
				"loading":    statusInst(t, "loading", session.Loading),
				"deleting":   statusInst(t, "deleting", session.Deleting),
				"orphan":     statusInst(t, "orphan", session.Recoverable),
				"new":        newInst(t, "new"),
				"aider":      programInst(t, "aider", "aider"),
			}
			before := map[string]session.Status{}
			programs := map[string]string{}
			ids := map[string]InstanceID{}
			for name, inst := range insts {
				ws.add(inst)
				before[name] = inst.GetStatus()
				programs[name] = inst.Program()
			}
			m.SetWorkspacesForTest(ws)
			for name, inst := range insts {
				ids[name] = m.idOf(inst)
			}

			tc.do(fixture{m: m, id: ids})
			out := m.Drain()
			assert.Empty(t, out.Jobs, "a refused request runs nothing")
			rs := replies(out)
			require.Len(t, rs, 1)
			assert.Equal(t, ReqID(1), rs[0].Req)
			assert.EqualError(t, rs[0].Err, tc.want)
			for name, inst := range insts {
				assert.Equal(t, before[name], inst.GetStatus(), "%s's status is unchanged", name)
				assert.Equal(t, programs[name], inst.Program(), "%s's program is unchanged", name)
			}
		})
	}
}

// TestRequests_ARefusalWithoutAReqIDIsOnlyLogged: with no ReqID a refused
// precondition answers nothing and changes nothing.
func TestRequests_ARefusalWithoutAReqIDIsOnlyLogged(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	term := runningTerminal(t, "term")
	ws.add(term)
	m.SetWorkspacesForTest(ws)

	m.Kill(m.idOf(term), 0)
	assert.True(t, m.Drain().Empty())
	assert.Equal(t, session.Running, term.GetStatus())
}

// TestMerge_AnUnknownSourceIsRefused: a source no loaded workspace holds
// refuses the merge, naming the target.
func TestMerge_AnUnknownSourceIsRefused(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	target := pausedInst(t, "t")
	ws.add(target)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(target)

	m.Merge(id, 99, 2)
	out := m.Drain()
	assert.Empty(t, out.Jobs)
	assert.Equal(t, []Reply{{Req: 2, ID: id, Err: ErrNoSession}}, replies(out))
}

// TestKill_ASecondKillIsRefusedWhileTheFirstRuns: the first kill moved the
// session to Deleting, which refuses the second, so one kill job runs.
func TestKill_ASecondKillIsRefusedWhileTheFirstRuns(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := pausedInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(inst)

	m.Kill(id, 1)
	m.Kill(id, 2)
	out := m.Drain()
	assert.Len(t, out.Jobs, 1, "one kill job")
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(2), rs[0].Req)
	assert.EqualError(t, rs[0].Err, "kill x: the session is busy (Deleting)")
}

// TestKill_AdmitsWhatTheTUIKills: D kills a Paused session and discards a
// Recoverable one, so both are admitted.
func TestKill_AdmitsWhatTheTUIKills(t *testing.T) {
	for _, st := range []session.Status{session.Paused, session.Recoverable, session.Running} {
		t.Run(st.String(), func(t *testing.T) {
			m := NewForTest(Options{})
			ws := storedWorkspace(t, "a")
			inst := statusInst(t, "x", st)
			ws.add(inst)
			m.SetWorkspacesForTest(ws)

			m.Kill(m.idOf(inst), 1)
			out := m.Drain()
			assert.Empty(t, replies(out), "no refusal")
			assert.Len(t, out.Jobs, 1)
			assert.Equal(t, session.Deleting, inst.GetStatus())
		})
	}
}

// TestInstJobs_ANilWorktreeIsAnErrorNotAPanic: a started workspace terminal
// has no worktree. The kill, push and merge jobs must report that, not
// dereference nil, since a job panics on the TUI's Cmd goroutine.
func TestInstJobs_ANilWorktreeIsAnErrorNotAPanic(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	term := runningTerminal(t, "term")
	other := pausedInst(t, "other")
	ws.add(term)
	ws.add(other)
	m.SetWorkspacesForTest(ws)

	_, kill := m.killInst(ws, term)
	var killed any
	require.NotPanics(t, func() { killed = kill() })
	failed, ok := killed.(OpFailed)
	require.True(t, ok, "an OpFailed, got %#v", killed)
	assert.EqualError(t, failed.Err, "instance term has no worktree")
	assert.Equal(t, session.Running, failed.Previous)

	var pushed any
	require.NotPanics(t, func() { pushed = m.pushInst(term)() })
	assert.Equal(t, pushResult{err: errors.New("push: term has no worktree")}, pushed)

	var merged any
	require.NotPanics(t, func() { merged = m.mergeInst(term, other)() })
	assert.Equal(t, MergeResult{Err: errors.New("merge: term has no worktree")}, merged)
}

// TestResumeIfLoadingInst_ASkipRepliesWithAnError: a resume whose job finds
// the session no longer Loading did nothing, so its Reply is an error, not
// a success. It shows no notice, as the skip never did.
func TestResumeIfLoadingInst_ASkipRepliesWithAnError(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := pausedInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(inst)

	m.spawn(m.track(3, id, m.resumeIfLoadingInst(ws, inst)))
	out := run(m, m.Drain())
	require.Len(t, out.Events, 1, "only the Reply: no notice")
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.EqualError(t, rs[0].Err, "resume skipped: x is no longer loading (Paused)")
	assert.Equal(t, session.Paused, inst.GetStatus(), "nothing reverted")
}

// TestTracked_ANilResultRepliesSuccess: a job with nothing to report (a
// prompt sent) answers its request with a success: no Err, no Notice.
func TestTracked_ANilResultRepliesSuccess(t *testing.T) {
	m := NewForTest(Options{})
	m.spawn(m.track(3, 9, func() any { return nil }))
	assert.Equal(t, []Reply{{Req: 3, ID: 9}}, replies(run(m, m.Drain())))
}

// TestSendPrompt_RepliesSuccessOnceSent: the send's job finished without
// error, so the Reply has none; it comes only after the job.
func TestSendPrompt_RepliesSuccessOnceSent(t *testing.T) {
	m := NewForTest(Options{})
	inst := probedRunning(t, m)
	id := m.idOf(inst)

	m.SendPrompt(id, "hi", 6)
	out := m.Drain()
	assert.Empty(t, replies(out), "no reply before the send finishes")
	require.Len(t, out.Jobs, 1)
	assert.Equal(t, []Reply{{Req: 6, ID: id}}, replies(run(m, out)))
}

// TestPush_RepliesWithTheJobsError: an unstarted session has no worktree to
// push (the TUI's gate admits it), so the job's error is the Reply's.
func TestPush_RepliesWithTheJobsError(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(inst)

	m.Push(id, 4)
	out := m.Drain()
	assert.Empty(t, replies(out), "no reply before the push finishes")
	rs := replies(run(m, out))
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(4), rs[0].Req)
	assert.Equal(t, id, rs[0].ID)
	assert.ErrorContains(t, rs[0].Err, "has not been started")
}

// TestMerge_RepliesWithTheOutcome: a merge of two real worktrees succeeds
// (the branches are level, so git has nothing to do); a source on a branch
// that doesn't exist fails. Both reply naming the target.
func TestMerge_RepliesWithTheOutcome(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	repo := gitRepo(t)
	target := pausedWorktreeInst(t, repo, "target", "loom-target")
	source := pausedWorktreeInst(t, repo, "source", "loom-source")
	ghost, err := session.FromInstanceData(session.InstanceData{Title: "ghost", Status: session.Paused, Branch: "no-such-branch", Program: "claude"}, t.TempDir())
	require.NoError(t, err)
	ws.add(target)
	ws.add(source)
	ws.add(ghost)
	m.SetWorkspacesForTest(ws)
	tid := m.idOf(target)

	m.Merge(tid, m.idOf(source), 5)
	assert.Equal(t, []Reply{{Req: 5, ID: tid}}, replies(run(m, m.Drain())))

	m.Merge(tid, m.idOf(ghost), 6)
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(6), rs[0].Req)
	assert.Equal(t, tid, rs[0].ID)
	assert.ErrorContains(t, rs[0].Err, "no-such-branch")
}

// TestCreate_WithAnIssueJoinsGitHubState: an issue-born session gets the
// latest poll's state for its issue at once, not at the next poll.
func TestCreate_WithAnIssueJoinsGitHubState(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	repo := t.TempDir()
	m.ghState = map[string]github.Snapshot{repo: {Issues: map[int]github.Issue{7: {Number: 7, Title: "Fix it"}}}}

	m.createWS(ws, NewInstance{Title: "i", Path: repo, Program: "claude", Issue: 7}, 1)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	v, ok := m.View(rs[0].ID)
	require.True(t, ok)
	assert.Equal(t, 7, v.Issue)
	assert.Equal(t, github.State{Known: true, IssueNumber: 7, IssueTitle: "Fix it"}, v.GitHub)
}

// TestKill_ASessionThatNeverStartedIsRemoved: a script's ctx:new_instance
// creates a session unstarted, with no tmux session or worktree. Its kill
// failed ("has not been started"), so D could never remove the row until
// the daemon restarted. There is nothing to clean up: the kill removes it.
func TestKill_ASessionThatNeverStartedIsRemoved(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "draft")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	m.Kill(m.idOf(inst), 3)
	rs := replies(run(m, m.Drain()))

	require.Len(t, rs, 1)
	assert.NoError(t, rs[0].Err)
	assert.NotContains(t, ws.instances(), inst, "the row is gone")
}

// baseRefSHA is a well-formed commit SHA: createWS only passes it on, and
// the worktree checks it at the first start.
const baseRefSHA = "0123456789abcdef0123456789abcdef01234567"

func TestCreate_PassesBaseRefToTheInstance(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)

	m.createWS(ws, NewInstance{Title: "w", Path: t.TempDir(), Program: "claude", BaseRef: baseRefSHA}, 1)
	rs := replies(m.Drain())

	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	insts := ws.instances()
	require.Len(t, insts, 1)
	assert.Equal(t, baseRefSHA, insts[0].BaseRef())
}

func TestCreate_CreatedByReachesTheInstanceAndItsView(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)

	m.createWS(ws, NewInstance{Title: "owned", Path: t.TempDir(), Program: "claude", CreatedBy: "weaver"}, 5)
	rs := replies(m.Drain())

	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	insts := ws.instances()
	require.Len(t, insts, 1)
	assert.Equal(t, "weaver", insts[0].CreatedBy())
	assert.Equal(t, "weaver", insts[0].Snapshot().CreatedBy, "a save carries it")
	v, ok := m.View(rs[0].ID)
	require.True(t, ok)
	assert.Equal(t, "weaver", v.CreatedBy)
}

func TestCreate_CreatedByIsKeptByAStartedCreate(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)

	m.createWS(ws, NewInstance{Title: "owned", Path: t.TempDir(), Program: "claude", Start: true,
		Launch: launch.Options{BranchPrefix: "me/"}, CreatedBy: "weaver"}, 6)
	rs := replies(m.Drain())

	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	v, ok := m.View(rs[0].ID)
	require.True(t, ok)
	assert.Equal(t, session.Loading, v.Status)
	assert.Equal(t, "weaver", v.CreatedBy)
	insts := ws.instances()
	require.Len(t, insts, 1)
	assert.Equal(t, "weaver", insts[0].CreatedBy())
}

func TestCreate_WithoutCreatedByStaysEmpty(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)

	m.createWS(ws, NewInstance{Title: "plain", Path: t.TempDir(), Program: "claude"}, 7)
	first := replies(m.Drain())
	require.Len(t, first, 1)
	require.NoError(t, first[0].Err)

	m.createWS(ws, NewInstance{Title: "owned", Path: t.TempDir(), Program: "claude", CreatedBy: "weaver"}, 8)
	second := replies(m.Drain())
	require.Len(t, second, 1)
	require.NoError(t, second[0].Err)

	v, ok := m.View(first[0].ID)
	require.True(t, ok)
	assert.Equal(t, "", v.CreatedBy)
	for _, inst := range ws.instances() {
		if inst.Title == "plain" {
			assert.Equal(t, "", inst.CreatedBy())
		}
	}
	v2, ok := m.View(second[0].ID)
	require.True(t, ok)
	assert.Equal(t, "weaver", v2.CreatedBy)
}

func TestCreate_BaseRefWithAnExistingBranchIsRefused(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)

	m.createWS(ws, NewInstance{Title: "w", Path: t.TempDir(), Program: "claude", Branch: "feature", BaseRef: baseRefSHA}, 2)
	rs := replies(m.Drain())

	require.Len(t, rs, 1)
	assert.Zero(t, rs[0].ID)
	assert.ErrorContains(t, rs[0].Err, "BaseRef")
	assert.Empty(t, ws.instances(), "no row was added")
}

// mcpWS is a served workspace in a model, for the MCP create tests.
func mcpWS(t *testing.T) (*Model, *Workspace) {
	t.Helper()
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	m.SetWorkspacesForTest(ws)
	return m, ws
}

func mcpFlag(ws *Workspace, title string) string {
	return "--mcp-config '" + session.MCPConfigPath(ws.configDir(), title) + "'"
}

func TestCreate_MCPServersWriteTheFileAndTheFlag(t *testing.T) {
	for _, start := range []bool{true, false} {
		t.Run(fmt.Sprintf("start=%v", start), func(t *testing.T) {
			m, ws := mcpWS(t)
			servers := mcpServersFixture()

			m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: "claude", Start: start,
				Launch: launch.Options{BranchPrefix: "me/"}, MCPServers: servers}, 3)
			rs := replies(m.Drain())

			require.Len(t, rs, 1)
			require.NotZero(t, rs[0].ID)
			inst := ws.instances()[0]
			flag := mcpFlag(ws, "new")
			assert.Equal(t, 1, strings.Count(inst.Program(), flag), inst.Program())
			assert.True(t, strings.HasPrefix(inst.Program(), "claude "+flag), "right after claude: %s", inst.Program())
			assert.Contains(t, inst.Snapshot().Program, flag, "a save carries the flag")

			path := session.MCPConfigPath(ws.configDir(), "new")
			fi, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var got struct {
				MCPServers map[string]struct {
					Command string
					Args    []string
					Env     map[string]string
				} `json:"mcpServers"`
			}
			require.NoError(t, json.Unmarshal(data, &got))
			require.Len(t, got.MCPServers, len(servers))
			assert.Equal(t, servers["a"].Command, got.MCPServers["a"].Command)
			assert.Equal(t, servers["a"].Args, got.MCPServers["a"].Args)
			assert.Equal(t, servers["a"].Env, got.MCPServers["a"].Env)
		})
	}
}

func TestCreate_MCPServersAreRefused(t *testing.T) {
	nine := map[string]session.MCPServer{}
	for i := 0; i < 9; i++ {
		nine[fmt.Sprintf("s%d", i)] = session.MCPServer{Command: "c"}
	}
	ok := map[string]session.MCPServer{"a": {Command: "c"}}
	for _, tc := range []struct {
		name    string
		program string
		servers map[string]session.MCPServer
		prep    func(t *testing.T, ws *Workspace)
		want    string
		// writesDir marks the case whose refusal comes from the write
		// itself, which leaves the mcp dir behind.
		writesDir bool
	}{
		{"nine servers", "claude", nine, nil, "mcp_servers: at most 8 servers", false},
		{"a bad name", "claude", map[string]session.MCPServer{"a b": {Command: "c"}}, nil, "a server name must be", false},
		{"an empty command", "claude", map[string]session.MCPServer{"a": {}}, nil, "command is empty", false},
		{"a non-Claude program", "aider", ok, nil, "mcp_servers: the workspace's program is not Claude", false},
		{"an unwritable config dir", "claude", ok, func(t *testing.T, ws *Workspace) {
			require.NoError(t, os.WriteFile(filepath.Join(ws.configDir(), "mcp"), nil, 0o600))
		}, "mcp_servers: the config file could not be written", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ws := mcpWS(t)
			if tc.prep != nil {
				tc.prep(t, ws)
			}

			id, ok := m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: tc.program, MCPServers: tc.servers}, 3)
			rs := replies(m.Drain())

			assert.False(t, ok)
			assert.Zero(t, id)
			require.Len(t, rs, 1)
			assert.Zero(t, rs[0].ID)
			assert.ErrorContains(t, rs[0].Err, tc.want)
			assert.Empty(t, ws.instances())
			if !tc.writesDir {
				assert.NoDirExists(t, filepath.Join(ws.configDir(), "mcp"))
			}
		})
	}

	t.Run("a config dir holding a single quote", func(t *testing.T) {
		m := NewForTest(Options{})
		dir := filepath.Join(t.TempDir(), "it's")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		ws := storedWorkspace(t, "q")
		ws.ctx.ConfigDir = dir
		m.SetWorkspacesForTest(ws)

		_, ok := m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: "claude", MCPServers: ok}, 3)
		rs := replies(m.Drain())

		assert.False(t, ok)
		require.Len(t, rs, 1)
		assert.ErrorContains(t, rs[0].Err, "mcp_servers: the config file could not be written")
		assert.Empty(t, ws.instances())
		assert.NoDirExists(t, filepath.Join(dir, "mcp"))
	})
}

func TestCreate_MCPServersRefuseAHeldName(t *testing.T) {
	clash := "mcp_servers: another session of the workspace holds this session's name"
	holders := map[string]func(t *testing.T) *session.Instance{
		"started": func(t *testing.T) *session.Instance { return startedInst(t, "fix login", "claude") },
		"paused":  func(t *testing.T) *session.Instance { return pausedInst(t, "fix login") },
		"loading": func(t *testing.T) *session.Instance {
			inst := newInst(t, "fix login")
			require.NoError(t, inst.TransitionTo(session.Loading))
			return inst
		},
	}
	for name, mk := range holders {
		t.Run(name, func(t *testing.T) {
			m, ws := mcpWS(t)
			ws.add(mk(t))

			_, ok := m.createWS(ws, NewInstance{Title: "fixlogin", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}, 3)
			rs := replies(m.Drain())

			assert.False(t, ok)
			require.Len(t, rs, 1)
			assert.EqualError(t, rs[0].Err, clash)
			assert.NoFileExists(t, session.MCPConfigPath(ws.configDir(), "fixlogin"))
		})
	}

	t.Run("a second create of one title", func(t *testing.T) {
		m, ws := mcpWS(t)
		_, ok := m.createWS(ws, NewInstance{Title: "one", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}, 3)
		require.True(t, ok)
		path := session.MCPConfigPath(ws.configDir(), "one")
		before, err := os.ReadFile(path)
		require.NoError(t, err)
		m.Drain()

		_, ok = m.createWS(ws, NewInstance{Title: "one", Path: t.TempDir(), Program: "claude",
			MCPServers: map[string]session.MCPServer{"other": {Command: "x"}}}, 4)
		rs := replies(m.Drain())

		assert.False(t, ok)
		require.Len(t, rs, 1)
		assert.EqualError(t, rs[0].Err, `a already has a session titled "one"`, "the title check comes first")
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, before, after, "the first file's bytes are unchanged")
	})

	t.Run("a create without servers is not refused", func(t *testing.T) {
		m, ws := mcpWS(t)
		ws.add(pausedInst(t, "fix login"))

		_, ok := m.createWS(ws, NewInstance{Title: "fixlogin", Path: t.TempDir(), Program: "claude"}, 3)

		assert.True(t, ok)
	})
}

func TestCreate_MCPServersRefuseAWorkspaceWhoseLoadFailed(t *testing.T) {
	spec := NewInstance{Title: "new", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}
	check := func(t *testing.T, m *Model, ws *Workspace) {
		_, ok := m.createWS(ws, spec, 3)
		rs := replies(m.Drain())

		assert.False(t, ok)
		require.Len(t, rs, 1)
		assert.EqualError(t, rs[0].Err, "mcp_servers: the config file could not be written")
		assert.NoFileExists(t, session.MCPConfigPath(ws.configDir(), "new"))
		assert.Empty(t, ws.instances())
	}
	t.Run("a latched storage", func(t *testing.T) {
		broken := workspaceDef(t, "broken", `{"not":"an array"}`, "true")
		m := bootModel(t, broken)
		m.boot()
		ws := served(m, broken)
		require.True(t, ws.storage.WritesRefused())
		check(t, m, ws)
	})
	t.Run("a load error alone", func(t *testing.T) {
		m, ws := mcpWS(t)
		ws.loadErr = errors.New("unreadable")
		require.False(t, ws.storage.WritesRefused())
		check(t, m, ws)
	})
	t.Run("a healthy workspace still creates", func(t *testing.T) {
		m, ws := mcpWS(t)
		_, ok := m.createWS(ws, spec, 3)
		assert.True(t, ok)
	})
}

func TestCreate_MCPServersSurviveCompose(t *testing.T) {
	m, ws := mcpWS(t)
	_, ok := m.createWS(ws, NewInstance{Title: "new", Path: t.TempDir(), Program: "claude", Start: true,
		Launch: launch.Options{BranchPrefix: "me/"}, MCPServers: mcpServersFixture()}, 3)
	require.True(t, ok)
	inst := ws.instances()[0]
	flag := mcpFlag(ws, "new")

	opts, base := launch.Parse(inst.Program())

	assert.Contains(t, base, flag, "Parse keeps the flag and its quoted path in the base")
	assert.Contains(t, launch.Compose(opts, session.RemoteControlAuth{}, base, inst.Title), flag)
}

func TestCreate_NoValueOfTheMapIsLogged(t *testing.T) {
	path := log.LogFilePath()
	require.NotEmpty(t, path, "the test log")
	prev := slog.LevelError
	for _, l := range []slog.Level{slog.LevelWarn, slog.LevelInfo, slog.LevelDebug} {
		if log.For("core").Enabled(context.Background(), l) {
			prev = l
		}
	}
	log.SetLevel(slog.LevelDebug)
	t.Cleanup(func() { log.SetLevel(prev) })
	var before int64
	if fi, err := os.Stat(path); err == nil {
		before = fi.Size()
	}

	m, ws := mcpWS(t)
	var texts []string
	create := func(w *Workspace, spec NewInstance, req ReqID) {
		m.createWS(w, spec, req)
		for _, r := range replies(m.Drain()) {
			if r.Err != nil {
				texts = append(texts, r.Err.Error())
			}
		}
	}
	create(ws, NewInstance{Title: "ok", Path: t.TempDir(), Program: "claude", Start: true, MCPServers: mcpServersFixture()}, 1)
	bad := mcpServersFixture()
	bad["s3cret-token bad"] = session.MCPServer{Command: "s3cret-token"}
	create(ws, NewInstance{Title: "bad", Path: t.TempDir(), Program: "claude", MCPServers: bad}, 2)
	// ReqID 0 answers nobody, so its refusal is only logged (request.refused).
	create(ws, NewInstance{Title: "aider", Path: t.TempDir(), Program: "aider", MCPServers: mcpServersFixture()}, 0)
	create(ws, NewInstance{Title: "ok", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}, 4)
	// A write that fails logs its error, which must hold no value either.
	blocked := storedWorkspace(t, "blocked")
	require.NoError(t, os.WriteFile(filepath.Join(blocked.configDir(), "mcp"), nil, 0o600))
	m.SetWorkspacesForTest(ws, blocked)
	create(blocked, NewInstance{Title: "w", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}, 5)
	create(blocked, NewInstance{Title: "w0", Path: t.TempDir(), Program: "claude", MCPServers: mcpServersFixture()}, 0)
	require.NotEmpty(t, texts, "the refusals' Reply texts were checked")
	for _, text := range texts {
		assert.NotContains(t, text, "s3cret")
		assert.NotContains(t, text, "npx")
	}

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	appended := string(data[min(int(before), len(data)):])
	assert.Contains(t, appended, "request.refused", "a ReqID 0 refusal reached the log")
	assert.NotContains(t, appended, "s3cret")
	assert.NotContains(t, appended, "npx")
}
