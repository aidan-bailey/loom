package core

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// landqCheck is one check of loom-land.json: name running argv, claiming 1 GB.
func landqCheck(name string, argv ...string) map[string]any {
	return map[string]any{"name": name, "command": argv, "mem": 1}
}

// landqChecksFile is a version 1 loom-land.json holding checks.
func landqChecksFile(checks ...map[string]any) string {
	b, err := json.Marshal(map[string]any{"version": 1, "checks": checks})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// The tests' checks: one that passes, one that fails once and passes on its
// retry (an untracked file survives in the check's checkout), and one that
// always fails.
var (
	landqPass  = []string{"sh", "-c", "exit 0"}
	landqFlaky = []string{"sh", "-c", "echo '--- FAIL: TestFlaky (0.00s)'; test -f seen || { touch seen; exit 1; }"}
	landqRed   = []string{"sh", "-c", "echo '--- FAIL: TestRed'; exit 1"}
)

// landqRecorder is the land queue's executor in tests: it records every git
// command (its arguments after "git" and "-C <dir>", joined by spaces), runs
// before ahead of each one when set, and runs them for real.
type landqRecorder struct {
	mu     sync.Mutex
	calls  []string
	before func(args string)
}

func (r *landqRecorder) note(c *exec.Cmd) {
	argv := c.Args[1:]
	if len(argv) >= 2 && argv[0] == "-C" { // GitCommand's directory
		argv = argv[2:]
	}
	args := strings.Join(argv, " ")
	r.mu.Lock()
	r.calls = append(r.calls, args)
	before := r.before
	r.mu.Unlock()
	if before != nil {
		before(args)
	}
}

func (r *landqRecorder) Run(c *exec.Cmd) error {
	r.note(c)
	return internalexec.Default{}.Run(c)
}

func (r *landqRecorder) Output(c *exec.Cmd) ([]byte, error) {
	r.note(c)
	return internalexec.Default{}.Output(c)
}

func (r *landqRecorder) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	r.note(c)
	return internalexec.Default{}.CombinedOutput(c)
}

// saw counts the recorded commands that start with prefix.
func (r *landqRecorder) saw(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// landqGit runs git in dir as the tests' own identity and returns its trimmed
// output.
func landqGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := c.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// landqWorkspace is a workspace on repo with its config dir at configDir and
// the land queue switched on or off.
func landqWorkspace(t *testing.T, repo, configDir string, on bool) *Workspace {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Mutate(func(c *config.Config) { c.LandQueue = &on })
	return NewWorkspace(WorkspaceParts{
		Ctx:    &config.WorkspaceContext{Name: "polyoxide", ConfigDir: configDir, RepoPath: repo},
		Config: cfg,
	})
}

// landqRig is a land queue over real git: a bare origin, the owner's clone on
// main (its config dir at <clone>/.loom, as a workspace's is), a scratch
// clone that plays everyone else pushing to origin, and a model whose work
// queue runs real shims.
type landqRig struct {
	t      *testing.T
	m      *Model
	ws     *Workspace
	rec    *landqRecorder
	global string
	origin string
	repo   string
	work   string
	events []Event
}

// newLandqRig builds the rig with loom-land.json holding checks on origin's
// main.
func newLandqRig(t *testing.T, checks string) *landqRig {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin.git")
	landqGit(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", origin)
	work := filepath.Join(t.TempDir(), "work")
	landqGit(t, t.TempDir(), "clone", "-q", origin, work)
	landqGit(t, work, "checkout", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(work, "README"), []byte("seed\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(work, landq.ConfigFile), []byte(checks), 0o644))
	landqGit(t, work, "add", ".")
	landqGit(t, work, "commit", "-qm", "seed")
	landqGit(t, work, "push", "-q", "origin", "main")

	repo := filepath.Join(t.TempDir(), "repo")
	landqGit(t, t.TempDir(), "clone", "-q", origin, repo)
	landqGit(t, repo, "config", "user.name", "Land Owner")
	landqGit(t, repo, "config", "user.email", "owner@example.com")

	rig := &landqRig{t: t, rec: &landqRecorder{}, global: t.TempDir(), origin: origin, repo: repo, work: work}
	rig.m = wqModelAt(t, rig.global)
	m := rig.m
	t.Cleanup(func() { wqStop(t, m) })
	rig.m.ghExec = rig.rec
	rig.ws = landqWorkspace(t, repo, filepath.Join(repo, ".loom"), true)
	rig.m.SetWorkspacesForTest(rig.ws)
	return rig
}

// st is the workspace's land queue state, made and loaded on first use.
func (r *landqRig) st() *landqState { return r.m.landqFor(r.ws) }

// originMain is origin's main.
func (r *landqRig) originMain() string { return r.origin0("refs/heads/main") }

// origin0 is the commit ref names in origin, "" for none.
func (r *landqRig) origin0(ref string) string {
	r.t.Helper()
	out := landqGit(r.t, r.origin, "for-each-ref", "--format=%(objectname)", ref)
	return out
}

// commit makes a commit writing content to file on a branch of the scratch
// clone that starts at origin's start (a ref there) and pushes it to origin's
// branch, returning its SHA.
func (r *landqRig) commit(branch, start, file, content string) string {
	r.t.Helper()
	landqGit(r.t, r.work, "fetch", "-q", "origin")
	landqGit(r.t, r.work, "checkout", "-q", "-B", branch, start)
	path := filepath.Join(r.work, file)
	require.NoError(r.t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(r.t, os.WriteFile(path, []byte(content), 0o644))
	landqGit(r.t, r.work, "add", "-A")
	landqGit(r.t, r.work, "commit", "-qm", "change "+file+" on "+branch)
	landqGit(r.t, r.work, "push", "-q", "origin", branch)
	return landqGit(r.t, r.work, "rev-parse", "HEAD")
}

// branch is a commit on a new branch name off origin's main, pushed to
// origin.
func (r *landqRig) branch(name, file, content string) string {
	return r.commit(name, "origin/main", file, content)
}

// pushMain pushes a commit to origin's main, as someone else's land would.
func (r *landqRig) pushMain(file, content string) string {
	return r.commit("main", "origin/main", file, content)
}

// add queues a and saves the queue, returning the entry's ID.
func (r *landqRig) add(a landq.Add) int64 {
	r.t.Helper()
	st := r.st()
	e, _, err := st.q.Add(a, time.Now())
	require.NoError(r.t, err)
	require.NoError(r.t, r.m.landqSave(st))
	return e.ID
}

// pump runs the model's queued jobs and keeps their events.
func (r *landqRig) pump() {
	r.events = append(r.events, wqPump(r.t, r.m)...)
}

// tick is one tick of the land queue, its jobs run to the end, and one pass
// of the work queue.
func (r *landqRig) tick() {
	r.t.Helper()
	r.m.landqKick()
	r.pump()
	r.events = append(r.events, wqPass(r.t, r.m)...)
}

// until ticks until cond holds of the queue, for at most 30 seconds.
func (r *landqRig) until(what string, cond func(q landq.Queue) bool) {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		r.tick()
		if cond(r.st().q) {
			return
		}
		if time.Now().After(deadline) {
			b, _ := json.MarshalIndent(r.st().q, "", "  ")
			r.t.Fatalf("timed out waiting for %s; the queue:\n%s", what, b)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// entry is entry id as the queue holds it.
func (r *landqRig) entry(id int64) landq.Entry {
	r.t.Helper()
	e, ok := r.st().q.Find(id)
	require.True(r.t, ok, "entry %d", id)
	return e
}

// notices are the land queue's notices raised so far, as text.
func (r *landqRig) notices() []string {
	r.pump()
	var out []string
	for _, ev := range r.events {
		n, ok := ev.(Notice)
		if !ok {
			continue
		}
		text := n.Info
		if n.Err != nil {
			text = n.Err.Error()
		}
		if strings.HasPrefix(text, "land queue") {
			out = append(out, text)
		}
	}
	return out
}

// noticesWith are the notices that contain s.
func (r *landqRig) noticesWith(s string) []string {
	return slices.DeleteFunc(r.notices(), func(n string) bool { return !strings.Contains(n, s) })
}

// pushedMain counts the pushes to origin's main the land queue made.
func (r *landqRig) pushedMain() int {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	n := 0
	for _, c := range r.rec.calls {
		if strings.HasPrefix(c, "push ") && strings.HasSuffix(c, ":refs/heads/main") {
			n++
		}
	}
	return n
}

// finished, state and running are the conditions the tests wait on.
func finished(id int64) func(landq.Queue) bool {
	return func(q landq.Queue) bool { e, ok := q.Find(id); return ok && e.Finished() }
}

func inState(id int64, s landq.State) func(landq.Queue) bool {
	return func(q landq.Queue) bool { e, ok := q.Find(id); return ok && e.State == s }
}

// settled holds once entry id has stopped (conflict or failed) or finished,
// so a test expecting a stop fails on what happened instead of timing out.
func settled(id int64) func(landq.Queue) bool {
	return func(q landq.Queue) bool {
		e, ok := q.Find(id)
		return ok && (e.State == landq.Conflict || e.State == landq.Failed || e.Finished())
	}
}

// running holds once entry id has a run of check whose job the work queue
// runs.
func (r *landqRig) running(id int64, check string) func(landq.Queue) bool {
	return func(q landq.Queue) bool {
		e, ok := q.Find(id)
		if !ok {
			return false
		}
		for _, c := range e.Checks {
			if c.Name != check || len(c.Runs) == 0 {
				continue
			}
			i := r.m.queue.index(sched.JobID(c.Runs[len(c.Runs)-1].Job))
			return i >= 0 && r.m.queue.store.Jobs[i].State == sched.Running
		}
		return false
	}
}

func TestLandQueue_LandsAQueuedCommitAsANoFFMergeOnOrigin(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	old := rig.originMain()
	sha := rig.branch("feat", "a.txt", "a\n")
	id := rig.add(landq.Add{Commit: sha, Branch: "feat", Key: "ADEVT-1", PullRequest: "pr/7"})

	rig.until("the land", finished(id))

	e := rig.entry(id)
	main := rig.originMain()
	assert.Equal(t, landq.Landed, e.State)
	assert.Equal(t, e.Merge, main, "origin's main is the merge")
	assert.Equal(t, old, landqGit(t, rig.origin, "rev-parse", "main^1"))
	assert.Equal(t, sha, landqGit(t, rig.origin, "rev-parse", "main^2"))
	assert.Equal(t, "[ADEVT-1] Merge branch 'feat'", landqGit(t, rig.origin, "log", "-1", "--format=%s", "main"))
	trailers := landqGit(t, rig.origin, "log", "-1", "--format=%(trailers)", "main")
	assert.Contains(t, trailers, "Landed-by: loom land queue")
	assert.Contains(t, trailers, "Pull-request: pr/7")
	assert.Equal(t, "Land Owner", landqGit(t, rig.origin, "log", "-1", "--format=%an", "main"))
	assert.Equal(t, 1, rig.pushedMain(), "fixture: the recorder sees the one push")
	assert.Positive(t, rig.rec.saw("fetch"), "fixture: the recorder sees the fetches")

	require.NotNil(t, e.BranchResult)
	assert.True(t, e.BranchResult.Deleted)
	require.NotNil(t, e.OwnerCheckout)
	assert.Equal(t, "fast_forwarded", e.OwnerCheckout.Outcome)
	assert.Empty(t, landqGit(t, rig.repo, "ls-remote", "--heads", "origin", "feat"))
	assert.Equal(t, main, landqGit(t, rig.repo, "rev-parse", "HEAD"), "the owner's checkout is at the merge")
	assert.Equal(t, "main", landqGit(t, rig.repo, "symbolic-ref", "--short", "HEAD"))
	landed := rig.noticesWith("landed")
	require.Len(t, landed, 1)
	assert.Contains(t, landed[0], main[:12])
	assert.Contains(t, landed[0], "ADEVT-1")
}

func TestLandQueue_NeverPushesWhenACheckFailsTwice(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("red", landqRed...)))
	old := rig.originMain()
	sha := rig.branch("feat", "a.txt", "a\n")
	id := rig.add(landq.Add{Commit: sha, Branch: "feat"})

	rig.until("the stop", settled(id))

	e := rig.entry(id)
	assert.Equal(t, landq.Failed, e.State)
	assert.Equal(t, old, rig.originMain(), "origin's main is unchanged")
	assert.Zero(t, rig.pushedMain(), "nothing was pushed to main")
	assert.Equal(t, "check red failed twice", e.StopReason)
	require.Len(t, e.Checks, 1)
	assert.Len(t, e.Checks[0].Runs, 2)
	assert.Contains(t, e.Checks[0].FirstTail, "--- FAIL: TestRed")
	assert.Equal(t, sha, rig.origin0("refs/heads/feat"), "the branch is kept")
	stops := rig.noticesWith("stopped")
	require.Len(t, stops, 1)
	assert.Contains(t, stops[0], "check red failed twice")
}

func TestLandQueue_APassOnRetryLandsAndRecordsWhatFailedFirst(t *testing.T) {
	named := landqCheck("flaky", landqFlaky...)
	named["failure_pattern"] = `^--- FAIL: (\S+)`
	rig := newLandqRig(t, landqChecksFile(named, landqCheck("plain", landqFlaky...)))
	sha := rig.branch("feat", "a.txt", "a\n")
	id := rig.add(landq.Add{Commit: sha, Branch: "feat"})

	rig.until("the land", finished(id))

	e := rig.entry(id)
	assert.Equal(t, landq.Landed, e.State)
	require.Len(t, e.Checks, 2)
	for _, c := range e.Checks {
		require.Len(t, c.Runs, 2, c.Name)
		assert.NotEqual(t, c.Runs[0].Job, c.Runs[1].Job, "the retry is a job of its own")
		assert.Equal(t, landq.RunFailed, c.Runs[0].State)
		assert.Equal(t, landq.RunPassed, c.Runs[1].State)
		assert.NotEmpty(t, c.FirstTail, c.Name)
	}
	assert.Equal(t, []string{"TestFlaky"}, e.Checks[0].FailedTests)
	assert.Empty(t, e.Checks[1].FailedTests, "a check with no failure_pattern names no test")
}

func TestLandQueue_AConflictStopsTheEntryAndALaterOneLands(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	clash := rig.branch("clash", "conflict.txt", "the branch's\n")
	rig.pushMain("conflict.txt", "main's\n")
	later := rig.branch("later", "later.txt", "later\n")
	first := rig.add(landq.Add{Commit: clash, Branch: "clash"})
	second := rig.add(landq.Add{Commit: later, Branch: "later"})

	rig.until("the second land", finished(second))

	e := rig.entry(first)
	assert.Equal(t, landq.Conflict, e.State)
	assert.Contains(t, e.StopDetail, "conflict.txt")
	assert.Equal(t, rig.entry(second).Merge, rig.originMain())
	assert.Equal(t, later, landqGit(t, rig.origin, "rev-parse", "main^2"))
}

func TestLandQueue_OneEntryAtATime(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	rig := newLandqRig(t, landqChecksFile(landqCheck("gated", wqGated(gate, 0)...)))
	one := rig.add(landq.Add{Commit: rig.branch("one", "one.txt", "1\n"), Branch: "one"})
	two := rig.add(landq.Add{Commit: rig.branch("two", "two.txt", "2\n"), Branch: "two"})

	rig.until("the first entry's check to run", rig.running(one, "gated"))
	for range 3 {
		rig.tick()
	}
	assert.Equal(t, landq.Checking, rig.entry(one).State)
	assert.Equal(t, landq.Queued, rig.entry(two).State, "the second waits for the first")

	require.NoError(t, os.WriteFile(gate, nil, 0o644))
	rig.until("both lands", func(q landq.Queue) bool { return finished(one)(q) && finished(two)(q) })

	history := strings.Fields(landqGit(t, rig.origin, "rev-list", "--first-parent", "main"))
	require.GreaterOrEqual(t, len(history), 3)
	assert.Equal(t, []string{rig.entry(two).Merge, rig.entry(one).Merge}, history[:2], "the first landed first")
}

func TestLandQueue_MergesAgainWhenOriginMovesWhileChecksRun(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	rig := newLandqRig(t, landqChecksFile(landqCheck("gated", wqGated(gate, 0)...)))
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})
	rig.until("the check to run", rig.running(id, "gated"))
	firstJob := sched.JobID(rig.entry(id).Checks[0].Runs[0].Job)
	firstMerge := rig.entry(id).Merge

	moved := rig.pushMain("other.txt", "other\n")
	rig.st().fetched = time.Time{}
	rig.until("the restart", func(q landq.Queue) bool { e, _ := q.Find(id); return e.Restarts == 1 })
	assert.Equal(t, sched.Cancelled, wqSettle(t, rig.m, firstJob).State, "the first merge's check is cancelled")

	require.NoError(t, os.WriteFile(gate, nil, 0o644))
	rig.until("the land", finished(id))
	e := rig.entry(id)
	assert.Equal(t, landq.Landed, e.State)
	assert.Equal(t, 1, e.Restarts)
	assert.NotEqual(t, firstMerge, e.Merge)
	assert.Equal(t, moved, landqGit(t, rig.origin, "rev-parse", "main^1"), "it landed on the new main")
}

func TestLandQueue_APushRejectedBecauseOriginMovedMergesAgain(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})
	var firstMerge, moved string
	rig.rec.before = func(args string) {
		if firstMerge == "" && strings.HasPrefix(args, "push --porcelain origin ") && strings.HasSuffix(args, ":refs/heads/main") {
			firstMerge = strings.TrimSuffix(strings.TrimPrefix(args, "push --porcelain origin "), ":refs/heads/main")
			moved = rig.pushMain("other.txt", "other\n")
		}
	}

	rig.until("the land", finished(id))

	e := rig.entry(id)
	require.NotEmpty(t, firstMerge, "fixture: the first push was made")
	assert.Equal(t, landq.Landed, e.State)
	assert.Equal(t, 1, e.Restarts)
	assert.NotEqual(t, firstMerge, e.Merge)
	assert.Equal(t, moved, landqGit(t, rig.origin, "rev-parse", "main^1"))
	require.Len(t, e.Checks, 1)
	for _, r := range e.Checks[0].Runs {
		assert.Equal(t, e.Merge, r.Merge, "every run on record checked the merge that was pushed")
	}
	key := fmt.Sprintf("landq:%d:%d:%s:ok:1", rig.m.wsIDOf(rig.ws), id, e.Merge)
	assert.True(t, slices.ContainsFunc(rig.m.queue.store.Jobs, func(rec sched.Record) bool { return rec.Key == key }),
		"the second merge's check ran as its own job")
}

func TestLandQueue_EntriesAndRunningChecksSurviveARestart(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	rig := newLandqRig(t, landqChecksFile(landqCheck("gated", wqGated(gate, 0)...)))
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})
	rig.until("the check to run", rig.running(id, "gated"))
	job := rig.entry(id).Checks[0].Runs[0].Job

	rig.m = wqRestart(t, rig.global)
	rig.m.ghExec = rig.rec
	rig.ws = landqWorkspace(t, rig.repo, filepath.Join(rig.repo, ".loom"), true)
	rig.m.SetWorkspacesForTest(rig.ws)
	require.NoError(t, os.WriteFile(gate, nil, 0o644))

	rig.until("the land", finished(id))
	e := rig.entry(id)
	assert.Equal(t, landq.Landed, e.State)
	require.Len(t, e.Checks[0].Runs, 1)
	assert.Equal(t, job, e.Checks[0].Runs[0].Job, "the run kept its job across the restart")
	assert.Equal(t, landq.RunPassed, e.Checks[0].Runs[0].State)
}

func TestLandQueue_APushThatLandedBeforeACrashIsSeenAsLanded(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	base := rig.originMain()
	sha := rig.branch("feat", "a.txt", "a\n")
	landqGit(t, rig.work, "checkout", "-q", "-B", "main", "origin/main")
	landqGit(t, rig.work, "merge", "-q", "--no-ff", "-m", "Merge branch 'feat'", sha)
	landqGit(t, rig.work, "push", "-q", "origin", "main")
	merge := rig.originMain()
	id := rig.add(landq.Add{Commit: sha, Branch: "feat"})
	st := rig.st()
	i := slices.IndexFunc(st.q.Entries, func(e landq.Entry) bool { return e.ID == id })
	st.q.Entries[i].State, st.q.Entries[i].Base, st.q.Entries[i].Merge = landq.Pushing, base, merge
	st.q.Entries[i].Selected = true
	require.NoError(t, rig.m.landqSave(st))

	rig.until("the land", finished(id))

	assert.Equal(t, landq.Landed, rig.entry(id).State)
	assert.Equal(t, merge, rig.originMain())
	assert.Zero(t, rig.pushedMain(), "no second push")
}

func TestLandQueue_ADirtyOwnerCheckoutIsLeftAndReportedBehind(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	before := landqGit(t, rig.repo, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(rig.repo, "README"), []byte("the owner's edit\n"), 0o644))
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})

	rig.until("the land", finished(id))

	e := rig.entry(id)
	assert.Equal(t, landq.Landed, e.State)
	require.NotNil(t, e.OwnerCheckout)
	assert.Equal(t, "behind", e.OwnerCheckout.Outcome)
	assert.Equal(t, 1, e.OwnerCheckout.N)
	assert.Equal(t, before, landqGit(t, rig.repo, "rev-parse", "HEAD"), "the checkout was left alone")
	landed := rig.noticesWith("landed")
	require.Len(t, landed, 1)
	assert.Contains(t, landed[0], "1 land behind")
}

func TestLandQueue_ADivergedOwnerCheckoutIsReportedAndItsCommitsAreNeverPushed(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	require.NoError(t, os.WriteFile(filepath.Join(rig.repo, "mine.txt"), []byte("mine\n"), 0o644))
	landqGit(t, rig.repo, "add", "mine.txt")
	landqGit(t, rig.repo, "commit", "-qm", "the owner's own")
	mine := landqGit(t, rig.repo, "rev-parse", "HEAD")
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})

	rig.until("the land", finished(id))

	e := rig.entry(id)
	assert.Equal(t, landq.Landed, e.State)
	require.NotNil(t, e.OwnerCheckout)
	assert.Equal(t, "diverged", e.OwnerCheckout.Outcome)
	assert.Equal(t, 1, e.OwnerCheckout.N)
	assert.Equal(t, mine, landqGit(t, rig.repo, "rev-parse", "HEAD"))
	c := exec.Command("git", "merge-base", "--is-ancestor", mine, "main")
	c.Dir = rig.origin
	assert.Error(t, c.Run(), "origin's main holds none of the owner's local commits")
	assert.Len(t, rig.noticesWith("diverged"), 1)
}

func TestLandQueue_ABranchThatMovedSinceIsKept(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	rig := newLandqRig(t, landqChecksFile(landqCheck("gated", wqGated(gate, 0)...)))
	sha := rig.branch("feat", "a.txt", "a\n")
	id := rig.add(landq.Add{Commit: sha, Branch: "feat"})
	rig.until("the check to run", rig.running(id, "gated"))
	moved := rig.commit("feat", "origin/feat", "b.txt", "b\n")

	require.NoError(t, os.WriteFile(gate, nil, 0o644))
	rig.until("the land", finished(id))

	e := rig.entry(id)
	assert.Equal(t, landq.Landed, e.State)
	require.NotNil(t, e.BranchResult)
	assert.False(t, e.BranchResult.Deleted)
	assert.Contains(t, e.BranchResult.Why, "moved to")
	assert.Equal(t, moved, rig.origin0("refs/heads/feat"), "the branch is kept where it moved")
	assert.Equal(t, sha, landqGit(t, rig.origin, "rev-parse", "main^2"), "the landed commit is the one queued")
}

func TestLandQueue_ReadsTheChecksFileFromOriginsMainNeverTheBranch(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("red", landqRed...)))
	old := rig.originMain()
	id := rig.add(landq.Add{Commit: rig.branch("feat", landq.ConfigFile, landqChecksFile(landqCheck("red", landqPass...))), Branch: "feat"})

	rig.until("the stop", settled(id))

	assert.Equal(t, landq.Failed, rig.entry(id).State)
	assert.Equal(t, "check red failed twice", rig.entry(id).StopReason)
	assert.Equal(t, old, rig.originMain(), "the branch's passing copy of the file changed nothing")
}

func TestLandQueue_ALandThatLeavesTheChecksFileInvalidFails(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	old := rig.originMain()
	id := rig.add(landq.Add{Commit: rig.branch("feat", landq.ConfigFile, "{}"), Branch: "feat"})

	rig.until("the stop", settled(id))

	assert.Equal(t, landq.Failed, rig.entry(id).State)
	assert.Equal(t, "the land leaves loom-land.json invalid", rig.entry(id).StopReason)
	assert.Equal(t, old, rig.originMain())
	assert.Zero(t, rig.pushedMain())
}

func TestLandQueue_NoCheckSelectedGoesStraightToThePush(t *testing.T) {
	never := func(name string) map[string]any {
		c := landqCheck(name, landqRed...)
		c["when"] = map[string]any{"paths": []string{"never/**"}}
		return c
	}
	rig := newLandqRig(t, landqChecksFile(never("one"), never("two")))
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})

	rig.until("the land", finished(id))

	e := rig.entry(id)
	assert.Equal(t, landq.Landed, e.State)
	assert.Equal(t, e.Merge, rig.originMain())
	assert.Empty(t, e.Checks)
	assert.Equal(t, []string{"one", "two"}, e.Skipped)
	assert.True(t, slices.ContainsFunc(e.Notes, func(n landq.Note) bool { return n.Text == "no checks selected" }))
}

func TestLandQueue_ABadChecksFileWaitsStopsNoEntryAndNoticesOnce(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	rig.pushMain(landq.ConfigFile, `{"version": 1, "checks": [{"name": "ok", "command": ["true"]}]}`)
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})

	for range 3 {
		rig.tick()
	}

	assert.Equal(t, landq.Queued, rig.entry(id).State)
	assert.Contains(t, rig.st().cfgErr, "checks[0].mem")
	assert.Len(t, rig.notices(), 1, "one notice for the one fault")

	rig.pushMain(landq.ConfigFile, landqChecksFile(landqCheck("ok", landqPass...)))
	rig.until("the land", finished(id))
	assert.Equal(t, landq.Landed, rig.entry(id).State)
}

func TestLandQueue_ABadQueueFileStopsTheQueueAndIsLeftAlone(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	path := filepath.Join(rig.repo, ".loom", landq.QueueFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	body := []byte(`{"version":2}`)
	require.NoError(t, os.WriteFile(path, body, 0o600))

	for range 3 {
		rig.tick()
	}

	assert.Empty(t, rig.rec.calls, "nothing was polled")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(body), string(after), "the file is left as it was")
	assert.Contains(t, rig.st().loadErr, "newer loom")
	notices := rig.notices()
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0], "newer loom")
}

func TestLandQueue_SwitchedOffDoesNothingAndRunningChecksCarryOn(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	rig := newLandqRig(t, landqChecksFile(landqCheck("gated", wqGated(gate, 0)...)))
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})
	rig.until("the check to run", rig.running(id, "gated"))
	job := sched.JobID(rig.entry(id).Checks[0].Runs[0].Job)

	off, on := false, true
	rig.ws.cfg.Mutate(func(c *config.Config) { c.LandQueue = &off })
	queue, calls := rig.st().q.Clone(), rig.rec.saw("")
	rig.st().fetched = time.Time{}
	for range 3 {
		rig.tick()
	}
	assert.Equal(t, queue, rig.st().q, "no action was taken")
	assert.Equal(t, calls, rig.rec.saw(""), "no git ran")
	assert.Equal(t, sched.Running, wqRecord(t, rig.m, job).State, "the check carries on")

	rig.ws.cfg.Mutate(func(c *config.Config) { c.LandQueue = &on })
	require.NoError(t, os.WriteFile(gate, nil, 0o644))
	rig.until("the land", finished(id))
	assert.Equal(t, landq.Landed, rig.entry(id).State)
}

func TestLandQueue_ACancelAskedOfTheActiveEntryCancelsItsChecks(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	rig := newLandqRig(t, landqChecksFile(landqCheck("gated", wqGated(gate, 0)...)))
	one := rig.add(landq.Add{Commit: rig.branch("one", "one.txt", "1\n"), Branch: "one"})
	two := rig.add(landq.Add{Commit: rig.branch("two", "two.txt", "2\n"), Branch: "two"})
	rig.until("the first check to run", rig.running(one, "gated"))
	job := sched.JobID(rig.entry(one).Checks[0].Runs[0].Job)

	st := rig.st()
	require.NoError(t, st.q.Cancel(one, time.Now()))
	require.NoError(t, rig.m.landqSave(st))
	rig.until("the cancel", inState(one, landq.Cancelled))
	assert.Equal(t, sched.Cancelled, wqSettle(t, rig.m, job).State)

	require.NoError(t, os.WriteFile(gate, nil, 0o644))
	rig.until("the second land", finished(two))
	assert.Equal(t, landq.Landed, rig.entry(two).State)
	assert.Equal(t, rig.entry(two).Merge, rig.originMain())
}

func TestLandQueue_ACommitThatCannotBeFoundFailsAndTheNextLands(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))
	lost := rig.add(landq.Add{Commit: strings.Repeat("0123456789", 4), Branch: "gone"})
	next := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})

	rig.until("the next land", finished(next))

	e := rig.entry(lost)
	assert.Equal(t, landq.Failed, e.State)
	assert.Contains(t, e.StopDetail, "can't be found")
	assert.Equal(t, rig.entry(next).Merge, rig.originMain())
}

func TestMaybeLandQueue_PollsOnlyWorkspacesWithARepositoryAndTheQueueOn(t *testing.T) {
	queued := func(ws *Workspace) {
		m := NewForTest(Options{})
		st := m.landqFor(ws)
		_, _, err := st.q.Add(landq.Add{Commit: strings.Repeat("a", 40), Branch: "feat"}, time.Now())
		require.NoError(t, err)
		require.NoError(t, m.landqSave(st))
		ws.landq = nil
	}
	on := landqWorkspace(t, t.TempDir(), t.TempDir(), true)
	off := landqWorkspace(t, t.TempDir(), t.TempDir(), false)
	global := landqWorkspace(t, "", t.TempDir(), true)
	broken := landqWorkspace(t, t.TempDir(), t.TempDir(), true)
	broken.loadErr = fmt.Errorf("unreadable")
	resetting := landqWorkspace(t, t.TempDir(), t.TempDir(), true)
	resetting.resetting = true
	for _, ws := range []*Workspace{on, off, global, broken, resetting} {
		queued(ws)
	}
	m := NewForTest(Options{})
	m.SetWorkspacesForTest(on, off, global, broken, resetting)

	require.True(t, m.maybeLandQueue())

	assert.Len(t, m.Drain().Jobs, 1, "one poll, for the one workspace that qualifies")
	require.NotNil(t, on.landq)
	assert.True(t, on.landq.polling)
	assert.Nil(t, off.landq, "switched off: nothing is created or polled")
	assert.Nil(t, global.landq)
	assert.Nil(t, broken.landq, "a workspace that failed to load is not polled")
	assert.Nil(t, resetting.landq, "a workspace being reset is not polled")
}

// landqQueuedWorkspace is a workspace with the queue on and one entry queued.
func landqQueuedWorkspace(t *testing.T, m *Model) *Workspace {
	t.Helper()
	ws := landqWorkspace(t, t.TempDir(), t.TempDir(), true)
	st := m.landqFor(ws)
	_, _, err := st.q.Add(landq.Add{Commit: strings.Repeat("a", 40), Branch: "feat"}, time.Now())
	require.NoError(t, err)
	return ws
}

func TestMaybeLandQueue_KeepsItsCadenceAndArmsNothingWithoutAJob(t *testing.T) {
	m := NewForTest(Options{})
	ws := landqQueuedWorkspace(t, m)
	m.SetWorkspacesForTest(ws)

	require.True(t, m.maybeLandQueue())
	m.Drain()
	ws.landq.polling = false
	assert.False(t, m.maybeLandQueue(), "inside landQueueInterval")
	assert.Empty(t, m.Drain().Jobs)

	m.gate(gateLandQueue).last = time.Now().Add(-landQueueInterval)
	assert.True(t, m.maybeLandQueue(), "the interval has passed")
	m.Drain()

	m.gate(gateLandQueue).last = time.Time{}
	assert.False(t, m.maybeLandQueue(), "the workspace's poll is still out")
	assert.True(t, m.gate(gateLandQueue).last.IsZero(), "nothing ticked, so nothing is armed")

	none := NewForTest(Options{})
	assert.False(t, none.maybeLandQueue(), "no workspace at all")
	assert.True(t, none.gate(gateLandQueue).last.IsZero())
}

func TestLandqTick_OnePollAndOneActionAtATime(t *testing.T) {
	m := NewForTest(Options{})
	ws := landqQueuedWorkspace(t, m)
	m.SetWorkspacesForTest(ws)

	m.landqKick()
	assert.Len(t, m.bgJobs, 1, "the poll is the model's own job")
	assert.Empty(t, m.out.Jobs)
	m.landqKick()
	assert.Len(t, m.bgJobs, 1, "no second poll while one is out")

	ws.landq.polling, ws.landq.acting = false, true
	m.landqKick()
	assert.Len(t, m.bgJobs, 1, "nothing while an action is out")
	assert.Empty(t, m.out.Jobs)
}

func TestTickInst_PollsTheLandQueue(t *testing.T) {
	m := NewForTest(Options{})
	ws := landqQueuedWorkspace(t, m)
	m.SetWorkspacesForTest(ws)

	m.tickInst(nil)

	require.NotNil(t, ws.landq)
	assert.True(t, ws.landq.polling, "the health tick starts the land queue's poll")
}

func TestDeliverLandq_AResultForAWorkspaceSwitchedOffMidFlightRecordsNothing(t *testing.T) {
	m := NewForTest(Options{})
	ws := landqQueuedWorkspace(t, m)
	m.SetWorkspacesForTest(ws)
	st := ws.landq
	id := st.q.Entries[0].ID
	require.NoError(t, m.landqSave(st))
	body, err := os.ReadFile(st.path)
	require.NoError(t, err)
	off := false
	ws.cfg.Mutate(func(c *config.Config) { c.LandQueue = &off })

	st.polling = true
	m.Deliver(landqPollResult{ws: ws, st: st, at: time.Now(), base: "main", origin: strings.Repeat("b", 40)})
	assert.False(t, st.polling, "the in-flight bit clears even for a result that is dropped")
	assert.Empty(t, st.origin)
	assert.Empty(t, st.base)
	assert.True(t, st.fetched.IsZero())

	st.acting = true
	m.Deliver(landqActionResult{ws: ws, st: st, res: landq.Result{
		Action: landq.Action{Kind: landq.ActStop, Entry: id, State: landq.Failed, Reason: "late"},
	}})
	assert.False(t, st.acting)
	assert.Equal(t, landq.Queued, st.q.Entries[0].State, "the late stop is not applied")
	after, err := os.ReadFile(st.path)
	require.NoError(t, err)
	assert.Equal(t, string(body), string(after), "and nothing is saved")
	assert.Empty(t, m.Drain().Events)
}

func TestLandqTick_NoEntryMeansNoFetch(t *testing.T) {
	rig := newLandqRig(t, landqChecksFile(landqCheck("ok", landqPass...)))

	for range 3 {
		rig.tick()
	}

	assert.Zero(t, rig.rec.saw("fetch"), "an empty queue fetches nothing")
	assert.Zero(t, rig.rec.saw(""), "and runs no git at all")
}
