package core

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/watch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOriginWatch_NoClientCanSendIt(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")

	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWatch}, 9)

	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	require.Error(t, rs[0].Err)
	assert.Contains(t, rs[0].Err.Error(), "is no sender's origin")
	assert.Empty(t, m.mods, "nothing reaches the mod")
}

func TestOriginWatch_NeedsALiveMod(t *testing.T) {
	assert.True(t, OriginWatch.needsMod())
}

func TestOriginWatch_ANudgeGoesToALiveModAsItsOwnText(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))

	m.enqueue(inst, &modMessage{text: "merge origin/main", origin: OriginWatch})

	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: msgs[0].ID, Text: "merge origin/main"}, msgs[0], "no From line, and not the person's words")
}

func TestOriginWatch_ANudgeTheModNeverTookIsReportedAndNotPasted(t *testing.T) {
	for _, offered := range []bool{false, true} {
		t.Run(fmt.Sprintf("offered=%v", offered), func(t *testing.T) {
			withMod(t)
			m := NewForTest(Options{})
			inst := modInst(t, m, "x")
			var why string
			m.enqueue(inst, &modMessage{text: "nudge", origin: OriginWatch, onUndelivered: func(w string) { why = w }})
			if offered {
				require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
				msgs, _, err := m.ModInbox("L1", "")
				require.NoError(t, err)
				require.Len(t, msgs, 1)
			}

			m.ModsStop()

			if offered {
				assert.Contains(t, why, "may or may not have reached Claude")
			} else {
				assert.Equal(t, modsStoppedWhy, why)
			}
			assert.Empty(t, m.Drain().Jobs, "nothing is pasted")
		})
	}
}

func TestOriginWatch_AProgramWithoutAModIsReportedAtOnce(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := startedInst(t, "x", "aider")
	hold(m, inst)
	var why string

	m.enqueue(inst, &modMessage{text: "nudge", origin: OriginWatch, onUndelivered: func(w string) { why = w }})

	assert.Equal(t, "it runs aider, not Claude", why)
	assert.Empty(t, m.Drain().Jobs, "nothing is pasted")
}

// wactModel is a model serving one workspace "a" with the watcher on and a
// decided tick's state: the title template "heal {issue}", a loaded memory in
// a file of its own, the base main at abc123, and the snapshot's viewer "bot".
func wactModel(t *testing.T, o Options) (*Model, *Workspace, *watchState) {
	t.Helper()
	withMod(t)
	m := NewForTest(o)
	dir := t.TempDir()
	state := config.LoadStateFrom(dir)
	storage, err := session.NewStorage(state, dir)
	require.NoError(t, err)
	ws := NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "a", ConfigDir: dir, RepoPath: t.TempDir()}, Storage: storage, Config: config.DefaultConfig(), State: state})
	m.SetWorkspacesForTest(ws)
	wactOn(ws, true)
	tmpl, err := watch.ParseTitleTemplate("heal {issue}")
	require.NoError(t, err)
	st := m.watchFor(ws)
	st.tmpl, st.cfg = tmpl, watch.Config{Label: "drift", EscalateLabel: "needs-human", Title: "heal {issue}", Cap: 2, NudgeLimit: 3, LogTail: 50}
	st.mem, st.memLoaded, st.memPath = watch.Memory{Version: 1}, true, filepath.Join(dir, watch.MemoryFile)
	st.repo, st.base, st.baseSHA, st.startOK, st.checkout = "github.com/o/r", "main", "abc123", true, t.TempDir()
	st.snap = &watch.Snapshot{Now: time.Now(), Viewer: "bot"}
	st.inFlight = map[string]bool{}
	return m, ws, st
}

// wactOn switches ws's watcher on or off in its settings.
func wactOn(ws *Workspace, on bool) {
	ws.cfg.Mutate(func(c *config.Config) { c.Settings.Watch = &on })
}

// wactPR is a watcher PR for issue, open or not: its head branch is what the
// title "heal <issue>" makes, its author the snapshot's viewer.
func wactPR(issue, number int, state string) github.WatchPR {
	return github.WatchPR{Number: number, State: state, HeadRefName: git.SanitizeBranchName(fmt.Sprintf("heal %d", issue)), Author: "bot", Closes: []int{issue}, URL: fmt.Sprintf("https://github.test/o/r/pull/%d", number)}
}

// wactPaused is a Paused session in ws linked to issue.
func wactPaused(t *testing.T, ws *Workspace, title string, issue int) *session.Instance {
	t.Helper()
	inst := statusInst(t, title, session.Paused)
	inst.SetIssue(issue)
	ws.add(inst)
	return inst
}

func TestWatchKill_KillsTheWatchersOwnSession(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	inst := wactPaused(t, ws, "heal 7", 7)

	m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActKill, Issue: 7, Session: uint64(m.idOf(inst))}})

	assert.Equal(t, session.Deleting, inst.GetStatus())
	assert.Len(t, m.Drain().Jobs, 1, "the kill job")
}

func TestWatchKill_ABusySessionIsReportedAndAKillAfterItClearsTheReport(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	inst := wactPaused(t, ws, "heal 7", 7)
	a := watch.Action{Kind: watch.ActKill, Issue: 7, Session: uint64(m.idOf(inst))}
	require.NoError(t, inst.TransitionTo(session.Loading))

	m.dispatchWatchActions(ws, st, []watch.Action{a})

	assert.Equal(t, session.Loading, inst.GetStatus(), "nothing was killed")
	assert.Empty(t, m.Drain().Jobs)
	assert.Contains(t, st.actErrs[7], "busy", "the refusal is reported")

	require.NoError(t, inst.TransitionTo(session.Paused))
	m.dispatchWatchActions(ws, st, []watch.Action{a})

	assert.Equal(t, session.Deleting, inst.GetStatus())
	assert.Empty(t, st.actErrs, "the kill went ahead, so the old refusal is gone")
}

func TestWatchKill_RefusesWhatIsNotItsOwnSession(t *testing.T) {
	cases := []struct {
		name      string
		title     string
		issue     int
		elsewhere bool
	}{
		{"a title that does not parse", "other 7", 7, false},
		{"another issue's title", "heal 8", 7, false},
		{"no link to the issue", "heal 7", 0, false},
		{"another workspace's session", "heal 7", 7, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, ws, st := wactModel(t, Options{})
			inst := statusInst(t, c.title, session.Paused)
			inst.SetIssue(c.issue)
			if c.elsewhere {
				other := storedWorkspace(t, "b")
				other.add(inst)
				m.SetWorkspacesForTest(ws, other)
			} else {
				ws.add(inst)
			}

			m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActKill, Issue: 7, Session: uint64(m.idOf(inst))}})

			assert.Equal(t, session.Paused, inst.GetStatus(), "nothing was killed")
			assert.Empty(t, m.Drain().Jobs)
			assert.NotEmpty(t, st.actErrs[7], "the refusal is reported")
		})
	}
}

func TestDispatchWatchActions_ActsOnlyOnADecidedTickOfAnOwnedWorkspace(t *testing.T) {
	cases := []struct {
		name  string
		spoil func(ws *Workspace, st *watchState)
	}{
		{"no decided tick", func(_ *Workspace, st *watchState) { st.snap = nil }},
		{"memory not loaded", func(_ *Workspace, st *watchState) { st.memLoaded = false }},
		{"the watcher is off", func(ws *Workspace, _ *watchState) { wactOn(ws, false) }},
		{"no repository", func(ws *Workspace, _ *watchState) { ws.ctx.RepoPath = "" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, ws, st := wactModel(t, Options{})
			inst := wactPaused(t, ws, "heal 7", 7)
			c.spoil(ws, st)

			m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActKill, Issue: 7, Session: uint64(m.idOf(inst))}})

			assert.Equal(t, session.Paused, inst.GetStatus())
			assert.Empty(t, m.Drain().Jobs)
		})
	}
}

func TestWatchBusy_AStartWaitsForAnyStartAndOtherKindsOnlyForTheirOwnKey(t *testing.T) {
	st := &watchState{inFlight: map[string]bool{}}
	start := watch.Action{Kind: watch.ActStart, Issue: 8}
	assert.False(t, watchBusy(st, start))

	st.inFlight[watchActKey(watch.Action{Kind: watch.ActStart, Issue: 7})] = true
	assert.True(t, watchBusy(st, start), "another issue's start is out")

	send := watch.Action{Kind: watch.ActSend, Issue: 8, Session: 3}
	assert.False(t, watchBusy(st, send), "a start in flight blocks only starts")
	st.inFlight[watchActKey(send)] = true
	assert.True(t, watchBusy(st, send))
	assert.False(t, watchBusy(st, watch.Action{Kind: watch.ActSend, Issue: 8, Session: 4}), "another session's nudge")

	closePR := watch.Action{Kind: watch.ActClosePR, Issue: 8, PR: 5}
	kill := watch.Action{Kind: watch.ActKill, Issue: 8, Session: 3}
	assert.NotEqual(t, watchActKey(closePR), watchActKey(kill), "one issue's close and kill don't block each other")
}

func TestDeliverWatchAction_ReleasesTheKeyAndReportsAFailureOrARefusal(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	a := watch.Action{Kind: watch.ActClosePR, Issue: 7, PR: 5}

	st.inFlight["k"] = true
	m.Deliver(watchActionResult{ws: ws, st: st, key: "k", act: a, err: errors.New("boom")})
	assert.Empty(t, st.inFlight)
	assert.Contains(t, st.actErrs[7], "boom")

	m.Deliver(watchActionResult{ws: ws, st: st, key: "k", act: a, refused: "the hook said no"})
	assert.Contains(t, st.actErrs[7], "the hook said no")

	m.Deliver(watchActionResult{ws: ws, st: st, key: "k", act: a})
	assert.Empty(t, st.actErrs, "a success clears the kind's error")
}

func TestDeliverWatchAction_ALateResultForAStateNoLongerLiveRecordsNothing(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	a := watch.Action{Kind: watch.ActClosePR, Issue: 7, PR: 5}
	st.inFlight["k"] = true
	wactOn(ws, false)

	m.Deliver(watchActionResult{ws: ws, st: st, key: "k", act: a, err: errors.New("boom")})

	assert.Empty(t, st.inFlight, "the key is still released")
	assert.Empty(t, st.actErrs)
}

// wactGH is a gh the watcher's calls run against: it records each call's
// arguments after "gh", fails the calls whose arguments start with fail, and
// answers the ones that start with a key of out.
type wactGH struct {
	mu    sync.Mutex
	calls []string
	fail  string
	out   map[string]string
}

func (g *wactGH) do(c *exec.Cmd) ([]byte, error) {
	args := strings.Join(c.Args[1:], " ")
	g.mu.Lock()
	g.calls = append(g.calls, args)
	g.mu.Unlock()
	if g.fail != "" && strings.HasPrefix(args, g.fail) {
		return nil, errors.New("boom")
	}
	for prefix, text := range g.out {
		if strings.HasPrefix(args, prefix) {
			return []byte(text), nil
		}
	}
	if strings.HasPrefix(args, "label list") {
		return []byte("[]"), nil // AddLabel lists the repo's labels first
	}
	return nil, nil
}

func (g *wactGH) Run(c *exec.Cmd) error {
	_, err := g.do(c)
	return err
}

func (g *wactGH) Output(c *exec.Cmd) ([]byte, error) { return g.do(c) }

func (g *wactGH) CombinedOutput(c *exec.Cmd) ([]byte, error) { return g.do(c) }

func (g *wactGH) seen() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// wactRunAll runs out's jobs and then the jobs their results spawn, until none
// is left, and returns every event produced on the way (out's own included).
func wactRunAll(m *Model, out Out) []Event {
	var events []Event
	for {
		events = append(events, out.Events...)
		if len(out.Jobs) == 0 {
			return events
		}
		out = run(m, out)
	}
}

// wactCount is how many of calls start with prefix.
func wactCount(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestWatchClosePR_ClosesTheWatchersOwnOpenPRWithTheCommentItWasGiven(t *testing.T) {
	gh := &wactGH{}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	a := watch.Action{Kind: watch.ActClosePR, Issue: 7, PR: 5, Reason: "Closing: issue #7 is closed."}

	m.dispatchWatchActions(ws, st, []watch.Action{a})
	out := m.Drain()

	require.Len(t, out.Jobs, 1)
	assert.True(t, st.inFlight[watchActKey(a)])
	run(m, out)
	calls := gh.seen()
	require.Len(t, calls, 1)
	assert.True(t, strings.HasPrefix(calls[0], "pr close"), calls[0])
	assert.Contains(t, calls[0], "Closing: issue #7 is closed.")
	assert.Empty(t, st.inFlight)
	assert.Empty(t, st.actErrs)
	assert.True(t, st.mem.PRs[5].Settled, "a PR the watcher closed is settled, so it never meets rule 5")
	onDisk, err := watch.LoadMemory(st.memPath)
	require.NoError(t, err)
	assert.True(t, onDisk.PRs[5].Settled, "and saved")
}

func TestWatchClosePR_AFailedCloseSettlesNothing(t *testing.T) {
	gh := &wactGH{fail: "pr close"}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}

	m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActClosePR, Issue: 7, PR: 5, Reason: "close"}})
	run(m, m.Drain())

	assert.False(t, st.mem.PRs[5].Settled)
}

func TestWatchClosePR_ASettledCloseDoesNotMeetRuleFiveWhenTheLabelIsRemoved(t *testing.T) {
	m, ws, st := wactModel(t, Options{GHExec: &wactGH{}})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActClosePR, Issue: 7, PR: 5, Reason: "close"}})
	run(m, m.Drain())

	// The PR now reads CLOSED on GitHub, and the owner removed L: the issue
	// is open and labelled, the PR closed.
	snap := watch.Snapshot{
		Now: time.Now(), Viewer: "bot",
		Issues: []github.WatchIssue{{Number: 7, Labels: []string{"drift"}}},
		PRs:    []github.WatchPR{wactPR(7, 5, "CLOSED")},
	}
	acts := watch.Decide(snap, st.mem, st.cfg, st.tmpl)

	require.Len(t, acts, 1)
	assert.Equal(t, watch.ActStart, acts[0].Kind, "the issue is the watcher's again, not escalated")
}

func TestWatchClosePR_ARecordThatCannotBeSavedIsReported(t *testing.T) {
	m, ws, st := wactModel(t, Options{GHExec: &wactGH{}})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	st.memPath = t.TempDir() // a directory: the file cannot be written

	m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActClosePR, Issue: 7, PR: 5, Reason: "close"}})
	run(m, m.Drain())

	assert.Contains(t, st.actErrs[7], "record the closed PR #5")
}

func TestWatchClosePR_RefusesAPRThatIsNotItsOwnOpenPR(t *testing.T) {
	own := wactPR(7, 5, "OPEN")
	merged := own
	merged.State = "MERGED"
	stranger := own
	stranger.Author = "someone"
	crossRepo := own
	crossRepo.CrossRepo = true
	cases := []struct {
		name string
		prs  []github.WatchPR
	}{
		{"absent from the snapshot", nil},
		{"not open", []github.WatchPR{merged}},
		{"someone else's", []github.WatchPR{stranger}},
		{"cross-repository", []github.WatchPR{crossRepo}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gh := &wactGH{}
			m, ws, st := wactModel(t, Options{GHExec: gh})
			st.snap.PRs = c.prs

			m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActClosePR, Issue: 7, PR: 5, Reason: "close"}})

			assert.Empty(t, m.Drain().Jobs)
			assert.Empty(t, gh.seen())
			assert.NotEmpty(t, st.actErrs[7], "the refusal is reported")
		})
	}
}

func TestWatchClosePR_AFailedCloseIsReported(t *testing.T) {
	gh := &wactGH{fail: "pr close"}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}

	m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActClosePR, Issue: 7, PR: 5, Reason: "close"}})
	run(m, m.Drain())

	assert.Contains(t, st.actErrs[7], "close PR #5")
	assert.Contains(t, st.actErrs[7], "boom")
	assert.Empty(t, st.inFlight)
}

func TestDispatchWatchActions_AnActionInFlightIsNotDispatchedAgain(t *testing.T) {
	m, ws, st := wactModel(t, Options{GHExec: &wactGH{}})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	actions := []watch.Action{
		{Kind: watch.ActClosePR, Issue: 7, PR: 5, Reason: "close"},
		{Kind: watch.ActEscalate, Issue: 7, Reason: "stuck"},
	}

	m.dispatchWatchActions(ws, st, actions)
	m.dispatchWatchActions(ws, st, actions)

	assert.Len(t, m.Drain().Jobs, 2, "one close and one escalation, not four jobs")
}

func TestWatchEscalate_CommentsLabelsAlertsThenRecords(t *testing.T) {
	gh := &wactGH{}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	a := watch.Action{Kind: watch.ActEscalate, Issue: 7, PR: 5, Reason: "PR #5 was closed unmerged", Settle: []int{5}}
	st.mem.RecordResumeFailure(5, "the hook failed", time.Now().Add(-3*time.Hour))

	m.dispatchWatchActions(ws, st, []watch.Action{a})
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	assert.Empty(t, st.mem.Issues, "nothing is recorded before the comment and the label are posted")
	assert.True(t, st.inFlight[watchActKey(a)])

	out = run(m, out)
	assert.Equal(t, 0, wactCount(gh.seen(), "issue edit"), "the label waits for the comment's record")
	assert.Equal(t, "PR #5 was closed unmerged", st.mem.Issues[7].Commented, "the posted comment is recorded before the label is tried")
	assert.Nil(t, st.mem.Issues[7].Escalated, "the escalation is recorded only once the label is on")
	require.Len(t, out.Jobs, 1, "the label is its own job")
	assert.True(t, st.inFlight[watchActKey(a)], "the key is held across the two jobs")
	onDisk, err := watch.LoadMemory(st.memPath)
	require.NoError(t, err)
	assert.Equal(t, "PR #5 was closed unmerged", onDisk.Issues[7].Commented, "and saved")
	notes, _ := noticesAndStarts(wactRunAll(m, out))
	require.Len(t, notes, 1, "one alert, after the label")

	calls := gh.seen()
	comment := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "issue comment") })
	label := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "issue edit") })
	require.GreaterOrEqual(t, comment, 0, "calls: %v", calls)
	require.Greater(t, label, comment, "the comment comes before the label")
	assert.Contains(t, calls[comment], "PR #5 was closed unmerged")
	assert.Contains(t, calls[label], "needs-human")
	assert.Contains(t, notes[0].Info, "#7")
	assert.Contains(t, notes[0].Info, "PR #5 was closed unmerged")
	rec := st.mem.Issues[7].Escalated
	require.NotNil(t, rec)
	assert.Equal(t, "PR #5 was closed unmerged", rec.Reason)
	assert.False(t, rec.At.IsZero())
	assert.True(t, st.mem.PRs[5].Settled, "rule 5 settles its PRs")
	assert.Empty(t, st.mem.Issues[7].Commented, "recording the escalation clears the comment's record, so a later one comments again")
	onDisk, err = watch.LoadMemory(st.memPath)
	require.NoError(t, err)
	require.NotNil(t, onDisk.Issues[7].Escalated)
	assert.Empty(t, onDisk.Issues[7].Commented)
	assert.True(t, onDisk.PRs[5].Settled)
	assert.Nil(t, onDisk.PRs[5].ResumeFailed, "the escalation clears the PR's resume failures, so after L is removed they count afresh")
	assert.Empty(t, st.inFlight)
}

func TestWatchEscalate_AFailedStepAlertsAndEscalatesNothing(t *testing.T) {
	cases := []struct {
		name          string
		fail          string
		wantLabel     bool
		wantCommented string
	}{
		{"the comment", "issue comment", false, ""},
		{"the label", "issue edit", true, "stuck"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gh := &wactGH{fail: c.fail}
			m, ws, st := wactModel(t, Options{GHExec: gh})

			m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActEscalate, Issue: 7, Reason: "stuck"}})
			events := wactRunAll(m, m.Drain())

			calls := gh.seen()
			assert.Equal(t, c.wantLabel, wactCount(calls, "issue edit") > 0, "the label is tried only after the comment was posted: %v", calls)
			notes, _ := noticesAndStarts(events)
			assert.Empty(t, notes, "no alert")
			assert.Nil(t, st.mem.Issues[7].Escalated, "the escalation is not recorded")
			assert.Equal(t, c.wantCommented, st.mem.Issues[7].Commented, "only a posted comment is recorded")
			assert.Contains(t, st.actErrs[7], "boom")
			assert.Empty(t, st.inFlight, "the next tick decides again")
		})
	}
}

func TestWatchEscalate_ARetryAfterAFailedLabelPostsNoSecondComment(t *testing.T) {
	gh := &wactGH{fail: "issue edit"}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	a := watch.Action{Kind: watch.ActEscalate, Issue: 7, Reason: "stuck"}

	m.dispatchWatchActions(ws, st, []watch.Action{a})
	wactRunAll(m, m.Drain())
	require.Equal(t, 1, wactCount(gh.seen(), "issue comment"))
	require.Equal(t, 1, wactCount(gh.seen(), "issue edit"), "the first label failed")
	gh.fail = ""

	m.dispatchWatchActions(ws, st, []watch.Action{a})
	events := wactRunAll(m, m.Drain())

	calls := gh.seen()
	assert.Equal(t, 1, wactCount(calls, "issue comment"), "the retry skips the comment already posted: %v", calls)
	assert.Equal(t, 2, wactCount(calls, "issue edit"), "and tries the label again")
	notes, _ := noticesAndStarts(events)
	assert.Len(t, notes, 1, "the alert follows the label that finally went on")
	require.NotNil(t, st.mem.Issues[7].Escalated)
	assert.Empty(t, st.actErrs[7])
	assert.Empty(t, st.inFlight)
}

func TestWatchEscalate_ACommentRecordedForAnotherReasonOrNoneIsPostedAgain(t *testing.T) {
	cases := []struct{ name, recorded, reason string }{
		{"another reason", "old reason", "new reason"},
		{"none recorded and an empty reason", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gh := &wactGH{}
			m, ws, st := wactModel(t, Options{GHExec: gh})
			if c.recorded != "" {
				st.mem.RecordCommented(7, c.recorded)
			}

			m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActEscalate, Issue: 7, Reason: c.reason}})
			wactRunAll(m, m.Drain())

			assert.Equal(t, 1, wactCount(gh.seen(), "issue comment"), "the recorded comment was for another escalation: %v", gh.seen())
			assert.Equal(t, 1, wactCount(gh.seen(), "issue edit"))
		})
	}
}

func TestWatchEscalate_AMemorySaveThatFailsIsReported(t *testing.T) {
	cases := []struct {
		name        string
		want        string
		breakAfter  bool
		wantLabeled bool
	}{
		{"the comment's record", "record the comment", false, false},
		{"the escalation's record", "record the escalation", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gh := &wactGH{}
			m, ws, st := wactModel(t, Options{GHExec: gh})
			if !c.breakAfter {
				st.memPath = t.TempDir()
			}

			m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActEscalate, Issue: 7, Reason: "stuck"}})
			out := run(m, m.Drain())
			if c.breakAfter {
				st.memPath = t.TempDir()
			}
			events := wactRunAll(m, out)

			assert.Contains(t, st.actErrs[7], c.want)
			assert.Equal(t, c.wantLabeled, wactCount(gh.seen(), "issue edit") > 0, "an unsaved comment's record stops the label: %v", gh.seen())
			notes, _ := noticesAndStarts(events)
			var errs int
			for _, n := range notes {
				if n.Err != nil {
					errs++
				}
			}
			assert.Equal(t, 1, errs, "the failure is shown to the clients")
		})
	}
}

func TestWatchEscalationComment_NamesTheReasonTheSessionThePRAndTheCounts(t *testing.T) {
	_, _, st := wactModel(t, Options{})
	st.mem.RecordNudge(5, "ci", "k1", time.Now())
	st.mem.RecordNudge(5, "ci", "k2", time.Now())
	st.mem.RecordNudge(5, "conflict", "k3", time.Now())
	a := watch.Action{Kind: watch.ActEscalate, Issue: 7, PR: 5, Reason: "PR #5: ci nudge limit (3) reached"}

	got := watchEscalationComment(st, a, "heal 7")

	assert.Contains(t, got, "PR #5: ci nudge limit (3) reached")
	assert.Contains(t, got, "Session: heal 7")
	assert.Contains(t, got, "PR: #5")
	assert.Contains(t, got, "ci 2, conflict 1")
	assert.Contains(t, got, "`needs-human`")

	bare := watchEscalationComment(st, watch.Action{Kind: watch.ActEscalate, Issue: 7, Reason: "x"}, "")
	assert.NotContains(t, bare, "Session:")
	assert.NotContains(t, bare, "PR:")
	assert.NotContains(t, bare, "Nudges sent")
}

// wactReady is a Ready Claude session titled title in ws, linked to issue, on a
// live mod's launch L1.
func wactReady(t *testing.T, m *Model, title string, issue int) *session.Instance {
	t.Helper()
	inst := modInst(t, m, title)
	inst.SetIssue(issue)
	require.NoError(t, inst.TransitionTo(session.Ready))
	return inst
}

// wactNudge is a nudge action for issue 7's PR 5.
func wactNudge(m *Model, inst *session.Instance, kind, key, text string) watch.Action {
	return watch.Action{Kind: watch.ActSend, Issue: 7, Session: uint64(m.idOf(inst)), PR: 5, Nudge: watch.Nudge{Kind: kind, Key: key, Text: text}, N: 1}
}

func TestWatchSend_CountsAndSavesThenQueuesTheNudgeThroughTheMod(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	inst := wactReady(t, m, "heal 7", 7)

	m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "conflict", "k1", "merge origin/main, never rebase")})

	l := m.linkFor(inst)
	require.Len(t, l.outbox, 1)
	assert.Equal(t, "From loom-watch:\n\nmerge origin/main, never rebase\n\n(nudge 1 of 2; the next escalates to the owner)", l.outbox[0].text)
	assert.Equal(t, OriginWatch, l.outbox[0].origin)
	assert.False(t, l.outbox[0].asUser)
	rec := st.mem.PRs[5].Nudges["conflict"]
	assert.Equal(t, 1, rec.N)
	assert.Equal(t, "k1", rec.Key)
	onDisk, err := watch.LoadMemory(st.memPath)
	require.NoError(t, err)
	assert.Equal(t, 1, onDisk.PRs[5].Nudges["conflict"].N, "saved")
}

func TestWatchSend_AnIssueChangedNudgeMovesSeen(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	inst := wactReady(t, m, "heal 7", 7)

	m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "issue-changed", "h2:c9", "the issue changed")})

	assert.Equal(t, "h2:c9", st.mem.Issues[7].Seen)
	assert.Len(t, m.linkFor(inst).outbox, 1)
}

func TestWatchSend_AFailedSaveSendsNothing(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	st.memPath = t.TempDir()
	inst := wactReady(t, m, "heal 7", 7)

	m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "conflict", "k1", "merge")})

	assert.Empty(t, m.linkFor(inst).outbox, "the count must be on disk before the message is sent")
	assert.Contains(t, st.actErrs[7], "nothing was sent")
	notes, _ := noticesAndStarts(m.Drain().Events)
	require.Len(t, notes, 1)
	assert.Error(t, notes[0].Err)
}

func TestWatchSend_AFailedSaveLeavesMemoryAsItWas(t *testing.T) {
	for _, kind := range []string{"conflict", "issue-changed"} {
		t.Run(kind, func(t *testing.T) {
			m, ws, st := wactModel(t, Options{})
			st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
			st.memPath = t.TempDir()
			st.mem.RecordNudge(5, "ci", "old", time.Now()) // another kind's record stays
			st.mem.RecordNudge(5, kind, "k0", time.Now())
			st.mem.SetSeen(7, "s0")
			before := st.mem.Clone()
			inst := wactReady(t, m, "heal 7", 7)

			m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, kind, "k1", "merge")})

			assert.Equal(t, before.PRs, st.mem.PRs, "the count is back")
			assert.Equal(t, before.Issues, st.mem.Issues, "seen is back")
		})
	}
}

func TestWatchSend_AFailedSaveForAFirstNudgeLeavesNoRecord(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	st.memPath = t.TempDir()
	inst := wactReady(t, m, "heal 7", 7)

	m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "issue-changed", "k1", "merge")})

	assert.Empty(t, st.mem.PRs)
	assert.Empty(t, st.mem.Issues)
}

func TestWatchSend_ARefusedSendFollowedByASuccessfulOneLeavesNoError(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	inst := wactReady(t, m, "heal 7", 7)
	require.NoError(t, inst.TransitionTo(session.Running))
	a := wactNudge(m, inst, "conflict", "k1", "merge")

	m.dispatchWatchActions(ws, st, []watch.Action{a})
	require.NotEmpty(t, st.actErrs[7], "the refusal is reported")

	require.NoError(t, inst.TransitionTo(session.Ready))
	m.dispatchWatchActions(ws, st, []watch.Action{a})

	assert.Len(t, m.linkFor(inst).outbox, 1)
	assert.Empty(t, st.actErrs, "the nudge is on its way, so the old refusal is gone")
}

func TestWatchSend_ANudgeNoModCanTakeStaysReportedAfterItIsQueued(t *testing.T) {
	m, ws, st := wactModel(t, Options{})
	st.snap.PRs = []github.WatchPR{wactPR(7, 5, "OPEN")}
	inst := startedInst(t, "heal 7", "aider")
	inst.SetIssue(7)
	ws.add(inst)
	require.NoError(t, inst.TransitionTo(session.Ready))

	m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "conflict", "k1", "merge")})

	assert.Contains(t, st.actErrs[7], "not delivered", "the report enqueue made at once is not cleared")
}

func TestWatchSend_SendsOnlyToTheWatchersOwnReadySessionForItsOwnPR(t *testing.T) {
	cases := []struct {
		name  string
		title string
		issue int
		ready bool
		prs   []github.WatchPR
		// elsewhere puts the session in another workspace.
		elsewhere bool
	}{
		{"a session that is Running", "heal 7", 7, false, []github.WatchPR{wactPR(7, 5, "OPEN")}, false},
		{"a title that does not parse", "other 7", 7, true, []github.WatchPR{wactPR(7, 5, "OPEN")}, false},
		{"a session linked to another issue", "heal 7", 8, true, []github.WatchPR{wactPR(7, 5, "OPEN")}, false},
		{"a PR that is not its own open PR", "heal 7", 7, true, []github.WatchPR{wactPR(7, 5, "MERGED")}, false},
		{"another workspace's session", "heal 7", 7, true, []github.WatchPR{wactPR(7, 5, "OPEN")}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, ws, st := wactModel(t, Options{})
			st.snap.PRs = c.prs
			inst := modInst(t, m, c.title)
			inst.SetIssue(c.issue)
			if !c.ready {
				require.NoError(t, inst.TransitionTo(session.Running)) // modInst's hook scan leaves it Ready
			}
			if c.elsewhere {
				other := storedWorkspace(t, "b")
				require.True(t, ws.remove(inst))
				other.add(inst)
				m.SetWorkspacesForTest(ws, other)
			}

			m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "conflict", "k1", "merge")})

			assert.Empty(t, m.linkFor(inst).outbox, "nothing is sent")
			assert.Empty(t, st.mem.PRs, "and nothing is counted")
			assert.NotEmpty(t, st.actErrs[7])
		})
	}
}

func TestWatchSend_ACINudgeCarriesEachFailedJobsLogTailAfterTheCountIsSaved(t *testing.T) {
	gh := &wactGH{out: map[string]string{"run view": "compiling\nerror: expected `;`\n"}}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	pr := wactPR(7, 5, "OPEN")
	pr.Failing = []github.FailedCheck{{Name: "build", JobID: 11}, {Name: "lint", JobID: 12}, {Name: "deploy", JobID: 0}}
	st.snap.PRs = []github.WatchPR{pr}
	inst := wactReady(t, m, "heal 7", 7)
	a := wactNudge(m, inst, "ci", "sha1", "CI failed on the head commit:\n- build\n- lint\n- deploy")

	m.dispatchWatchActions(ws, st, []watch.Action{a})
	m.dispatchWatchActions(ws, st, []watch.Action{a})
	out := m.Drain()

	require.Len(t, out.Jobs, 1, "one log fetch, however often the action is dispatched")
	assert.Equal(t, 1, st.mem.PRs[5].Nudges["ci"].N, "counted before the logs are fetched")
	assert.Empty(t, m.linkFor(inst).outbox, "nothing is sent before the logs are in")

	run(m, out)

	calls := gh.seen()
	require.Len(t, calls, 2, "a check that names no Actions job has no log: %v", calls)
	l := m.linkFor(inst)
	require.Len(t, l.outbox, 1)
	text := l.outbox[0].text
	assert.True(t, strings.HasPrefix(text, "From loom-watch:\n\nCI failed on the head commit:"), text)
	assert.Contains(t, text, "Log of build:\ncompiling\nerror: expected `;`")
	assert.Contains(t, text, "Log of lint:")
	assert.True(t, strings.HasSuffix(text, "(nudge 1 of 2; the next escalates to the owner)"), text)
	assert.Empty(t, st.inFlight)
}

func TestWatchSend_ACINudgeFetchesAtMostFiveJobsAndSurvivesAFailedFetch(t *testing.T) {
	gh := &wactGH{fail: "run view"}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	pr := wactPR(7, 5, "OPEN")
	for i := 1; i <= 7; i++ {
		pr.Failing = append(pr.Failing, github.FailedCheck{Name: fmt.Sprintf("job%d", i), JobID: int64(100 + i)})
	}
	st.snap.PRs = []github.WatchPR{pr}
	inst := wactReady(t, m, "heal 7", 7)

	m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "ci", "sha1", "CI failed")})
	run(m, m.Drain())

	assert.Len(t, gh.seen(), 5, "at most five jobs")
	l := m.linkFor(inst)
	require.Len(t, l.outbox, 1, "the nudge goes without the tails it could not fetch")
	assert.Contains(t, l.outbox[0].text, "the log could not be fetched")
	assert.NotContains(t, l.outbox[0].text, "job6")
}

func TestWatchSend_ACINudgeWhoseSessionCanNoLongerTakeItIsReported(t *testing.T) {
	gh := &wactGH{out: map[string]string{"run view": "log\n"}}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	pr := wactPR(7, 5, "OPEN")
	pr.Failing = []github.FailedCheck{{Name: "build", JobID: 11}}
	st.snap.PRs = []github.WatchPR{pr}
	inst := wactReady(t, m, "heal 7", 7)
	m.dispatchWatchActions(ws, st, []watch.Action{wactNudge(m, inst, "ci", "sha1", "CI failed")})
	out := m.Drain()
	require.NoError(t, inst.TransitionTo(session.Paused))

	run(m, out)

	assert.Empty(t, m.linkFor(inst).outbox)
	assert.Contains(t, st.actErrs[7], "not running")
}

func TestWatchNudgeText_CutsLogTailsFromTheTopToFitTheCap(t *testing.T) {
	suffix := "\n\n(nudge 1 of 2; the next escalates to the owner)"
	var long strings.Builder
	for i := 0; i < 40000; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}

	got := watchNudgeText("CI failed", []watchLog{{name: "build", tail: long.String()}}, suffix)

	assert.LessOrEqual(t, len(got), watchTextCap)
	assert.True(t, strings.HasSuffix(got, suffix))
	assert.Contains(t, got, "line 39999", "the bottom of the log is kept")
	assert.NotContains(t, got, "line 0\n", "the top is cut")
	assert.True(t, strings.HasPrefix(got, watchNudgeSignature+"CI failed\n\nLog of build:\n"))
}

func TestWatchNudgeText_NeverSplitsARune(t *testing.T) {
	tail := strings.Repeat("é", watchTextCap)

	got := watchNudgeText("CI failed", []watchLog{{name: "build", tail: tail}}, "")

	assert.True(t, utf8.ValidString(got))
	assert.LessOrEqual(t, len(got), watchTextCap)
}

func TestWatchNudgeText_AnUnfetchedLogIsNamedAndNoRoomLeftDropsTheRest(t *testing.T) {
	got := watchNudgeText("head", []watchLog{{name: "a", err: errors.New("gone")}}, "!")
	assert.Equal(t, "From loom-watch:\n\nhead\n\nLog of a:\n(the log could not be fetched: gone)!", got, "signed, so the session can tell it from its owner's typing")

	huge := strings.Repeat("x", watchTextCap)
	got = watchNudgeText(huge, []watchLog{{name: "b", tail: "late"}}, "!")
	assert.NotContains(t, got, "Log of b", "no room is left for it")
	assert.True(t, strings.HasSuffix(got, "!"))
}

// Each write names the repository the watcher had read when the action was
// dispatched, whatever it reads by the time the job runs.
func TestWatchWrites_NameTheRepositoryOfTheirDispatch(t *testing.T) {
	gh := &wactGH{out: map[string]string{"run view": "log\n"}}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	pr := wactPR(7, 5, "OPEN")
	pr.Failing = []github.FailedCheck{{Name: "build", JobID: 11}}
	st.snap.PRs = []github.WatchPR{pr, wactPR(8, 6, "OPEN")}
	inst := wactReady(t, m, "heal 7", 7)
	m.dispatchWatchActions(ws, st, []watch.Action{
		{Kind: watch.ActClosePR, Issue: 8, PR: 6, Reason: "close"},
		{Kind: watch.ActEscalate, Issue: 7, Reason: "stuck"},
		wactNudge(m, inst, "ci", "sha1", "CI failed"),
	})
	out := m.Drain()
	require.Len(t, out.Jobs, 3)
	st.repo, st.cfg.EscalateLabel = "github.com/moved/away", "another-label"

	wactRunAll(m, out)

	calls := gh.seen()
	for _, want := range []string{"pr close", "issue comment", "run view", "label list", "label create", "issue edit"} {
		assert.Equal(t, 1, wactCount(calls, want), "%s in %v", want, calls)
	}
	for _, c := range calls {
		assert.True(t, strings.HasSuffix(c, " -R github.com/o/r"), "the label follows its comment too: %s", c)
	}
	assert.Equal(t, 1, wactCount(calls, "issue edit 7 --add-label needs-human"), "and is the one the comment named: %v", calls)
}

// A retry after a failed label posts no comment, so its label goes to the
// repository the watcher reads now.
func TestWatchEscalate_ARetriedLabelNamesTheRepositoryReadNow(t *testing.T) {
	gh := &wactGH{}
	m, ws, st := wactModel(t, Options{GHExec: gh})
	st.mem.RecordCommented(7, "stuck")
	st.repo = "github.com/o/renamed"

	m.dispatchWatchActions(ws, st, []watch.Action{{Kind: watch.ActEscalate, Issue: 7, Reason: "stuck"}})
	wactRunAll(m, m.Drain())

	require.Len(t, gh.seen(), 3)
	for _, c := range gh.seen() {
		assert.True(t, strings.HasSuffix(c, " -R github.com/o/renamed"), c)
	}
}
