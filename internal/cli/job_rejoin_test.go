package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two lines of an outage, on a daemon the test stopped.
var (
	lostLine    = regexp.MustCompile(`(?m)^loom: lost the loom daemon \(rpc: connection to the model lost: .+\); trying for up to 10m0s to follow job \d+ again$`)
	reachedLine = regexp.MustCompile(`(?m)^loom: reached the loom daemon again after (\d+m)?\d+s; following job \d+$`)
)

// liveBuffer is an output a test reads while the command writes it, which
// both of a follower's streams also keep in order (all). With hold set, the
// first write waits until the test closes it, having closed held; gone, when
// set, is what every write after that one fails with.
type liveBuffer struct {
	mu         sync.Mutex
	b          bytes.Buffer
	all        *liveBuffer
	hold, held chan struct{}
	gone       error
	once       sync.Once
}

func (l *liveBuffer) Write(p []byte) (int, error) {
	if l.hold != nil {
		first := false
		l.once.Do(func() { first = true; close(l.held) })
		<-l.hold
		if !first && l.gone != nil {
			return 0, l.gone
		}
	}
	if l.all != nil {
		_, _ = l.all.Write(p)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *liveBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// followerRun is a `loom job` command that follows a job beside the test.
type followerRun struct {
	t                *testing.T
	out, errOut, all *liveBuffer
	sigs             chan os.Signal
	ended            chan error
}

// newFollower is a follower not yet started; its interrupts are the test's.
func newFollower(t *testing.T) *followerRun {
	t.Helper()
	f := &followerRun{t: t, all: &liveBuffer{}, sigs: make(chan os.Signal, 1), ended: make(chan error, 1)}
	f.out, f.errOut = &liveBuffer{all: f.all}, &liveBuffer{all: f.all}
	orig := notifySignals
	notifySignals = func() (<-chan os.Signal, func()) { return f.sigs, func() {} }
	t.Cleanup(func() { notifySignals = orig })
	return f
}

// start runs `loom job args…`. A follower the test left running is
// interrupted at its end.
func (f *followerRun) start(args ...string) *followerRun {
	f.t.Helper()
	root := newJobCmd()
	root.SetOut(f.out)
	root.SetErr(f.errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(args)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.ended <- root.Execute()
	}()
	f.t.Cleanup(func() {
		select {
		case f.sigs <- syscall.SIGTERM:
		default:
		}
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			f.t.Errorf("the follower didn't end when interrupted:\n%s", f.all)
		}
	})
	return f
}

// waitFor waits until the follower has printed text on either stream.
func (f *followerRun) waitFor(text string) {
	f.t.Helper()
	require.Eventually(f.t, func() bool { return strings.Contains(f.all.String(), text) }, 30*time.Second, 5*time.Millisecond,
		"the follower never printed %q", text)
}

// end waits for the follower's end and returns its error.
func (f *followerRun) end() error {
	f.t.Helper()
	select {
	case err := <-f.ended:
		return err
	case <-time.After(60 * time.Second):
		require.Fail(f.t, "the follower never ended", "%s", f.all)
		return nil
	}
}

// endsWith asserts how the follower ended: code, 0 for no error.
func (f *followerRun) endsWith(code int) {
	f.t.Helper()
	err := f.end()
	if code == 0 {
		assert.NoError(f.t, err, "%s", f.all)
		return
	}
	assert.Equal(f.t, code, exitCode(f.t, err), "%s", f.all)
}

// saidOnce asserts that stderr holds one line for the outage's start and one
// for its end.
func (f *followerRun) saidOnce() {
	f.t.Helper()
	assert.Len(f.t, lostLine.FindAllString(f.errOut.String(), -1), 1, "%s", f.errOut)
	assert.Len(f.t, reachedLine.FindAllString(f.errOut.String(), -1), 1, "%s", f.errOut)
}

// jobScript is script for a test's job, whose $1 is the test's directory.
// Its `await F` waits until the test opens F there; it gives up in minutes,
// so a test that fails leaves no process behind for good.
func jobScript(script string) string {
	return `await() { n=0; until [ -e "$1" ] || [ $n -gt 6000 ]; do n=$((n+1)); sleep 0.05; done; }
cd "$1"
` + script
}

// rejoinFixture is a daemon, and the directory its jobs' scripts work in.
func rejoinFixture(t *testing.T) (*testDaemon, string) {
	t.Helper()
	isolateWorkspaces(t)
	pinCaps(t)
	t.Setenv(claudemod.EnvLaunch, "")
	return serveDaemon(t, "true"), t.TempDir()
}

// open opens what a job's script awaits.
func open(t *testing.T, dir, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
}

// submitted queues script as job 1 and waits until it has printed text.
func submitted(t *testing.T, d *testDaemon, dir, script, text string) {
	t.Helper()
	_, _, err := runJob(t, "submit", "-d", "job", "--no-notify", "--", "sh", "-c", jobScript(script), "sh", dir)
	require.NoError(t, err)
	d.waitLog(t, 1, text)
}

// numbered is the lines from first to last, as the numbered job prints them.
func numbered(first, last int) string {
	var b strings.Builder
	for i := first; i <= last; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

// follows are the commands that follow job 1, with the code each ends with
// when that job exits 7, and when the follower can't go on (0 for an error
// that is no *ExitError, which exits 1).
var follows = []struct {
	name    string
	args    []string
	ownCode int
	lost    int
}{
	{"run", nil, 7, 125},
	{"wait", []string{"wait", "1"}, 7, 125},
	{"logs -f", []string{"logs", "-f", "1"}, 0, 0},
}

// startFollow starts the command follows names on a job running script, which
// prints text first: `run` queues it, and the others follow it once it runs.
func startFollow(t *testing.T, d *testDaemon, args []string, dir, script, text string) (*restartable, *followerRun) {
	t.Helper()
	f := newFollower(t)
	if args == nil {
		r := restartableDaemon(t, d)
		f.start("run", "-d", "job", "--", "sh", "-c", jobScript(script), "sh", dir)
		f.waitFor(text)
		return r, f
	}
	submitted(t, d, dir, script, text)
	r := restartableDaemon(t, d)
	f.start(args...)
	f.waitFor(text)
	return r, f
}

// waitRefused waits until the stopped daemon refused the follower.
func (r *restartable) waitRefused(t *testing.T) {
	t.Helper()
	select {
	case <-r.refused:
	case <-time.After(30 * time.Second):
		require.Fail(t, "the follower never tried the stopped daemon")
	}
}

// restart stops the daemon until it has refused the follower, then starts it
// and waits until the follower is back.
func (r *restartable) restart(t *testing.T) {
	t.Helper()
	for len(r.refused) > 0 { // what an earlier stop refused
		<-r.refused
	}
	r.stop()
	r.waitRefused(t)
	r.start()
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.conns) == 1
	}, 30*time.Second, 5*time.Millisecond, "the follower never came back")
}

// A restart of the daemon is a pause in a follower's output: each line comes
// once, the job is started once and its own exit code ends the command. The
// follower joins once and dials after that, and leaves no client open.
func TestJobFollow_CarriesOnAcrossARestart(t *testing.T) {
	const script = `echo run >> runs
lines() { i=$1; while [ $i -le $2 ]; do echo line $i; i=$((i+1)); done; }
lines 1 5; await away; lines 6 10; await back; lines 11 15; exit 7`
	for _, tc := range follows {
		t.Run(tc.name, func(t *testing.T) {
			d, dir := rejoinFixture(t)
			r, f := startFollow(t, d, tc.args, dir, script, "line 5\n")

			r.stop()
			r.waitRefused(t)
			open(t, dir, "away")
			d.waitLog(t, 1, "line 10\n")
			assert.Equal(t, numbered(1, 5), f.out.String(), "nothing is copied while the daemon is away")
			r.start()
			f.waitFor("line 10\n")
			open(t, dir, "back")

			f.endsWith(tc.ownCode)
			assert.Equal(t, numbered(1, 15), f.out.String())
			f.saidOnce()
			runs, err := os.ReadFile(filepath.Join(dir, "runs"))
			require.NoError(t, err)
			assert.Equal(t, "run\n", string(runs), "the job was started once")
			assert.Len(t, d.jobs(), 1, "and submitted once")
			joins, dials, left := r.counts()
			assert.Equal(t, 1, joins, "a lost daemon is only dialed")
			assert.Greater(t, dials, 1)
			assert.Zero(t, left, "every client is closed")
		})
	}
}

// A job still waiting when the daemon goes is followed to its start and its
// end all the same.
func TestJobFollow_CarriesOnWithAJobThatWaits(t *testing.T) {
	const script = `echo run >> runs; echo out; exit 7`
	for _, state := range []struct {
		name, flag, says string
		state            sched.State
		losses           int
	}{
		{"queued", "--cpus=1", "loom: job 2 queued (1st in line, 1 running)\n", sched.Queued, 1},
		{"held", "--after=1", "loom: job 2 held: runs after job 1 (running)\n", sched.Held, 2},
	} {
		for _, command := range []string{"run", "wait"} {
			t.Run(command+" of a "+state.name+" job", func(t *testing.T) {
				d, dir := rejoinFixture(t)
				_, _, err := runJob(t, "submit", "-d", "hog", "--exclusive", "--no-notify", "--", "sh", "-c", jobScript("echo up; await hog"), "sh", dir)
				require.NoError(t, err)
				d.waitLog(t, 1, "up")
				line := []string{"-d", "next", state.flag, "--", "sh", "-c", jobScript(script), "sh", dir}
				args := append([]string{"run"}, line...)
				if command == "wait" {
					_, _, err := runJob(t, append([]string{"submit", "--no-notify"}, line...)...)
					require.NoError(t, err)
					args = []string{"wait", "2"}
				}
				r := restartableDaemon(t, d)
				f := newFollower(t).start(args...)
				f.waitFor(state.says)

				for range state.losses {
					r.restart(t)
					f.waitFor("loom: reached the loom daemon again")
				}
				require.Equal(t, state.state, d.job(2).State, "it waited all the while")
				open(t, dir, "hog")

				f.endsWith(7)
				assert.Equal(t, "out\n", f.out.String())
				f.saidOnce()
				assert.Equal(t, 1, strings.Count(f.errOut.String(), state.says), "%s", f.errOut)
				assert.Regexp(t, `(?s)reached the loom daemon again.*loom: job 2 started \S+ after job 1 ended|(?s)reached the loom daemon again.*loom: job 2 started after `, f.errOut.String())
				runs, err := os.ReadFile(filepath.Join(dir, "runs"))
				require.NoError(t, err)
				assert.Equal(t, "run\n", string(runs))
				assert.Len(t, d.jobs(), 2)
				joins, _, _ := r.counts()
				assert.Equal(t, 1, joins)
			})
		}
	}
}

// A daemon lost before it answered the submission may have queued the job:
// nothing is sent again, and nothing is dialed.
func TestJobRun_ALossBeforeTheAnswerIsNeverSubmittedAgain(t *testing.T) {
	d, _ := rejoinFixture(t)
	r := restartableDaemon(t, d)
	r.joinThrough = func(nc io.ReadWriteCloser) io.ReadWriteCloser {
		return &frameEdit{ReadWriteCloser: nc, edit: func(frame []byte) ([]byte, bool) {
			if isEvent(frame, "Reply") {
				return nil, true
			}
			return frame, false
		}}
	}

	_, errOut, err := runJob(t, "run", "-d", "quick", "--", "true")

	exit := exitOf(t, err)
	assert.Equal(t, 125, exit.Code)
	assert.Contains(t, exit.Msg, "the job may be queued (loom job list shows it)")
	assert.Empty(t, errOut)
	d.waitFinished(t, 1)
	assert.Len(t, d.jobs(), 1, "one job")
	joins, dials, _ := r.counts()
	assert.Equal(t, 1, joins)
	assert.Zero(t, dials)
}

// A daemon lost once it answered, before the job's first view, is reached
// again and the job followed to its own code.
func TestJobRun_ALossBeforeTheFirstViewIsFollowed(t *testing.T) {
	d, _ := rejoinFixture(t)
	r := restartableDaemon(t, d)
	r.joinThrough = func(nc io.ReadWriteCloser) io.ReadWriteCloser { return queueBlind(nc, true) }

	out, errOut, err := runJob(t, "run", "-d", "quick", "--", "sh", "-c", "echo out; exit 7")

	assert.Equal(t, 7, exitCode(t, err))
	assert.Equal(t, "out\n", out)
	assert.Len(t, lostLine.FindAllString(errOut, -1), 1, errOut)
	assert.Len(t, reachedLine.FindAllString(errOut, -1), 1, errOut)
	assert.Len(t, d.jobs(), 1)
}

// editQueue is a connection whose client sees the queue as edit leaves it.
func editQueue(t *testing.T, edit func(*core.QueueView)) func(io.ReadWriteCloser) io.ReadWriteCloser {
	return func(nc io.ReadWriteCloser) io.ReadWriteCloser {
		return &frameEdit{ReadWriteCloser: nc, edit: func(frame []byte) ([]byte, bool) {
			if !isEvent(frame, "QueueChanged") {
				return frame, false
			}
			var (
				f  rpc.Frame
				ev core.QueueChanged
			)
			if !assert.NoError(t, json.Unmarshal(frame, &f)) || !assert.NoError(t, json.Unmarshal(f.Data, &ev)) {
				return frame, true
			}
			edit(&ev.View)
			data, err := json.Marshal(ev)
			assert.NoError(t, err)
			f.Data = data
			edited, err := json.Marshal(f)
			assert.NoError(t, err)
			return append(edited, '\n'), false
		}}
	}
}

// The check that the daemon took the job's locks waits for the first view,
// on whichever connection it comes.
func TestJobRun_ChecksTheLocksOnTheFirstViewAfterARejoin(t *testing.T) {
	run := func(t *testing.T, r *restartable, dir string) (string, error) {
		r.joinThrough = func(nc io.ReadWriteCloser) io.ReadWriteCloser { return queueBlind(nc, true) }
		out, _, err := runJob(t, "run", "-d", "job", "--lock", "port:4300", "--", "sh", "-c", jobScript("await end; echo out; exit 7"), "sh", dir)
		return out, err
	}
	t.Run("a daemon that ignores them", func(t *testing.T) { // the job runs until it is cancelled
		d, dir := rejoinFixture(t)
		r := restartableDaemon(t, d)
		r.dialThrough = editQueue(t, func(q *core.QueueView) {
			for i := range q.Jobs {
				q.Jobs[i].Locks = nil
			}
		})
		out, err := run(t, r, dir)
		exit := exitOf(t, err)
		assert.Equal(t, 125, exit.Code)
		assert.Contains(t, exit.Msg, "ignores --lock, so job 1 was cancelled")
		assert.Empty(t, out)
		assert.Equal(t, sched.Cancelled, d.waitFinished(t, 1).State)
	})
	t.Run("a daemon that took them", func(t *testing.T) {
		d, dir := rejoinFixture(t)
		open(t, dir, "end")
		out, err := run(t, restartableDaemon(t, d), dir)
		assert.Equal(t, 7, exitCode(t, err))
		assert.Equal(t, "out\n", out)
	})
}

// requeuedScript is a job whose first attempt never ends by itself, and whose
// second exits 7.
const requeuedScript = `if [ ! -e second ]; then
  : > second; echo first 1; await more; echo first 2; await never
fi
echo second 1; await end; echo second 2; exit 7`

// requeue kills job 1 for its next attempt and waits until that has begun.
func requeue(t *testing.T, d *testDaemon) {
	t.Helper()
	require.Eventually(t, func() bool { return d.loop.RequeueJobForTest(1, "memory ran short") }, 30*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool { return d.job(1).Attempt == 1 }, 30*time.Second, 20*time.Millisecond)
	d.waitLog(t, 1, "second 1\n")
}

// requeuedLine is what a follower says of requeue.
const requeuedLine = "loom: job 1 requeued: memory ran short; following its next attempt\n"

// assertRequeueOrder asserts that the old attempt's output comes before the
// line about the requeue, and the new one's after it.
func (f *followerRun) assertRequeueOrder() {
	f.t.Helper()
	assert.Equal(f.t, "first 1\nfirst 2\nsecond 1\nsecond 2\n", f.out.String(), "each attempt's lines once")
	all := f.all.String()
	require.Equal(f.t, 1, strings.Count(all, requeuedLine), "%s", all)
	before, after, _ := strings.Cut(all, requeuedLine)
	assert.Contains(f.t, before, "first 2\n")
	assert.Contains(f.t, after, "second 1\n")
}

// A job requeued while the daemon was away: the old attempt's last lines are
// in a renamed log, and the new one's are where the old one's were.
func TestJobFollow_ARequeueWhileTheDaemonIsAway(t *testing.T) {
	d, dir := rejoinFixture(t)
	r, f := startFollow(t, d, nil, dir, requeuedScript, "first 1\n")

	r.stop()
	r.waitRefused(t)
	open(t, dir, "more")
	d.waitLog(t, 1, "first 2\n")
	requeue(t, d)
	r.start()
	f.waitFor("second 1\n")
	open(t, dir, "end")

	f.endsWith(7)
	f.assertRequeueOrder()
	f.saidOnce()
}

// A job requeued between two looks of the follower, with the daemon there:
// here its stderr is held at the first line, so it looks at nothing until the
// next attempt has printed.
func TestJobFollow_ARequeueBetweenTwoLooks(t *testing.T) {
	d, dir := rejoinFixture(t)
	submitted(t, d, dir, requeuedScript, "first 1\n")
	f := newFollower(t)
	f.errOut.hold, f.errOut.held = make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(f.errOut.hold) })
	f.start("wait", "1")
	t.Cleanup(release) // before start's, which waits for the follower's end
	select {
	case <-f.errOut.held: // the first look has copied, and reports how the job was sized
	case <-time.After(30 * time.Second):
		require.Fail(t, "the follower said nothing", "%s", f.all)
	}

	open(t, dir, "more")
	d.waitLog(t, 1, "first 2\n")
	requeue(t, d)
	release()
	f.waitFor("second 1\n")
	open(t, dir, "end")

	f.endsWith(7)
	f.assertRequeueOrder()
}

// followRunning is startFollow of a job that runs until the test ends.
func followRunning(t *testing.T, args []string) (*testDaemon, *restartable, *followerRun) {
	t.Helper()
	d, dir := rejoinFixture(t)
	r, f := startFollow(t, d, args, dir, "echo up; await end", "up\n")
	t.Cleanup(func() { open(t, dir, "end") })
	return d, r, f
}

// lostWith asserts that a follower that can't go on ended with want as its
// line: on stderr and with 125 for `run` and `wait`, as its error for
// `logs -f`, which exits 1.
func (f *followerRun) lostWith(code int, want string) {
	f.t.Helper()
	err := f.end()
	if code != 0 {
		assert.Equal(f.t, code, exitCode(f.t, err))
		assert.Regexp(f.t, `(?m)^loom: `+want+`\n\z`, f.errOut.String())
		return
	}
	require.Error(f.t, err, "%s", f.all)
	var exit *ExitError
	assert.False(f.t, errors.As(err, &exit), "logs exits 1")
	assert.Regexp(f.t, `^`+want+`$`, err.Error())
}

func TestJobFollow_GivesUpAtTheBound(t *testing.T) {
	for _, tc := range follows {
		t.Run(tc.name, func(t *testing.T) {
			_, r, f := followRunning(t, tc.args)
			cutRejoinFor(t, 300*time.Millisecond)
			r.stop()
			f.lostWith(tc.lost, `the loom daemon has been out of reach for 300ms: .+; job 1 may still be running \(loom job wait 1 follows it again\)`)
			joins, _, _ := r.counts()
			assert.Equal(t, 1, joins)
		})
	}
}

// With no way to dial, a loss is final.
func TestJobFollow_WithNoDialALossIsFinal(t *testing.T) {
	_, r, f := followRunning(t, []string{"wait", "1"})
	Dial = nil // restartableDaemon puts the old one back
	r.stop()
	f.lostWith(125, `lost the loom daemon: rpc: connection to the model lost: .+; job 1 may still be running \(loom job wait 1 follows it again\)`)
	assert.NotContains(t, f.errOut.String(), "trying")
}

// A daemon that takes every connection and drops it is one outage: it is said
// once, and the bound still ends it.
func TestJobFollow_ADaemonThatDropsEveryConnectionIsNotFollowedForEver(t *testing.T) {
	_, r, f := followRunning(t, []string{"wait", "1"})
	cutRejoinFor(t, 3*time.Second)
	r.mu.Lock()
	r.drops = 1 << 30
	r.mu.Unlock()
	r.drop()

	f.lostWith(125, `the loom daemon has been out of reach for 3s: .+; job 1 may still be running \(loom job wait 1 follows it again\)`)
	assert.Equal(t, 1, strings.Count(f.errOut.String(), "loom: lost the loom daemon ("), "%s", f.errOut)
	assert.Equal(t, 1, strings.Count(f.errOut.String(), "loom: reached the loom daemon again after "), "%s", f.errOut)
	_, dials, _ := r.counts()
	assert.Greater(t, dials, 1, "it went on trying")
}

// A connection lost again soon after it came back goes on with the same
// outage; one lost later begins another, which is said again. Either way the
// job is submitted once and each of its lines printed once.
func TestJobFollow_ALossSoonAfterARejoinIsTheSameOutage(t *testing.T) {
	for _, tc := range []struct {
		same time.Duration
		said int
	}{{sameOutage, 1}, {0, 4}} {
		t.Run(tc.same.String(), func(t *testing.T) {
			defer func(old time.Duration) { sameOutage = old }(sameOutage)
			d, dir := rejoinFixture(t)
			r, f := startFollow(t, d, nil, dir, "echo up; await end; echo down; exit 7", "up\n")
			sameOutage = tc.same
			r.mu.Lock()
			r.drops = 3
			r.mu.Unlock()
			r.drop()
			require.Eventually(t, func() bool { _, dials, _ := r.counts(); return dials == 4 }, 30*time.Second, 10*time.Millisecond)
			open(t, dir, "end")

			f.endsWith(7)
			assert.Equal(t, "up\ndown\n", f.out.String())
			assert.Len(t, d.jobs(), 1)
			assert.Len(t, lostLine.FindAllString(f.errOut.String(), -1), tc.said, "%s", f.errOut)
			assert.Len(t, reachedLine.FindAllString(f.errOut.String(), -1), tc.said, "%s", f.errOut)
		})
	}
}

// A daemon of another protocol can't be talked to however long one waits.
func TestJobFollow_ADaemonOfAnotherProtocolEndsItAtOnce(t *testing.T) {
	for _, tc := range follows {
		t.Run(tc.name, func(t *testing.T) {
			_, r, f := followRunning(t, tc.args)
			r.mu.Lock()
			r.dialErr = &rpc.MismatchError{Peer: &rpc.Hello{Protocol: 99}}
			r.mu.Unlock()
			r.stop()
			f.lostWith(tc.lost, fmt.Sprintf(`the loom daemon that runs now can't talk to this loom \(rpc: protocol mismatch: the server speaks 99, this client %d\); `+
				`job 1 may still be running: loom job wait 1, run again, follows it`, rpc.Protocol))
			_, dials, _ := r.counts()
			assert.Equal(t, 1, dials, "it tried once")
		})
	}
}

// awayLine is the last line of a follower interrupted while the daemon is
// away: there is nobody to ask for a message.
const awayLine = "loom: job 1 may still be running; no message was asked for: the loom daemon is away (loom job wait 1 follows it again)\n"

func TestJobFollow_AnInterruptWhileAwayEndsItAtOnce(t *testing.T) {
	for _, tc := range follows {
		t.Run("in a pause of "+tc.name, func(t *testing.T) {
			_, r, f := followRunning(t, tc.args)
			rejoinFirst, rejoinMax = 5*time.Minute, 5*time.Minute // restartableDaemon puts them back
			r.stop()
			f.waitFor("loom: lost the loom daemon (")
			f.sigs <- syscall.SIGTERM

			f.endsWith(143)
			if tc.lost == 0 {
				assert.NotContains(t, f.errOut.String(), "message", "logs asks for none")
				return
			}
			assert.True(t, strings.HasSuffix(f.errOut.String(), awayLine), "%s", f.errOut)
			assert.NotContains(t, f.errOut.String(), "job 1 continues")
		})
	}
	t.Run("in a dial that hangs", func(t *testing.T) {
		_, r, f := followRunning(t, []string{"wait", "1"})
		dialing, answer, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
		connect := Dial
		Dial = func() (*rpc.Client, error) { // restartableDaemon puts the old one back
			close(dialing)
			<-answer
			defer close(answered)
			return connect()
		}
		r.drop()
		select {
		case <-dialing:
		case <-time.After(30 * time.Second):
			require.Fail(t, "the follower never dialed")
		}
		f.sigs <- os.Interrupt

		f.endsWith(130)
		assert.True(t, strings.HasSuffix(f.errOut.String(), awayLine), "%s", f.errOut)
		close(answer)
		<-answered
		require.Eventually(t, func() bool { _, _, left := r.counts(); return left == 0 }, 30*time.Second, 10*time.Millisecond,
			"the client that came too late is closed")
	})
}

// A job the daemon no longer lists when the follower is back, and whose folder
// holds no result, has no outcome to give.
func TestJobFollow_AJobGoneAfterARejoin(t *testing.T) {
	for _, tc := range follows {
		t.Run(tc.name, func(t *testing.T) {
			_, r, f := followRunning(t, tc.args)
			r.mu.Lock()
			r.dialThrough = editQueue(t, func(q *core.QueueView) { q.Jobs = nil })
			r.mu.Unlock()
			r.drop()
			f.lostWith(tc.lost, goneText)
		})
	}
}

// An interrupt is answered before more output goes out, unless the job is
// already seen to have ended: then its outcome and its own code stand.
func TestJobFollow_AnInterruptComesBeforeTheOutput(t *testing.T) {
	d, dir := rejoinFixture(t)
	submitted(t, d, dir, "echo up; await end; exit 7", "up\n")
	follow := func() (string, string, error) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var out, errOut bytes.Buffer
		c := &client{Client: d.client, errOut: &errOut, ctx: ctx}
		err := c.follow(&out, 1, func() os.Signal { return syscall.SIGTERM }, nil)
		return out.String(), errOut.String(), err
	}
	require.Equal(t, sched.Running, d.job(1).State)

	out, errOut, err := follow()
	assert.Equal(t, 143, exitCode(t, err))
	assert.Empty(t, out)
	assert.Equal(t, "loom: job 1 continues (loom job wait 1 follows it again)\n", errOut)

	open(t, dir, "end")
	d.waitFinished(t, 1)
	out, errOut, err = follow()
	assert.Equal(t, 7, exitCode(t, err))
	assert.Equal(t, "up\n", out)
	assert.Regexp(t, `^loom: job 1 failed in \S+ \(exit 7\)\n$`, errOut)
}

// `wait` that can't reach the daemon at first did not see the job, whose own
// exit code 1 would be; a command line it can't read is a usage error.
func TestJobWait_ADaemonItCannotJoinExits125(t *testing.T) {
	old := Join
	t.Cleanup(func() { Join = old })
	Join = func() (*rpc.Client, error) { return nil, errors.New("no daemon to join") }

	_, _, err := runJob(t, "wait", "14")
	exit := exitOf(t, err)
	assert.Equal(t, 125, exit.Code)
	assert.Equal(t, "loom: job 14 was not followed: no daemon to join; loom job wait 14 tries again", exit.Msg)

	_, _, err = runJob(t, "wait", "soon")
	require.EqualError(t, err, `"soon" is not a job ID`)
	assert.False(t, errors.As(err, &exit), "a usage error exits 1")

	_, _, err = runJob(t, "logs", "14")
	require.EqualError(t, err, "no daemon to join")
	assert.False(t, errors.As(err, &exit), "logs keeps exit 1")
}

// A client given up for another is closed, though its connection still stands
// (it could not read an event), and withDaemon closes the one its work holds
// at its end.
func TestWithDaemon_ClosesTheClientsItIsDoneWith(t *testing.T) {
	d, _ := rejoinFixture(t)
	r := restartableDaemon(t, d)
	var garble atomic.Bool
	r.joinThrough = func(nc io.ReadWriteCloser) io.ReadWriteCloser {
		return &frameEdit{ReadWriteCloser: nc, edit: func(frame []byte) ([]byte, bool) {
			if garble.Load() && isEvent(frame, "QueueChanged") {
				return []byte(`{"event":"QueueChanged","data":"garbled"}` + "\n"), false
			}
			return frame, false
		}}
	}
	c := &cobra.Command{}
	c.SetErr(io.Discard)

	err := withDaemon(c, func(held *client) error {
		garble.Store(true)
		d.client.SubmitJob(sched.Submit{Description: "job", Argv: []string{"true"}, Cwd: t.TempDir()}, sessionReq)
		require.Eventually(t, func() bool { return held.Err() != nil }, 30*time.Second, 5*time.Millisecond)
		_, _, left := r.counts()
		require.Equal(t, 1, left, "its connection still stands")
		lost := held.Client
		require.NoError(t, held.reach(&outage{since: time.Now(), wait: rejoinFirst}))
		assert.NotSame(t, lost, held.Client)
		assert.NoError(t, held.Err())
		_, _, left = r.counts()
		assert.Equal(t, 1, left, "the lost client is closed")
		return nil
	})

	require.NoError(t, err)
	_, _, left := r.counts()
	assert.Zero(t, left, "and the last one at the end")
}
