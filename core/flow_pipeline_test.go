package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// submitFixture is a model holding a started Claude session "owner" on launch
// L1 whose flows may be looked at (flowLookable).
func submitFixture(t *testing.T) (*Model, *session.Instance) {
	t.Helper()
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "owner")
	_, _, ok := flowLookable(inst)
	require.True(t, ok, "fixture: the session's flows can be looked at")
	return m, inst
}

// goodSubmit is a submit from inst's launch L1 that passes every early check.
func goodSubmit(t *testing.T, inst *session.Instance) FlowSubmit {
	t.Helper()
	tree := inst.GetWorktreePath()
	require.True(t, filepath.IsAbs(tree))
	return FlowSubmit{
		Launch: "L1", Worktree: tree, Plan: "docs/plan.md", Spec: "docs/spec.md",
		Part: "3 of 3", Budget: "draft $15; run $43 (estimate 2026-11-30)",
		Stories:  []flowpipe.Entry{{ID: "1", Title: "One", Tier: "deep", Form: "brief"}, {ID: "2", Title: "Two", Tier: "intermediate-dev", Form: "mechanical"}},
		Estimate: "E",
	}
}

// submitReplies runs m's jobs to the end and returns the replies.
func submitReplies(t *testing.T, m *Model) []Reply {
	t.Helper()
	return replies(Out{Events: fbRunAll(t, m)})
}

// baselessInst is a held Claude session on launch launch whose worktree has no
// base commit.
func baselessInst(t *testing.T, m *Model, title, launch string) *session.Instance {
	t.Helper()
	repo := gitRepo(t)
	tree := filepath.Join(t.TempDir(), title)
	runGit(t, repo, "worktree", "add", "-q", "-b", "b-"+title, tree)
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: tree, SessionName: title, BranchName: "b-" + title},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	hold(m, inst)
	adoptLaunch(t, m, inst, launch, time.Now())
	return inst
}

func TestSubmitFlow_RefusesBeforeAnyJob(t *testing.T) {
	m, inst := submitFixture(t)
	term := startedInst(t, "term", "claude")
	term.IsWorkspaceTerminal = true
	hold(m, term)
	adoptLaunch(t, m, term, "L2", time.Now())
	bare := baselessInst(t, m, "bare", "L3")
	m.Drain()

	with := func(f func(*FlowSubmit)) FlowSubmit {
		s := goodSubmit(t, inst)
		f(&s)
		return s
	}
	foreign := t.TempDir()
	type row struct {
		name   string
		submit FlowSubmit
		want   string
		prefix bool
	}
	rows := []row{
		{"no launch", with(func(s *FlowSubmit) { s.Launch = "" }), "no launch: loom flow submit runs inside a session loom launched ($LOOM_LAUNCH)", false},
		{"unknown launch", with(func(s *FlowSubmit) { s.Launch = "L9" }), "the launch is no served session's", false},
		{"wrong worktree", with(func(s *FlowSubmit) { s.Worktree = foreign }), foreign + " is not owner's worktree", false},
		{"relative worktree", with(func(s *FlowSubmit) { s.Worktree = "rel/tree" }), "rel/tree is not owner's worktree", false},
		{"terminal", FlowSubmit{Launch: "L2", Worktree: term.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}, "term is not a session the board shows flows for: it is a workspace terminal", false},
		{"no base commit", FlowSubmit{Launch: "L3", Worktree: bare.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}, "bare is not a session the board shows flows for: ", true},
	}
	for _, p := range []string{"", "/abs.md", "docs/../plan.md", "../plan.md", "docs//plan.md"} {
		rows = append(rows,
			row{"plan " + p, with(func(s *FlowSubmit) { s.Plan = p }), sprintBad("plan", p), false},
			row{"spec " + p, with(func(s *FlowSubmit) { s.Spec = p }), sprintBad("spec", p), false})
	}
	for _, r := range rows {
		m.SubmitFlow(r.submit, 7)
		out := m.Drain()
		assert.Empty(t, out.Jobs, r.name+": no job is queued")
		rs := replies(out)
		require.Len(t, rs, 1, r.name)
		assert.ErrorIs(t, rs[0].Err, ErrRefused, r.name)
		assert.Equal(t, ReqID(7), rs[0].Req, r.name)
		if r.prefix {
			assert.True(t, strings.HasPrefix(rs[0].Err.Error(), r.want), r.name+": "+rs[0].Err.Error())
		} else {
			assert.EqualError(t, rs[0].Err, r.want, r.name)
		}
		assert.False(t, m.flowSubmitting, r.name)
	}

	m.SubmitFlow(goodSubmit(t, inst), 8)
	assert.Len(t, m.Drain().Jobs, 1, "the sparing side queues a job")
}

func sprintBad(which, p string) string {
	return "the " + which + " path \"" + p + "\" is not a clean path inside the worktree"
}

func TestSubmitFlow_ASymlinkedSpellingOfTheWorktreeIsTheSessions(t *testing.T) {
	m, inst := submitFixture(t)
	link := filepath.Join(t.TempDir(), "ln")
	require.NoError(t, os.Symlink(inst.GetWorktreePath(), link))
	s := goodSubmit(t, inst)
	s.Worktree = link
	m.SubmitFlow(s, 7)
	out := m.Drain()
	assert.Len(t, out.Jobs, 1)
	assert.Empty(t, replies(out))
}

func TestSubmitFlow_ASecondSubmitIsRefusedWhileOneIsInFlight(t *testing.T) {
	m, inst := submitFixture(t)
	other := startedInst(t, "other", "claude")
	hold(m, other)
	adoptLaunch(t, m, other, "L2", time.Now())
	m.Drain()
	second := FlowSubmit{Launch: "L2", Worktree: other.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}
	const inFlight = "a submit is in flight; try again when it has ended"

	m.SubmitFlow(goodSubmit(t, inst), 1)
	m.SubmitFlow(goodSubmit(t, inst), 2)
	m.SubmitFlow(second, 3)
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "only the first queues")
	rs := replies(out)
	require.Len(t, rs, 2)
	for i, r := range rs {
		assert.ErrorIs(t, r.Err, ErrRefused)
		assert.EqualError(t, r.Err, inFlight)
		assert.Equal(t, ReqID(i+2), r.Req)
	}

	for _, j := range out.Jobs {
		m.Deliver(j())
	}
	m.Drain()
	m.SubmitFlow(second, 4)
	assert.Len(t, m.Drain().Jobs, 1, "the hold is released once the first was delivered")
}

func TestSubmitFlow_TheReplyNamesTheSession(t *testing.T) {
	m, inst := submitFixture(t)
	m.SubmitFlow(goodSubmit(t, inst), 5)
	rs := submitReplies(t, m)
	require.Len(t, rs, 1)
	assert.Equal(t, m.idOf(inst), rs[0].ID)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.EqualError(t, rs[0].Err, "submit: the record is not written yet")
	assert.False(t, m.flowSubmitting)
}
