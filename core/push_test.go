package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withOrigin gives repo a bare origin holding its main, and returns the
// origin's path.
func withOrigin(t *testing.T, repo string) string {
	t.Helper()
	origin := t.TempDir()
	runGit(t, origin, "init", "-q", "--bare")
	runGit(t, repo, "remote", "add", "origin", origin)
	runGit(t, repo, "push", "-q", "origin", "main")
	return origin
}

// pushModel serves insts from one workspace whose push_on_commit is on when
// on is set, and left unset (the default) otherwise.
func pushModel(t *testing.T, repo string, on bool, insts ...*session.Instance) *Model {
	t.Helper()
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	ws.ctx.RepoPath = repo
	if on {
		ws.cfg.Mutate(func(c *config.Config) { c.PushOnCommit = &on })
	}
	for _, inst := range insts {
		ws.add(inst)
	}
	m.SetWorkspacesForTest(ws)
	return m
}

// pushRig is a Running session on branch b-x of a repository with a bare
// origin, one commit ahead of main, in a workspace with push_on_commit on
// or left unset.
func pushRig(t *testing.T, on bool) (m *Model, inst *session.Instance, id InstanceID, origin, tree string) {
	t.Helper()
	repo := gitRepo(t)
	origin = withOrigin(t, repo)
	inst, _ = landInst(t, repo, "x")
	m = pushModel(t, repo, on, inst)
	return m, inst, m.idOf(inst), origin, inst.GetWorktreePath()
}

// tick stands in for a health tick: it reads the heads the probe reads
// (probeJob), every active session's and a paused one's only while it is
// unknown, and delivers the tick's result.
func tick(m *Model) {
	for _, inst := range append(m.activeInstances(), m.pausedWithoutHead()...) {
		inst.UpdateHead()
	}
	m.Deliver(HealthResult{})
}

// commitIn commits a new file in tree and returns the new tip.
func commitIn(t *testing.T, tree, name string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(tree, name), []byte(name+"\n"), 0o644))
	runGit(t, tree, "add", name)
	runGit(t, tree, "commit", "-qm", name)
	return revParse(t, tree, "HEAD")
}

// originHas returns origin's tip of branch, "" when it has none.
func originHas(t *testing.T, origin, branch string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", origin, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// pushClockAt fixes m's pusher clock at *now, which the test moves.
func pushClockAt(m *Model, now *time.Time) { m.pushClock = func() time.Time { return *now } }

func TestPushBackoff_DoublesFromThirtySecondsToHalfAnHour(t *testing.T) {
	assert.Equal(t, 30*time.Second, pushBackoff(1))
	assert.Equal(t, 60*time.Second, pushBackoff(2))
	assert.Equal(t, 16*time.Minute, pushBackoff(6))
	assert.Equal(t, 30*time.Minute, pushBackoff(7))
	assert.Equal(t, 30*time.Minute, pushBackoff(1000))
}

func TestPush_OffByDefaultQueuesNothing(t *testing.T) {
	m, inst, _, origin, _ := pushRig(t, false)
	tick(m)
	assert.Empty(t, m.Drain().Jobs)
	assert.Equal(t, PushView{}, m.viewOf(inst).Push)
	assert.Empty(t, originHas(t, origin, "b-x"))
}

func TestPush_ANewCommitReachesOrigin(t *testing.T) {
	m, inst, _, origin, tree := pushRig(t, true)
	tip := revParse(t, tree, "HEAD")

	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	after := run(m, out)

	assert.Equal(t, tip, originHas(t, origin, "b-x"))
	v := m.viewOf(inst).Push
	assert.True(t, v.Auto)
	assert.Equal(t, tip, v.Head)
	assert.False(t, v.At.IsZero())
	assert.Empty(t, v.Err)
	assert.True(t, v.ErrAt.IsZero())
	for _, ev := range after.Events {
		_, isNotice := ev.(Notice)
		assert.False(t, isNotice, "an automatic push raises no notice: %#v", ev)
	}
}

// TestPush_AHeadOriginHasAlreadyIsAPushThatSucceeds is the first tick after
// a daemon restart: origin already has the head, and the no-op push records
// it with no error.
func TestPush_AHeadOriginHasAlreadyIsAPushThatSucceeds(t *testing.T) {
	m, inst, _, origin, tree := pushRig(t, true)
	tip := revParse(t, tree, "HEAD")
	runGit(t, tree, "push", "-q", "origin", "b-x")

	tick(m)
	run(m, m.Drain())

	assert.Equal(t, tip, originHas(t, origin, "b-x"))
	v := m.viewOf(inst).Push
	assert.Equal(t, tip, v.Head)
	assert.Empty(t, v.Err)
}

func TestPush_OneAtATimeAndAHeadThatMovedIsPushedAtTheDelivery(t *testing.T) {
	m, _, _, origin, tree := pushRig(t, true)

	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	held := out.Jobs[0]()

	tip2 := commitIn(t, tree, "second")
	tick(m)
	assert.Empty(t, m.Drain().Jobs, "one push at a time")

	m.Deliver(held)
	out = m.Drain()
	require.Len(t, out.Jobs, 1, "the head that moved is pushed at the delivery, without a tick")
	run(m, out)
	assert.Equal(t, tip2, originHas(t, origin, "b-x"))
}

func TestPush_AFailureBacksOffAndANewHeadRetriesAtOnce(t *testing.T) {
	m, inst, _, _, tree := pushRig(t, true)
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	pushClockAt(m, &now)
	runGit(t, tree, "remote", "set-url", "origin", "/nonexistent")

	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	assert.Empty(t, run(m, out).Jobs, "a failure is not retried at its delivery")
	v := m.viewOf(inst).Push
	assert.NotEmpty(t, v.Err)
	assert.Equal(t, now, v.ErrAt)
	assert.Empty(t, v.Head)

	tick(m)
	assert.Empty(t, m.Drain().Jobs, "the same head backs off")

	now = now.Add(31 * time.Second)
	tick(m)
	out = m.Drain()
	require.Len(t, out.Jobs, 1, "past the 30 s backoff it retries")
	run(m, out)

	now = now.Add(31 * time.Second)
	tick(m)
	assert.Empty(t, m.Drain().Jobs, "a second failure backs off 60 s")

	commitIn(t, tree, "new")
	tick(m)
	assert.Len(t, m.Drain().Jobs, 1, "a new head retries at once")
}

func TestPush_TheBaseBranchIsNeverPushed(t *testing.T) {
	repo := gitRepo(t)
	origin := withOrigin(t, repo)
	before := originHas(t, origin, "main")
	runGit(t, repo, "checkout", "-q", "--detach")
	tree := filepath.Join(t.TempDir(), "onmain")
	runGit(t, repo, "worktree", "add", "-q", tree, "main")
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: "onmain", Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: tree, SessionName: "onmain", BranchName: "main", BaseCommitSHA: before, IsExistingBranch: true},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	commitIn(t, tree, "local")
	m := pushModel(t, repo, true, inst)

	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	assert.Empty(t, run(m, out).Jobs, "the refusal is not retried at its delivery")

	assert.Contains(t, m.viewOf(inst).Push.Err, "is the workspace's base branch")
	assert.Equal(t, before, originHas(t, origin, "main"))
	tick(m)
	assert.Empty(t, m.Drain().Jobs, "the refusal backs off like any failure")
}

func TestPush_ABranchAtItsBaseCommitIsNotPushed(t *testing.T) {
	repo := gitRepo(t)
	withOrigin(t, repo)
	base := revParse(t, repo, "main")
	tree := filepath.Join(t.TempDir(), "fresh")
	runGit(t, repo, "worktree", "add", "-q", "-b", "b-fresh", tree)
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: "fresh", Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: tree, SessionName: "fresh", BranchName: "b-fresh", BaseCommitSHA: base},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	m := pushModel(t, repo, true, inst)

	tick(m)
	assert.Empty(t, m.Drain().Jobs)
}

func TestPush_APausedSessionsCommitsArePushedOnce(t *testing.T) {
	repo := gitRepo(t)
	origin := withOrigin(t, repo)
	inst := pausedWorktreeInst(t, repo, "p", "b-p")
	tip := commitIn(t, inst.GetWorktreePath(), "paused")
	m := pushModel(t, repo, true, inst)

	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	run(m, out)
	assert.Equal(t, tip, originHas(t, origin, "b-p"))

	tick(m)
	assert.Empty(t, m.Drain().Jobs)
}

// TestPush_APushNowOfAPausedSessionsNewCommitStartsNoLoop: a paused
// session's head is read once, so after push now pushed a commit made since
// (a hand commit, a merge into it), the head the model knows is older than
// the one pushed. That head was covered by the push: no automatic push
// follows, at the delivery or at any tick, and a failure backs off the same
// way.
func TestPush_APushNowOfAPausedSessionsNewCommitStartsNoLoop(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "a push that works", true: "a push that fails"}[fail], func(t *testing.T) {
			repo := gitRepo(t)
			origin := withOrigin(t, repo)
			inst := pausedWorktreeInst(t, repo, "p", "b-p")
			tree := inst.GetWorktreePath()
			commitIn(t, tree, "paused")
			m := pushModel(t, repo, true, inst)
			id := m.idOf(inst)
			if fail {
				runGit(t, tree, "remote", "set-url", "origin", "/nonexistent")
			}
			tick(m)
			require.Len(t, run(m, m.Drain()).Jobs, 0)
			assert.Equal(t, !fail, originHas(t, origin, "b-p") != "")

			tip := commitIn(t, tree, "by hand")
			m.Push(id, 7)
			out := m.Drain()
			require.Len(t, out.Jobs, 1)
			after := run(m, out)
			require.Len(t, replies(after), 1)
			assert.Empty(t, after.Jobs, "the delivery starts no automatic push")
			if !fail {
				assert.Equal(t, tip, originHas(t, origin, "b-p"))
			}

			tick(m)
			assert.Empty(t, m.Drain().Jobs, "nor does the next tick")
		})
	}
}

// TestPush_APushThatReadANewerTipCoversTheHeadTheTickRead: a running
// session's push read a tip newer than the tick's; the next tick still knows
// only the older head, which that push covered.
func TestPush_APushThatReadANewerTipCoversTheHeadTheTickRead(t *testing.T) {
	m, _, _, origin, tree := pushRig(t, true)
	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	newer := commitIn(t, tree, "during")
	after := run(m, out)
	assert.Equal(t, newer, originHas(t, origin, "b-x"), "the job read the tip when it ran")
	assert.Empty(t, after.Jobs, "the head the model knows was covered: no second push")
}

func TestPush_AtMostFourAutomaticPushesAtOnce(t *testing.T) {
	repo := gitRepo(t)
	withOrigin(t, repo)
	var insts []*session.Instance
	for _, title := range []string{"a", "b", "c", "d", "e", "f"} {
		inst, _ := landInst(t, repo, title)
		insts = append(insts, inst)
	}
	m := pushModel(t, repo, true, insts...)

	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 4)
	m.Deliver(out.Jobs[0]())
	assert.Len(t, m.Drain().Jobs, 1, "a delivery frees a place for the next")
}

func TestPush_PushNowAnswersWithWhatItPushed(t *testing.T) {
	m, inst, id, origin, tree := pushRig(t, false)
	tip := revParse(t, tree, "HEAD")

	m.Push(id, 7)
	out := m.Drain()
	assert.Empty(t, replies(out), "no reply before the push")
	require.Len(t, out.Jobs, 1)
	assert.Equal(t, []Reply{{Req: 7, ID: id, Pushed: git.Pushed{Branch: "b-x", Head: tip}}}, replies(run(m, out)))
	assert.Equal(t, tip, originHas(t, origin, "b-x"))
	v := m.viewOf(inst).Push
	assert.False(t, v.Auto)
	assert.Equal(t, tip, v.Head)
}

func TestPush_PushNowWaitsForThePushInFlightAndAnswersWithAFreshOne(t *testing.T) {
	m, _, id, origin, tree := pushRig(t, true)

	tick(m)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	held := out.Jobs[0]()

	tip2 := commitIn(t, tree, "second")
	m.Push(id, 7)
	out = m.Drain()
	assert.Empty(t, replies(out))
	assert.Empty(t, out.Jobs, "it waits for the push in flight")

	m.Deliver(held)
	out = m.Drain()
	assert.Empty(t, replies(out), "the push in flight read the old tip")
	require.Len(t, out.Jobs, 1)

	rs := replies(run(m, out))
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, tip2, rs[0].Pushed.Head)
	assert.Equal(t, tip2, originHas(t, origin, "b-x"))
}

func TestPush_PushNowIgnoresTheBackoff(t *testing.T) {
	m, _, id, origin, tree := pushRig(t, true)
	runGit(t, tree, "remote", "set-url", "origin", "/nonexistent")
	tick(m)
	run(m, m.Drain())

	runGit(t, tree, "remote", "set-url", "origin", origin)
	m.Push(id, 7)
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "queued at once, backoff or not")
	rs := replies(run(m, out))
	require.Len(t, rs, 1)
	assert.NoError(t, rs[0].Err)
}

func TestPush_APushNowFailureIsTheRepliesErrorAndANotice(t *testing.T) {
	m, _, id, _, tree := pushRig(t, false)
	runGit(t, tree, "remote", "set-url", "origin", "/nonexistent")

	m.Push(id, 7)
	out := run(m, m.Drain())
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Error(t, rs[0].Err)
	assert.NotErrorIs(t, rs[0].Err, ErrRefused, "a failed push is not a refusal")
	assert.Equal(t, git.Pushed{}, rs[0].Pushed, "nothing was pushed")
	assert.Equal(t, 1, noticesFor(out.Events, 7))
}

func TestPush_TurningTheSettingOffStopsAutomaticPushesNotPushNow(t *testing.T) {
	m, inst, id, _, tree := pushRig(t, true)
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	pushClockAt(m, &now)
	runGit(t, tree, "remote", "set-url", "origin", "/nonexistent")
	tick(m)
	run(m, m.Drain())

	off := false
	m.holding(inst).cfg.Mutate(func(c *config.Config) { c.PushOnCommit = &off })
	now = now.Add(time.Hour)
	tick(m)
	assert.Empty(t, m.Drain().Jobs)
	assert.False(t, m.viewOf(inst).Push.Auto)

	m.Push(id, 7)
	assert.Len(t, m.Drain().Jobs, 1)
}

func TestPush_ARemovedSessionsInFlightPushAnswersAndDropsItsState(t *testing.T) {
	t.Run("a push now waiting on an automatic push", func(t *testing.T) {
		m, inst, id, _, _ := pushRig(t, true)
		tick(m)
		out := m.Drain()
		require.Len(t, out.Jobs, 1)
		held := out.Jobs[0]()
		m.Push(id, 7)
		require.Empty(t, replies(m.Drain()))

		m.removeEverywhere(inst)
		require.NotPanics(t, func() { m.Deliver(held) })
		out = m.Drain()
		assert.Empty(t, out.Jobs, "nothing pushes a removed session")
		rs := replies(out)
		require.Len(t, rs, 1, "the waiting push now is answered")
		assert.ErrorIs(t, rs[0].Err, ErrNoSession)
		assert.Equal(t, id, rs[0].ID)

		tick(m)
		assert.NotContains(t, m.pushes, inst)
	})
	t.Run("a push now waiting while the session is killed", func(t *testing.T) {
		m, inst, id, _, _ := pushRig(t, true)
		tick(m)
		out := m.Drain()
		require.Len(t, out.Jobs, 1)
		held := out.Jobs[0]()
		m.Push(id, 7)
		require.Empty(t, replies(m.Drain()))

		require.NoError(t, inst.TransitionTo(session.Deleting))
		m.Deliver(held)
		out = m.Drain()
		assert.Empty(t, out.Jobs, "nothing pushes a session being killed")
		rs := replies(out)
		require.Len(t, rs, 1)
		assert.EqualError(t, rs[0].Err, "push x: the session is busy (Deleting)")
	})
	t.Run("a push now in flight", func(t *testing.T) {
		m, inst, id, _, tree := pushRig(t, false)
		tip := revParse(t, tree, "HEAD")
		m.Push(id, 7)
		out := m.Drain()
		require.Len(t, out.Jobs, 1)
		held := out.Jobs[0]()

		m.removeEverywhere(inst)
		require.NotPanics(t, func() { m.Deliver(held) })
		out = m.Drain()
		assert.Empty(t, out.Jobs)
		assert.Equal(t, []Reply{{Req: 7, ID: id, Pushed: git.Pushed{Branch: "b-x", Head: tip}}}, replies(out), "its push went through")

		tick(m)
		assert.NotContains(t, m.pushes, inst)
	})
}

// TestPush_AnUnstartedSessionHasNoWorktree: the TUI's gate admits an
// unstarted session, which has nothing to push, so the request is refused
// at once with no job.
func TestPush_AnUnstartedSessionHasNoWorktree(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(inst)

	m.Push(id, 4)
	out := m.Drain()
	assert.Empty(t, out.Jobs)
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, id, rs[0].ID)
	assert.EqualError(t, rs[0].Err, "push: x has no worktree")
	assert.ErrorIs(t, rs[0].Err, ErrRefused, "the TUI shows a refusal")
}
