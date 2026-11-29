//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/worker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The remote job workers end to end, in one process: the model, its rpc
// server and the real web layer on a loopback listener, and real worker.Run
// goroutines dialling it as `loom worker --no-bootstrap` does, running jobs as
// the current user in a temp git repo whose workspace has remote jobs on.

// workerE2EBuild is the build string the model and every worker here carry: a
// worker whose build differs from the model's is told to drain.
const workerE2EBuild = "worker e2e build"

// workerRepo makes a git repository with one commit, which is what a remote
// job's snapshot is taken of, and returns its canonical path. Its .gitignore
// keeps the .loom directory that registering a workspace makes out of the
// snapshot.
func workerRepo(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo := filepath.Join(root, "shop")
	require.NoError(t, os.Mkdir(repo, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".loom/\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("a shop\n"), 0o644))
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.name", "loom test"},
		{"config", "user.email", "test@example.invalid"},
		{"config", "commit.gpgsign", "false"},
		{"add", "-A"},
		{"commit", "-q", "--no-verify", "-m", "chore: initial commit"},
	} {
		out, err := internalexec.GitCommand(context.Background(), repo, args...).CombinedOutput()
		require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	}
	return repo
}

// workerRig is the stack under test: the web layer serving on a loopback
// listener, the workspace "shop" over repo with remote jobs on, and the
// workers started so far.
type workerRig struct {
	t       *testing.T
	s       *webStack
	origin  string
	repo    string
	jobs    string // the queue's jobs directory
	next    core.ReqID
	replies map[core.ReqID]core.Reply
	workers []*runningWorker
}

// workerLowDisk mirrors the worker's own `lowDisk` (5 GiB, unexported in
// package worker): an idle worker whose work directory has less free space
// drains and leaves, which no test here could tell from a worker that never
// joined.
const workerLowDisk = 5 << 30

// requireDiskForWorkers fails the test, naming lowDisk, when the temp
// directory's filesystem (where every worker's work directory is) has less than
// the worker's threshold free.
func requireDiskForWorkers(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	var st syscall.Statfs_t
	require.NoError(t, syscall.Statfs(dir, &st), "read the free space of %s", dir)
	free := int64(st.Bavail) * int64(st.Bsize)
	require.GreaterOrEqual(t, free, int64(workerLowDisk),
		"%s has %d bytes free, under the worker's lowDisk (%d): its workers would drain and leave, and no job here would run on one", dir, free, int64(workerLowDisk))
}

func newWorkerRig(t *testing.T) *workerRig {
	t.Helper()
	requireDiskForWorkers(t)
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	reg, err := config.LoadWorkspaceRegistry()
	require.NoError(t, err)
	// The job runner is this test binary, for the jobs that run here after a
	// worker was lost; the model reads it at Boot.
	s := newWebStackWith(t, dir, core.Options{Registry: reg, CmdExec: deadMachine(), Build: workerE2EBuild}, func(m *core.Model) {
		m.SetJobRunnerForTest(sched.TestRunner())
	})
	s.start(t)
	_, origin := s.enable(t)
	r := &workerRig{
		t: t, s: s, origin: origin, repo: workerRepo(t), jobs: filepath.Join(dir, "jobs"),
		next: 1, replies: map[core.ReqID]core.Reply{},
	}
	_, err = s.connect(t).Register("shop", r.repo)
	require.NoError(t, err)
	set := r.call(func(req core.ReqID) {
		s.connect(t).SetWorkspaceRemote("shop", core.WorkspaceRemote{On: true}, req)
	})
	require.NoError(t, set.Err)
	return r
}

// call sends one request on the stack's ordinary client, through send with a
// fresh request ID, and returns its Reply.
func (r *workerRig) call(send func(req core.ReqID)) core.Reply {
	r.t.Helper()
	req := r.next
	r.next++
	send(req)
	var got core.Reply
	require.Eventually(r.t, func() bool {
		for _, ev := range r.s.connect(r.t).Sync() {
			if rep, ok := ev.(core.Reply); ok {
				r.replies[rep.Req] = rep
			}
		}
		rep, ok := r.replies[req]
		got = rep
		return ok
	}, 10*time.Second, 10*time.Millisecond, "no Reply to request %d", req)
	return got
}

// runningWorker is one worker.Run on a goroutine of the test.
type runningWorker struct {
	cancel context.CancelFunc
	ended  chan struct{}
	err    error // Run's result, set before ended closes
}

// startWorker enrolls a worker through the model and runs it, as `loom worker
// --daemon <origin> --join <token> --no-bootstrap` would, with a state and a
// work directory of its own. The test's cleanup stops it.
func (r *workerRig) startWorker() *runningWorker {
	t := r.t
	t.Helper()
	enrolled := r.call(func(req core.ReqID) { r.s.connect(t).EnrollWorker(req) })
	require.NoError(t, enrolled.Err)
	require.Equal(t, r.origin, enrolled.Enrollment.Origin, "the enrollment names the origin the layer serves")
	ctx, cancel := context.WithCancel(context.Background())
	w := &runningWorker{cancel: cancel, ended: make(chan struct{})}
	o := worker.Options{
		Daemon: enrolled.Enrollment.Origin, Token: enrolled.Enrollment.Token, NoBootstrap: true,
		StateDir: t.TempDir(), WorkDir: t.TempDir(), Build: workerE2EBuild,
	}
	go func() {
		w.err = worker.Run(ctx, o)
		close(w.ended)
	}()
	r.workers = append(r.workers, w)
	t.Cleanup(func() { _ = w.stop(t) })
	return w
}

// stop cancels the worker's context and returns what Run returned. A cancelled
// context stops Run at once: it kills its job's group, sends nothing and
// closes the connection.
func (w *runningWorker) stop(t *testing.T) error {
	t.Helper()
	w.cancel()
	select {
	case <-w.ended:
		return w.err
	case <-time.After(30 * time.Second):
		t.Errorf("the worker did not stop within 30s")
		return errors.New("the worker did not stop")
	}
}

// ended says, for a failure message, which workers' Run has already returned
// and with what.
func (r *workerRig) ended() string {
	var out []string
	for i, w := range r.workers {
		select {
		case <-w.ended:
			out = append(out, fmt.Sprintf("worker %d: %v", i+1, w.err))
		default:
		}
	}
	return strings.Join(out, "; ")
}

// awaitIdle waits until exactly want workers are idle in the model, which is
// when a job submitted next can be offered to one, and returns their IDs,
// longest idle first (the order dispatch takes them in). A job submitted
// before its worker says idle would run here instead.
func (r *workerRig) awaitIdle(want int) []string {
	r.t.Helper()
	var ids []string
	ok := assert.Eventually(r.t, func() bool {
		ids = r.s.loop.IdleWorkersForTest()
		return len(ids) == want
	}, 30*time.Second, 20*time.Millisecond)
	if !ok {
		r.t.Fatalf("wanted %d idle workers, the model has %v; workers that already returned: [%s]",
			want, r.s.loop.IdleWorkersForTest(), r.ended())
	}
	return ids
}

// submit queues a build job in the repo, after the job after (0 for none),
// with a fixed small claim so no job waits to be sized, and an environment of
// one variable the worker passes on (CARGO_ is on the allowlist) and one it
// never does. The workspace's setting, not the submission, makes it remote.
func (r *workerRig) submit(description string, after sched.JobID, argv ...string) sched.JobID {
	r.t.Helper()
	spec := sched.Submit{
		Argv: argv, Cwd: r.repo, Description: description, Claim: sched.Claim{CPUs: 1, MemoryGB: 1}, After: after,
		Env: []string{"CARGO_TERM_COLOR=always", "SECRET_TOKEN=hunter2"},
	}
	reply := r.call(func(req core.ReqID) { r.s.connect(r.t).SubmitJob(spec, req) })
	require.NoError(r.t, reply.Err)
	require.NotZero(r.t, reply.Job, "the reply carries the new job's ID")
	return reply.Job
}

// record is job id's record in the queue's own file, which the model saves at
// every change.
func (r *workerRig) record(id sched.JobID) (sched.Record, bool) {
	store, err := sched.LoadStore(r.jobs)
	if err != nil {
		return sched.Record{}, false
	}
	for _, rec := range store.Jobs {
		if rec.ID == id {
			return rec, true
		}
	}
	return sched.Record{}, false
}

// awaitRecord waits until job id's record satisfies ok, and returns it.
func (r *workerRig) awaitRecord(id sched.JobID, what string, ok func(sched.Record) bool) sched.Record {
	r.t.Helper()
	var got sched.Record
	require.Eventually(r.t, func() bool {
		rec, found := r.record(id)
		got = rec
		return found && ok(rec)
	}, 30*time.Second, 20*time.Millisecond, "job %d never %s", id, what)
	return got
}

// logOf is job id's output.log as it is now.
func (r *workerRig) logOf(id sched.JobID) string {
	b, err := os.ReadFile(filepath.Join(sched.JobDir(r.jobs, id), sched.LogFile))
	if err != nil {
		return ""
	}
	return string(b)
}

// awaitLog waits until job id's output.log holds want.
func (r *workerRig) awaitLog(id sched.JobID, want string) {
	r.t.Helper()
	require.Eventually(r.t, func() bool { return strings.Contains(r.logOf(id), want) },
		30*time.Second, 20*time.Millisecond, "job %d's output.log never held %q: %q", id, want, r.logOf(id))
}

// A job that exits 3 after printing, on a worker: the daemon's queue holds
// its log in the job's own output.log and its code in exit.json, as for a
// job that ran here, and the worker is idle again for the next one. The
// allowlist shows in what the job's shell sees: the CARGO_ variable the
// submission carried arrives, the other does not.
func TestWorkerE2E_ARemoteJobsLogAndExitLandInTheQueue(t *testing.T) {
	r := newWorkerRig(t)
	r.startWorker()
	idle := r.awaitIdle(1)

	id := r.submit("remote hi", 0, "sh", "-c", `echo hi; echo "env: ${CARGO_TERM_COLOR-unset} ${SECRET_TOKEN-unset}"; exit 3`)
	rec := r.awaitRecord(id, "ended", func(rec sched.Record) bool { return rec.State.Finished() })

	assert.Equal(t, sched.Failed, rec.State, "a non-zero exit fails the job, as a local one does")
	assert.Equal(t, sched.PlaceRemote, rec.Placement)
	assert.Equal(t, idle[0], rec.Worker, "the job ran on the worker, not here")
	assert.Empty(t, rec.RemoteNote, "nothing sent it local")
	assert.Equal(t, "hi\nenv: always unset\n", r.logOf(id), "the worker's output is in the job's own log, and only the allowlisted variable reached it")
	exit, err := sched.ReadExit(sched.JobDir(r.jobs, id))
	require.NoError(t, err, "the daemon wrote exit.json as the shim does")
	assert.Equal(t, 3, exit.Code)
	assert.Empty(t, exit.Signal)
	assert.Empty(t, exit.Error)
	assert.Equal(t, idle, r.awaitIdle(1), "the worker is idle again once its exit is settled")
}

// gateArgv is the argv of a job that says "up" and waits for the gate file:
// this test binary as the gate command (TestMain), with the file to write its
// pid to when pidFile is not "".
func gateArgv(t *testing.T, gate, pidFile string) []string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	argv := []string{exe, gateArg, gate}
	if pidFile != "" {
		argv = append(argv, pidFile)
	}
	return argv
}

// A dependent is offered first to the worker its prerequisite ran on, since it
// may need what that job built. The second worker has been idle longer than
// the first will have been once the prerequisite ends, so dispatch's own order
// (longest idle first) would pick it: only the affinity sends the dependent
// back to the first worker.
func TestWorkerE2E_ADependentGoesToTheWorkerItsPrerequisiteRanOn(t *testing.T) {
	r := newWorkerRig(t)
	gate := filepath.Join(t.TempDir(), "gate")
	r.startWorker()
	first := r.awaitIdle(1)[0]
	one := r.submit("prerequisite", 0, gateArgv(t, gate, "")...)
	r.awaitLog(one, "up\n")
	running, ok := r.record(one)
	require.True(t, ok)
	require.Equal(t, first, running.Worker, "the only worker took the prerequisite")

	// The second worker joins while the prerequisite runs, so it is the idle
	// one, and the first will be idle later than it.
	r.startWorker()
	idle := r.awaitIdle(1)
	require.NotEqual(t, first, idle[0], "the one idle worker is the second")
	second := idle[0]

	two := r.submit("dependent", one, "sh", "-c", "echo two")
	held, ok := r.record(two)
	require.True(t, ok)
	assert.Equal(t, sched.Held, held.State, "the dependent is held by its prerequisite")
	assert.Empty(t, held.Worker)

	require.NoError(t, os.WriteFile(gate, nil, 0o644), "the prerequisite may end")
	prereq := r.awaitRecord(one, "ended", func(rec sched.Record) bool { return rec.State.Finished() })
	dependent := r.awaitRecord(two, "ended", func(rec sched.Record) bool { return rec.State.Finished() })

	assert.Equal(t, sched.Done, prereq.State)
	assert.Equal(t, first, prereq.Worker)
	assert.Equal(t, sched.Done, dependent.State, "the dependent ran: %q", r.logOf(two))
	assert.Equal(t, first, dependent.Worker, "the dependent went to its prerequisite's worker")
	assert.NotEqual(t, second, dependent.Worker, "and not to the one that had been idle longest")
	assert.Equal(t, "two\n", r.logOf(two))
}

// A worker that dies mid-job says nothing. Past the grace period the daemon
// loses the job and, under the queue's own rule, requeues it as the next
// attempt to run here; until then a connected worker is never lost for
// silence.
func TestWorkerE2E_AWorkerLostMidJobRequeuesItsJobLocally(t *testing.T) {
	r := newWorkerRig(t)
	gate := filepath.Join(t.TempDir(), "gate")
	w := r.startWorker()
	lost := r.awaitIdle(1)[0]
	id := r.submit("lost mid-job", 0, gateArgv(t, gate, "")...)
	r.awaitLog(id, "up\n")
	remote, ok := r.record(id)
	require.True(t, ok)
	require.Equal(t, lost, remote.Worker)
	require.Equal(t, sched.Running, remote.State)
	late := func() time.Time { return time.Now().Add(core.WorkerGrace + time.Second) }

	// The other side of the rule: the worker is connected, so a clock far past
	// the grace period loses nothing.
	r.s.loop.TendWorkersForTest(late())
	still, ok := r.record(id)
	require.True(t, ok)
	assert.Equal(t, sched.Running, still.State, "a connected worker is never lost for silence")
	assert.Equal(t, lost, still.Worker)

	// The worker dies; the job may end if it runs again.
	require.ErrorIs(t, w.stop(t), context.Canceled)
	require.NoError(t, os.WriteFile(gate, nil, 0o644))

	// The daemon hears the disconnect on its own time: run the timers until it
	// has, and the first run after it loses the job.
	var rec sched.Record
	require.Eventually(t, func() bool {
		r.s.loop.TendWorkersForTest(late())
		var found bool
		rec, found = r.record(id)
		return found && rec.State.Finished()
	}, 30*time.Second, 50*time.Millisecond, "the lost worker's job never ended")

	assert.Equal(t, sched.Done, rec.State, "the job ran again, here: %q", r.logOf(id))
	assert.Equal(t, "worker "+lost+" was lost", rec.RemoteNote, "the note says why it ran here")
	assert.Empty(t, rec.Placement, "the next attempt is local")
	assert.Empty(t, rec.Worker)
	assert.Equal(t, 1, rec.Requeues, "the queue's own requeue rule applied")
	assert.Greater(t, rec.Attempt, remote.Attempt, "it is the next attempt")
	assert.Equal(t, "up\n", r.logOf(id), "this attempt's log is the local run's")
}

// processAlive reports whether pid names a running process: signal 0 is sent
// to nothing and fails for one that has gone (and been waited for).
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

// A cancel of a job on a worker reaches the worker, ends the job's process,
// and settles the job Cancelled with the exit the worker reported. It takes
// about 10 s by design: the worker keeps the leader unreaped until its
// cancelEscalation SIGKILL has gone to the group, so the exit is published that
// long after the cancel. That is not a hang.
func TestWorkerE2E_ACancelEndsTheRemoteProcess(t *testing.T) {
	r := newWorkerRig(t)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	r.startWorker()
	idle := r.awaitIdle(1)
	id := r.submit("cancel me", 0, gateArgv(t, filepath.Join(dir, "never"), pidFile)...)
	r.awaitLog(id, "up\n")
	raw, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	require.True(t, processAlive(pid), "the job's process runs on the worker")

	reply := r.call(func(req core.ReqID) { r.s.connect(t).CancelJob(id, core.CancelFromCLI, req) })
	require.NoError(t, reply.Err)
	rec := r.awaitRecord(id, "ended", func(rec sched.Record) bool { return rec.State.Finished() })

	assert.Equal(t, sched.Cancelled, rec.State)
	assert.Equal(t, idle[0], rec.Worker)
	assert.Zero(t, rec.Requeues, "a cancelled job is never run again")
	exit, err := sched.ReadExit(sched.JobDir(r.jobs, id))
	require.NoError(t, err, "the worker reported the exit: the job was not marked cancelled for want of one")
	assert.Equal(t, "SIGTERM", exit.Signal, "the worker sent SIGTERM to the job's group")
	assert.Equal(t, -1, exit.Code)
	require.Eventually(t, func() bool { return !processAlive(pid) }, 10*time.Second, 50*time.Millisecond,
		"the job's process outlived its cancel")
	assert.Equal(t, idle, r.awaitIdle(1), "the worker is idle again")
}
