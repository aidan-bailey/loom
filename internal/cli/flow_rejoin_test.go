package cli

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restartable lets a test stop the daemon under the commands it serves and
// start it again, as a restart to deploy a build does: the model, and so
// its jobs, carry on, while stop drops every connection Join and Dial made
// and both fail until start. The test's own client (testDaemon.client) stays
// up.
type restartable struct {
	d       *testDaemon
	mu      sync.Mutex
	conns   []net.Conn
	down    bool
	joins   chan struct{} // a value for each Join that connected
	refused chan struct{} // a value for each Join or Dial the stopped daemon refused
	// joinCalls and dialCalls count the calls, refused ones included; open is
	// the clients made and not closed yet.
	joinCalls, dialCalls, open int
	// drops is how many of the next Dials lose the daemon as soon as they
	// have connected.
	drops int
	// dialErr, when set, is what every Dial answers.
	dialErr error
	// joinThrough and dialThrough, when set, put a connection of the test's
	// between the client and the daemon.
	joinThrough, dialThrough func(io.ReadWriteCloser) io.ReadWriteCloser
}

// restartableDaemon makes d restartable from here on, with rejoin's backoff
// cut to milliseconds.
func restartableDaemon(t *testing.T, d *testDaemon) *restartable {
	t.Helper()
	r := &restartable{d: d, joins: make(chan struct{}, 64), refused: make(chan struct{}, 64)}
	oldJoin, oldDial := Join, Dial
	Join = func() (*rpc.Client, error) {
		r.mu.Lock()
		r.joinCalls++
		through := r.joinThrough
		r.mu.Unlock()
		c, err := r.connect(through)
		if err == nil {
			r.joins <- struct{}{}
		}
		return c, err
	}
	Dial = func() (*rpc.Client, error) {
		r.mu.Lock()
		r.dialCalls++
		through, err := r.dialThrough, r.dialErr
		drop := !r.down && r.drops > 0
		if drop {
			r.drops--
		}
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		c, err := r.connect(through)
		if err == nil && drop {
			r.drop()
		}
		return c, err
	}
	first, most := rejoinFirst, rejoinMax
	rejoinFirst, rejoinMax = 10*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { Join, Dial, rejoinFirst, rejoinMax = oldJoin, oldDial, first, most })
	return r
}

// connect is one connection to the daemon, or its refusal while it is down.
func (r *restartable) connect(through func(io.ReadWriteCloser) io.ReadWriteCloser) (*rpc.Client, error) {
	r.mu.Lock()
	if r.down {
		r.mu.Unlock()
		select { // a full channel already says it
		case r.refused <- struct{}{}:
		default:
		}
		return nil, errors.New("dial: no loom daemon listens (the test stopped it)")
	}
	a, b := net.Pipe()
	r.conns = append(r.conns, a)
	r.open++
	r.mu.Unlock()
	r.d.srv.Serve(a)
	var nc io.ReadWriteCloser = &closeCounted{ReadWriteCloser: b, closed: func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.open--
	}}
	if through != nil {
		nc = through(nc)
	}
	return rpc.Dial(nc)
}

// closeCounted is a connection that calls closed once, when it is closed.
type closeCounted struct {
	io.ReadWriteCloser
	once   sync.Once
	closed func()
}

func (c *closeCounted) Close() error {
	c.once.Do(c.closed)
	return c.ReadWriteCloser.Close()
}

// counts are the calls of Join and Dial so far, and the clients still open.
func (r *restartable) counts() (joins, dials, open int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.joinCalls, r.dialCalls, r.open
}

// drop loses every connection and leaves the daemon up.
func (r *restartable) drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		c.Close()
	}
	r.conns = nil
}

func (r *restartable) stop() {
	r.mu.Lock()
	r.down = true
	r.mu.Unlock()
	r.drop()
}

func (r *restartable) start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.down = false
}

// stopOnJoin stops the daemon once a command has joined it, then runs
// then (nil: nothing) once the command has been refused a join, which is
// after it has noticed the loss and said so; the returned channel closes
// when that is done; a command not refused within 10 s fails t. Without the wait, then can finish before a loaded
// command first reads the state, and the command never sees the loss.
func (r *restartable) stopOnJoin(t *testing.T, then func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-r.joins
		r.stop()
		if then != nil {
			select {
			case <-r.refused:
			case <-time.After(10 * time.Second):
				t.Error("the command was never refused a join within 10 s: it did not notice the loss")
			}
			then()
		}
	}()
	return done
}

// cutRejoinFor cuts the bound of an outage until the test ends.
func cutRejoinFor(t *testing.T, d time.Duration) {
	t.Helper()
	old := rejoinFor
	rejoinFor = d
	t.Cleanup(func() { rejoinFor = old })
}

// setRunStatus rewrites run id's state with status, as an engine does.
func setRunStatus(t *testing.T, state, id, status string) {
	t.Helper()
	path := filepath.Join(state, "runs", id+".json")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Status = status
	require.NoError(t, flowrun.Save(path, st))
}

func TestFlowRunWait_FollowsTheRunAcrossADaemonRestart(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	engineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	r := restartableDaemon(t, d)
	restarted := r.stopOnJoin(t, func() {
		setRunStatus(t, state, "plan", flowrun.Done) // the run ends while the daemon is away
		r.start()
	})

	out, errOut, err := runRun(t, "", "wait", "plan")
	<-restarted

	require.NoError(t, err, out)
	assert.Contains(t, out, "ended plan: done\n")
	assert.Contains(t, errOut, "loom: lost the loom daemon (")
	assert.Contains(t, errOut, "); joining again in ")
}

func TestFlowRunWait_GivesUpWhenTheDaemonStaysAway(t *testing.T) {
	d, _, _ := runFixture(t, runStory("1", "intermediate-dev"))
	engineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	r := restartableDaemon(t, d)
	defer func(f time.Duration) { rejoinFor = f }(rejoinFor)
	rejoinFor = 300 * time.Millisecond
	stopped := r.stopOnJoin(t, nil)

	_, _, err = runRun(t, "", "wait", "plan")
	<-stopped

	assert.Equal(t, exitNotRun, flowExit(err))
	assert.ErrorContains(t, err, "the run goes on, but the loom daemon has been out of reach for 300ms")
	assert.ErrorContains(t, err, "(loom flow run wait plan follows it again)")
}

func TestFlowGatesWait_FollowsTheRunAcrossADaemonRestart(t *testing.T) {
	d, conf := flowJobsDaemon(t)
	conf.gates = []string{"RUN echo up; sleep 1"}
	_, _, err := runFlow(t, "gates", "start", "--story", "abc")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	r := restartableDaemon(t, d)
	restarted := r.stopOnJoin(t, func() {
		d.waitFinished(t, 1) // the gate ends while the daemon is away
		r.start()
	})

	out, errOut, err := runFlow(t, "gates", "wait", "60")
	<-restarted

	require.NoError(t, err, out)
	assert.Contains(t, out, "1 PASS: echo up; sleep 1\n")
	assert.Contains(t, errOut, "loom: lost the loom daemon (")
}

func TestFlowGatesWait_StillAwayAtTheBoundIs75(t *testing.T) {
	d, conf := flowJobsDaemon(t)
	conf.gates = []string{"RUN echo up; sleep 30"}
	_, _, err := runFlow(t, "gates", "start", "--story", "abc")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	r := restartableDaemon(t, d)
	stopped := r.stopOnJoin(t, nil)

	out, _, err := runFlow(t, "gates", "wait", "1")
	<-stopped

	assert.Equal(t, exitStillRunning, flowExit(err), "call it again")
	assert.Contains(t, out, "story-abc: the run's jobs go on, but the loom daemon has been out of reach for ")
	assert.Contains(t, out, "(loom flow gates wait story-abc follows them again)\n")
}

func TestFlowWaitWait_FollowsTheJobAcrossADaemonRestart(t *testing.T) {
	d, _ := flowJobsDaemon(t)
	_, _, err := runFlow(t, "wait", "start", "build", "--", "sh", "-c", "echo up; sleep 1; exit 4")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	r := restartableDaemon(t, d)
	restarted := r.stopOnJoin(t, func() {
		d.waitFinished(t, 1)
		r.start()
	})

	out, errOut, err := runFlow(t, "wait", "wait", "build", "60")
	<-restarted

	assert.Equal(t, 4, flowExit(err), out)
	assert.Equal(t, "done build exit 4\n", out)
	assert.Contains(t, errOut, "loom: lost the loom daemon (")
}

func TestFlowWaitWait_StillAwayAtTheBoundIs75(t *testing.T) {
	d, _ := flowJobsDaemon(t)
	_, _, err := runFlow(t, "wait", "start", "build", "--", "sh", "-c", "echo up; sleep 30")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	r := restartableDaemon(t, d)
	stopped := r.stopOnJoin(t, nil)

	out, _, err := runFlow(t, "wait", "wait", "build", "1")
	<-stopped

	assert.Equal(t, exitStillRunning, flowExit(err))
	assert.Contains(t, out, "running build: job 1 goes on, but the loom daemon has been out of reach for ")
	assert.Contains(t, out, "(loom flow wait wait build follows it again)\n")
}

func TestFlowRunWait_TheLostLineNamesTheEnginesCause(t *testing.T) {
	runFixture(t, runStory("1", "intermediate-dev"))
	engineArgv = func(string) ([]string, error) {
		return []string{"sh", "-c", "echo starting; echo 'write runs/plan.json.tmp: no space left on device' >&2; echo; exit 1"}, nil
	}
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)

	out, _, err := runRun(t, "", "wait", "plan")

	assert.Equal(t, 1, exitCode(t, err), out)
	assert.Equal(t, "lost plan: the engine (job 1) ended failed (exit 1) without parking; its log ends: "+
		"write runs/plan.json.tmp: no space left on device; loom flow run resume plan carries on\n", out)
}

func TestFlowRunShow_ALostEngineIsLost(t *testing.T) {
	d, _, _ := runFixture(t, runStory("1", "intermediate-dev"))
	engineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo 'disk full' >&2; exit 1"}, nil }
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitFinished(t, 1)

	out, _, err := runRun(t, "", "show", "plan")

	require.NoError(t, err)
	assert.Contains(t, out, "plan: lost, ")
	assert.Contains(t, out, "lost plan: the engine (job 1) ended failed (exit 1) without parking; its log ends: disk full; loom flow run resume plan carries on\n")
	assert.NotContains(t, out, "running")
}

func TestFlowRunShow_ARunningEngineIsRunning(t *testing.T) {
	d, _, _ := runFixture(t, runStory("1", "intermediate-dev"))
	engineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")

	out, _, err := runRun(t, "", "show", "plan")

	require.NoError(t, err)
	assert.Contains(t, out, "plan: running, ")
	assert.Contains(t, out, "engine: job 1\n")
	assert.NotContains(t, out, "lost")
}

// show names the last agent run's job and report, so a manager doesn't
// search the queue for them (feedback thread 18).
func TestFlowRunShow_NamesTheLastAgentRunsJobAndReport(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan")
	require.NoError(t, err, out)
	require.Contains(t, out, "parked plan: needs-context (story 2)")
	rec, err := flowrun.LoadAgent(filepath.Join(state, "agents"), "plan-s2-dev1")
	require.NoError(t, err)

	out, _, err = runRun(t, "", "show", "plan")

	require.NoError(t, err)
	report := filepath.Join(state, "agents", "plan-s2-dev1", "report.md")
	require.FileExists(t, report)
	assert.Contains(t, out, fmt.Sprintf("last agent run: plan-s2-dev1 (job %d, report %s)\n", rec.Current().ID, report))
}

// agentRunLine names a report only once the run has ended with one, and
// the bare name when it can't read the record.
func TestAgentRunLine(t *testing.T) {
	dir := t.TempDir()
	save := func(name, status, report string) {
		require.NoError(t, flowrun.SaveAgent(dir, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: name, Role: "story-reviewer",
			Jobs: []flowrun.AgentRecordJob{{ID: 7}, {ID: 9, Answer: "go on"}}, Status: status, Report: report}))
	}
	save("ended", "DONE", "VERDICT: APPROVED")
	save("running", flowrun.AgentRunning, "")
	save("failed", flowrun.AgentFailed, "")
	require.NoError(t, flowrun.SaveAgent(dir, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "jobless", Role: "story-reviewer", Status: "DONE", Report: "x"}))

	assert.Equal(t, "ended (job 9, report "+filepath.Join(dir, "ended", "report.md")+")", agentRunLine(dir, "ended"))
	assert.Equal(t, "running (job 9)", agentRunLine(dir, "running"))
	assert.Equal(t, "failed (job 9)", agentRunLine(dir, "failed"), "a run that left no report names its job alone")
	assert.Equal(t, "missing", agentRunLine(dir, "missing"))
	assert.Equal(t, "jobless", agentRunLine(dir, "jobless"), "a record with no job is one it can't read")
}

func TestFlowRunShow_WithoutADaemonPrintsTheState(t *testing.T) {
	d, _, _ := runFixture(t, runStory("1", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitFinished(t, 1)
	old := Join
	Join = func() (*rpc.Client, error) { return nil, errors.New("no daemon for the test") }
	t.Cleanup(func() { Join = old })

	out, _, err := runRun(t, "", "show", "plan")

	require.NoError(t, err)
	assert.Contains(t, out, "plan: running, ")
	assert.Contains(t, out, "engine: job 1\n")
}

func TestFlowAgentWait_FollowsTheRunAcrossADaemonRestart(t *testing.T) {
	d, state, _ := runFixture(t)
	t.Setenv("FAKE_SLOW", "1") // the developer takes a few seconds
	_, _, err := runAgent(t, "Build Story 1.", "run", "intermediate-dev")
	require.NoError(t, err)
	r := restartableDaemon(t, d)
	restarted := r.stopOnJoin(t, func() {
		d.waitFinished(t, 1) // the agent ends while the daemon is away
		r.start()
	})

	out, errOut, err := runAgent(t, "", "wait", "60")
	<-restarted

	require.NoError(t, err, out)
	assert.Equal(t, "done intermediate-dev-1: DONE\nreport: "+filepath.Join(state, "agents", "intermediate-dev-1", "report.md")+"\n", out)
	assert.Contains(t, errOut, "loom: lost the loom daemon (")
}

// loseTheReplyOnce makes the first submission of a gate whose description
// starts with prefix reach the daemon, which queues it, and then lose the
// daemon before its reply arrives, as a restart mid-submit does; the
// daemon is back for the command's next join. It returns that job's ID.
func loseTheReplyOnce(t *testing.T, r *restartable, prefix string) *sched.JobID {
	t.Helper()
	var queued sched.JobID
	var once sync.Once
	old := submitFlowJob
	submitFlowJob = func(c *client, sub sched.Submit) (sched.JobID, error) {
		lose := false
		if strings.HasPrefix(sub.Description, prefix) {
			once.Do(func() { lose = true })
		}
		id, err := old(c, sub)
		if !lose || err != nil {
			return id, err
		}
		queued = id
		r.stop()
		require.Eventually(t, func() bool { return c.Err() != nil }, 5*time.Second, 5*time.Millisecond, "the command saw the daemon go")
		r.start()
		return 0, errors.New("the reply was lost")
	}
	t.Cleanup(func() { submitFlowJob = old })
	return &queued
}

// gatesNamed counts the daemon's jobs whose description starts with prefix.
func gatesNamed(d *testDaemon, prefix string) int {
	n := 0
	for _, j := range d.jobs() {
		if strings.HasPrefix(j.Description, prefix) {
			n++
		}
	}
	return n
}

// TestFlowGatesWait_ARestartMidRequeueQueuesNoGateTwice: a final run's wait
// queues the gates after a failure again; a restart that loses the reply to
// one of those submits must not leave that job behind while the wait,
// joined again, queues the gate a second time.
func TestFlowGatesWait_ARestartMidRequeueQueuesNoGateTwice(t *testing.T) {
	d, conf := flowJobsDaemon(t)
	conf.gates = []string{"RUN echo one; exit 3", "RUN echo two", "RUN echo three"}
	_, _, err := runFlow(t, "gates", "start", "--final")
	require.NoError(t, err)
	d.waitFinished(t, 1)
	r := restartableDaemon(t, d)
	queued := loseTheReplyOnce(t, r, "gate 2/3:")

	out, errOut, err := runFlow(t, "gates", "wait", "60")

	assert.Equal(t, 1, flowExit(err), out)
	assert.Contains(t, errOut, "loom: lost the loom daemon (")
	assert.Contains(t, out, "2 PASS: echo two\n")
	assert.Contains(t, out, "3 PASS: echo three\n")
	assert.Equal(t, 2, gatesNamed(d, "gate 2/3:"), "gate 2 ran in two generations, not three")
	assert.Equal(t, 2, gatesNamed(d, "gate 3/3:"))
	run := readTestRun(t, conf, "final")
	assert.Equal(t, *queued, run.Steps[1].Job(), "the job queued before the loss is the gate's")
	assert.Equal(t, *queued, d.job(run.Steps[2].Job()).After, "and the gate after it runs after it")
}

// TestFlowGatesStart_ARestartMidChainQueuesNoGateTwice: a start that loses
// the daemon partway through its chain joins again and queues the rest, the
// gates queued before the loss included once.
func TestFlowGatesStart_ARestartMidChainQueuesNoGateTwice(t *testing.T) {
	d, conf := flowJobsDaemon(t)
	conf.gates = []string{"RUN echo one", "RUN echo two"}
	r := restartableDaemon(t, d)
	queued := loseTheReplyOnce(t, r, "gate 1/2:")

	out, errOut, err := runFlow(t, "gates", "start", "--final")

	require.NoError(t, err, errOut)
	assert.Contains(t, errOut, "loom: lost the loom daemon (")
	assert.Equal(t, fmt.Sprintf("started final: 2 steps, jobs %d, %d\n", *queued, *queued+1), out)
	assert.Len(t, d.jobs(), 2, "no gate was queued twice")
	run := readTestRun(t, conf, "final")
	assert.Equal(t, *queued, d.job(run.Steps[1].Job()).After)
}

// TestFlowGatesStart_ARestartAfterAGateFailedStillStartsTheRun: a restart
// loses a submit's reply, and gate 1 fails before the start joins again, so
// the gates it queued after gate 1 are cancelled. Sent again, the chain's
// keys answer with gate 1's job but not the cancelled ones (core's keyed),
// and the daemon refuses gate 2 behind the failure: the cascade the chain
// had, so the run starts with the rest SKIPPED and queues no gate again.
func TestFlowGatesStart_ARestartAfterAGateFailedStillStartsTheRun(t *testing.T) {
	d, conf := flowJobsDaemon(t)
	latch := newGateLatch(t)
	conf.gates = []string{"RUN " + latch.wait() + "; exit 3", "RUN echo two", "RUN echo three"}
	r := restartableDaemon(t, d)
	lost := false
	old := submitFlowJob
	submitFlowJob = func(c *client, sub sched.Submit) (sched.JobID, error) {
		id, err := old(c, sub)
		if lost || err != nil || !strings.HasPrefix(sub.Description, "gate 3/3:") {
			return id, err
		}
		lost = true
		r.stop()
		require.Eventually(t, func() bool { return c.Err() != nil }, 5*time.Second, 5*time.Millisecond, "the command saw the daemon go")
		latch.open(t)
		d.waitFinished(t, 1)
		r.start()
		return 0, errors.New("the reply was lost")
	}
	t.Cleanup(func() { submitFlowJob = old })

	out, errOut, err := runFlow(t, "gates", "start", "--story", "abc")

	require.NoError(t, err, errOut)
	assert.Contains(t, errOut, "loom: lost the loom daemon (")
	assert.Equal(t, "started story-abc: 3 steps, job 1\n2 SKIPPED: echo two (not run: gate 1 failed)\n3 SKIPPED: echo three (not run: gate 1 failed)\n", out)
	assert.Len(t, d.jobs(), 3, "no gate was queued again")
	out, _, err = runFlow(t, "gates", "wait", "60")
	assert.Equal(t, 1, flowExit(err), out)
	assert.Contains(t, out, "\nended: 1 FAIL, 2 SKIPPED\n")
}

// refuseAsNewer makes every join fail as daemon_client.go's
// newerDaemonError does (it matches rpc.ErrDaemonNewer), counting the
// joins, with rejoin's backoff cut to milliseconds and its outage bound to
// seconds, so a rejoin that keeps trying fails rather than hangs.
func refuseAsNewer(t *testing.T) *int {
	t.Helper()
	joins := 0
	old, first, most, bound := Join, rejoinFirst, rejoinMax, rejoinFor
	Join = func() (*rpc.Client, error) {
		joins++
		return nil, fmt.Errorf("the loom daemon is v2, newer than this loom (v1): upgrade loom: %w", rpc.ErrDaemonNewer)
	}
	rejoinFirst, rejoinMax, rejoinFor = 10*time.Millisecond, 40*time.Millisecond, 2*time.Second
	t.Cleanup(func() { Join, rejoinFirst, rejoinMax, rejoinFor = old, first, most, bound })
	return &joins
}

// TestRejoin_ANewerDaemonIsPermanent pins thread 16: a join refused because
// the daemon is newer can never succeed for this build, so rejoin returns
// at once rather than trying for its outage bound.
func TestRejoin_ANewerDaemonIsPermanent(t *testing.T) {
	joins := refuseAsNewer(t)
	var said []string
	start := time.Now()

	err := rejoin(&cobra.Command{}, time.Time{}, time.Minute, failOnUpgrade, func(s string) { said = append(said, s) }, func(*client) error { return nil })

	assert.Less(t, time.Since(start), 5*time.Second, "it returned at once")
	assert.Equal(t, 1, *joins, "it joined once")
	assert.Empty(t, said, "and never said it would join again")
	var up *daemonUpgradedError
	require.ErrorAs(t, err, &up)
	assert.ErrorIs(t, err, rpc.ErrDaemonNewer)
	assert.ErrorContains(t, err, "the loom daemon was upgraded")
	assert.ErrorContains(t, err, "newer than this loom (v1)")
}

// TestRejoin_AnOrdinaryLossStillRejoins is the other side: a daemon that
// can't be reached is joined again until the outage bound.
func TestRejoin_AnOrdinaryLossStillRejoins(t *testing.T) {
	joins := 0
	old, first, most := Join, rejoinFirst, rejoinMax
	Join = func() (*rpc.Client, error) { joins++; return nil, errors.New("dial: no loom daemon listens") }
	rejoinFirst, rejoinMax = 10*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { Join, rejoinFirst, rejoinMax = old, first, most })

	err := rejoin(&cobra.Command{}, time.Time{}, 200*time.Millisecond, reexecOnUpgrade, func(string) {}, func(*client) error { return nil })

	var away *outOfReachError
	require.ErrorAs(t, err, &away)
	assert.Greater(t, joins, 1, "it joined again")
}

func TestFlowRunWait_ANewerDaemonSaysResumeWithTheNewLoom(t *testing.T) {
	d, _, _ := runFixture(t, runStory("1", "intermediate-dev"))
	engineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	refuseAsNewer(t)

	out, _, err := runRun(t, "", "wait", "plan")

	assert.Equal(t, exitNotRun, flowExit(err), out)
	assert.ErrorContains(t, err, "the loom daemon was upgraded")
	assert.ErrorContains(t, err, "with the new loom: loom flow run resume plan")
}

func TestFlowRunEngine_ANewerDaemonSaysResumeWithTheNewLoom(t *testing.T) {
	runFixture(t, runStory("1", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	refuseAsNewer(t)

	out, _, err := runRun(t, "", "engine", "plan")

	assert.Equal(t, exitNotRun, flowExit(err), out)
	assert.ErrorContains(t, err, "the loom daemon was upgraded")
	assert.ErrorContains(t, err, "with the new loom: loom flow run resume plan")
}

func TestFlowGatesWait_ANewerDaemonCantBeFollowed(t *testing.T) {
	d, conf := flowJobsDaemon(t)
	conf.gates = []string{"RUN echo up; sleep 30"}
	_, _, err := runFlow(t, "gates", "start", "--story", "abc")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	refuseAsNewer(t)

	out, _, err := runFlow(t, "gates", "wait", "60")

	assert.Equal(t, exitNotRun, flowExit(err), "125, not 1, which says a gate failed: %s", out)
	assert.ErrorContains(t, err, "the loom daemon was upgraded")
	assert.ErrorContains(t, err, "with the new loom: loom flow gates wait story-abc")
}

// agentRecorded is false only for a step with no record file; a record it
// can't read is left to the caller, which reports it.
func TestAgentRecorded(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, flowrun.SaveAgent(dir, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "ran", Role: "story-reviewer",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))
	require.NoError(t, os.WriteFile(flowrun.AgentPath(dir, "garbled"), []byte("{"), 0o600))

	assert.True(t, agentRecorded(dir, "ran"))
	assert.True(t, agentRecorded(dir, "garbled"), "a record that can't be read is cancelAgentRun's to report")
	assert.False(t, agentRecorded(dir, "plan-s1-mgr-00000000-1"), "a step that never started has none")
}

// show names the last step that has a record, not the manager step the judge
// named in the state before it ran (and which may never have started an agent).
func TestFlowRunShow_NamesTheLastRecordedAgentStep(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	agents := filepath.Join(state, "agents")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Contains(t, st.Agents[len(st.Agents)-1], "-mgr-", "the parked run's last step is the judge's manager step")

	out, _, err := runRun(t, "", "show", "plan")
	require.NoError(t, err)
	assert.Contains(t, out, "last agent run: plan-s2-dev1 (job ", "the manager step has no record, so the step before it is named")
	assert.NotContains(t, out, "-mgr-")

	st.Agents = append(st.Agents, "plan-s2-review1")
	require.NoError(t, flowrun.Save(path, st))
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-s2-review1", Role: "story-reviewer",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))
	out, _, err = runRun(t, "", "show", "plan")
	require.NoError(t, err)
	assert.Contains(t, out, "last agent run: plan-s2-review1 (job 7)\n", "a last step with a record is the one named")

	st.Agents = []string{"plan-s2-mgr-00000000-1"}
	require.NoError(t, flowrun.Save(path, st))
	out, _, err = runRun(t, "", "show", "plan")
	require.NoError(t, err)
	assert.NotContains(t, out, "last agent run", "no step has a record, so none is named")
}
