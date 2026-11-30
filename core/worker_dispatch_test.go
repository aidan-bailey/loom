package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReply_TheWorkerFramesCrossTheWire(t *testing.T) {
	in := Reply{Req: 4, WorkerFrames: []wire.Frame{
		{Type: wire.TypeAck, Ack: &wire.Ack{Job: 7, Attempt: 1, Offset: 12, Exit: true}},
		{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: 8, Attempt: 2}},
	}}

	data, err := json.Marshal(in)
	require.NoError(t, err)

	var out Reply
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in.WorkerFrames, out.WorkerFrames, "a Reply has a wire form of its own (replyJSON): a field it does not list reads as zero")
	assert.Equal(t, ReqID(4), out.Req)
}

func TestWorkerOrder_CrossesTheWireWithItsFrame(t *testing.T) {
	in := WorkerOrder{Worker: "w-00000001", Frame: wire.Frame{Type: wire.TypeOffer, Offer: &wire.Offer{
		Job: 7, Attempt: 1, Repo: "app-1a2b3c4d", Commit: "abc123", Folder: "crates/x",
		Argv: []string{"cargo", "test"}, Env: []string{"CARGO_TERM_COLOR=always"}, Bundle: true,
	}}}

	data, err := json.Marshal(in)
	require.NoError(t, err)

	var out WorkerOrder
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in, out)
	assert.Contains(t, EventTypes(), Event(WorkerOrder{}), "a codec decodes it by its type name")
}

// workerT0 is the instant the dispatch tests' remote clock reads when they fix
// it.
var workerT0 = time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)

// workerBuild is the build string the dispatch tests' model has as its own.
const workerBuild = "v1.2.3 abc1234"

// dispatchModel is Story 5's placementModel with a build string, its
// workspace's folder a git repository with one commit, and the workspace's
// remote jobs on. It returns the model and the repository's folder.
func dispatchModel(t *testing.T) (m *Model, repo string) {
	t.Helper()
	m, repo, key := placementModel(t)
	m.build = workerBuild
	m.remote.setWorkspace(key, WorkspaceRemote{On: true})
	runGit(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644))
	runGit(t, repo, "add", "a.txt")
	runGit(t, repo, "commit", "-q", "-m", "one")
	return m, repo
}

// enrollWorker adds a worker called id to m's store as RedeemEnrollment
// would have, its credential good for life from now.
func enrollWorker(m *Model, id string, now time.Time, life time.Duration) {
	m.remote.workers = append(m.remote.workers, &enrolledWorker{
		id: id, credHash: sha256.Sum256([]byte(id)), enrolled: now, expires: now.Add(life),
	})
}

// helloOf is a hello of m's own build from a worker holding heads.
func helloOf(m *Model, heads ...wire.RepoHead) wire.Hello {
	return wire.Hello{Build: m.build, Arch: "linux/amd64", CPUs: 8, Heads: heads}
}

// connectWorker says hello for worker as connection conn and returns the
// frames the web layer would send it.
func connectWorker(t *testing.T, m *Model, worker string, conn uint64, hello wire.Hello) []wire.Frame {
	t.Helper()
	m.WorkerConnected(worker, conn, hello, 11)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, ReqID(11), rs[0].Req)
	return rs[0].WorkerFrames
}

// readyWorker connects an enrolled worker and marks it idle, as its state
// frame would (Task 7.5 tests that frame itself).
func readyWorker(t *testing.T, m *Model, worker string, heads ...wire.RepoHead) {
	t.Helper()
	connectWorker(t, m, worker, 1, helloOf(m, heads...))
	e := m.workers[worker]
	e.Idle, e.IdleSince = true, time.Now()
}

// idleWorker enrolls a worker for the longest a credential lives and makes it
// idle.
func idleWorker(t *testing.T, m *Model, worker string, heads ...wire.RepoHead) {
	t.Helper()
	enrollWorker(m, worker, time.Now(), WorkerMaxAge)
	readyWorker(t, m, worker, heads...)
}

// ordersIn is the WorkerOrder events among events.
func ordersIn(events []Event) []WorkerOrder {
	var out []WorkerOrder
	for _, ev := range events {
		if o, ok := ev.(WorkerOrder); ok {
			out = append(out, o)
		}
	}
	return out
}

// seedRemote adds a remote job running on worker to m's queue, as dispatch
// would have left it: with a spec of its own (argv `sh -c "exit 0"`, folder
// repo, an environment of one name the offer's allowlist passes by default, one
// it passes by request and one it never passes) and a record that edit may
// change before it is stored. It returns the job's ID.
func seedRemote(t *testing.T, m *Model, repo, worker string, edit func(*sched.Record)) sched.JobID {
	t.Helper()
	q := m.queue
	id := max(q.store.NextID, 1)
	argv := []string{"sh", "-c", "exit 0"}
	require.NoError(t, sched.CreateJobDir(q.dir, id))
	spec := sched.Spec{ID: id, Argv: argv, Cwd: repo, Env: []string{"CARGO_TERM_COLOR=always", "SECRET=x", "FOO=bar"}}
	require.NoError(t, sched.WriteSpec(q.jobDir(id), spec))
	rec := sched.Record{
		ID: id, Order: int64(id), Description: "seeded", Argv: argv, Cwd: repo,
		State: sched.Running, Submitted: workerT0, Started: workerT0, Ready: workerT0,
		Placement: sched.PlaceRemote, RemoteEnv: []string{"FOO"}, Worker: worker,
	}
	if edit != nil {
		edit(&rec)
	}
	q.store.NextID = id + 1
	q.store.Jobs = append(q.store.Jobs, rec)
	return id
}

// repoKeyOf is the key a worker names the checkout of the repository at repo
// under: RepoKey of its real path.
func repoKeyOf(t *testing.T, repo string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(repo)
	require.NoError(t, err)
	return remote.RepoKey(resolved)
}

func TestWorkerConnected_WelcomesTheWorkerAndRecordsIt(t *testing.T) {
	m, _ := dispatchModel(t)
	m.remote.now = func() time.Time { return workerT0 }
	enrollWorker(m, "w-00000001", workerT0, 3*time.Hour)
	hello := helloOf(m, wire.RepoHead{Repo: "app-1a2b3c4d", Commit: "c1"}, wire.RepoHead{Repo: "lib-5e6f7a8b", Commit: "c2"})

	frames := connectWorker(t, m, "w-00000001", 7, hello)

	welcome := wire.Welcome{Worker: "w-00000001", IdleTimeoutSecs: 900, MaxAgeSecs: 3 * 3600, JobCapSecs: 5400}
	require.Len(t, frames, 1, "a worker of the daemon's own build is told nothing else")
	assert.Equal(t, wire.Frame{Type: wire.TypeWelcome, Welcome: &welcome}, frames[0])
	e := m.workers["w-00000001"]
	require.NotNil(t, e)
	assert.Equal(t, uint64(7), e.Conn)
	assert.True(t, e.Connected)
	assert.Equal(t, workerT0, e.Since)
	assert.Equal(t, workerBuild, e.Build)
	assert.Equal(t, map[string]string{"app-1a2b3c4d": "c1", "lib-5e6f7a8b": "c2"}, e.Heads)
	assert.False(t, e.Idle, "a worker is idle only once it says so")
	assert.Zero(t, e.Job)
}

func TestWorkerConnected_RefusesAWorkerThatIsNotEnrolled(t *testing.T) {
	m, _ := dispatchModel(t)

	m.WorkerConnected("w-00000009", 1, helloOf(m), 11)

	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	require.Error(t, rs[0].Err)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.Equal(t, "worker w-00000009 is not enrolled", rs[0].Err.Error())
	assert.Empty(t, m.workers, "no entry is made for it")
}

func TestWorkerConnected_RefusesAWorkerWhoseCredentialHasExpired(t *testing.T) {
	for _, tc := range []struct {
		name string
		life time.Duration
		ok   bool
	}{
		{"a second left", time.Second, true},
		{"a moment under a second left", time.Second - time.Millisecond, false},
		{"expired this instant", 0, false},
		{"expired earlier", -time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := dispatchModel(t)
			m.remote.now = func() time.Time { return workerT0 }
			enrollWorker(m, "w-00000001", workerT0.Add(-time.Hour), time.Hour+tc.life)

			m.WorkerConnected("w-00000001", 1, helloOf(m), 11)

			rs := replies(m.Drain())
			require.Len(t, rs, 1)
			if tc.ok {
				require.NoError(t, rs[0].Err)
				require.Len(t, rs[0].WorkerFrames, 1)
				assert.Equal(t, 1, rs[0].WorkerFrames[0].Welcome.MaxAgeSecs, "never 0: the worker reads 0 as no limit")
				assert.Contains(t, m.workers, "w-00000001")
				return
			}
			require.Error(t, rs[0].Err)
			assert.ErrorIs(t, rs[0].Err, ErrRefused)
			assert.Equal(t, "worker w-00000001's credential has expired", rs[0].Err.Error())
			assert.Empty(t, rs[0].WorkerFrames)
			assert.Empty(t, m.workers, "no entry is made for it")
		})
	}
}

func TestWorkerConnected_AnOlderConnectionsHelloChangesNothing(t *testing.T) {
	m, _ := dispatchModel(t)
	enrollWorker(m, "w-00000001", time.Now(), WorkerMaxAge)
	connectWorker(t, m, "w-00000001", 6, helloOf(m, wire.RepoHead{Repo: "app-1a2b3c4d", Commit: "new"}))
	e := m.workers["w-00000001"]
	e.Idle = true

	m.WorkerConnected("w-00000001", 5, helloOf(m, wire.RepoHead{Repo: "app-1a2b3c4d", Commit: "old"}), 11)

	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	require.Error(t, rs[0].Err)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.Equal(t, "worker w-00000001: connection 5 is older than its current connection 6", rs[0].Err.Error())
	assert.Empty(t, rs[0].WorkerFrames)
	assert.Equal(t, uint64(6), e.Conn, "a slow older connection does not replace the live one")
	assert.True(t, e.Connected)
	assert.True(t, e.Idle, "nor undo what the live one has said")
	assert.Equal(t, map[string]string{"app-1a2b3c4d": "new"}, e.Heads)

	m.WorkerDisconnected("w-00000001", 5)
	assert.True(t, e.Connected, "and its late end is no loss of the live worker")

	connectWorker(t, m, "w-00000001", 6, helloOf(m))
	assert.Equal(t, uint64(6), e.Conn, "the current connection saying hello again is not older than itself")
}

func TestWorkerConnected_ABuildThatIsNotTheDaemonsIsToldToDrain(t *testing.T) {
	m, _ := dispatchModel(t)
	enrollWorker(m, "w-00000001", time.Now(), WorkerMaxAge)
	stale := helloOf(m)
	stale.Build = "v1.2.2 0000000"

	frames := connectWorker(t, m, "w-00000001", 1, stale)

	require.Len(t, frames, 2)
	assert.Equal(t, wire.TypeWelcome, frames[0].Type, "after its welcome")
	assert.Equal(t, wire.Frame{Type: wire.TypeDrain, Drain: &wire.Reason{Reason: "the daemon was upgraded"}}, frames[1])
}

func TestWorkerConnected_AReconnectIsNotIdleUntilItSaysSoAndStaysLeft(t *testing.T) {
	m, _ := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	e := m.workers["w-00000001"]
	require.True(t, e.Idle)
	e.Left, e.Draining = true, true

	connectWorker(t, m, "w-00000001", 2, helloOf(m))

	assert.Same(t, e, m.workers["w-00000001"], "the same entry")
	assert.Equal(t, uint64(2), e.Conn)
	assert.False(t, e.Idle, "a new connection starts not idle")
	assert.False(t, e.Draining, "and not draining")
	assert.True(t, e.Left, "but a worker that left stays left")
}

func TestWorkerConnected_AnAckForTheJobTheHelloHolds(t *testing.T) {
	m, repo := dispatchModel(t)
	enrollWorker(m, "w-00000001", time.Now(), WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) {
		r.RemoteCommit, r.RemoteStarted, r.Attempt = "abc", workerT0, 2
	})
	require.NoError(t, os.WriteFile(filepath.Join(m.queue.jobDir(id), sched.LogFile), []byte("hello"), 0o600))
	hello := helloOf(m)
	hello.Held = &wire.Held{Job: int64(id), Attempt: 2, Offset: 9}

	frames := connectWorker(t, m, "w-00000001", 1, hello)

	require.Len(t, frames, 2, "after the welcome: the ack, and no offer for a job it already runs")
	assert.Equal(t, wire.Frame{Type: wire.TypeAck, Ack: &wire.Ack{Job: int64(id), Attempt: 2, Offset: 5}}, frames[1],
		"the daemon's own output length: the worker resends from there")
	e := m.workers["w-00000001"]
	assert.Equal(t, id, e.Job, "found again from the queue, as after a restart")
	assert.Equal(t, 2, e.Attempt)
	assert.True(t, e.Started)
	assert.True(t, e.Accepted)
}

func TestWorkerConnected_TheOfferAgainForAJobItHasNotStarted(t *testing.T) {
	m, repo := dispatchModel(t)
	m.remote.now = func() time.Time { return workerT0 }
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	sub := filepath.Join(repo, "crates", "x")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	id := seedRemote(t, m, sub, "w-00000001", func(r *sched.Record) { r.RemoteCommit, r.RemoteBundle = "abc", true })

	frames := connectWorker(t, m, "w-00000001", 1, helloOf(m))

	require.Len(t, frames, 2, "the welcome, then the offer")
	want := wire.Offer{
		Job: int64(id), Repo: repoKeyOf(t, repo), Commit: "abc", Folder: "crates/x",
		Argv: []string{"sh", "-c", "exit 0"}, Env: []string{"CARGO_TERM_COLOR=always", "FOO=bar"}, Bundle: true,
	}
	assert.Equal(t, wire.Frame{Type: wire.TypeOffer, Offer: &want}, frames[1], "the environment is the allowlist's, plus the names the job asked for")
	e := m.workers["w-00000001"]
	assert.Equal(t, workerT0, e.OfferedAt, "the acceptance wait starts again")
	assert.False(t, e.Accepted)
	assert.False(t, e.Started)
}

func TestWorkerConnected_NothingMoreWhenThereIsNothingToSay(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*sched.Record)
	}{
		{"a job whose snapshot is not done", func(r *sched.Record) {}},
		{"a started job the hello does not hold (Story 8's)", func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := dispatchModel(t)
			enrollWorker(m, "w-00000001", time.Now(), WorkerMaxAge)
			seedRemote(t, m, repo, "w-00000001", tc.edit)

			frames := connectWorker(t, m, "w-00000001", 1, helloOf(m))

			require.Len(t, frames, 1, "only the welcome")
		})
	}
}

func TestWorkerConnected_ACancelForAJobItHoldsThatIsNotRunningThere(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, m *Model, repo string) (held wire.Held)
	}{
		{"a job the queue has never heard of", func(t *testing.T, m *Model, repo string) wire.Held {
			return wire.Held{Job: 99, Attempt: 0}
		}},
		{"a job running on another worker", func(t *testing.T, m *Model, repo string) wire.Held {
			id := seedRemote(t, m, repo, "w-00000002", nil)
			return wire.Held{Job: int64(id)}
		}},
		{"its own job at another attempt", func(t *testing.T, m *Model, repo string) wire.Held {
			id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) {
				r.RemoteCommit, r.RemoteStarted, r.Attempt = "abc", workerT0, 3
			})
			return wire.Held{Job: int64(id), Attempt: 2}
		}},
		{"a job that has ended", func(t *testing.T, m *Model, repo string) wire.Held {
			id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.State = sched.Done })
			return wire.Held{Job: int64(id)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := dispatchModel(t)
			enrollWorker(m, "w-00000001", time.Now(), WorkerMaxAge)
			held := tc.seed(t, m, repo)
			hello := helloOf(m)
			hello.Held = &held

			frames := connectWorker(t, m, "w-00000001", 1, hello)

			require.Len(t, frames, 2, "the welcome and the cancel, nothing for a job it does not run")
			assert.Equal(t, wire.Frame{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: held.Job, Attempt: held.Attempt}}, frames[1])
		})
	}
}

func TestWorkerDisconnected_OnlyTheCurrentConnectionEndsTheWorkersConnection(t *testing.T) {
	m, _ := dispatchModel(t)
	t1, t2 := workerT0.Add(time.Minute), workerT0.Add(2*time.Minute)
	idleWorker(t, m, "w-00000001")
	connectWorker(t, m, "w-00000001", 2, helloOf(m)) // replaces connection 1
	e := m.workers["w-00000001"]
	e.Idle = true
	m.remote.now = func() time.Time { return t1 }

	m.WorkerDisconnected("w-00000001", 1)
	assert.True(t, e.Connected, "a replaced connection's late cleanup is not the worker's loss")
	assert.True(t, e.Idle)

	m.WorkerDisconnected("w-00000001", 2)
	assert.False(t, e.Connected)
	assert.False(t, e.Idle)
	assert.Equal(t, t1, e.Since, "the grace period starts now")

	m.remote.now = func() time.Time { return t2 }
	m.WorkerDisconnected("w-00000001", 2)
	assert.Equal(t, t1, e.Since, "a second end of the same connection starts nothing again")
	m.WorkerDisconnected("w-00000009", 1) // no entry: nothing to do, and no panic
	assert.NotContains(t, m.workers, "w-00000009")
}

func TestOrderWorker_ReachesAConnectedWorkerOnly(t *testing.T) {
	m, _ := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	f := wire.Frame{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: 3, Attempt: 1}}

	m.orderWorker("w-00000001", f)
	assert.Equal(t, []WorkerOrder{{Worker: "w-00000001", Frame: f}}, ordersIn(m.Drain().Events))

	m.orderWorker("w-00000009", f)
	assert.Empty(t, ordersIn(m.Drain().Events), "a worker with no entry")

	m.WorkerDisconnected("w-00000001", 1)
	m.orderWorker("w-00000001", f)
	assert.Empty(t, ordersIn(m.Drain().Events), "a worker that is not connected: the order is sent again at its next connect")
}

func TestCurrentAttempt_NamesTheJobRunningOnThatWorkerAtThatAttempt(t *testing.T) {
	m, repo := dispatchModel(t)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.Attempt = 1 })
	ended := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.State = sched.Done })
	queued := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} })

	i, ok := m.currentAttempt("w-00000001", int64(id), 1)
	assert.True(t, ok)
	assert.Equal(t, id, m.queue.store.Jobs[i].ID)

	for _, c := range []struct {
		name    string
		worker  string
		job     sched.JobID
		attempt int
	}{
		{"another worker", "w-00000002", id, 1},
		{"another attempt", "w-00000001", id, 0},
		{"an ended job", "w-00000001", ended, 0},
		{"a queued job", "w-00000001", queued, 0},
		{"no such job", "w-00000001", 99, 0},
	} {
		_, ok := m.currentAttempt(c.worker, int64(c.job), c.attempt)
		assert.False(t, ok, c.name)
	}
}

// headOf is the commit HEAD names in the repository at repo.
func headOf(t *testing.T, repo string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

// submitRemote submits a `sh -c "exit 0"` job from folder cwd, an environment
// holding one name of each kind the offer's allowlist treats alike (passed by
// default, passed on request, never passed) and the one name FOO asked for;
// edit changes the submission first. Its workspace's remote jobs are on, so it
// is remote-eligible unless cwd is outside the workspace.
func submitRemote(t *testing.T, m *Model, cwd string, edit func(*sched.Submit)) sched.JobID {
	t.Helper()
	sub := wqJob(t, "sh", "-c", "exit 0")
	sub.Cwd = cwd
	sub.Env = []string{"PATH=" + os.Getenv("PATH"), "CARGO_TERM_COLOR=always", "SECRET=x", "FOO=bar"}
	sub.RemoteEnv = []string{"FOO"}
	if edit != nil {
		edit(&sub)
	}
	id, warning, err := m.submitJob(sub)
	require.NoError(t, err)
	require.Empty(t, warning)
	return id
}

// runJobsOnce runs the jobs out holds and delivers their results, as the loop
// would, and returns what the deliveries produced: the events, and the jobs
// they queued (a local start's shim among them), which it does not run.
func runJobsOnce(t *testing.T, m *Model, out Out) Out {
	t.Helper()
	for _, j := range out.Jobs {
		m.Deliver(j())
	}
	return m.Drain()
}

func TestDispatchRemote_AnIdleWorkerTakesAnEligibleJobAndIsOfferedItAfterItsSnapshot(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	sub := filepath.Join(repo, "crates", "x")
	require.NoError(t, os.MkdirAll(sub, 0o755))

	id := submitRemote(t, m, sub, nil)

	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Running, rec.State)
	assert.Equal(t, "w-00000001", rec.Worker)
	assert.Equal(t, sched.PlaceRemote, rec.Placement)
	assert.False(t, rec.Started.IsZero())
	assert.Zero(t, rec.Attempt, "its attempt is unchanged")
	assert.Empty(t, rec.RemoteCommit, "the snapshot is not taken yet")
	e := m.workers["w-00000001"]
	assert.False(t, e.Idle)
	assert.Equal(t, id, e.Job)
	assert.Contains(t, m.snapshots, id, "its snapshot is in flight")
	saved, err := sched.LoadStore(m.queue.dir)
	require.NoError(t, err)
	require.Len(t, saved.Jobs, 1)
	assert.Equal(t, "w-00000001", saved.Jobs[0].Worker, "written to jobs.json")
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "the snapshot is the one job queued: no shim starts")
	assert.Empty(t, ordersIn(out.Events), "and no offer goes out before it is done")

	next := runJobsOnce(t, m, out)

	head := headOf(t, repo)
	rec = wqRecord(t, m, id)
	assert.Equal(t, head, rec.RemoteCommit)
	assert.True(t, rec.RemoteBundle, "the worker holds nothing")
	orders := ordersIn(next.Events)
	require.Len(t, orders, 1)
	assert.Equal(t, "w-00000001", orders[0].Worker)
	want := wire.Offer{
		Job: int64(id), Repo: repoKeyOf(t, repo), Commit: head, Folder: "crates/x",
		Argv: []string{"sh", "-c", "exit 0"}, Env: []string{"CARGO_TERM_COLOR=always", "FOO=bar"}, Bundle: true,
	}
	assert.Equal(t, wire.Frame{Type: wire.TypeOffer, Offer: &want}, orders[0].Frame)
	dir := filepath.Join(m.queue.jobDir(id), "source", "0")
	assert.FileExists(t, filepath.Join(dir, "head.bundle"))
	assert.FileExists(t, filepath.Join(dir, "changes.patch"))
	assert.False(t, e.OfferedAt.IsZero())
	assert.Empty(t, m.snapshots, "the snapshot's cancel is let go")
	saved, err = sched.LoadStore(m.queue.dir)
	require.NoError(t, err)
	assert.Equal(t, head, saved.Jobs[0].RemoteCommit, "saved before the offer went out")
}

func TestDispatchRemote_AWorkerThatHoldsTheCommitGetsNoBundle(t *testing.T) {
	m, repo := dispatchModel(t)
	head := headOf(t, repo)
	idleWorker(t, m, "w-00000001", wire.RepoHead{Repo: repoKeyOf(t, repo), Commit: head})
	id := submitRemote(t, m, repo, nil)

	next := runJobsOnce(t, m, m.Drain())

	assert.False(t, wqRecord(t, m, id).RemoteBundle)
	orders := ordersIn(next.Events)
	require.Len(t, orders, 1)
	offer := orders[0].Frame.Offer
	require.NotNil(t, offer)
	assert.False(t, offer.Bundle)
	assert.Equal(t, head, offer.Commit)
	assert.Empty(t, offer.Folder, "the checkout's top")
	dir := filepath.Join(m.queue.jobDir(id), "source", "0")
	assert.NoFileExists(t, filepath.Join(dir, "head.bundle"))
	assert.FileExists(t, filepath.Join(dir, "changes.patch"), "the patch is always there, empty when nothing changed")
}

func TestDispatchRemote_ASecondJobOfTheRepoOnTheSameConnectionShipsNoBundleOnceTheFirstStarted(t *testing.T) {
	m, repo := dispatchModel(t)
	head := headOf(t, repo)
	idleWorker(t, m, "w-00000001")
	first := submitRemote(t, m, repo, nil)
	next := runJobsOnce(t, m, m.Drain())
	require.True(t, wqRecord(t, m, first).RemoteBundle, "the worker holds nothing yet")
	require.Len(t, ordersIn(next.Events), 1)
	e := m.workers["w-00000001"]
	assert.Empty(t, e.Heads, "nothing is held before it started")

	reportFrom(t, m, "w-00000001", startedFrame(first, 0))
	assert.Equal(t, map[string]string{repoKeyOf(t, repo): head}, e.Heads, "the started job's commit is what the worker holds")
	reportFrom(t, m, "w-00000001", exitFrame(first, 0, 0))
	require.True(t, e.Idle, "the exit frees the worker on the same connection")

	second := submitRemote(t, m, repo, nil)
	next = runJobsOnce(t, m, m.Drain())

	assert.Equal(t, "w-00000001", wqRecord(t, m, second).Worker)
	assert.False(t, wqRecord(t, m, second).RemoteBundle, "bundled against the commit the worker holds, not the whole history")
	orders := ordersIn(next.Events)
	require.Len(t, orders, 1)
	require.NotNil(t, orders[0].Frame.Offer)
	assert.False(t, orders[0].Frame.Offer.Bundle)
	assert.NoFileExists(t, filepath.Join(m.queue.jobDir(second), "source", "0", "head.bundle"))
}

func TestDispatchRemote_WithNoIdleWorkerTheJobGoesLocalAtOnce(t *testing.T) {
	m, repo := dispatchModel(t)

	id := submitRemote(t, m, repo, nil)

	rec := wqRecord(t, m, id)
	assert.Empty(t, rec.Placement)
	assert.Equal(t, "no worker was idle", rec.RemoteNote)
	assert.Empty(t, rec.Worker)
	assert.Equal(t, sched.Running, rec.State, "local admission took it in the same pass")
	assert.True(t, m.queue.starting[id], "through its start job")
	assert.Empty(t, m.snapshots)
}

func TestDispatchRemote_ADependentOfAJobThatRanLocallyGoesLocalAndSaysSo(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	waiting := func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} }
	ranHere := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Placement = sched.Done, "" })
	ranThere := seedRemote(t, m, repo, "w-00000009", func(r *sched.Record) { r.State = sched.Done })
	afterLocal := seedRemote(t, m, repo, "", func(r *sched.Record) { waiting(r); r.After = ranHere })
	afterRemote := seedRemote(t, m, repo, "", func(r *sched.Record) { waiting(r); r.After = ranThere })

	m.dispatchRemote(time.Now())

	rec := wqRecord(t, m, afterLocal)
	assert.Empty(t, rec.Placement, "a worker is idle, and it still goes local")
	assert.Equal(t, "its prerequisite ran locally", rec.RemoteNote)
	assert.Empty(t, rec.Worker)
	assert.Equal(t, "w-00000001", wqRecord(t, m, afterRemote).Worker, "a dependent of a job that ran on a worker is picked like any other")
}

func TestDispatchRemote_ADependentOfARemoteJobWithNoIdleWorkerIsNotBlamedOnItsPrerequisite(t *testing.T) {
	m, repo := dispatchModel(t)
	ranThere := seedRemote(t, m, repo, "w-00000009", func(r *sched.Record) { r.State = sched.Done })
	id := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started, r.After = sched.Queued, time.Time{}, ranThere })

	m.dispatchRemote(time.Now())

	rec := wqRecord(t, m, id)
	assert.Empty(t, rec.Placement)
	assert.Equal(t, "no worker was idle", rec.RemoteNote)
}

func TestDispatchRemote_OnlyAnIdleConnectedWorkerOfTheDaemonsBuildWithLifeLeftTakesAJob(t *testing.T) {
	base := workerT0
	// The whole path of a job: its snapshot, the wait for its acceptance, the
	// worker's own preparing, the job's cap and the grace after it.
	enough := snapshotTimeout + OfferAcceptWait + RemotePrepareCap + RemoteJobCap + WorkerGrace
	for _, tc := range []struct {
		name   string
		edit   func(m *Model, e *workerEntry)
		life   time.Duration
		picked bool
	}{
		{"an idle worker", nil, enough, true},
		{"not connected", func(_ *Model, e *workerEntry) { e.Connected = false }, enough, false},
		{"not idle", func(_ *Model, e *workerEntry) { e.Idle = false }, enough, false},
		{"left", func(_ *Model, e *workerEntry) { e.Left = true }, enough, false},
		{"draining", func(_ *Model, e *workerEntry) { e.Draining = true }, enough, false},
		{"another build", func(_ *Model, e *workerEntry) { e.Build = "v1.2.2 0000000" }, enough, false},
		{"no longer enrolled", func(m *Model, _ *workerEntry) { m.remote.workers = nil }, enough, false},
		{"a credential with exactly the whole path left", nil, enough, true},
		{"a credential a nanosecond short of it", nil, enough - time.Nanosecond, false},
		{"a credential with only the cap and the grace left", nil, RemoteJobCap + WorkerGrace, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := dispatchModel(t)
			m.remote.now = func() time.Time { return workerT0 }
			enrollWorker(m, "w-00000001", base, tc.life)
			readyWorker(t, m, "w-00000001")
			if tc.edit != nil {
				tc.edit(m, m.workers["w-00000001"])
			}
			id := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} })

			m.dispatchRemote(base)

			rec := wqRecord(t, m, id)
			if tc.picked {
				assert.Equal(t, sched.Running, rec.State)
				assert.Equal(t, "w-00000001", rec.Worker)
				return
			}
			assert.Equal(t, sched.Queued, rec.State)
			assert.Empty(t, rec.Worker)
			assert.Empty(t, rec.Placement, "with no worker to take it the job is local")
			assert.Equal(t, "no worker was idle", rec.RemoteNote)
		})
	}
}

func TestDispatchRemote_TheLongestIdleWorkerGoesFirstThenTheLowerID(t *testing.T) {
	m, repo := dispatchModel(t)
	base := workerT0
	m.remote.now = func() time.Time { return workerT0 }
	for _, id := range []string{"w-00000003", "w-00000001", "w-00000002"} {
		enrollWorker(m, id, base, WorkerMaxAge)
		readyWorker(t, m, id)
	}
	m.workers["w-00000003"].IdleSince = base
	m.workers["w-00000001"].IdleSince = base.Add(time.Minute)
	m.workers["w-00000002"].IdleSince = base.Add(time.Minute)
	var jobs []sched.JobID
	for range 3 {
		jobs = append(jobs, seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} }))
	}

	m.dispatchRemote(base.Add(time.Hour))

	assert.Equal(t, "w-00000003", wqRecord(t, m, jobs[0]).Worker, "idle the longest")
	assert.Equal(t, "w-00000001", wqRecord(t, m, jobs[1]).Worker, "then the tie goes to the lower ID")
	assert.Equal(t, "w-00000002", wqRecord(t, m, jobs[2]).Worker)
}

func TestDispatchRemote_AWorkerTakesOneJobAtATime(t *testing.T) {
	m, repo := dispatchModel(t)
	m.remote.now = func() time.Time { return workerT0 }
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	readyWorker(t, m, "w-00000001")
	first := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} })
	second := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} })

	m.dispatchRemote(workerT0)

	assert.Equal(t, "w-00000001", wqRecord(t, m, first).Worker)
	rec := wqRecord(t, m, second)
	assert.Empty(t, rec.Worker, "the worker holds the first")
	assert.Empty(t, rec.Placement, "so the second goes local")
	assert.Equal(t, "no worker was idle", rec.RemoteNote)
}

func TestDispatchRemote_LeavesARecordWhoseLockCouldNotBeTestedAlone(t *testing.T) {
	m, repo := dispatchModel(t)
	m.remote.now = func() time.Time { return workerT0 }
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	readyWorker(t, m, "w-00000001")
	id := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} })
	m.queue.unprobed[id] = errors.New("its lock could not be tested")

	m.dispatchRemote(workerT0)

	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Queued, rec.State, "a shim may be behind it")
	assert.Equal(t, sched.PlaceRemote, rec.Placement, "and it is not sent local either")
	assert.Empty(t, rec.RemoteNote)
	assert.True(t, m.workers["w-00000001"].Idle)

	delete(m.queue.unprobed, id)
	m.dispatchRemote(workerT0)

	assert.Equal(t, "w-00000001", wqRecord(t, m, id).Worker, "tested, it is picked like any other")
}

func TestSubmitJob_OnlyAForcedSubmissionIsRecordedAsRemoteForced(t *testing.T) {
	m, repo := dispatchModel(t) // its workspace has remote jobs on; no worker is idle
	optedIn := submitRemote(t, m, repo, nil)
	forced := submitRemote(t, m, repo, func(s *sched.Submit) { s.Placement = sched.PlaceRemote })

	assert.False(t, wqRecord(t, m, optedIn).RemoteForced, "the workspace's opt-in placed it")
	assert.True(t, wqRecord(t, m, forced).RemoteForced, "--remote asked for it")
}

func TestSubmitJob_AForcedSubmissionPlacedLocalIsNotRecordedAsRemoteForced(t *testing.T) {
	m, repo := dispatchModel(t)
	m.remote.loadErr = "remote.json is unreadable"
	sub := wqJob(t, "sh", "-c", "exit 0")
	sub.Cwd, sub.Placement = repo, sched.PlaceRemote
	id, warning, err := m.submitJob(sub)
	require.NoError(t, err)
	assert.Contains(t, warning, "running locally")

	rec := wqRecord(t, m, id)
	assert.NotEqual(t, sched.PlaceRemote, rec.Placement, "an unreadable remote.json runs it here")
	assert.False(t, rec.RemoteForced, "it was forced but not placed remote")
}

// TestDispatchRemote_ReJudgesTheWorkspacesOptInAtDispatch: a job its
// workspace's opt-in placed runs locally, with a note, when the workspace no
// longer has remote jobs on (switched off, or unregistered) at dispatch; a job
// a submission forced (--remote) still ships, and an opted-in one whose
// workspace is still on does too.
func TestDispatchRemote_ReJudgesTheWorkspacesOptInAtDispatch(t *testing.T) {
	const note = "its workspace no longer has remote jobs on"
	off := func(m *Model, key string) { m.remote.setWorkspace(key, WorkspaceRemote{On: false}) }
	gone := func(m *Model, key string) { m.SetRegistryForTest(&config.WorkspaceRegistry{}) }
	cases := []struct {
		name   string
		change func(m *Model, key string)
		forced bool
		ships  bool
	}{
		{"still on", func(m *Model, key string) {}, false, true},
		{"switched off", off, false, false},
		{"unregistered", gone, false, false},
		{"forced, switched off", off, true, true},
		{"forced, unregistered", gone, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, repo := dispatchModel(t)
			m.remote.now = func() time.Time { return workerT0 }
			enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
			readyWorker(t, m, "w-00000001")
			id := seedRemote(t, m, repo, "", func(r *sched.Record) {
				r.State, r.Started, r.RemoteForced = sched.Queued, time.Time{}, c.forced
			})
			c.change(m, config.CanonicalPath(repo))

			m.dispatchRemote(workerT0)

			rec := wqRecord(t, m, id)
			e := m.workers["w-00000001"]
			if c.ships {
				assert.Equal(t, sched.Running, rec.State)
				assert.Equal(t, "w-00000001", rec.Worker)
				assert.Contains(t, m.snapshots, id)
				assert.False(t, e.Idle)
				return
			}
			assert.Equal(t, sched.Queued, rec.State)
			assert.Empty(t, rec.Placement)
			assert.Empty(t, rec.Worker)
			assert.Equal(t, note, rec.RemoteNote)
			assert.Zero(t, rec.Requeues, "no requeue is counted")
			assert.Zero(t, rec.Attempt)
			assert.NotContains(t, m.snapshots, id, "nothing is snapshotted")
			assert.True(t, e.Idle, "the worker stays idle")
			assert.Zero(t, e.Job)
		})
	}
}

func TestDispatchRemote_WaitsWhileAdmissionIsPaused(t *testing.T) {
	m, repo := dispatchModel(t)
	enrollWorker(m, "w-00000001", time.Now(), WorkerMaxAge)
	readyWorker(t, m, "w-00000001")
	id := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} })
	wqConfig(t, m, `{"cpus": 5000}`)

	m.admitJobs()

	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Queued, rec.State, "a paused queue starts nothing, here or on a worker")
	assert.Equal(t, sched.PlaceRemote, rec.Placement)
	assert.Empty(t, rec.Worker)

	wqConfig(t, m, `{"cpus": 8}`)
	m.admitJobs()

	assert.Equal(t, "w-00000001", wqRecord(t, m, id).Worker, "the fixed block hands out what waited")
}

func TestDeliverWorkerSnapshot_AFailedSnapshotSendsTheJobLocalWithItsReason(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".env"), []byte("TOKEN=x\n"), 0o600))
	id := submitRemote(t, m, repo, nil)
	require.Equal(t, "w-00000001", wqRecord(t, m, id).Worker, "fixture: picked first")

	next := runJobsOnce(t, m, m.Drain())

	rec := wqRecord(t, m, id)
	assert.Empty(t, rec.Worker)
	assert.Empty(t, rec.Placement)
	assert.Equal(t, "a file looks like a secret: .env", rec.RemoteNote)
	assert.Zero(t, rec.Requeues, "a return to local is no requeue")
	assert.Zero(t, rec.Attempt)
	assert.Empty(t, rec.RemoteCommit)
	assert.Equal(t, sched.Running, rec.State, "local admission took it in the same breath")
	assert.True(t, m.queue.starting[id])
	assert.Empty(t, ordersIn(next.Events), "no offer for source that was refused")
	e := m.workers["w-00000001"]
	assert.True(t, e.Idle, "the worker is free again")
	assert.Zero(t, e.Job)
	assert.Empty(t, m.snapshots)
	assert.NoDirExists(t, filepath.Join(m.queue.jobDir(id), "source", "0"), "nothing was written for a refused job")
}

func TestDeliverWorkerSnapshot_ASnapshotWhoseRecordCannotBeSavedIsNotOffered(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	id := submitRemote(t, m, repo, nil)
	require.Equal(t, "w-00000001", wqRecord(t, m, id).Worker, "fixture: picked first")
	out := m.Drain()
	unblock := wqBlockJobsJSON(t, m)
	t.Cleanup(unblock)

	next := runJobsOnce(t, m, out)

	rec := wqRecord(t, m, id)
	assert.Empty(t, ordersIn(next.Events), "no offer for a commit jobs.json does not hold")
	assert.Empty(t, rec.Worker, "the job goes back to local")
	assert.Empty(t, rec.Placement)
	assert.Contains(t, rec.RemoteNote, "write jobs.json", "with the save's error as its note")
	assert.Empty(t, rec.RemoteCommit)
	assert.Zero(t, rec.Requeues, "no requeue is counted")
	e := m.workers["w-00000001"]
	assert.True(t, e.Idle, "and the worker, which was never offered it, is free")
	assert.Zero(t, e.Job)
	assert.Empty(t, m.snapshots)
}

func TestDeliverWorkerSnapshot_ARepositoryGitCannotReadSendsTheJobLocal(t *testing.T) {
	m, _ := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	id := submitRemote(t, m, t.TempDir(), func(s *sched.Submit) { s.Placement = sched.PlaceRemote })
	require.Equal(t, "w-00000001", wqRecord(t, m, id).Worker, "fixture: --remote outside a workspace is picked")

	runJobsOnce(t, m, m.Drain())

	rec := wqRecord(t, m, id)
	assert.Empty(t, rec.Worker)
	assert.Empty(t, rec.Placement)
	assert.NotEmpty(t, rec.RemoteNote, "the reason is kept")
	assert.True(t, m.workers["w-00000001"].Idle)
}

func TestDeliverWorkerSnapshot_ATimedOutSnapshotSaysSo(t *testing.T) {
	was := snapshotTimeout
	snapshotTimeout = time.Nanosecond
	t.Cleanup(func() { snapshotTimeout = was })
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	id := submitRemote(t, m, repo, nil)

	runJobsOnce(t, m, m.Drain())

	rec := wqRecord(t, m, id)
	assert.Empty(t, rec.Worker)
	assert.Equal(t, "the snapshot took longer than 1ns", rec.RemoteNote)
}

func TestSnapshotNote(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"a secret file", &remote.SecretFileError{Path: ".env"}, "a file looks like a secret: .env"},
		{"too big", fmt.Errorf("%w: the bundle is %d bytes", remote.ErrTooBig, int64(3)<<30), "the snapshot is too big to ship: the bundle is 3221225472 bytes"},
		{"a timeout", fmt.Errorf("git bundle: %w", context.DeadlineExceeded), "the snapshot took longer than 5m0s"},
		{"anything else", errors.New("boom"), "boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, snapshotNote(tc.err))
		})
	}
}

func TestDeliverWorkerSnapshot_AResultForAJobThatMovedOnChangesNothing(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	id := submitRemote(t, m, repo, nil)
	out := m.Drain()
	m.queue.store.Jobs[m.queue.index(id)].Worker = "w-00000002" // the job was given to another worker meanwhile

	next := runJobsOnce(t, m, out)

	rec := wqRecord(t, m, id)
	assert.Empty(t, rec.RemoteCommit, "the stale snapshot is not recorded")
	assert.Empty(t, ordersIn(next.Events), "and no offer goes out for it")
	assert.Empty(t, m.snapshots, "its cancel is let go all the same")
}

func TestStopSnapshot_CancelsTheSnapshotAndForgetsIt(t *testing.T) {
	m, _ := dispatchModel(t)
	called := 0
	m.snapshots = map[sched.JobID]snapshotRun{4: {attempt: 1, cancel: func() { called++ }}}

	m.stopSnapshot(5)
	assert.Zero(t, called, "another job's snapshot is left")
	assert.Len(t, m.snapshots, 1)

	m.stopSnapshot(4)
	assert.Equal(t, 1, called)
	assert.Empty(t, m.snapshots)
}

// reportFrom hands the model a frame from worker, on the connection the worker
// has now (1 for one with no entry), as request 12, and returns the Reply and
// everything the model produced with it (its other events, and the jobs it
// queued).
func reportFrom(t *testing.T, m *Model, worker string, f wire.Frame) (Reply, Out) {
	t.Helper()
	conn := uint64(1)
	if e := m.workers[worker]; e != nil {
		conn = e.Conn
	}
	return reportOn(t, m, worker, conn, f)
}

// reportOn is reportFrom on connection conn.
func reportOn(t *testing.T, m *Model, worker string, conn uint64, f wire.Frame) (Reply, Out) {
	t.Helper()
	m.WorkerReport(worker, conn, f, 12)
	out := m.Drain()
	var got []Reply
	for _, ev := range out.Events {
		if r, ok := ev.(Reply); ok {
			got = append(got, r)
		}
	}
	require.Len(t, got, 1)
	assert.Equal(t, ReqID(12), got[0].Req)
	return got[0], out
}

// The frames a worker sends, and the cancel the daemon answers a stale one
// with.
func stateFrame(state string) wire.Frame {
	return wire.Frame{Type: wire.TypeState, State: &wire.State{State: state}}
}

func acceptedFrame(job sched.JobID, attempt int) wire.Frame {
	return wire.Frame{Type: wire.TypeAccepted, Accepted: &wire.JobRef{Job: int64(job), Attempt: attempt}}
}

func startedFrame(job sched.JobID, attempt int) wire.Frame {
	return wire.Frame{Type: wire.TypeStarted, Started: &wire.JobRef{Job: int64(job), Attempt: attempt}}
}

func refusedFrame(job sched.JobID, attempt int, reason string) wire.Frame {
	return wire.Frame{Type: wire.TypeRefused, Refused: &wire.Refused{Job: int64(job), Attempt: attempt, Reason: reason}}
}

func cancelFrame(job sched.JobID, attempt int) wire.Frame {
	return wire.Frame{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: int64(job), Attempt: attempt}}
}

// runningOn enrolls worker, seeds a remote job running on it (its snapshot
// done, and started when started says so), and connects the worker, which
// finds its job again. It returns the job's ID.
func runningOn(t *testing.T, m *Model, repo, worker string, started bool) sched.JobID {
	t.Helper()
	enrollWorker(m, worker, time.Now(), WorkerMaxAge)
	id := seedRemote(t, m, repo, worker, func(r *sched.Record) {
		r.RemoteCommit = "abc"
		if started {
			r.RemoteStarted = workerT0
		}
	})
	hello := helloOf(m)
	if started {
		// A worker running a job says so: a started job its hello doesn't
		// hold is lost at once.
		hello.Held = &wire.Held{Job: int64(id), Attempt: 0}
	}
	connectWorker(t, m, worker, 1, hello)
	return id
}

func TestWorkerReport_StateIdleFreesTheWorkerAndRunsAnAdmissionPass(t *testing.T) {
	m, _ := dispatchModel(t)
	enrollWorker(m, "w-00000001", time.Now(), WorkerMaxAge)
	connectWorker(t, m, "w-00000001", 1, helloOf(m))
	e := m.workers["w-00000001"]
	m.remote.now = func() time.Time { return workerT0 }
	before := m.queue.lastPass

	r, _ := reportFrom(t, m, "w-00000001", stateFrame(wire.StateIdle))

	require.NoError(t, r.Err)
	assert.Empty(t, r.WorkerFrames)
	assert.True(t, e.Idle)
	assert.Equal(t, workerT0, e.IdleSince)
	assert.True(t, m.queue.lastPass.After(before), "an admission pass ran: a queued job would be offered to it now")

	m.remote.now = func() time.Time { return workerT0.Add(time.Minute) }
	reportFrom(t, m, "w-00000001", stateFrame(wire.StateIdle))
	assert.Equal(t, workerT0, e.IdleSince, "idle again is no later idleness")
}

func TestWorkerReport_OtherStatesTakeNoOffer(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	e := m.workers["w-00000001"]

	reportFrom(t, m, "w-00000001", stateFrame(wire.StateBootstrapping))
	assert.False(t, e.Idle)
	assert.False(t, e.Draining)

	reportFrom(t, m, "w-00000001", stateFrame(wire.StateIdle))
	require.True(t, e.Idle)
	reportFrom(t, m, "w-00000001", stateFrame(wire.StateDraining))
	assert.False(t, e.Idle)
	assert.True(t, e.Draining)

	reportFrom(t, m, "w-00000001", stateFrame(wire.StateIdle))
	assert.False(t, e.Idle, "a draining worker stays out of the pool until it reconnects")

	id := submitRemote(t, m, repo, nil)
	assert.Empty(t, wqRecord(t, m, id).Worker, "so a job is not offered to it")
	assert.Equal(t, "no worker was idle", wqRecord(t, m, id).RemoteNote)
}

func TestWorkerReport_ANewStateIsRefusedAndAnIdleWorkerWithAJobStaysBusy(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	e := m.workers["w-00000001"]
	require.Equal(t, id, e.Job)

	r, _ := reportFrom(t, m, "w-00000001", stateFrame("sleeping"))
	require.Error(t, r.Err)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Equal(t, `unknown worker state "sleeping"`, r.Err.Error())

	r, _ = reportFrom(t, m, "w-00000001", stateFrame(wire.StateIdle))
	require.NoError(t, r.Err)
	assert.False(t, e.Idle, "the daemon says it holds a job: that is not idle")
}

func TestWorkerReport_RefusesWhatItCannotTake(t *testing.T) {
	m, _ := dispatchModel(t)
	idleWorker(t, m, "w-00000001")

	m.WorkerReport("w-00000009", 1, stateFrame(wire.StateIdle), 12)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.Equal(t, "worker w-00000009 has said no hello", rs[0].Err.Error())

	r, _ := reportFrom(t, m, "w-00000001", wire.Frame{Type: wire.TypeState})
	require.Error(t, r.Err)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "frame: ", "an invalid frame is refused with Validate's text")

	for _, f := range []wire.Frame{
		{Type: wire.TypeHello, Hello: &wire.Hello{}},
		{Type: wire.TypeAck, Ack: &wire.Ack{}},
	} {
		r, _ = reportFrom(t, m, "w-00000001", f)
		require.Error(t, r.Err, f.Type)
		assert.Equal(t, fmt.Sprintf("a %q frame is not a report", f.Type), r.Err.Error())
	}
}

func TestWorkerReport_AcceptedAndStartedAreNotedAndSaved(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", false)
	e := m.workers["w-00000001"]
	m.remote.now = func() time.Time { return workerT0 }

	r, _ := reportFrom(t, m, "w-00000001", acceptedFrame(id, 0))
	require.NoError(t, r.Err)
	assert.Empty(t, r.WorkerFrames)
	assert.True(t, e.Accepted)
	assert.False(t, e.Started)
	assert.True(t, wqRecord(t, m, id).RemoteStarted.IsZero())

	m.remote.now = func() time.Time { return workerT0.Add(time.Minute) }
	r, _ = reportFrom(t, m, "w-00000001", startedFrame(id, 0))

	require.NoError(t, r.Err)
	assert.Empty(t, r.WorkerFrames)
	assert.True(t, e.Started)
	assert.Equal(t, workerT0.Add(time.Minute), wqRecord(t, m, id).RemoteStarted)
	assert.FileExists(t, filepath.Join(m.queue.jobDir(id), sched.LogFile), "the log exists from the start, as a shim's does")
	saved, err := sched.LoadStore(m.queue.dir)
	require.NoError(t, err)
	assert.Equal(t, workerT0.Add(time.Minute).UTC(), saved.Jobs[0].RemoteStarted.UTC(), "written to jobs.json")

	m.remote.now = func() time.Time { return workerT0.Add(time.Hour) }
	reportFrom(t, m, "w-00000001", startedFrame(id, 0))
	assert.Equal(t, workerT0.Add(time.Minute), wqRecord(t, m, id).RemoteStarted, "a second started does not move the first")
}

func TestWorkerReport_ARefusalSendsTheJobLocalAndLeavesTheWorkerNotIdleUntilItSaysSo(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", false)
	m.remote.now = func() time.Time { return workerT0 }
	next := seedRemote(t, m, repo, "", func(r *sched.Record) { r.State, r.Started = sched.Queued, time.Time{} })

	r, out := reportFrom(t, m, "w-00000001", refusedFrame(id, 0, "no space left on device"))

	require.NoError(t, r.Err)
	assert.Empty(t, r.WorkerFrames)
	rec := wqRecord(t, m, id)
	assert.Empty(t, rec.Worker)
	assert.Empty(t, rec.Placement)
	assert.Equal(t, "worker w-00000001 refused it: no space left on device", rec.RemoteNote)
	assert.Empty(t, rec.RemoteCommit)
	assert.Zero(t, rec.Requeues, "a refusal is no requeue")
	assert.Zero(t, rec.Attempt)
	assert.Equal(t, sched.Running, rec.State, "local admission took it in the same request")
	assert.True(t, m.queue.starting[id])
	assert.Empty(t, ordersIn(out.Events), "and nothing is offered again")
	e := m.workers["w-00000001"]
	assert.Zero(t, e.Job, "the job is off the worker")
	assert.False(t, e.Idle, "but the worker that refused is not idle: it says so when it can take one")
	following := wqRecord(t, m, next)
	assert.Empty(t, following.Worker, "so the next job is not offered to it in the same request")
	assert.Equal(t, "no worker was idle", following.RemoteNote)

	m.remote.now = func() time.Time { return workerT0.Add(time.Minute) }
	reportFrom(t, m, "w-00000001", stateFrame(wire.StateIdle))
	assert.True(t, e.Idle, "its own state idle frees it")
	assert.Equal(t, workerT0.Add(time.Minute), e.IdleSince)
}

func TestWorkerReport_ARefusalAfterTheJobStartedIsNotBelieved(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)

	r, _ := reportFrom(t, m, "w-00000001", refusedFrame(id, 0, "too late"))

	require.NoError(t, r.Err)
	assert.Empty(t, r.WorkerFrames)
	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Running, rec.State)
	assert.Equal(t, "w-00000001", rec.Worker, "it may be running there, and must not run twice")
	assert.Equal(t, id, m.workers["w-00000001"].Job)
}

func TestWorkerReport_AStaleReportIsAnsweredWithACancelAndChangesNothing(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", false)
	other := seedRemote(t, m, repo, "w-00000002", nil)
	e := m.workers["w-00000001"]
	for _, tc := range []struct {
		name    string
		job     sched.JobID
		attempt int
	}{
		{"a job the queue has never heard of", 99, 0},
		{"a job running on another worker", other, 0},
		{"another attempt of its own job", id, 1},
	} {
		for kind, frame := range map[string]func(sched.JobID, int) wire.Frame{
			"accepted": acceptedFrame,
			"started":  startedFrame,
			"refused":  func(j sched.JobID, a int) wire.Frame { return refusedFrame(j, a, "no") },
		} {
			t.Run(tc.name+", "+kind, func(t *testing.T) {
				r, _ := reportFrom(t, m, "w-00000001", frame(tc.job, tc.attempt))

				require.NoError(t, r.Err)
				assert.Equal(t, []wire.Frame{cancelFrame(tc.job, tc.attempt)}, r.WorkerFrames)
				assert.False(t, e.Accepted)
				assert.False(t, e.Started)
				rec := wqRecord(t, m, id)
				assert.Equal(t, "w-00000001", rec.Worker, "its own job is untouched")
				assert.True(t, rec.RemoteStarted.IsZero())
				assert.Equal(t, "w-00000002", wqRecord(t, m, other).Worker)
			})
		}
	}
}

func TestWorkerReport_AReportFromAnOlderConnectionChangesNothing(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	hello := helloOf(m, wire.RepoHead{Repo: "app-1a2b3c4d", Commit: "c1"})
	hello.Held = &wire.Held{Job: int64(id), Attempt: 0} // the worker still runs its job after the reconnect
	connectWorker(t, m, "w-00000001", 2, hello)         // replaces connection 1
	e := m.workers["w-00000001"]
	require.Equal(t, id, e.Job, "fixture: found again from the queue")
	require.False(t, e.Idle)

	for name, f := range map[string]wire.Frame{
		"a state idle":  stateFrame(wire.StateIdle),
		"a leaving":     {Type: wire.TypeLeaving, Leaving: &wire.Reason{Reason: "idle for 15m"}},
		"a chunk":       chunkFrame(id, 0, 0, "late"),
		"an exit":       exitFrame(id, 0, 0),
		"a draining":    stateFrame(wire.StateDraining),
		"a refusal":     refusedFrame(id, 0, "no"),
		"a bad state":   stateFrame("sleeping"),
		"a stale frame": acceptedFrame(99, 0),
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := reportOn(t, m, "w-00000001", 1, f)

			require.Error(t, r.Err)
			assert.ErrorIs(t, r.Err, ErrRefused)
			assert.Equal(t, "worker w-00000001: connection 1 is not its current connection 2", r.Err.Error())
			assert.Empty(t, r.WorkerFrames, "not even a cancel: it names no job it may know")
			assert.False(t, e.Idle)
			assert.False(t, e.Left)
			assert.False(t, e.Draining)
			assert.Equal(t, id, e.Job)
			rec := wqRecord(t, m, id)
			assert.Equal(t, sched.Running, rec.State)
			assert.Equal(t, "w-00000001", rec.Worker)
			assert.NoFileExists(t, filepath.Join(m.queue.jobDir(id), sched.LogFile), "no output is taken from it")
			assert.NoFileExists(t, filepath.Join(m.queue.jobDir(id), sched.ExitFile))
		})
	}

	r, _ := reportOn(t, m, "w-00000001", 2, exitFrame(id, 0, 0))
	require.NoError(t, r.Err, "the live connection's own exit is taken")
	assert.Equal(t, sched.Done, wqRecord(t, m, id).State)
}

func TestWorkerReport_AReportFromAConnectionTheModelHasNoHelloOfChangesNothing(t *testing.T) {
	m, _ := dispatchModel(t)
	idleWorker(t, m, "w-00000001") // current connection 1
	e := m.workers["w-00000001"]
	e.Idle = false

	r, _ := reportOn(t, m, "w-00000001", 2, stateFrame(wire.StateIdle))

	require.Error(t, r.Err, "a newer connection than the one the model knows is no live one yet")
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Equal(t, "worker w-00000001: connection 2 is not its current connection 1", r.Err.Error())
	assert.False(t, e.Idle)

	r, _ = reportOn(t, m, "w-00000001", 1, stateFrame(wire.StateIdle))
	require.NoError(t, r.Err, "the current connection's own report is taken")
	assert.True(t, e.Idle)
}

func TestWorkerReport_ALateIdleOnAConnectionThatEndedDoesNotMakeTheWorkerACandidate(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	e := m.workers["w-00000001"]
	m.WorkerDisconnected("w-00000001", e.Conn)
	require.False(t, e.Connected)
	require.False(t, e.Idle)

	r, _ := reportOn(t, m, "w-00000001", e.Conn, stateFrame(wire.StateIdle))

	require.NoError(t, r.Err)
	assert.False(t, e.Idle, "a worker that is not connected is not idle")
	id := submitRemote(t, m, repo, nil)
	assert.Empty(t, wqRecord(t, m, id).Worker, "so no job is handed to it")

	connectWorker(t, m, "w-00000001", e.Conn+1, helloOf(m))
	reportFrom(t, m, "w-00000001", stateFrame(wire.StateIdle))
	assert.True(t, e.Idle, "connected again, the same report is taken")
}

func TestWorkerReport_LeavingTakesTheWorkerOutOfThePool(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	e := m.workers["w-00000001"]

	r, _ := reportFrom(t, m, "w-00000001", wire.Frame{Type: wire.TypeLeaving, Leaving: &wire.Reason{Reason: "idle for 15m"}})

	require.NoError(t, r.Err)
	assert.True(t, e.Left)
	assert.False(t, e.Idle)
	id := submitRemote(t, m, repo, nil)
	assert.Empty(t, wqRecord(t, m, id).Worker, "no job is offered to a worker that left")
}

func chunkFrame(job sched.JobID, attempt int, offset int64, data string) wire.Frame {
	return wire.Frame{Type: wire.TypeChunk, Chunk: &wire.Chunk{Job: int64(job), Attempt: attempt, Offset: offset, Data: []byte(data)}}
}

func exitFrame(job sched.JobID, attempt, code int) wire.Frame {
	return wire.Frame{Type: wire.TypeExit, Exit: &wire.Exit{Job: int64(job), Attempt: attempt, Code: code, MaxRSSKB: 2048, CPUSeconds: 1.5, WallSeconds: 3}}
}

// ackFor is the ack frame a chunk or an exit is answered with.
func ackFor(job sched.JobID, attempt int, offset int64, exit bool) wire.Frame {
	return wire.Frame{Type: wire.TypeAck, Ack: &wire.Ack{Job: int64(job), Attempt: attempt, Offset: offset, Exit: exit}}
}

func TestWorkerReport_AChunkIsAppendedAtItsOffsetAndAcknowledged(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	path := filepath.Join(m.queue.jobDir(id), sched.LogFile)
	send := func(offset int64, data string) wire.Frame {
		r, _ := reportFrom(t, m, "w-00000001", chunkFrame(id, 0, offset, data))
		require.NoError(t, r.Err)
		require.Len(t, r.WorkerFrames, 1)
		return r.WorkerFrames[0]
	}
	read := func() string {
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(b)
	}

	assert.Equal(t, ackFor(id, 0, 5, false), send(0, "hello"))
	assert.Equal(t, ackFor(id, 0, 11, false), send(5, " world"))
	assert.Equal(t, "hello world", read())

	assert.Equal(t, ackFor(id, 0, 11, false), send(0, "hello"), "bytes the daemon holds are ignored")
	assert.Equal(t, "hello world", read())

	assert.Equal(t, ackFor(id, 0, 13, false), send(8, "rld!!"), "an overlapping chunk adds only what is new")
	assert.Equal(t, "hello world!!", read())

	assert.Equal(t, ackFor(id, 0, 13, false), send(20, "late"), "a gap is not written: the ack tells the worker where to resume")
	assert.Equal(t, "hello world!!", read())
}

func TestWorkerReport_AChunkStartsTheLogWhenStartedWasNotSeen(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", false)

	r, _ := reportFrom(t, m, "w-00000001", chunkFrame(id, 0, 0, "early"))

	require.NoError(t, r.Err)
	assert.Equal(t, []wire.Frame{ackFor(id, 0, 5, false)}, r.WorkerFrames)
	b, err := os.ReadFile(filepath.Join(m.queue.jobDir(id), sched.LogFile))
	require.NoError(t, err)
	assert.Equal(t, "early", string(b))
	info, err := os.Stat(filepath.Join(m.queue.jobDir(id), sched.LogFile))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "as a shim's log is")
}

func TestWorkerReport_AStaleChunkIsAnsweredWithACancelAndWritesNothing(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	other := seedRemote(t, m, repo, "w-00000002", nil)

	for _, tc := range []struct {
		name    string
		job     sched.JobID
		attempt int
	}{
		{"another attempt of its own job", id, 1},
		{"a job running on another worker", other, 0},
		{"no such job", 99, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := reportFrom(t, m, "w-00000001", chunkFrame(tc.job, tc.attempt, 0, "x"))

			require.NoError(t, r.Err)
			assert.Equal(t, []wire.Frame{cancelFrame(tc.job, tc.attempt)}, r.WorkerFrames)
			assert.NoFileExists(t, filepath.Join(m.queue.jobDir(tc.job), sched.LogFile))
		})
	}
}

func TestWorkerReport_AnExitSettlesTheJobAsALocalEndDoes(t *testing.T) {
	cancelled := func(r *sched.Record) { r.CancelReason = "from the work view" }
	for _, tc := range []struct {
		name    string
		edit    func(*sched.Record)
		exit    wire.Exit
		want    sched.State
		failure string
	}{
		{"code 0", nil, wire.Exit{Code: 0}, sched.Done, ""},
		{"a non-zero code", nil, wire.Exit{Code: 3}, sched.Failed, ""},
		{"a signal", nil, wire.Exit{Code: -1, Signal: "SIGTERM"}, sched.Failed, ""},
		{"an error of the worker's", nil, wire.Exit{Code: 1, Error: "the log spool is full"}, sched.Failed, "the log spool is full"},
		{"a cancel asked for meanwhile", cancelled, wire.Exit{Code: 0}, sched.Cancelled, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := dispatchModel(t)
			id := runningOn(t, m, repo, "w-00000001", true)
			if tc.edit != nil {
				tc.edit(&m.queue.store.Jobs[m.queue.index(id)])
			}
			reportFrom(t, m, "w-00000001", chunkFrame(id, 0, 0, "abc"))
			f := wire.Frame{Type: wire.TypeExit, Exit: &tc.exit}
			f.Exit.Job, f.Exit.Attempt, f.Exit.MaxRSSKB, f.Exit.CPUSeconds = int64(id), 0, 2048, 1.5

			r, _ := reportFrom(t, m, "w-00000001", f)

			require.NoError(t, r.Err)
			assert.Equal(t, []wire.Frame{ackFor(id, 0, 3, true)}, r.WorkerFrames, "acknowledged, with the output it holds")
			rec := wqRecord(t, m, id)
			assert.Equal(t, tc.want, rec.State)
			assert.Equal(t, "w-00000001", rec.Worker, "the worker that ran it is kept")
			assert.Equal(t, tc.failure, rec.Failure)
			require.NotNil(t, rec.Exit)
			assert.Empty(t, rec.Exit.Error, "a job that started has no start error: the worker's text is its Failure")
			assert.Equal(t, tc.exit.Code, rec.Exit.Code)
			assert.Equal(t, tc.exit.Signal, rec.Exit.Signal)
			assert.Equal(t, int64(2048), rec.PeakRSSKB)
			written, err := sched.ReadExit(m.queue.jobDir(id))
			require.NoError(t, err, "exit.json is written, as the shim writes it")
			assert.Equal(t, tc.exit.Code, written.Code)
			assert.Empty(t, written.Error, "nor does exit.json say so")
			assert.Equal(t, 1.5, written.CPUSeconds)
			assert.False(t, written.Ended.IsZero())
		})
	}
}

func TestWorkerReport_AWorkersErrorOnAJobThatStartedIsItsFailureAndNoStartError(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	f := exitFrame(id, 0, -1)
	f.Exit.Signal, f.Exit.Error = "SIGKILL", "the job passed the 90m cap"

	r, _ := reportFrom(t, m, "w-00000001", f)

	require.NoError(t, r.Err)
	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Failed, rec.State)
	assert.Equal(t, "the job passed the 90m cap", rec.Failure)
	require.NotNil(t, rec.Exit)
	assert.Empty(t, rec.Exit.Error, "an exit error reads as a job that could not start (startFailed)")
	assert.Equal(t, "SIGKILL", rec.Exit.Signal)
	written, err := sched.ReadExit(m.queue.jobDir(id))
	require.NoError(t, err)
	assert.Empty(t, written.Error)
	assert.False(t, startFailed(rec.State, rec.Failure, rec.Exit))
	head := noticeHead(rec, "")
	assert.Contains(t, head, "was killed by SIGKILL (the job passed the 90m cap)")
	assert.NotContains(t, head, "could not start", "a job that ran for 90 minutes did start")
}

func TestWorkerReport_AWorkersErrorOnAJobThatNeverStartedIsItsStartError(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", false)
	f := exitFrame(id, 0, 127)
	f.Exit.Error = "fork/exec /nope: no such file or directory"

	r, _ := reportFrom(t, m, "w-00000001", f)

	require.NoError(t, r.Err)
	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Failed, rec.State)
	assert.Equal(t, "fork/exec /nope: no such file or directory", rec.Failure)
	require.NotNil(t, rec.Exit)
	assert.Equal(t, "fork/exec /nope: no such file or directory", rec.Exit.Error)
	written, err := sched.ReadExit(m.queue.jobDir(id))
	require.NoError(t, err)
	assert.Equal(t, "fork/exec /nope: no such file or directory", written.Error)
	assert.True(t, startFailed(rec.State, rec.Failure, rec.Exit))
	assert.Contains(t, noticeHead(rec, ""), "could not start: fork/exec /nope: no such file or directory")
}

func TestWorkerReport_AnExitFreesTheWorkerSoADependentGoesToTheSameOne(t *testing.T) {
	m, repo := dispatchModel(t)
	first := runningOn(t, m, repo, "w-00000001", true)
	enrollWorker(m, "w-00000002", time.Now(), WorkerMaxAge)
	readyWorker(t, m, "w-00000002")
	m.workers["w-00000002"].IdleSince = workerT0 // idle far longer than the worker that is about to be freed
	dependent := seedRemote(t, m, repo, "", func(r *sched.Record) {
		r.State, r.Started, r.After, r.Ready = sched.Held, time.Time{}, first, time.Time{}
	})

	r, _ := reportFrom(t, m, "w-00000001", exitFrame(first, 0, 0))

	require.NoError(t, r.Err)
	rec := wqRecord(t, m, dependent)
	assert.Equal(t, sched.Running, rec.State, "released by its prerequisite's end, and picked in the same request")
	assert.Equal(t, "w-00000001", rec.Worker, "the worker its prerequisite ran on, though w-00000002 has been idle longer")
	assert.Equal(t, "w-00000001", wqRecord(t, m, first).Worker)
}

func TestWorkerReport_AnExitThatCannotBeWrittenIsRefusedAndChangesNothing(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	require.NoError(t, os.Mkdir(filepath.Join(m.queue.jobDir(id), sched.ExitFile), 0o700)) // a directory where exit.json goes

	r, _ := reportFrom(t, m, "w-00000001", exitFrame(id, 0, 0))

	require.Error(t, r.Err)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "exit")
	assert.Empty(t, r.WorkerFrames, "no ack: the worker keeps its exit and sends it again")
	assert.Equal(t, sched.Running, wqRecord(t, m, id).State)
	e := m.workers["w-00000001"]
	assert.Equal(t, id, e.Job)
	assert.False(t, e.Idle)
}

func TestWorkerReport_AnExitSentAgainIsAnsweredWithACancel(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	reportFrom(t, m, "w-00000001", exitFrame(id, 0, 0))
	require.Equal(t, sched.Done, wqRecord(t, m, id).State)
	ended := wqRecord(t, m, id).Ended

	r, _ := reportFrom(t, m, "w-00000001", exitFrame(id, 0, 7))

	require.NoError(t, r.Err)
	assert.Equal(t, []wire.Frame{cancelFrame(id, 0)}, r.WorkerFrames, "the worker drops what the daemon has settled")
	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Done, rec.State, "a second exit settles nothing")
	assert.Equal(t, 0, rec.Exit.Code)
	assert.Equal(t, ended, rec.Ended)
}

func TestWorkerReport_AnExitFromAnotherWorkerSettlesNothing(t *testing.T) {
	m, repo := dispatchModel(t)
	id := runningOn(t, m, repo, "w-00000001", true)
	enrollWorker(m, "w-00000002", time.Now(), WorkerMaxAge)
	connectWorker(t, m, "w-00000002", 1, helloOf(m))

	r, _ := reportFrom(t, m, "w-00000002", exitFrame(id, 0, 0))

	assert.Equal(t, []wire.Frame{cancelFrame(id, 0)}, r.WorkerFrames)
	assert.Equal(t, sched.Running, wqRecord(t, m, id).State)
	assert.NoFileExists(t, filepath.Join(m.queue.jobDir(id), sched.ExitFile))
}

// sourceFor writes a snapshot's two files under job id's directory for attempt
// and returns the directory.
func sourceFor(t *testing.T, m *Model, id sched.JobID, attempt int) string {
	t.Helper()
	dir := filepath.Join(m.queue.jobDir(id), "source", fmt.Sprint(attempt))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "head.bundle"), []byte("bundle"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "changes.patch"), []byte("patch"), 0o600))
	return dir
}

func TestWorkerSource_ServesTheCurrentAttemptsPartsToItsOwnWorker(t *testing.T) {
	m, repo := dispatchModel(t)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) {
		r.RemoteCommit, r.RemoteBundle, r.Attempt = "abc", true, 2
	})
	dir := sourceFor(t, m, id, 2)

	bundle, err := m.WorkerSource("w-00000001", id, 2, "bundle")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "head.bundle"), bundle)
	patch, err := m.WorkerSource("w-00000001", id, 2, "patch")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "changes.patch"), patch)
}

func TestWorkerSource_RefusesWhatThisWorkerMayNotHave(t *testing.T) {
	for _, tc := range []struct {
		name    string
		edit    func(*sched.Record)
		worker  string
		attempt int
		part    string
		remove  string // a file to remove first
	}{
		{"another worker", nil, "w-00000002", 1, "patch", ""},
		{"another attempt", nil, "w-00000001", 0, "patch", ""},
		{"a job that has ended", func(r *sched.Record) { r.State = sched.Done }, "w-00000001", 1, "patch", ""},
		{"a snapshot that is not done", func(r *sched.Record) { r.RemoteCommit = "" }, "w-00000001", 1, "patch", ""},
		{"no bundle for a worker that held the commit", func(r *sched.Record) { r.RemoteBundle = false }, "w-00000001", 1, "bundle", ""},
		{"a part that is none", nil, "w-00000001", 1, "index", ""},
		{"a part that is gone", nil, "w-00000001", 1, "patch", "changes.patch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := dispatchModel(t)
			id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) {
				r.RemoteCommit, r.RemoteBundle, r.Attempt = "abc", true, 1
				if tc.edit != nil {
					tc.edit(r)
				}
			})
			dir := sourceFor(t, m, id, 1)
			if tc.remove != "" {
				require.NoError(t, os.Remove(filepath.Join(dir, tc.remove)))
			}

			path, err := m.WorkerSource(tc.worker, id, tc.attempt, tc.part)

			assert.ErrorIs(t, err, ErrWorkerSource)
			assert.Equal(t, "no such source for this worker", err.Error())
			assert.Empty(t, path)
		})
	}
}

func TestWorkerSource_ARegularFileOnly(t *testing.T) {
	m, repo := dispatchModel(t)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.RemoteCommit = "abc" })
	dir := sourceFor(t, m, id, 0)
	require.NoError(t, os.Remove(filepath.Join(dir, "changes.patch")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "changes.patch"), 0o700))

	_, err := m.WorkerSource("w-00000001", id, 0, "patch")

	assert.ErrorIs(t, err, ErrWorkerSource)
}

func TestWorkerSource_ServesWhatTheSnapshotWrote(t *testing.T) {
	m, repo := dispatchModel(t)
	idleWorker(t, m, "w-00000001")
	id := submitRemote(t, m, repo, nil)
	_, err := m.WorkerSource("w-00000001", id, 0, "patch")
	assert.ErrorIs(t, err, ErrWorkerSource, "before the snapshot is done there is nothing to serve")

	runJobsOnce(t, m, m.Drain())

	for _, part := range []string{"bundle", "patch"} {
		path, err := m.WorkerSource("w-00000001", id, 0, part)
		require.NoError(t, err, part)
		assert.FileExists(t, path, "the names the model serves are the names the snapshot writes")
	}
}

func TestLoopWebHost_WorkerSourceRunsOnTheModelAndAStoppedLoopServesNothing(t *testing.T) {
	m, repo := dispatchModel(t)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.RemoteCommit = "abc" })
	dir := sourceFor(t, m, id, 0)
	l := StartForTest(m)

	path, err := l.WorkerSource("w-00000001", id, 0, "patch")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "changes.patch"), path)
	_, err = l.WorkerSource("w-00000002", id, 0, "patch")
	assert.ErrorIs(t, err, ErrWorkerSource)

	l.Stop()
	path, err = l.WorkerSource("w-00000001", id, 0, "patch")
	assert.ErrorIs(t, err, ErrUnavailable, "the loop runs nothing, and a nil error would read as a path")
	assert.Empty(t, path)
}
