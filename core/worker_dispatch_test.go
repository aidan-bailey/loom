package core

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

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
