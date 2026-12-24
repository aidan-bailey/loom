//go:build e2e

package e2e

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/devsandbox"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// followedJob counts its starts in $1/runs and prints numbered lines, five a
// second, until the test makes $1/end (or, for a test that failed, a few
// minutes have passed); it exits 7.
const followedJob = `echo run >> "$1/runs"; i=0
until [ -e "$1/end" ] || [ $i -gt 1500 ]; do i=$((i+1)); echo line $i; sleep 0.2; done
exit 7`

// jobFollower is a `loom job` command that follows a job beside the test.
type jobFollower struct {
	out, errOut lockedBuffer
	pid         int
	exe         string // the build it runs, "" where /proc can't say
	ended       chan error
}

// followJob starts `loom job <args>` of the sandbox's own build, a plain
// shell's (no launch), and waits until it has printed some of the job's lines.
func followJob(t *testing.T, sb *devsandbox.Sandbox, args ...string) *jobFollower {
	t.Helper()
	f := &jobFollower{ended: make(chan error, 1)}
	cmd := sb.Cmd(append([]string{"env", "LOOM_LAUNCH=", sb.LoomBin(), "job"}, args...)...)
	cmd.Stdout, cmd.Stderr = &f.out, &f.errOut
	require.NoError(t, cmd.Start())
	f.pid = cmd.Process.Pid
	go func() { f.ended <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	require.Eventually(t, func() bool { return strings.Contains(f.out.String(), "line 3\n") }, 2*uiTimeout, 50*time.Millisecond,
		"the follower never printed the job's output:\n%s", &f.errOut)
	f.exe = exeOf(f.pid)
	return f
}

// waitSaid waits until the follower has written text to stderr.
func (f *jobFollower) waitSaid(t *testing.T, text string) {
	t.Helper()
	require.Eventually(t, func() bool { return strings.Contains(f.errOut.String(), text) }, 2*uiTimeout, 50*time.Millisecond,
		"the follower never said %q:\n%s", text, &f.errOut)
}

// exitCode waits for the follower's end and returns its exit code.
func (f *jobFollower) exitCode(t *testing.T) int {
	t.Helper()
	select {
	case err := <-f.ended:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		require.NoError(t, err)
		return 0
	case <-time.After(2 * uiTimeout):
		t.Fatalf("the follower never ended:\n%s", &f.errOut)
		return -1
	}
}

// A `loom job run` and a `loom job wait` of an older loom carry on when a
// newer build replaces the daemon, which is what a restart brings: they
// neither end nor replace themselves (a re-executed `run` would submit its
// job again), print each line of the job once and exit with its code.
func TestE2E_Job_AFollowerCarriesOnUnderANewerDaemon(t *testing.T) {
	sb := newSandbox(t, "")
	newer := buildLoom(t, sb, "loom-99", "-X main.version=99.0.0")
	marks := t.TempDir()

	// The sandbox's own build, the older one, starts the daemon and the job.
	run := followJob(t, sb, "run", "-d", "followed", "--cpus", "1", "--mem", "1", "--", "sh", "-c", followedJob, "sh", marks)
	old := servingDaemon(t, sb)
	wait := followJob(t, sb, "wait", "1")

	out, err := runLoom(t, sb, "env", "LOOM_LAUNCH=", newer, "job", "list")
	require.NoError(t, err, out)
	fresh := servingDaemon(t, sb, old.PID)
	if exe := exeOf(fresh.PID); exe != "" {
		require.Equal(t, newer, exe, "the newer build serves")
	}

	for _, f := range []*jobFollower{run, wait} {
		f.waitSaid(t, "loom: reached the loom daemon again after ")
		assert.True(t, alive(f.pid))
		assert.Equal(t, f.exe, exeOf(f.pid), "it runs the build it was started with")
	}
	require.NoError(t, os.WriteFile(filepath.Join(marks, "end"), nil, 0o600))

	codes := []int{run.exitCode(t), wait.exitCode(t)}
	logged, err := os.ReadFile(filepath.Join(sched.JobDir(filepath.Join(sb.GlobalDir(), "jobs"), 1), sched.LogFile))
	require.NoError(t, err)
	for i, f := range []*jobFollower{run, wait} {
		said := f.errOut.String()
		assert.Equal(t, 7, codes[i], said)
		assert.Equal(t, string(logged), f.out.String(), "each line once, none lost")
		assert.Len(t, regexp.MustCompile(`(?m)^loom: lost the loom daemon \(.+\); trying for up to 10m0s to follow job 1 again$`).FindAllString(said, -1), 1, said)
		assert.Len(t, regexp.MustCompile(`(?m)^loom: reached the loom daemon again after \d+s; following job 1$`).FindAllString(said, -1), 1, said)
	}
	runs, err := os.ReadFile(filepath.Join(marks, "runs"))
	require.NoError(t, err)
	assert.Equal(t, "run\n", string(runs), "the job was started once")
	out, err = runLoom(t, sb, "env", "LOOM_LAUNCH=", newer, "job", "list", "--all")
	require.NoError(t, err, out)
	assert.NotRegexp(t, `(?m)^2 `, out, "and submitted once")
}

// A follower whose daemon was stopped waits for another and starts none: it
// could bring an old build back in the middle of an update. An interrupt ends
// it at once, and its job goes on.
func TestE2E_Job_AFollowerStartsNoDaemon(t *testing.T) {
	sb := newSandbox(t, "")
	marks := t.TempDir()
	f := followJob(t, sb, "run", "-d", "followed", "--cpus", "1", "--mem", "1", "--", "sh", "-c", followedJob, "sh", marks)
	rec := servingDaemon(t, sb)
	started, err := sched.ReadStarted(sched.JobDir(filepath.Join(sb.GlobalDir(), "jobs"), 1))
	require.NoError(t, err)

	out, err := runLoom(t, sb, sb.LoomBin(), "serve", "stop")
	require.NoError(t, err, out)
	require.True(t, waitExit(rec.PID, uiTimeout))
	f.waitSaid(t, "loom: lost the loom daemon (")
	// It tries 2 s after the loss and 4 s after that.
	require.Never(t, func() bool { _, held := sb.Daemon(); return held }, 9*time.Second, 50*time.Millisecond, "nobody starts a daemon")
	assert.True(t, alive(f.pid), "the follower waits")

	require.NoError(t, syscall.Kill(f.pid, syscall.SIGTERM))
	assert.Equal(t, 143, f.exitCode(t), &f.errOut)
	assert.True(t, strings.HasSuffix(f.errOut.String(),
		"loom: job 1 may still be running; no message was asked for: the loom daemon is away (loom job wait 1 follows it again)\n"), "%s", &f.errOut)
	assert.True(t, alive(started.PID), "the job goes on")
	require.NoError(t, os.WriteFile(filepath.Join(marks, "end"), nil, 0o600))
	require.True(t, waitExit(started.PID, uiTimeout))
}
