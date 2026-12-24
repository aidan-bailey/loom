package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// logEnd is what `wait --for` prints of a log at path that holds lines, all of
// which it shows, written out here rather than taken from core.LogEnd.
func logEnd(path string, lines ...string) string {
	noun := "lines"
	if len(lines) == 1 {
		noun = "line"
	}
	return fmt.Sprintf("Log: %s (%d %s). Last %d %s:\n\n%s\n", path, len(lines), noun, len(lines), noun, strings.Join(lines, "\n"))
}

// queued submits script with flags as the daemon's next job, id.
func queued(t *testing.T, id sched.JobID, dir, script string, flags ...string) {
	t.Helper()
	args := append([]string{"submit", "-d", "job", "--no-notify"}, flags...)
	out, _, err := runJob(t, append(args, "--", "sh", "-c", jobScript(script), "sh", dir)...)
	require.NoError(t, err)
	require.Contains(t, out, fmt.Sprintf("job %d ", id))
}

// joined waits until a command has joined the daemon.
func (r *restartable) joined(t *testing.T) {
	t.Helper()
	select {
	case <-r.joins:
	case <-time.After(30 * time.Second):
		require.Fail(t, "the command never joined the daemon")
	}
}

// A job that hasn't ended at the bound: where it stands and how to go on,
// alone, and an exit code that is not a job's own.
func TestJobWaitFor_AJobThatHasNotEnded(t *testing.T) {
	d, dir := rejoinFixture(t)
	t.Cleanup(func() { open(t, dir, "end") })
	queued(t, 1, dir, "echo up; await end", "--exclusive")
	d.waitLog(t, 1, "up\n")
	for id := sched.JobID(2); id <= 4; id++ {
		queued(t, id, dir, "true", "--cpus=1")
	}
	queued(t, 5, dir, "true", "--after=1")

	for _, tc := range []struct{ name, id, stands string }{
		{"running", "1", `running \d+s`},
		{"queued", "4", `queued \(3rd in line\)`},
		{"held", "5", `held: runs after job 1 \(running\)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			began := time.Now()
			out, errOut, err := runJob(t, "wait", tc.id, "--for", "3")
			took := time.Since(began)

			assert.Equal(t, 75, exitCode(t, err))
			assert.Empty(t, out)
			assert.Regexp(t, `^loom: job `+tc.id+` hasn't ended after 3 s: `+tc.stands+`\. Go on with loom job wait `+tc.id+` --for 3\n$`, errOut)
			assert.GreaterOrEqual(t, took, 3*time.Second)
		})
	}
}

// A queued job with no room is said to have none, with what to do about it: its
// place in line says nothing of when it starts, and to a submitter that takes no
// messages nobody else says so. A queued job that has room, and a job that runs,
// stand as they do.
func TestJobWaitFor_AJobWithNoRoom(t *testing.T) {
	d, dir := rejoinFixture(t)
	t.Cleanup(func() { open(t, dir, "end") })
	queued(t, 1, dir, "echo up; await end", "--exclusive")
	d.waitLog(t, 1, "up\n")
	queued(t, 2, dir, "true", "--cpus=1")
	queued(t, 3, dir, "true", "--cpus=1")
	r := restartableDaemon(t, d)
	r.joinThrough = editQueue(t, func(q *core.QueueView) {
		for i := range q.Jobs {
			if q.Jobs[i].ID != 3 {
				q.Jobs[i].NoRoom, q.Jobs[i].Waiting = true, "needs ~12 GB at its peak (the host leaves 8 with no job running)"
			}
		}
	})

	for id, stands := range map[int]string{
		1: `running \S+`,
		2: `it cannot start as it is: needs ~12 GB at its peak \(the host leaves 8 with no job running\), and no running job's end changes that; ` +
			`if the command needs less, cancel it \(loom job cancel 2\) and submit it again with --mem`,
		3: `queued \(2nd in line\)`,
	} {
		out, errOut, err := runJob(t, "wait", fmt.Sprint(id), "--for", "3")

		assert.Equal(t, 75, exitCode(t, err))
		assert.Empty(t, out)
		assert.Regexp(t, fmt.Sprintf(`^loom: job %d hasn't ended after 3 s: %s\. Go on with loom job wait %d --for 3\n$`, id, stands, id), errOut)
	}
}

// The bound is a time, counted from the command's start: a wait that has it
// behind it when the daemon is joined looks at the job once, and gives a job
// that has ended its own end.
func TestJobWaitFor_CountsFromTheCommandsStart(t *testing.T) {
	var f waitFlags
	c := &cobra.Command{}
	f.add(c)
	require.NoError(t, c.ParseFlags([]string{"--for", "3600"}))
	began := time.Now().Add(-2 * time.Hour)
	w, err := f.bound(c, "1", began)
	require.NoError(t, err)
	require.Equal(t, began.Add(time.Hour), w.deadline)
	w.id = 1

	d, dir := rejoinFixture(t)
	submitted(t, d, dir, "echo up; await end; exit 7", "up\n")
	t.Cleanup(func() { open(t, dir, "end") })
	wait := func() (string, string, error) {
		var out, errOut bytes.Buffer
		c := &client{Client: d.client, errOut: &errOut, ctx: context.Background()}
		ended := make(chan error, 1)
		go func() { ended <- c.waitFor(&out, *w, nil) }()
		select {
		case err := <-ended:
			return out.String(), errOut.String(), err
		case <-time.After(60 * time.Second):
			require.Fail(t, "it waited on")
			return "", "", nil
		}
	}

	out, errOut, err := wait()
	assert.Equal(t, 75, exitCode(t, err))
	assert.Empty(t, out)
	assert.Regexp(t, `^loom: job 1 hasn't ended after 3600 s: running \S+\. Go on with loom job wait 1 --for 3600\n$`, errOut)

	open(t, dir, "end")
	d.waitFinished(t, 1)
	out, errOut, err = wait()
	assert.Equal(t, 7, exitCode(t, err))
	assert.Equal(t, logEnd(filepath.Join(d.jobDir(1), sched.LogFile), "up"), out)
	assert.Regexp(t, `^loom: job 1 failed in \S+ \(exit 7\)\n$`, errOut)
}

// A job that has ended by the bound: the end of its log on stdout, how it ended
// on stderr, and its own exit code, 75 included.
func TestJobWaitFor_AJobThatHasEnded(t *testing.T) {
	d, dir := rejoinFixture(t)
	r := restartableDaemon(t, d)
	ends := []struct {
		script string
		code   int
		line   string
	}{
		{"exit 0", 0, `done in \S+ \(exit 0\)`},
		{"exit 7", 7, `failed in \S+ \(exit 7\)`},
		{"exit 75", 75, `failed in \S+ \(exit 75\)`},
		{"kill -KILL $$", 137, `was killed by SIGKILL after \S+`},
	}
	for i, end := range ends {
		queued(t, sched.JobID(i+1), dir, "echo one; echo two; "+end.script)
		d.waitFinished(t, sched.JobID(i+1))
	}
	t.Run("with its own code", func(t *testing.T) {
		for i, end := range ends {
			id := sched.JobID(i + 1)
			out, errOut, err := runJob(t, "wait", fmt.Sprint(id), "--for", "600")
			if end.code == 0 {
				assert.NoError(t, err)
			} else {
				assert.Equal(t, end.code, exitCode(t, err))
			}
			path := filepath.Join(d.jobDir(id), sched.LogFile)
			assert.Equal(t, logEnd(path, "one", "two"), out)
			assert.Equal(t, core.LogEnd(path, defaultTail)+"\n", out, "as a message has it")
			assert.Regexp(t, fmt.Sprintf(`^loom: job %d %s\n$`, id, end.line), errOut)
		}
	})
	t.Run("lost", func(t *testing.T) {
		r.mu.Lock()
		r.joinThrough = editQueue(t, func(q *core.QueueView) {
			for i := range q.Jobs {
				q.Jobs[i].State, q.Jobs[i].Failure = sched.Lost, "its runner died"
			}
		})
		r.mu.Unlock()
		out, errOut, err := runJob(t, "wait", "1", "--for", "600")
		assert.Equal(t, 125, exitCode(t, err))
		assert.Equal(t, logEnd(filepath.Join(d.jobDir(1), sched.LogFile), "one", "two"), out)
		assert.Equal(t, "loom: job 1 was lost: its runner died\n", errOut)
	})
}

// A job that ends before the bound ends the wait then, which has printed
// nothing until it, whatever the job did.
func TestJobWaitFor_AJobThatEndsMeanwhile(t *testing.T) {
	d, dir := rejoinFixture(t)
	queued(t, 1, dir, "echo hog; await hog", "--exclusive")
	d.waitLog(t, 1, "hog\n")
	queued(t, 2, dir, "echo up; await end; echo down; exit 7", "--cpus=1")
	t.Cleanup(func() { open(t, dir, "hog"); open(t, dir, "end") })
	r := restartableDaemon(t, d)
	f := newFollower(t).start("wait", "2", "--for", "600")
	r.joined(t)

	open(t, dir, "hog")
	d.waitLog(t, 2, "up\n")
	time.Sleep(5 * logPoll) // a follower with output of its own has copied it
	assert.Empty(t, f.all.String())
	open(t, dir, "end")

	f.endsWith(7)
	assert.Equal(t, logEnd(filepath.Join(d.jobDir(2), sched.LogFile), "up", "down"), f.out.String())
	assert.Regexp(t, `^loom: job 2 failed in \S+ \(exit 7\)\n$`, f.errOut.String())
}

// A job that left the list ends the wait with the result kept of it; one with
// no output, and one never issued, have no log to print.
func TestJobWaitFor_AJobWithNoViewOrNoLog(t *testing.T) {
	d, dir := rejoinFixture(t)
	queued(t, 1, dir, "echo out; exit 7")
	d.waitFinished(t, 1)
	d.leaves(t, 1)
	path := filepath.Join(d.jobDir(1), sched.LogFile)
	wait := func(t *testing.T, id string, code int) (string, string) {
		out, errOut, err := runJob(t, "wait", id, "--for", "600")
		assert.Equal(t, code, exitCode(t, err))
		return out, errOut
	}

	t.Run("kept", func(t *testing.T) {
		out, errOut := wait(t, "1", 7)
		assert.Equal(t, logEnd(path, "out"), out)
		assert.Regexp(t, `^loom: job 1 failed in \S+ \(exit 7\)\n$`, errOut)
	})
	t.Run("its log can't be read", func(t *testing.T) {
		queued(t, 3, dir, "echo out")
		d.waitFinished(t, 3)
		log := filepath.Join(d.jobDir(3), sched.LogFile)
		require.NoError(t, os.Remove(log))
		require.NoError(t, os.Mkdir(log, 0o700)) // a directory opens, then fails to read
		out, errOut, err := runJob(t, "wait", "3", "--for", "600")
		assert.NoError(t, err, "the exit stays the job's own")
		assert.Regexp(t, `^Log: \S+/3/output\.log \(could not be read: .+\)\n$`, out)
		assert.Regexp(t, `^loom: job 3 done in \S+ \(exit 0\)\n$`, errOut)
	})
	t.Run("kept, its log gone", func(t *testing.T) {
		require.NoError(t, os.Remove(path))
		out, errOut := wait(t, "1", 7)
		assert.Empty(t, out)
		assert.Regexp(t, `^loom: job 1's output is gone\nloom: job 1 failed in \S+ \(exit 7\)\n$`, errOut)
	})
	t.Run("no longer kept", func(t *testing.T) {
		d.forget(t, 1)
		out, errOut := wait(t, "1", 125)
		assert.Empty(t, out)
		assert.Equal(t, "loom: "+goneText+"\n", errOut)
	})
	t.Run("never issued", func(t *testing.T) {
		out, errOut := wait(t, "99", 125)
		assert.Empty(t, out)
		assert.Equal(t, "loom: there is no job 99\n", errOut)
	})
	t.Run("never started", func(t *testing.T) {
		t.Cleanup(func() { open(t, dir, "end") })
		queued(t, 4, dir, "echo up; await end", "--exclusive")
		d.waitLog(t, 4, "up\n")
		queued(t, 5, dir, "true")
		_, _, err := runJob(t, "cancel", "5")
		require.NoError(t, err)
		out, errOut := wait(t, "5", 125)
		assert.Empty(t, out)
		assert.Equal(t, "loom: job 5 was cancelled with loom job cancel\n", errOut)
	})
}

// --tail says how many of the log's last lines are printed, 20 without it, as
// for a submission's message.
func TestJobWaitFor_Tail(t *testing.T) {
	d, dir := rejoinFixture(t)
	queued(t, 1, dir, "i=1; while [ $i -le 30 ]; do echo line $i; i=$((i+1)); done")
	d.waitFinished(t, 1)
	head := "Log: " + filepath.Join(d.jobDir(1), sched.LogFile) + " (30 lines)."
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, head + " Last 20 lines:\n\n" + numbered(11, 30)},
		{[]string{"--tail", "2"}, head + " Last 2 lines:\n\nline 29\nline 30\n"},
		{[]string{"--tail", "0"}, head + "\n"},
		{[]string{"--tail", "200"}, head + " Last 30 lines:\n\n" + numbered(1, 30)},
	} {
		out, _, err := runJob(t, append([]string{"wait", "1", "--for", "600"}, tc.args...)...)
		require.NoError(t, err)
		assert.Equal(t, tc.want, out, tc.args)
	}
}

// A daemon away at the bound leaves open how the job stands: the wait ends
// then, however it is trying to reach the daemon, and the bound of an outage
// doesn't end it before.
func TestJobWaitFor_TheDaemonIsAwayAtTheBound(t *testing.T) {
	const away = "loom: job 1 may still be running: the loom daemon is away. Go on with loom job wait 1 --for 2\n"
	for _, tc := range []struct {
		name string
		set  func(t *testing.T)
	}{
		{"trying often", func(*testing.T) {}},
		{"past the bound of an outage", func(t *testing.T) { cutRejoinFor(t, 50*time.Millisecond) }},
		{"in a pause", func(*testing.T) { rejoinFirst, rejoinMax = 5*time.Minute, 5*time.Minute }}, // restartableDaemon puts them back
		{"in a dial that hangs", func(t *testing.T) {
			answer := make(chan struct{})
			t.Cleanup(func() { close(answer) })
			Dial = func() (*rpc.Client, error) { // restartableDaemon puts the old one back
				<-answer
				return nil, errors.New("too late")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir := rejoinFixture(t)
			submitted(t, d, dir, "echo up; await end", "up\n")
			t.Cleanup(func() { open(t, dir, "end") })
			r := restartableDaemon(t, d)
			tc.set(t)
			join := Join // restartableDaemon puts the old one back
			Join = func() (*rpc.Client, error) {
				c, err := join()
				r.stop() // before the first look, however slow the host is
				return c, err
			}
			began := time.Now()
			f := newFollower(t).start("wait", "1", "--for", "2")

			f.endsWith(75)
			assert.GreaterOrEqual(t, time.Since(began), 2*time.Second)
			assert.Empty(t, f.out.String())
			assert.Equal(t, away, f.errOut.String())
		})
	}
}

// A daemon that comes back within the bound goes unsaid, and a job that ended
// meanwhile ends the wait.
func TestJobWaitFor_TheDaemonComesBack(t *testing.T) {
	d, dir := rejoinFixture(t)
	submitted(t, d, dir, "echo up; await end; exit 7", "up\n")
	t.Cleanup(func() { open(t, dir, "end") })
	r := restartableDaemon(t, d)
	f := newFollower(t).start("wait", "1", "--for", "600")
	r.joined(t)
	r.restart(t)
	r.stop()
	r.waitRefused(t)
	open(t, dir, "end")
	d.waitFinished(t, 1)
	r.start()

	f.endsWith(7)
	assert.Equal(t, logEnd(filepath.Join(d.jobDir(1), sched.LogFile), "up"), f.out.String())
	assert.Regexp(t, `^loom: job 1 failed in \S+ \(exit 7\)\n$`, f.errOut.String())
}

// A daemon this loom can't talk to, or can't join, is not waited for: that is
// not a job that goes on, whose code asks for another call.
func TestJobWaitFor_ADaemonItCannotFollowOnExits125(t *testing.T) {
	d, dir := rejoinFixture(t)
	submitted(t, d, dir, "echo up; await end", "up\n")
	t.Cleanup(func() { open(t, dir, "end") })
	r := restartableDaemon(t, d)
	r.dialErr = &rpc.MismatchError{Peer: &rpc.Hello{Protocol: 99}}
	f := newFollower(t).start("wait", "1", "--for", "600")
	r.joined(t)
	r.stop()
	f.endsWith(125)
	assert.Regexp(t, `^loom: the loom daemon that runs now can't talk to this loom \(.+\); job 1 may still be running: loom job wait 1 --for 600, run again, follows it\n$`, f.errOut.String())

	for _, failure := range []error{
		errors.New("no daemon to join"),
		fmt.Errorf("its handshake: %w", context.DeadlineExceeded), // a bound of the join's own
	} {
		Join = func() (*rpc.Client, error) { return nil, failure }
		_, _, err := runJob(t, "wait", "1", "--for", "170")
		exit := exitOf(t, err)
		assert.Equal(t, 125, exit.Code)
		assert.Equal(t, "loom: job 1 was not followed: "+failure.Error()+"; loom job wait 1 --for 170 tries again", exit.Msg)
	}
}

// blockedJoin makes the next Join wait, having said so on asked, until release,
// which returns once its client, too late by then, was made and closed.
func blockedJoin(t *testing.T, d *testDaemon) (asked chan struct{}, release func()) {
	t.Helper()
	r := restartableDaemon(t, d)
	asked = make(chan struct{}, 1)
	answer := make(chan struct{})
	join := Join // restartableDaemon puts the old one back
	Join = func() (*rpc.Client, error) {
		asked <- struct{}{}
		<-answer
		return join()
	}
	return asked, sync.OnceFunc(func() {
		close(answer)
		assert.Eventually(t, func() bool { _, _, open := r.counts(); return len(r.joins) == 1 && open == 0 }, 30*time.Second, 10*time.Millisecond,
			"the client that came too late is closed")
	})
}

// A daemon that doesn't answer the join (one that boots, or hangs) is away at
// the bound, which the join doesn't outlast. A client that comes after it is
// closed.
func TestJobWaitFor_AJoinThatOutlastsTheBound(t *testing.T) {
	d, dir := rejoinFixture(t)
	submitted(t, d, dir, "echo up; await end", "up\n")
	t.Cleanup(func() { open(t, dir, "end") })
	_, release := blockedJoin(t, d)
	f := newFollower(t).start("wait", "1", "--for", "1")
	t.Cleanup(release) // before start's, which waits for the command's end

	f.endsWith(75)
	assert.Empty(t, f.out.String())
	assert.Equal(t, "loom: job 1 may still be running: the loom daemon is away. Go on with loom job wait 1 --for 1\n", f.errOut.String())

	release()
}

// An interrupt ends a join that hasn't come back, with the signal's code.
func TestJobWaitFor_AnInterruptEndsTheJoin(t *testing.T) {
	for sig, code := range map[syscall.Signal]int{syscall.SIGINT: 130, syscall.SIGTERM: 143, syscall.SIGHUP: 129} {
		t.Run(sig.String(), func(t *testing.T) {
			d, _ := rejoinFixture(t)
			asked, release := blockedJoin(t, d)
			f := newFollower(t).start("wait", "1", "--for", "3600")
			t.Cleanup(release)
			select {
			case <-asked:
			case <-time.After(30 * time.Second):
				require.Fail(t, "it never joined")
			}
			f.sigs <- sig

			f.endsWith(code)
			assert.Equal(t, "loom: job 1 may still be running (loom job wait 1 follows it again)\n", f.errOut.String())
		})
	}
}

// An interrupted `wait --for` asks for no message, where a plain `wait` of the
// same job asks for one: the submission has settled that.
func TestJobWaitFor_AnInterruptAsksForNoMessage(t *testing.T) {
	d, _, dir := waitingJobs(t)
	queued(t, 2, dir, "true", "--cpus=1")
	var asked atomic.Bool
	joined := make(chan struct{}, 8)
	join := Join
	t.Cleanup(func() { Join = join })
	Join = func() (*rpc.Client, error) {
		a, b := net.Pipe()
		d.srv.Serve(a)
		c, err := rpc.Dial(&frameEdit{ReadWriteCloser: b, edit: func(frame []byte) ([]byte, bool) {
			if isEvent(frame, "Reply") { // a wait's one request is the one for a message
				asked.Store(true)
			}
			return frame, false
		}})
		joined <- struct{}{}
		return c, err
	}
	for _, tc := range []struct {
		id, last string
		sig      os.Signal
		code     int
	}{
		{"1", "loom: job 1 continues (loom job wait 1 follows it again)\n", syscall.SIGTERM, 143},
		{"1", "loom: job 1 continues (loom job wait 1 follows it again)\n", os.Interrupt, 130},
		{"2", "loom: job 2 is still queued (loom job wait 2 follows it again)\n", syscall.SIGHUP, 129},
	} {
		t.Run(fmt.Sprintf("job %s, %v", tc.id, tc.sig), func(t *testing.T) {
			f := newFollower(t).start("wait", tc.id, "--for", "600")
			select {
			case <-joined:
			case <-time.After(30 * time.Second):
				require.Fail(t, "the command never joined the daemon")
			}
			time.Sleep(5 * logPoll) // it waits, and isn't on its way to
			f.sigs <- tc.sig
			f.endsWith(tc.code)
			assert.Empty(t, f.out.String())
			assert.Equal(t, tc.last, f.errOut.String())
			assert.False(t, asked.Load(), "asked for a message")
		})
	}
	t.Run("without --for", func(t *testing.T) {
		f := newFollower(t).start("wait", "1")
		f.waitFor("up\n")
		f.sigs <- syscall.SIGTERM
		f.endsWith(143)
		assert.True(t, asked.Load(), "asked for a message")
	})
	t.Run("while the daemon is away", func(t *testing.T) {
		r := restartableDaemon(t, d)
		f := newFollower(t).start("wait", "1", "--for", "600")
		r.joined(t)
		r.stop()
		r.waitRefused(t)
		f.sigs <- syscall.SIGTERM
		f.endsWith(143)
		assert.Equal(t, "loom: job 1 may still be running (loom job wait 1 follows it again)\n", f.errOut.String())
	})
}

// A command line it can't take is refused with 125 before it joins the daemon:
// exit 1 would read as the job's own.
func TestJobWaitFor_Refusals(t *testing.T) {
	join := Join
	t.Cleanup(func() { Join = join })
	Join = func() (*rpc.Client, error) {
		t.Error("it joined the daemon")
		return nil, errors.New("no daemon")
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--for", "0"}, `--for is "0": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", ""}, `--for is "": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", "-1"}, `--for is "-1": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", "1.5"}, `--for is "1.5": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", "2m"}, `--for is "2m": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", "170s"}, `--for is "170s": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", "3601"}, `--for is "3601": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", "0", "--tail", "201"}, `--for is "0": it must be whole seconds from 1 to 3600`},
		{[]string{"--for", "1", "--tail", "201"}, "--tail is 201: it must be 0–200"},
		{[]string{"--for", "1", "--tail", "-1"}, "--tail is -1: it must be 0–200"},
		{[]string{"--for", "1", "--tail", "all"}, "--tail is all: it must be 0–200"},
		{[]string{"--for", "1", "--tail", "2.5"}, "--tail is 2.5: it must be 0–200"},
		{[]string{"--tail", "all"}, "--tail is all: it must be 0–200"},
		{[]string{"--tail", "20"}, "--tail goes with --for: loom job logs 14 --tail 20 prints the end of a log"},
		{[]string{"--tail", "0"}, "--tail goes with --for: loom job logs 14 --tail 0 prints the end of a log"},
	} {
		out, errOut, err := runJob(t, append([]string{"wait", "14"}, tc.args...)...)
		exit := exitOf(t, err)
		assert.Equal(t, 125, exit.Code, tc.args)
		assert.Equal(t, tc.want, exit.Msg)
		assert.Empty(t, out+errOut, tc.args)
	}
	Join = func() (*rpc.Client, error) { return nil, errors.New("no daemon") }
	for _, args := range [][]string{{"--for", "1"}, {"--for", "3600"}, {"--for", "1", "--tail", "0"}, {"--for", "1", "--tail", "200"}} {
		_, _, err := runJob(t, append([]string{"wait", "14"}, args...)...)
		assert.Contains(t, exitOf(t, err).Msg, "job 14 was not followed: no daemon", args)
	}
}

// A reader that has gone ends it as it ends a plain `wait`: silently, with 141.
// Another write that fails is said, with how the job ended.
func TestJobWaitFor_AReaderThatIsGone(t *testing.T) {
	d, dir := rejoinFixture(t)
	queued(t, 1, dir, "echo out")
	d.waitFinished(t, 1)
	grace := pipeGrace
	t.Cleanup(func() { pipeGrace = grace })
	pipeGrace = 10 * time.Millisecond
	for _, tc := range []struct {
		err  error
		code int
		said string
	}{
		{syscall.EPIPE, 141, `^$`},
		{syscall.EIO, 125, `^loom: print the end of the log: input/output error; job 1 done in \S+ \(exit 0\)\n$`},
	} {
		w := &failingWriter{err: tc.err, wrote: make(chan struct{}), fail: make(chan struct{})}
		close(w.fail)
		root := newJobCmd()
		var errOut bytes.Buffer
		root.SetOut(w)
		root.SetErr(&errOut)
		root.SetArgs([]string{"wait", "1", "--for", "600"})
		assert.Equal(t, tc.code, exitCode(t, root.Execute()))
		assert.Regexp(t, tc.said, errOut.String())
	}
}
