package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runJob runs `loom job args…` on a fresh command tree (newJobCmd), so no
// flag carries over from another test.
func runJob(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := newJobCmd()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(args)
	err = root.Execute()
	return out.String(), errOut.String(), err
}

// jobs is the daemon's jobs as the test's own client has them now.
func (d *testDaemon) jobs() []core.JobView {
	if d.client.FlushForTest() != nil {
		return nil
	}
	d.client.Sync()
	return d.client.Queue().Jobs
}

// job is the daemon's view of job id, or the zero view when it serves none.
func (d *testDaemon) job(id sched.JobID) core.JobView {
	for _, j := range d.jobs() {
		if j.ID == id {
			return j
		}
	}
	return core.JobView{}
}

// waitFinished waits until job id has ended, which the daemon notices when
// its queue gate next runs (every 3 s), and returns its view.
func (d *testDaemon) waitFinished(t *testing.T, id sched.JobID) core.JobView {
	t.Helper()
	var v core.JobView
	require.Eventually(t, func() bool {
		v = d.job(id)
		return v.State.Finished()
	}, 30*time.Second, 100*time.Millisecond, "job %d never ended", id)
	return v
}

// waitLog waits until job id's output holds text: the command ran, so its
// runner holds the lock a cancel needs.
func (d *testDaemon) waitLog(t *testing.T, id sched.JobID, text string) {
	t.Helper()
	require.Eventually(t, func() bool {
		path := d.job(id).LogPath
		if path == "" {
			return false
		}
		b, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(b), text)
	}, 30*time.Second, 50*time.Millisecond, "job %d never printed %q", id, text)
}

// parsedSubmit parses a submit command line's flags the way cobra does and
// returns them with the command and the arguments left over.
func parsedSubmit(t *testing.T, line ...string) (*claimFlags, *cobra.Command, []string) {
	t.Helper()
	f := &claimFlags{}
	c := &cobra.Command{Use: "submit"}
	f.add(c)
	require.NoError(t, c.Flags().Parse(line))
	return f, c, c.Flags().Args()
}

func TestJobShellWord(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"cargo", "cargo"},
		{"--release", "--release"},
		{"a/b-c.d=1,2:3@x%y+z_w", "a/b-c.d=1,2:3@x%y+z_w"},
		{"", "''"},
		{"two words", "'two words'"},
		{"it's", `'it'\''s'`},
		{"$HOME", "'$HOME'"},
		{"a;b", "'a;b'"},
		{"é", "'é'"},
	} {
		assert.Equal(t, tc.want, shellWord(tc.in), "%q", tc.in)
	}
}

func TestJobDefaultDescription(t *testing.T) {
	assert.Equal(t, "cargo test -p sched 'two words'", defaultDescription([]string{"cargo", "test", "-p", "sched", "two words"}))

	long := defaultDescription([]string{"echo", strings.Repeat("é", 100)})
	assert.Equal(t, 60, len([]rune(long)), "cut to 60 characters, not 60 bytes")
	assert.True(t, strings.HasPrefix(long, "echo 'éé"), "the cut keeps whole characters: %q", long)
}

// A multi-line script gives a one-line description, and a description (or an
// owner) with control characters keeps list's rows whole.
func TestJobDescription_StaysOnOneLine(t *testing.T) {
	desc := defaultDescription([]string{"sh", "-c", "echo one\n\techo two"})
	assert.NotContains(t, desc, "\n")
	assert.NotContains(t, desc, "\t")
	assert.Equal(t, "sh -c 'echo one  echo two'", desc)

	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	q := core.QueueView{Jobs: []core.JobView{
		{ID: 1, State: sched.Running, Description: "line one\nline two\tend", OwnerTitle: "al\rpha", Owner: 7, Claim: sched.Claim{CPUs: 1, MemoryGB: 1}, Started: now},
		{ID: 2, State: sched.Running, Description: "plain", Claim: sched.Claim{CPUs: 1, MemoryGB: 1}, Started: now},
	}}
	var out bytes.Buffer
	require.NoError(t, writeJobList(&out, q, true, now))

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	require.Len(t, lines, 3, "a header and one row per job: %q", out.String())
	assert.Regexp(t, `^1 +running +line one line two end +al pha +1c/1G`, lines[1])
	assert.Regexp(t, `^2 +running +plain +- +1c/1G`, lines[2])
}

func TestJobOrdinal(t *testing.T) {
	for n, want := range map[int]string{
		1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 10: "10th", 11: "11th", 12: "12th", 13: "13th",
		21: "21st", 22: "22nd", 23: "23rd", 101: "101st", 111: "111th", 112: "112th",
	} {
		assert.Equal(t, want, ordinal(n), "%d", n)
	}
}

func TestJobParseID(t *testing.T) {
	id, err := parseJobID("14")
	require.NoError(t, err)
	assert.Equal(t, sched.JobID(14), id)

	for _, bad := range []string{"", "0", "-3", "x", "1.5", "12abc"} {
		_, err := parseJobID(bad)
		require.Error(t, err, "%q", bad)
		assert.Contains(t, err.Error(), "is not a job ID", "%q", bad)
	}
}

func TestJobCheckPlatform(t *testing.T) {
	err := checkPlatform("windows")
	require.ErrorIs(t, err, sched.ErrUnsupported)
	assert.Equal(t, "the work queue isn't available on Windows", err.Error())
	assert.NoError(t, checkPlatform("linux"))
	assert.NoError(t, checkPlatform("darwin"))
}

func TestJobQueuePlace(t *testing.T) {
	q := core.QueueView{Jobs: []core.JobView{
		{ID: 1, State: sched.Running},
		{ID: 2, State: sched.Running},
		{ID: 3, State: sched.Queued},
		{ID: 4, State: sched.Queued},
		{ID: 5, State: sched.Done},
	}}

	n, running := queuePlace(q, 4)
	assert.Equal(t, 2, n, "the second queued job")
	assert.Equal(t, 2, running)

	n, _ = queuePlace(q, 3)
	assert.Equal(t, 1, n)

	n, running = queuePlace(q, 1)
	assert.Zero(t, n, "a running job is in no line")
	assert.Equal(t, 2, running)
}

func TestJobSubmission_CapturesTheShellItRunsIn(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("LOOMJOB_TEST", "bar")
	t.Setenv(claudemod.EnvLaunch, "L1")
	f, c, args := parsedSubmit(t, "--cpus", "8", "--mem", "12", "--io", "--", "cargo", "test", "--release")

	sub, err := f.submission(c, args, true, 20)

	require.NoError(t, err)
	assert.Equal(t, []string{"cargo", "test", "--release"}, sub.Argv)
	wd, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, wd, sub.Cwd)
	assert.Contains(t, sub.Env, "LOOMJOB_TEST=bar", "the shell's environment travels with the job")
	assert.Equal(t, "L1", sub.Launch)
	assert.Equal(t, "cargo test --release", sub.Description, "the command line, when -d is not given")
	assert.Equal(t, sched.Claim{CPUs: 8, MemoryGB: 12, IO: true}, sub.Claim)
	assert.True(t, sub.Notify)
	assert.Equal(t, 20, sub.Tail)
}

func TestJobSubmission_TheDescription(t *testing.T) {
	f, c, args := parsedSubmit(t, "-d", "polyoxide tests", "--", "cargo", "test")
	sub, err := f.submission(c, args, true, 20)
	require.NoError(t, err)
	assert.Equal(t, "polyoxide tests", sub.Description)

	// An empty -d is sent as it is: the daemon refuses it, saying so.
	f, c, args = parsedSubmit(t, "-d", "", "--", "cargo", "test")
	sub, err = f.submission(c, args, true, 20)
	require.NoError(t, err)
	assert.Equal(t, "", sub.Description)
}

func TestJobSubmission_TheClaim(t *testing.T) {
	f, c, args := parsedSubmit(t, "--exclusive", "--", "bench")
	sub, err := f.submission(c, args, true, 20)
	require.NoError(t, err)
	assert.Equal(t, sched.Claim{Exclusive: true}, sub.Claim)

	f, c, args = parsedSubmit(t, "--", "true")
	sub, err = f.submission(c, args, false, 20)
	require.NoError(t, err)
	assert.Equal(t, sched.Claim{}, sub.Claim, "no flags: the daemon applies the default claim")
	assert.False(t, sub.Notify)

	// On the wire a 0 means the default claim, so an explicit 0 cannot be
	// sent: it is refused here, with the daemon's wording.
	for _, tc := range []struct {
		flag, value, want string
	}{
		{"--cpus", "0", "--cpus is 0: it must be at least 1"},
		{"--cpus", "-4", "--cpus is -4: it must be at least 1"},
		{"--mem", "0", `--mem is "0": it must be whole GB, at least 1, as 4 or 4G`},
		{"--mem", "", `--mem is "": it must be whole GB, at least 1, as 4 or 4G`},
	} {
		f, c, args = parsedSubmit(t, tc.flag, tc.value, "--", "true")
		_, err = f.submission(c, args, true, 20)
		require.Error(t, err, tc.flag+" "+tc.value)
		assert.Equal(t, tc.want, err.Error())
	}
}

// --mem takes the number alone or with the unit it is in, and nothing else:
// a fraction or another unit would be claimed as something it doesn't say.
func TestParseGB(t *testing.T) {
	for s, want := range map[string]int{
		"4": 4, "4G": 4, "4g": 4, "4GB": 4, "4gb": 4, "4GiB": 4, "4gib": 4, "+4": 4, "010": 10, "010G": 10, "1": 1, "12gB": 12,
	} {
		got, err := parseGB(s)
		assert.NoError(t, err, s)
		assert.Equal(t, want, got, s)
	}
	for _, s := range []string{
		"", "0", "0G", "-1", "1.5", "4M", "4T", "4 G", " 4", "0x4", "1_000", "G", "4GG", "4B", "4iB", "99999999999999999999", "99999999999999999999G",
	} {
		_, err := parseGB(s)
		assert.EqualError(t, err, fmt.Sprintf(`--mem is "%s": it must be whole GB, at least 1, as 4 or 4G`, s))
	}
}

// A --mem loom can't read is refused in loom's words, not the flag parser's
// (which come with the usage), and queues nothing.
func TestJobMem_ARefusalIsOneLine(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	const refusal = `--mem is "1.5": it must be whole GB, at least 1, as 4 or 4G`

	out, errOut, err := runJob(t, "run", "-d", "x", "--mem", "1.5", "--", "true")
	exit := exitOf(t, err)
	assert.Equal(t, 125, exit.Code)
	assert.Equal(t, "loom: nothing was submitted: "+refusal, exit.Msg)
	assert.Empty(t, out+errOut)

	out, _, err = runJob(t, "submit", "-d", "x", "--mem", "1.5", "--", "true")
	require.EqualError(t, err, refusal)
	assert.False(t, errors.As(err, &exit), "submit keeps exit 1")
	assert.Empty(t, out)
	assert.Empty(t, d.jobs())

	_, _, err = runJob(t, "submit", "-d", "x", "--no-notify", "--mem", "1GiB", "--", "true")
	require.NoError(t, err)
	assert.Equal(t, 1, d.waitFinished(t, 1).Claim.MemoryGB)
}

func TestJobMem_TheHelpNamesItsUnit(t *testing.T) {
	for _, c := range []*cobra.Command{newJobSubmitCmd(), newJobRunCmd()} {
		assert.Regexp(t, `(?m)^ +--mem GB +GB of memory to claim, whole and at least 1, as 4 or 4G `, c.Flags().FlagUsages(), c.Name())
	}
}

func TestJobSubmission_TheCommandComesAfterTheDash(t *testing.T) {
	for _, line := range [][]string{
		{"cargo", "test"},
		{"-d", "x"},
		{"--"},
		{"cargo", "--", "test"},
	} {
		f, c, args := parsedSubmit(t, line...)
		_, err := f.submission(c, args, true, 20)
		require.Error(t, err, "%q", line)
		assert.Contains(t, err.Error(), "put the command after --", "%q", line)
	}
}

func TestJobList_ShowsEachJobsStateOwnerClaimAndWait(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	q := core.QueueView{Jobs: []core.JobView{
		{ID: 3, State: sched.Running, Description: "tests", Owner: 7, OwnerTitle: "alpha", Claim: sched.Claim{CPUs: 4, MemoryGB: 6}, Submitted: now.Add(-5 * time.Minute), Started: now.Add(-3 * time.Minute)},
		{ID: 4, State: sched.Queued, Description: "bench", Claim: sched.Claim{Exclusive: true}, Submitted: now.Add(-90 * time.Second), Waiting: "needs 14 cores (2 free)"},
		{ID: 2, State: sched.Failed, Description: "build", Owner: 9, Claim: sched.Claim{CPUs: 2, MemoryGB: 2, IO: true}, Submitted: now.Add(-time.Hour), Started: now.Add(-50 * time.Minute), Ended: now.Add(-40 * time.Minute), Exit: &sched.Exit{Code: 3}},
		{ID: 1, State: sched.Failed, Description: "link", Claim: sched.Claim{CPUs: 1, MemoryGB: 1}, Submitted: now.Add(-2 * time.Hour), Started: now.Add(-110 * time.Minute), Ended: now.Add(-100 * time.Minute), Exit: &sched.Exit{Code: -1, Signal: "SIGKILL"}},
	}}

	var all bytes.Buffer
	require.NoError(t, writeJobList(&all, q, true, now))

	assert.Regexp(t, `(?m)^ID +STATE +DESCRIPTION +OWNER +CLAIM +TIME +USUAL +WAITS FOR$`, all.String())
	assert.Regexp(t, `(?m)^3 +running +tests +alpha +4c/6G +3m0s +- *$`, all.String())
	assert.Regexp(t, `(?m)^4 +queued +bench +- +exclusive +1m30s +- +needs 14 cores \(2 free\)$`, all.String())
	assert.Regexp(t, `(?m)^2 +failed \(exit 3\) +build +#9 +2c/2G io +10m0s +- *$`, all.String())
	assert.Regexp(t, `(?m)^1 +failed \(SIGKILL\) +link +- +1c/1G +10m0s +- *$`, all.String())

	var live bytes.Buffer
	require.NoError(t, writeJobList(&live, q, false, now))
	assert.Contains(t, live.String(), "tests")
	assert.Contains(t, live.String(), "bench")
	assert.NotContains(t, live.String(), "build", "finished jobs need --all")
	assert.NotContains(t, live.String(), "link", "finished jobs need --all")
}

func TestJobList_SaysWhenThereIsNothingToList(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer

	require.NoError(t, writeJobList(&out, core.QueueView{}, false, now))
	assert.Equal(t, "No running or queued jobs.\n", out.String())

	out.Reset()
	require.NoError(t, writeJobList(&out, core.QueueView{}, true, now))
	assert.Equal(t, "No jobs.\n", out.String())

	out.Reset()
	done := core.QueueView{Jobs: []core.JobView{{ID: 1, State: sched.Done, Started: now, Ended: now}}}
	require.NoError(t, writeJobList(&out, done, false, now))
	assert.Equal(t, "No running or queued jobs. 1 finished (loom job list --all shows them).\n", out.String())

	out.Reset()
	paused := core.QueueView{Paused: "scheduler.cpus is 5000: it must be 1–1024"}
	require.NoError(t, writeJobList(&out, paused, false, now))
	assert.Equal(t, "admission paused: scheduler.cpus is 5000: it must be 1–1024\nNo running or queued jobs.\n", out.String())
}

// pinCaps writes this test's global config.json with the scheduler's caps
// set, so a default claim (min(4, cpus), min(6, memory_gb)) reads the same
// on any host: the cpus cap defaults to the host's cores less 2, which gave
// a 4-core CI runner 2c where these tests print 4c. Call it after
// isolateWorkspaces, which gives the test a global dir of its own.
func pinCaps(t *testing.T) {
	t.Helper()
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	c, err := config.ReadConfigFrom(dir)
	require.NoError(t, err)
	c.Mutate(func(c *config.Config) { c.Scheduler = &config.SchedulerSettings{CPUs: 8, MemoryGB: 16} })
	require.NoError(t, config.SaveConfigTo(c, dir))
}

// A job claiming every cap holds the host: the next one queues behind it,
// `list` says why it waits, and a cancel ends each (a queued job at once, a
// running one when the daemon next settles it).
func TestJobSubmit_QueuesBehindAnExclusiveJobAndListShowsWhy(t *testing.T) {
	isolateWorkspaces(t)
	pinCaps(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")

	out, _, err := runJob(t, "submit", "-d", "hog", "--exclusive", "--", "sh", "-c", "echo up; exec sleep 60")
	require.NoError(t, err)
	assert.Equal(t, "job 1 started\nno session to notify: follow it with loom job wait 1\n", out)
	d.waitLog(t, 1, "up")

	t.Setenv(claudemod.EnvLaunch, "no-such-launch")
	out, errOut, err := runJob(t, "submit", "-d", "next", "--", "true")
	require.NoError(t, err)
	assert.Equal(t, "job 2 queued (1st in line, 1 running)\nsized 4c/6G (default)\n", out)
	assert.Contains(t, errOut, "this shell's loom session (launch no-such-launch) isn't one the daemon serves: job 2 has no owner, so no message will come")

	out, _, err = runJob(t, "list")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^1 +running +hog +- +exclusive +\S+ +- *$`, out)
	assert.Regexp(t, `(?m)^2 +queued +next +- +\d+c/\d+G default +\S+ +- +(starts \S+ · )?needs \d+ cores \(0 free\)$`, out)

	out, _, err = runJob(t, "cancel", "2")
	require.NoError(t, err)
	assert.Equal(t, "cancel requested for job 2\n", out)
	require.Eventually(t, func() bool { return d.job(2).State == sched.Cancelled }, 10*time.Second, 50*time.Millisecond,
		"a queued job is cancelled at once")
	assert.Equal(t, "with loom job cancel", d.job(2).CancelReason)

	out, _, err = runJob(t, "list", "--all")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^2 +cancelled +next `, out)

	_, _, err = runJob(t, "cancel", "2")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "job 2 has finished")
	_, _, err = runJob(t, "cancel", "99")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "there is no job 99")
	_, _, err = runJob(t, "cancel", "soon")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"soon" is not a job ID`)

	_, _, err = runJob(t, "cancel", "1")
	require.NoError(t, err)
	hog := d.waitFinished(t, 1)
	assert.Equal(t, sched.Cancelled, hog.State)
	assert.Equal(t, "with loom job cancel", hog.CancelReason)
}

// The daemon holds every bound, so a refused submission is the daemon's text,
// printed as the command's error, and queues nothing.
func TestJobSubmit_RefusalsArePrintedAndQueueNothing(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"exclusive with cpus", []string{"submit", "-d", "x", "--exclusive", "--cpus", "2", "--", "true"}, "--exclusive claims everything: drop --cpus, --mem and --io"},
		{"zero cpus", []string{"submit", "-d", "x", "--cpus", "0", "--", "true"}, "--cpus is 0: it must be at least 1"},
		{"zero memory", []string{"submit", "-d", "x", "--mem", "0", "--", "true"}, `--mem is "0": it must be whole GB, at least 1, as 4 or 4G`},
		{"over the cpu cap", []string{"submit", "-d", "x", "--cpus", "5000", "--", "true"}, "claims 5000 cores; this host's cap is"},
		{"over the memory cap", []string{"submit", "-d", "x", "--mem", "500000", "--", "true"}, "claims 500000 GB; this host's cap is"},
		{"empty description", []string{"submit", "-d", "", "--", "true"}, "the description is empty"},
		{"tail out of range", []string{"submit", "-d", "x", "--tail", "201", "--", "true"}, "--tail is 201: it must be 0–200"},
		{"no command", []string{"submit", "-d", "x"}, "put the command after --"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := runJob(t, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Empty(t, out)
		})
	}
	assert.Empty(t, d.jobs(), "no refusal queued a job")
}

// exitCode is the exit code a command's error asks main to end with.
func exitCode(t *testing.T, err error) int {
	t.Helper()
	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	return exit.Code
}

// interruptWhen replaces the follower's signal source with one that delivers
// sig once ready holds, and restores it when the test ends.
func interruptWhen(t *testing.T, sig os.Signal, ready func() bool) {
	t.Helper()
	sigs := make(chan os.Signal, 1)
	orig := notifySignals
	notifySignals = func() (<-chan os.Signal, func()) { return sigs, func() {} }
	t.Cleanup(func() { notifySignals = orig })
	go func() {
		for {
			if ready() {
				sigs <- sig
				return
			}
			select {
			case <-t.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
}

func TestJobOutcome(t *testing.T) {
	t0 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	ran := func(state sched.State, exit *sched.Exit) core.JobView {
		return core.JobView{ID: 5, State: state, Submitted: t0.Add(-time.Minute), Started: t0, Ended: t0.Add(190 * time.Second), Exit: exit}
	}
	cancelled := ran(sched.Cancelled, &sched.Exit{Code: -1, Signal: "SIGTERM"})
	cancelled.CancelReason = "from the work view"
	cancelledBare := ran(sched.Cancelled, nil)
	lost := ran(sched.Lost, nil)
	lost.Failure = "its runner died without a result (the host may have rebooted)"
	noStart := ran(sched.Failed, nil)
	noStart.Failure = "its folder is gone"
	execFailed := ran(sched.Failed, &sched.Exit{Code: 127, Error: `exec: "nope": executable file not found in $PATH`})
	// The daemon never writes this pair; core.JobView.StartFailed counts it as
	// a start that failed, as the notice and the TUI do, and so does the CLI.
	reasonedWithExit := ran(sched.Failed, &sched.Exit{Code: 3})
	reasonedWithExit.Failure = "its folder is gone"
	// A reason beside a signal is why loom or the kernel killed a job that
	// ran (killed for memory and not requeued).
	oom := ran(sched.Failed, &sched.Exit{Code: -1, Signal: "SIGKILL"})
	oom.Failure = "the kernel killed it: out of memory"

	for _, tc := range []struct {
		name string
		job  core.JobView
		line string
		code int
	}{
		{"done", ran(sched.Done, &sched.Exit{Code: 0}), "job 5 done in 3m10s (exit 0)", 0},
		{"failed", ran(sched.Failed, &sched.Exit{Code: 3}), "job 5 failed in 3m10s (exit 3)", 3},
		{"killed", ran(sched.Failed, &sched.Exit{Code: -1, Signal: "SIGKILL"}), "job 5 was killed by SIGKILL after 3m10s", 137},
		{"terminated", ran(sched.Failed, &sched.Exit{Code: -1, Signal: "SIGTERM"}), "job 5 was killed by SIGTERM after 3m10s", 143},
		{"a signal beyond the usual few", ran(sched.Failed, &sched.Exit{Code: -1, Signal: "SIGXCPU"}), "job 5 was killed by SIGXCPU after 3m10s", 152},
		{"a real-time signal the platform has no name for", ran(sched.Failed, &sched.Exit{Code: -1, Signal: "SIG63"}), "job 5 was killed by SIG63 after 3m10s", 191},
		{"a name no signal has", ran(sched.Failed, &sched.Exit{Code: -1, Signal: "SIGBOGUS"}), "job 5 was killed by SIGBOGUS after 3m10s", exitNotRun},
		{"cancelled", cancelled, "job 5 was cancelled from the work view", exitNotRun},
		{"cancelled, no reason", cancelledBare, "job 5 was cancelled", exitNotRun},
		{"lost", lost, "job 5 was lost: its runner died without a result (the host may have rebooted)", exitNotRun},
		{"its start failed", noStart, "job 5 could not start: its folder is gone", exitNotRun},
		{"a reason beside an exit record without an error", reasonedWithExit, "job 5 could not start: its folder is gone", exitNotRun},
		{"killed for memory", oom, "job 5 was killed by SIGKILL after 3m10s (the kernel killed it: out of memory)", 137},
		{"its exec failed", execFailed, `job 5 could not start: exec: "nope": executable file not found in $PATH`, exitNotRun},
	} {
		line, code := jobOutcome(tc.job)
		assert.Equal(t, tc.line, line, tc.name)
		assert.Equal(t, tc.code, code, tc.name)
	}
}

func TestJobInterruptCode(t *testing.T) {
	assert.Equal(t, 130, interruptCode(syscall.SIGINT))
	assert.Equal(t, 143, interruptCode(syscall.SIGTERM))
	assert.Equal(t, 129, interruptCode(syscall.SIGHUP))
	assert.Equal(t, 130, interruptCode(nil), "an interrupt that no signal brought (a cancelled context)")
}

func TestJobTailOffset(t *testing.T) {
	tail := func(content string, n int) string {
		off, err := tailOffset(strings.NewReader(content), int64(len(content)), n)
		require.NoError(t, err)
		return content[off:]
	}

	assert.Equal(t, "", tail("a\nb\nc\n", 0))
	assert.Equal(t, "c\n", tail("a\nb\nc\n", 1))
	assert.Equal(t, "b\nc\n", tail("a\nb\nc\n", 2))
	assert.Equal(t, "a\nb\nc\n", tail("a\nb\nc\n", 3))
	assert.Equal(t, "a\nb\nc\n", tail("a\nb\nc\n", 10))
	assert.Equal(t, "b", tail("a\nb", 1), "a last line with no newline is a line")
	assert.Equal(t, "", tail("", 5))

	var long strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&long, "line %05d\n", i)
	}
	assert.Equal(t, "line 04998\nline 04999\nline 05000\n", tail(long.String(), 3), "found across several read blocks")
	assert.Equal(t, long.String(), tail(long.String(), 5000))
	assert.Equal(t, long.String()[len("line 00001\n"):], tail(long.String(), 4999))
}

// `run` follows the job to its end: the job's output goes to stdout, its
// progress to stderr, and the command exits with the job's exit code. `logs`
// and `wait` then read the finished job back.
func TestJobRun_FollowsAJobToItsExitCodeAndLogsReadItBack(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	serveDaemon(t, "true")

	out, errOut, err := runJob(t, "run", "-d", "fails", "--", "sh", "-c", "echo out; echo err >&2; exit 3")
	assert.Equal(t, 3, exitCode(t, err))
	assert.Equal(t, "out\nerr\n", out, "stdout and stderr of the job, in order")
	assert.Contains(t, errOut, "loom: job 1 started after ")
	assert.Regexp(t, `loom: job 1 failed in \S+ \(exit 3\)\n`, errOut)

	out, errOut, err = runJob(t, "run", "-d", "fine", "--", "sh", "-c", "echo fine")
	require.NoError(t, err)
	assert.Equal(t, "fine\n", out)
	assert.Regexp(t, `loom: job 2 done in \S+ \(exit 0\)\n`, errOut)

	out, _, err = runJob(t, "logs", "1")
	require.NoError(t, err)
	assert.Equal(t, "out\nerr\n", out)
	out, _, err = runJob(t, "logs", "1", "--tail", "1")
	require.NoError(t, err)
	assert.Equal(t, "err\n", out)
	out, _, err = runJob(t, "logs", "1", "--tail", "0")
	require.NoError(t, err)
	assert.Equal(t, "", out)
	out, _, err = runJob(t, "logs", "1", "-f")
	require.NoError(t, err, "following a finished job prints its output and returns")
	assert.Equal(t, "out\nerr\n", out)
	_, _, err = runJob(t, "logs", "99")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "there is no job 99")

	out, errOut, err = runJob(t, "wait", "1")
	assert.Equal(t, 3, exitCode(t, err), "wait follows a finished job too")
	assert.Equal(t, "out\nerr\n", out)
	assert.Regexp(t, `loom: job 1 failed in \S+ \(exit 3\)\n`, errOut)
}

// A job that queues behind another says where it stands, and when it starts
// how long it waited.
func TestJobRun_ShowsItsPlaceInLineThenItsStart(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	_, _, err := runJob(t, "submit", "-d", "hog", "--exclusive", "--no-notify", "--", "sh", "-c", "echo up; sleep 2")
	require.NoError(t, err)

	out, errOut, err := runJob(t, "run", "-d", "next", "--", "sh", "-c", "echo next")

	require.NoError(t, err)
	assert.Equal(t, "next\n", out)
	assert.Regexp(t, `(?s)loom: job 2 queued \(1st in line, 1 running\)\n.*loom: job 2 started after \d+s\n.*loom: job 2 done in \S+ \(exit 0\)\n`, errOut)
	assert.Equal(t, 1, strings.Count(errOut, "job 2 queued (1st in line, 1 running)"), "the place is said once while it holds, not on every poll: %q", errOut)
	d.waitFinished(t, 1)
}

// A job cancelled while waited on ends the wait with 125: it did not run to
// an exit.
func TestJobWait_ACancelledJobExits125(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	_, _, err := runJob(t, "submit", "-d", "nap", "--no-notify", "--", "sh", "-c", "echo up; exec sleep 60")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	_, _, err = runJob(t, "cancel", "1")
	require.NoError(t, err)

	_, errOut, err := runJob(t, "wait", "1")

	assert.Equal(t, 125, exitCode(t, err))
	assert.Contains(t, errOut, "loom: job 1 was cancelled with loom job cancel\n")

	_, errOut, err = runJob(t, "wait", "99")
	assert.Equal(t, 125, exitCode(t, err), "a job the daemon does not know is not the job's own exit")
	assert.Equal(t, "loom: there is no job 99\n", errOut)
}

// exitOf is the *ExitError a command ended with.
func exitOf(t *testing.T, err error) *ExitError {
	t.Helper()
	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	return exit
}

// `run` that submits nothing exits 125, whatever stopped it, and says so; the
// job's own code and `submit`'s 1 stay apart from it. Cobra's usage errors
// keep exit 1.
func TestJobRun_NothingSubmittedExits125(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	dial := Join
	t.Cleanup(func() { Join = dial })

	t.Run("a refused submission", func(t *testing.T) {
		_, _, err := runJob(t, "run", "-d", "x", "--cpus", "5000", "--", "true")
		exit := exitOf(t, err)
		assert.Equal(t, 125, exit.Code)
		assert.Contains(t, exit.Msg, "loom: nothing was submitted: ")
		assert.Contains(t, exit.Msg, "claims 5000 cores; this host's cap is")
		assert.Empty(t, d.jobs())

		_, _, err = runJob(t, "submit", "-d", "x", "--cpus", "5000", "--", "true")
		require.Error(t, err)
		var asExit *ExitError
		assert.False(t, errors.As(err, &asExit), "submit keeps exit 1 for a refusal")
	})
	t.Run("a bad command line", func(t *testing.T) {
		for _, args := range [][]string{
			{"run", "-d", "x"},
			{"run", "-d", "x", "--cpus", "0", "--", "true"},
		} {
			_, _, err := runJob(t, args...)
			exit := exitOf(t, err)
			assert.Equal(t, 125, exit.Code, "%v", args)
			assert.Contains(t, exit.Msg, "loom: nothing was submitted: ")
		}
		assert.Empty(t, d.jobs())
	})
	t.Run("no daemon", func(t *testing.T) {
		Join = func() (*rpc.Client, error) { return nil, errors.New("no daemon to join") }
		_, _, err := runJob(t, "run", "-d", "x", "--", "true")
		exit := exitOf(t, err)
		assert.Equal(t, 125, exit.Code)
		assert.Equal(t, "loom: nothing was submitted: no daemon to join", exit.Msg)
	})
	t.Run("the daemon lost before the submit went out", func(t *testing.T) {
		Join = func() (*rpc.Client, error) {
			c, err := dial()
			d.srv.Close() // before the submit is sent
			// and seen lost before it is: then the client knows nothing went out.
			deadline := time.Now().Add(5 * time.Second)
			for err == nil && c.Err() == nil && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			return c, err
		}
		_, _, err := runJob(t, "run", "-d", "x", "--", "true")
		exit := exitOf(t, err)
		assert.Equal(t, 125, exit.Code)
		assert.Contains(t, exit.Msg, "loom: nothing was submitted: lost the loom daemon")
	})
	t.Run("a usage error", func(t *testing.T) {
		Join = dial
		_, _, err := runJob(t, "run", "--no-such-flag", "--", "true")
		require.Error(t, err)
		var asExit *ExitError
		assert.False(t, errors.As(err, &asExit), "cobra's usage errors exit 1 as for every command")
	})
}

// A daemon lost after the submit went out may have queued the job (it saves
// before it replies): `run` says so and how to look, not that nothing was
// submitted, which would have the caller run the build twice. A refusal, or
// a daemon gone before the submit went out, submitted nothing.
func TestJobRun_ALossAfterTheSubmitWentOutMayHaveQueuedIt(t *testing.T) {
	lost := &lostAfterSend{err: errors.New("lost the loom daemon: EOF")}
	exit := exitOf(t, submitFailure(lost))
	assert.Equal(t, 125, exit.Code)
	assert.NotContains(t, exit.Msg, "nothing was submitted")
	assert.Contains(t, exit.Msg, "may be queued (loom job list shows it)")
	assert.Contains(t, exit.Msg, "lost the loom daemon: EOF")

	exit = exitOf(t, submitFailure(errors.New("claims 5000 cores")))
	assert.Equal(t, "loom: nothing was submitted: claims 5000 cores", exit.Msg)
}

// The Windows refusal comes before anything is submitted, so `run` ends it
// with the same 125 and line.
func TestJobRun_TheWindowsRefusalIsNothingSubmitted(t *testing.T) {
	exit := exitOf(t, notSubmitted(checkPlatform("windows")))
	assert.Equal(t, 125, exit.Code)
	assert.Contains(t, exit.Msg, "loom: nothing was submitted: ")
}

// A join that fails is a *joinError, which reads as its cause, and the
// command's work does not run: `run` reports it as nothing submitted. An error
// of the work's own is not one.
func TestWithDaemon_AFailedJoinIsAJoinError(t *testing.T) {
	isolateWorkspaces(t)
	serveDaemon(t, "true")
	dial := Join
	t.Cleanup(func() { Join = dial })
	c := &cobra.Command{}
	c.SetErr(io.Discard)
	var join *joinError

	cause := errors.New("no daemon to join")
	Join = func() (*rpc.Client, error) { return nil, cause }
	ran := false
	err := withDaemon(c, func(*client) error { ran = true; return nil })
	require.ErrorAs(t, err, &join)
	assert.ErrorIs(t, err, cause)
	assert.Equal(t, "no daemon to join", err.Error())
	assert.False(t, ran, "the work does not run without a daemon")

	Join = nil
	err = withDaemon(c, func(*client) error { ran = true; return nil })
	assert.ErrorAs(t, err, &join)
	assert.False(t, ran)

	Join = dial
	own := errors.New("the work's own")
	err = withDaemon(c, func(*client) error { ran = true; return own })
	assert.True(t, ran)
	assert.ErrorIs(t, err, own)
	assert.False(t, errors.As(err, &join), "an error of the work's own is not the join's")
}

// A follower that can't read the job's output.log can't go on, and exits 125:
// for a job it saw ended, saying how the job ended; for one that may still be
// running, saying so and how to follow it again.
func TestJobWait_AnUnreadableLogExits125(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	// A directory in the log's place opens, then fails to read: whoever runs
	// the test, root included.
	unreadable := func(t *testing.T, id sched.JobID) {
		t.Helper()
		log := d.job(id).LogPath
		require.NotEmpty(t, log)
		require.NoError(t, os.Remove(log))
		require.NoError(t, os.Mkdir(log, 0o755))
	}

	t.Run("a job seen ended", func(t *testing.T) {
		_, _, err := runJob(t, "run", "-d", "quick", "--", "sh", "-c", "echo hi")
		require.NoError(t, err)
		unreadable(t, 1)

		_, errOut, err := runJob(t, "wait", "1")

		assert.Equal(t, 125, exitCode(t, err))
		assert.Regexp(t, `^loom: copy the job's output: .*; job 1 done in \S+ \(exit 0\)\n$`, errOut)
	})
	t.Run("a job still running", func(t *testing.T) {
		_, _, err := runJob(t, "submit", "-d", "nap", "--no-notify", "--", "sh", "-c", "echo up; exec sleep 60")
		require.NoError(t, err)
		d.waitLog(t, 2, "up")
		unreadable(t, 2)

		_, errOut, err := runJob(t, "wait", "2")

		assert.Equal(t, 125, exitCode(t, err))
		assert.Regexp(t, `^loom: copy the job's output: .*; job 2 may still be running \(loom job wait 2 follows it again\)\n$`, errOut)
		_, _, err = runJob(t, "cancel", "2")
		require.NoError(t, err)
		d.waitFinished(t, 2)
	})
}

// frameEdit is a connection to the daemon whose client reads each frame as
// edit makes it, dropped where edit returns none, until edit says to cut: the
// client reads that frame, then a closed connection. The wire is one JSON
// frame per line.
type frameEdit struct {
	io.ReadWriteCloser
	edit    func(frame []byte) (edited []byte, cut bool)
	in, out []byte // what was read short of a whole frame; frames to deliver
	cut     bool
}

func (c *frameEdit) Read(p []byte) (int, error) {
	for len(c.out) == 0 {
		if c.cut {
			c.ReadWriteCloser.Close()
			return 0, io.EOF
		}
		chunk := make([]byte, 4096)
		n, err := c.ReadWriteCloser.Read(chunk)
		c.in = append(c.in, chunk[:n]...)
		for !c.cut {
			end := bytes.IndexByte(c.in, '\n')
			if end < 0 {
				break
			}
			var edited []byte
			edited, c.cut = c.edit(c.in[:end+1])
			c.out = append(c.out, edited...)
			c.in = c.in[end+1:]
		}
		if err != nil && len(c.out) == 0 {
			return 0, err
		}
	}
	n := copy(p, c.out)
	c.out = c.out[n:]
	return n, nil
}

// isEvent reports whether frame carries the event named name.
func isEvent(frame []byte, name string) bool {
	return bytes.Contains(frame, []byte(`"event":"`+name+`"`))
}

// queueBlind is a connection that drops the queue's views (QueueChanged), so
// its client never sees a job. With cutAtReply the daemon is lost the moment
// the submit's answer lands, before the job's view has (the Reply can come
// first, as awaitJob allows).
func queueBlind(nc io.ReadWriteCloser, cutAtReply bool) io.ReadWriteCloser {
	return &frameEdit{ReadWriteCloser: nc, edit: func(frame []byte) ([]byte, bool) {
		if isEvent(frame, "QueueChanged") {
			return nil, false
		}
		return frame, cutAtReply && isEvent(frame, "Reply")
	}}
}

// `run` whose job the daemon accepted but never reported (the queue's views
// never reach it, though the daemon stays up) can't go on: awaitJob gives up,
// and the command says the job may still be running and how to follow it
// again, and exits 125.
func TestJobRun_AJobTheDaemonNeverReportsExits125(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	t.Cleanup(func(j func() (*rpc.Client, error)) func() { return func() { Join = j } }(Join))
	Join = func() (*rpc.Client, error) {
		a, b := net.Pipe()
		d.srv.Serve(a)
		return rpc.Dial(queueBlind(b, false))
	}
	defer func(w time.Duration) { jobWait = w }(jobWait)
	jobWait = 50 * time.Millisecond

	_, errOut, err := runJob(t, "run", "-d", "quick", "--", "true")

	assert.Equal(t, 125, exitCode(t, err))
	assert.Equal(t, "loom: job 1 was submitted, but the loom daemon did not report it; job 1 may still be running (loom job wait 1 follows it again)\n", errOut)
	d.waitFinished(t, 1) // the job went on without the follower
}

// `run` that loses the daemon after it accepted the job, before the job's
// view arrives (awaitJob), and never reaches it again, says the job may still
// be running and exits 125.
func TestJobRun_LosingTheDaemonBeforeTheJobsViewSaysTheJobContinues(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	r := restartableDaemon(t, d)
	r.joinThrough = func(nc io.ReadWriteCloser) io.ReadWriteCloser { return queueBlind(nc, true) }
	r.dialErr = errors.New("dial: no loom daemon listens")
	cutRejoinFor(t, 300*time.Millisecond)

	_, errOut, err := runJob(t, "run", "-d", "quick", "--", "true")

	assert.Equal(t, 125, exitCode(t, err))
	assert.Regexp(t, `^loom: lost the loom daemon \(rpc: connection to the model lost: .+\); trying for up to 300ms to follow job 1 again\n`+
		`loom: the loom daemon has been out of reach for 300ms: .+; job 1 may still be running \(loom job wait 1 follows it again\)\n$`, errOut)
	d.waitFinished(t, 1) // the job went on without the follower
}

// An interrupted follower of a job with no owner has no message to ask for;
// it says the job goes on and how to follow it again, and exits with the
// signal's code. The job is never cancelled by the follower's end.
func TestJobRun_AnInterruptWithNoOwnerSaysSo(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	dir := t.TempDir()
	t.Cleanup(func() { open(t, dir, "end") })
	interruptWhen(t, syscall.SIGTERM, func() bool { return d.job(1).State == sched.Running })

	_, errOut, err := runJob(t, "run", "-d", "nap", "--", "sh", "-c", jobScript("await end"), "sh", dir)

	assert.Equal(t, 143, exitCode(t, err))
	assert.Contains(t, errOut, "loom: job 1 continues (loom job wait 1 follows it again)\n")
	assert.NotContains(t, errOut, "a message will bring")
	assert.NotContains(t, errOut, "no message was asked for", "a job with no owner is not asked about")
	open(t, dir, "end")
	v := d.waitFinished(t, 1)
	assert.Equal(t, sched.Done, v.State, "the job ran on and finished")
}

// Losing the daemon for good under a follower says the job may still be
// running and how to follow it again, and ends it with 125: the job's own
// exit code is not known.
func TestJobWait_LosingTheDaemonSaysTheJobContinues(t *testing.T) {
	isolateWorkspaces(t)
	pinCaps(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	_, _, err := runJob(t, "submit", "-d", "nap", "--no-notify", "--", "sh", "-c", "echo up; sleep 2")
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	// The daemon goes only once the follower has connected (and so holds the
	// running job in its replica), not after a guessed delay.
	r := restartableDaemon(t, d)
	cutRejoinFor(t, 300*time.Millisecond)
	stopped := r.stopOnJoin(t, nil)

	_, errOut, err := runJob(t, "wait", "1")
	<-stopped

	assert.Equal(t, 125, exitCode(t, err))
	assert.Regexp(t, `^loom: sized 4c/6G \(default\)\nloom: lost the loom daemon \(.+\); trying for up to 300ms to follow job 1 again\n`+
		`loom: the loom daemon has been out of reach for 300ms: .+; job 1 may still be running \(loom job wait 1 follows it again\)\n$`, errOut)
}

// An interrupt that lands after the job ended reports its outcome, not that
// it continues, and asks for no message; the exit code is the signal's.
func TestJobInterrupted_AJobThatEndedReportsItsOutcome(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	_, _, err := runJob(t, "run", "-d", "quick", "--", "true")
	require.NoError(t, err)
	// run followed the job on its own connection: the test's client sees
	// the end only once synced (d.job flushes and syncs it).
	require.Equal(t, sched.Done, d.job(1).State)
	var errOut bytes.Buffer
	c := &client{Client: d.client, errOut: &errOut, ctx: context.Background()}

	err = c.interrupted(1, syscall.SIGTERM, nil)

	assert.Equal(t, 143, exitCode(t, err))
	assert.Regexp(t, `loom: job 1 done in \S+ \(exit 0\)\n`, errOut.String())
	assert.NotContains(t, errOut.String(), "continues")
	assert.NotContains(t, errOut.String(), "no message was asked for")
}

// The follower's request for a message is refused when the daemon refuses it
// (here the job has no owner), and the refusal is written, not swallowed.
// interrupted itself asks only for an owned job that has not ended, so a test
// reaches the refusal through askForMessage: through interrupted it would
// need the job to end between the follower's look and its request.
func TestJobAskForMessage_ADaemonRefusalIsWritten(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	_, _, err := runJob(t, "submit", "-d", "nap", "--no-notify", "--", "sleep", "2")
	require.NoError(t, err)
	var errOut bytes.Buffer
	c := &client{Client: d.client, errOut: &errOut, ctx: context.Background()}

	assert.False(t, c.askForMessage(1))
	assert.Contains(t, errOut.String(), "loom: no message was asked for: job 1 has no owner\n")
	d.waitFinished(t, 1)
}

// An interrupted follower of a session's job asks the daemon for a message
// (`run` submitted it without one): the job's result then reaches the
// session's Claude through the mod when it ends.
func TestJobRun_AnInterruptAsksForAMessageWhenTheJobHasAnOwner(t *testing.T) {
	isolateWorkspaces(t)
	withModSocket(t)
	agent := fakeAgent(t, "claude.ai")
	liveWorkspace(t, "ws-a", agent, nil)
	d := serveDaemonLive(t, agent)
	_, _, err := runSession(t, "", "new", "alpha", "-w", "ws-a")
	require.NoError(t, err)
	launch := launchOf(t, d, "ws-a", "alpha")
	require.NoError(t, d.loop.ModHello(launch, core.ModHello{Mod: 1}))
	carried := playMod(t, d.loop, launch, "", "")
	t.Setenv(claudemod.EnvLaunch, launch)
	dir := t.TempDir()
	t.Cleanup(func() { open(t, dir, "end") })
	interruptWhen(t, syscall.SIGTERM, func() bool { return d.job(1).State == sched.Running })

	_, errOut, err := runJob(t, "run", "-d", "nap", "--", "sh", "-c", jobScript("await end"), "sh", dir)

	assert.Equal(t, 143, exitCode(t, err))
	assert.Contains(t, errOut, "loom: job 1 continues; a message will bring its result (loom job wait 1 follows it again)\n")
	open(t, dir, "end")
	select {
	case text := <-carried:
		assert.Contains(t, text, `[loom] job 1 "nap" finished: exit 0`, "the notice the interrupt asked for")
	case <-time.After(30 * time.Second):
		t.Fatal("the job's result never reached the session's Claude")
	}
}

// waitingJobs has a session's shell queue jobs behind one that claims the
// whole host: job 1 is that one, and runs until the test opens "hog" in dir.
func waitingJobs(t *testing.T) (d *testDaemon, launch, dir string) {
	t.Helper()
	d, launch = modSession(t)
	dir = t.TempDir()
	t.Setenv(claudemod.EnvLaunch, launch)
	_, _, err := runJob(t, "submit", "-d", "hog", "--exclusive", "--no-notify", "--", "sh", "-c", jobScript("echo up; await hog"), "sh", dir)
	require.NoError(t, err)
	t.Cleanup(func() { open(t, dir, "hog") })
	d.waitLog(t, 1, "up")
	return d, launch, dir
}

// A follower interrupted while its job waits says so, and `run` how to cancel
// it. The job stays where it is.
func TestJobRun_AnInterruptWhileTheJobWaitsNamesTheCancel(t *testing.T) {
	d, _, _ := waitingJobs(t)
	for _, tc := range []struct {
		name, says string
		args       []string
		id         sched.JobID
		state      sched.State
		last       string
	}{
		{"run of a queued job", "loom: job 2 queued (1st in line, 1 running)\n",
			[]string{"run", "-d", "next", "--cpus", "1", "--", "true"}, 2, sched.Queued,
			"loom: job 2 is still queued; a message will bring its result (loom job wait 2 follows it again, loom job cancel 2 cancels it)\n"},
		{"run of a held job", "loom: job 3 held: runs after job 1 (running)\n",
			[]string{"run", "-d", "after", "--after", "1", "--", "true"}, 3, sched.Held,
			"loom: job 3 is still held; a message will bring its result (loom job wait 3 follows it again, loom job cancel 3 cancels it)\n"},
		{"wait for a queued job", "loom: job 2 queued (1st in line, 1 running)\n",
			[]string{"wait", "2"}, 2, sched.Queued,
			"loom: job 2 is still queued; a message will bring its result to the main conversation of the session that submitted it (loom job wait 2 follows it again)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFollower(t).start(tc.args...)
			f.waitFor(tc.says)
			f.sigs <- syscall.SIGTERM

			f.endsWith(143)
			assert.True(t, strings.HasSuffix(f.errOut.String(), tc.last), "%s", f.errOut)
			assert.Equal(t, tc.state, d.job(tc.id).State)
		})
	}
}

// askedClient is a client of d's own whose daemon answers its request for a
// message (askForMessage) only once the queue shows what ready waits for:
// meanwhile runs when the answer has come and is kept back.
func askedClient(t *testing.T, d *testDaemon, meanwhile func(), ready func(core.QueueView) bool) (*client, *bytes.Buffer) {
	t.Helper()
	old := notifyWait
	notifyWait = 30 * time.Second
	t.Cleanup(func() { notifyWait = old })
	var kept []byte
	return editedClient(t, d, func(frame []byte) ([]byte, bool) {
		var (
			f     rpc.Frame
			reply core.Reply
			ev    core.QueueChanged
		)
		if !assert.NoError(t, json.Unmarshal(frame, &f)) {
			return nil, true
		}
		switch f.Event {
		case "Reply":
			if assert.NoError(t, json.Unmarshal(f.Data, &reply)) && reply.Req == notifyReq {
				kept = bytes.Clone(frame)
				meanwhile()
				return nil, false
			}
		case "QueueChanged":
			if assert.NoError(t, json.Unmarshal(f.Data, &ev)) && kept != nil && ready(ev.View) {
				both := append(bytes.Clone(frame), kept...)
				kept = nil
				return both, false
			}
		}
		return frame, false
	})
}

// asItIs is editedClient's edit that changes nothing.
func asItIs(frame []byte) ([]byte, bool) { return frame, false }

// editedClient is a client of d's own that reads each frame as edit makes it
// (frameEdit), with what it writes to stderr.
func editedClient(t *testing.T, d *testDaemon, edit func([]byte) ([]byte, bool)) (*client, *bytes.Buffer) {
	t.Helper()
	a, b := net.Pipe()
	d.srv.Serve(a)
	rc, err := rpc.Dial(&frameEdit{ReadWriteCloser: b, edit: edit})
	require.NoError(t, err)
	t.Cleanup(func() { rc.Close() })
	var errOut bytes.Buffer
	return &client{Client: rc, errOut: &errOut, ctx: context.Background()}, &errOut
}

// The daemon can take two seconds to answer the request for a message, so the
// last line says how the job stands once it has.
func TestJobRun_AnInterruptReadsTheStateAgainAfterItsRequest(t *testing.T) {
	d, launch, dir := waitingJobs(t)
	sub := &sched.Submit{Launch: launch}
	_, _, err := runJob(t, "submit", "-d", "next", "--no-notify", "--cpus", "1", "--", "sh", "-c", jobScript("await end; exit 7"), "sh", dir)
	require.NoError(t, err)
	t.Cleanup(func() { open(t, dir, "end") })
	shows := func(state sched.State) func(core.QueueView) bool {
		return func(q core.QueueView) bool {
			v, _ := jobOf(q, 2)
			return v.State == state
		}
	}

	t.Run("a queued job that started", func(t *testing.T) {
		c, errOut := askedClient(t, d, func() { open(t, dir, "hog") }, shows(sched.Running))
		v, err := c.awaitJob(2)
		require.NoError(t, err)
		require.Equal(t, sched.Queued, v.State)

		err = c.interrupted(2, syscall.SIGTERM, sub)

		assert.Equal(t, 143, exitCode(t, err))
		assert.Equal(t, "loom: job 2 continues; a message will bring its result (loom job wait 2 follows it again)\n", errOut.String())
	})
	t.Run("a job that ended", func(t *testing.T) {
		c, errOut := askedClient(t, d, func() { open(t, dir, "end") }, shows(sched.Failed))
		v, err := c.awaitJob(2)
		require.NoError(t, err)
		require.Equal(t, sched.Running, v.State)

		err = c.interrupted(2, syscall.SIGTERM, sub)

		assert.Equal(t, 143, exitCode(t, err))
		assert.Regexp(t, `^loom: job 2 failed in \S+ \(exit 7\)\n$`, errOut.String())
	})
	t.Run("a job that had ended before", func(t *testing.T) {
		c, errOut := editedClient(t, d, asItIs)
		_, err := c.awaitJob(2)
		require.NoError(t, err)

		err = c.interrupted(2, syscall.SIGTERM, sub)

		assert.Equal(t, 143, exitCode(t, err))
		assert.Regexp(t, `^loom: job 2 failed in \S+ \(exit 7\)\n$`, errOut.String(), "nothing is asked for")
	})
}

// A daemon lost before it answers the request for a message leaves how the job
// stands unknown; one lost once it has taken it will send the message.
func TestJobRun_AnInterruptWhoseRequestLosesTheDaemon(t *testing.T) {
	d, launch, _ := waitingJobs(t)
	interrupted := func(answered bool) string {
		c, errOut := editedClient(t, d, func(frame []byte) ([]byte, bool) {
			switch { // the client's one request is the one for a message
			case !isEvent(frame, "Reply"):
				return frame, false
			case answered:
				return frame, true
			}
			return nil, true
		})
		_, err := c.awaitJob(1)
		require.NoError(t, err)
		err = c.interrupted(1, syscall.SIGTERM, &sched.Submit{Launch: launch})
		assert.Equal(t, 143, exitCode(t, err))
		return errOut.String()
	}

	assert.Equal(t, "loom: job 1 continues; a message will bring its result (loom job wait 1 follows it again)\n", interrupted(true))
	assert.Regexp(t, `^loom: no message was asked for: lost the loom daemon: .+\nloom: job 1 may still be running \(loom job wait 1 follows it again\)\n$`, interrupted(false))
}

// `run` interrupted before the first view of its job came asks for a message
// all the same when a session submitted it, or nobody would hear of the job
// again. It reads as running.
func TestJobRun_AnInterruptBeforeTheFirstViewAsksForAMessage(t *testing.T) {
	d, launch, _ := waitingJobs(t)
	blind := func(frame []byte) ([]byte, bool) {
		if isEvent(frame, "QueueChanged") {
			return nil, false
		}
		return frame, false
	}

	c, errOut := editedClient(t, d, blind)
	err := c.interrupted(1, syscall.SIGTERM, &sched.Submit{Launch: launch})
	assert.Equal(t, 143, exitCode(t, err))
	assert.Equal(t, "loom: job 1 continues; a message will bring its result (loom job wait 1 follows it again)\n", errOut.String())

	c, errOut = editedClient(t, d, blind)
	err = c.interrupted(1, syscall.SIGTERM, &sched.Submit{})
	assert.Equal(t, 143, exitCode(t, err))
	assert.Equal(t, "loom: job 1 continues (loom job wait 1 follows it again)\n", errOut.String(), "from a plain shell there is nobody to message")
}

// sentClient is editedClient whose requests the test can read, as the wire
// has them.
func sentClient(t *testing.T, d *testDaemon, edit func([]byte) ([]byte, bool)) (c *client, errOut *bytes.Buffer, sent *liveBuffer) {
	t.Helper()
	a, b := net.Pipe()
	d.srv.Serve(a)
	sent = &liveBuffer{}
	rc, err := rpc.Dial(&frameEdit{ReadWriteCloser: writeTap{ReadWriteCloser: b, to: sent}, edit: edit})
	require.NoError(t, err)
	t.Cleanup(func() { rc.Close() })
	errOut = &bytes.Buffer{}
	return &client{Client: rc, errOut: errOut, ctx: context.Background()}, errOut, sent
}

// writeTap is a connection whose writes are copied to to.
type writeTap struct {
	io.ReadWriteCloser
	to io.Writer
}

func (w writeTap) Write(p []byte) (int, error) {
	_, _ = w.to.Write(p)
	return w.ReadWriteCloser.Write(p)
}

// An interrupted follower asks for no message that its submitter can't take:
// neither from inside a flow, whatever the job, nor for a job the daemon knows
// takes none. Its last line promises none then.
func TestJobInterrupted_AsksForNoMessageNobodyCanTake(t *testing.T) {
	d, launch, _ := waitingJobs(t)
	run := &sched.Submit{Launch: launch}
	for _, tc := range []struct {
		name  string
		env   string
		sub   *sched.Submit
		fate  sched.Notice
		asked bool
	}{
		{"run in a session", "", run, "", true},
		{"wait in a session", "", nil, "", true},
		{"run by a flow agent", "LOOM_FLOW_AGENT", run, "", false},
		{"wait by a flow run's job", "LOOM_FLOW_RUN", nil, "", false},
		{"run by an agent that takes no messages", "", run, sched.NoticeUnwanted, false},
		{"wait for a job whose submitter takes none", "", nil, sched.NoticeUnwanted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv(tc.env, "7")
			}
			c, errOut, sent := sentClient(t, d, func(frame []byte) ([]byte, bool) {
				return editedEvent(t, frame, func(*core.Reply) {}, func(j *core.JobView) { j.Notice = tc.fate }), false
			})
			_, err := c.awaitJob(1)
			require.NoError(t, err)

			err = c.interrupted(1, syscall.SIGTERM, tc.sub)

			assert.Equal(t, 143, exitCode(t, err))
			if tc.asked {
				assert.Contains(t, sent.String(), `"method":"NotifyJob"`)
				assert.Contains(t, errOut.String(), "a message will bring its result")
				return
			}
			assert.NotContains(t, sent.String(), "NotifyJob")
			assert.Equal(t, "loom: job 1 continues (loom job wait 1 follows it again)\n", errOut.String())
		})
	}
}

// An interrupt ends the copy of the job's output where it is, so the request
// for a message goes out though the job writes on and nobody reads any more.
// The output's first write is held until the job has written more and the
// interrupt has come, and its next one would fail.
func TestJobRun_AnInterruptStopsTheCopyBeforeItAsks(t *testing.T) {
	d, launch := modSession(t)
	dir := t.TempDir()
	t.Setenv(claudemod.EnvLaunch, launch)
	submitted(t, d, dir, "echo one; await more; echo two; await end", "one\n")
	t.Cleanup(func() { open(t, dir, "end") })
	c, errOut := editedClient(t, d, asItIs)
	var interrupt context.CancelFunc
	c.ctx, interrupt = context.WithCancel(context.Background())
	defer interrupt()
	_, err := c.awaitJob(1)
	require.NoError(t, err)
	out := &liveBuffer{hold: make(chan struct{}), held: make(chan struct{}), gone: syscall.EPIPE}
	release := sync.OnceFunc(func() { close(out.hold) })
	defer release()
	ended := make(chan error, 1)

	go func() {
		ended <- c.follow(out, 1, func() os.Signal { return syscall.SIGTERM }, &sched.Submit{Launch: launch})
	}()
	select {
	case <-out.held:
	case <-time.After(30 * time.Second):
		require.Fail(t, "the follower copied nothing")
	}
	open(t, dir, "more")
	d.waitLog(t, 1, "two\n")
	interrupt()
	release()

	select {
	case err = <-ended:
	case <-time.After(30 * time.Second):
		require.Fail(t, "the follower never ended")
	}
	assert.Equal(t, 143, exitCode(t, err), "%s", errOut)
	assert.Equal(t, "one\n", out.String())
	assert.True(t, strings.HasSuffix(errOut.String(), "loom: job 1 continues; a message will bring its result (loom job wait 1 follows it again)\n"), "%s", errOut)
}

// failingWriter is an output whose every write fails with err, once the test
// has closed fail; wrote closes at the first.
type failingWriter struct {
	err         error
	wrote, fail chan struct{}
	once        sync.Once
}

func (w *failingWriter) Write([]byte) (int, error) {
	w.once.Do(func() { close(w.wrote) })
	<-w.fail
	return 0, w.err
}

// A write that fails because an interrupt also took its reader still has the
// message asked for. A reader that is gone with no interrupt ends the follower
// silently with a shell's 141, and asks for nothing. Any other failed write is
// said, as it was.
func TestJobWait_AReaderThatIsGone(t *testing.T) {
	d, launch := modSession(t)
	dir := t.TempDir()
	t.Setenv(claudemod.EnvLaunch, launch)
	submitted(t, d, dir, "echo one; await end", "one\n")
	t.Cleanup(func() { open(t, dir, "end") })
	grace := pipeGrace
	t.Cleanup(func() { pipeGrace = grace })
	const continues = "loom: job 1 continues; a message will bring its result to the main conversation of the session that submitted it (loom job wait 1 follows it again)\n"

	const (
		never  = iota
		before // the write fails
		after  // the write has failed
	)
	follow := func(t *testing.T, writeErr error, stderrToo bool, interrupted int) (code int, said string, asked bool) {
		var replied atomic.Bool
		c, errOut := editedClient(t, d, func(frame []byte) ([]byte, bool) {
			if isEvent(frame, "Reply") { // the client's one request is the one for a message
				replied.Store(true)
			}
			return frame, false
		})
		ctx, interrupt := context.WithCancel(context.Background())
		defer interrupt()
		c.ctx = ctx
		_, err := c.awaitJob(1)
		require.NoError(t, err)
		w := &failingWriter{err: writeErr, wrote: make(chan struct{}), fail: make(chan struct{})}
		fail := sync.OnceFunc(func() { close(w.fail) })
		defer fail()
		var out io.Writer = w
		if stderrToo {
			out, c.errOut = io.Discard, w
		}
		pipeGrace = 10 * time.Millisecond
		if interrupted == after {
			pipeGrace = 30 * time.Second
		}
		ended := make(chan error, 1)
		go func() { ended <- c.follow(out, 1, func() os.Signal { return syscall.SIGTERM }, nil) }()
		select {
		case <-w.wrote:
		case <-time.After(30 * time.Second):
			require.Fail(t, "the follower wrote nothing")
		}
		if interrupted == before {
			interrupt()
		}
		fail()
		if interrupted == after {
			time.Sleep(100 * time.Millisecond) // a follower that doesn't wait for the interrupt has ended
			interrupt()
		}
		select {
		case err = <-ended:
		case <-time.After(30 * time.Second):
			require.Fail(t, "the follower never ended")
		}
		return exitCode(t, err), errOut.String(), replied.Load()
	}

	for _, tc := range []struct {
		name        string
		err         error
		stderr      bool
		interrupted int
		code        int
		said        string
		asked       bool
	}{
		{"stdout's, taken by the interrupt", syscall.EPIPE, false, before, 143, continues, true},
		{"stdout's, just before the interrupt", syscall.EPIPE, false, after, 143, continues, true},
		{"stdout's, with no interrupt", syscall.EPIPE, false, never, 141, "", false},
		{"stderr's, taken by the interrupt", syscall.EPIPE, true, before, 143, "", true},
		{"stderr's, with no interrupt", syscall.EPIPE, true, never, 141, "", false},
		{"another failure, at an interrupt", syscall.EIO, false, before, 143, continues, true},
		{"another failure, with no interrupt", syscall.EIO, false, never, 125,
			"loom: copy the job's output: input/output error; job 1 may still be running (loom job wait 1 follows it again)\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, said, asked := follow(t, tc.err, tc.stderr, tc.interrupted)
			assert.Equal(t, tc.code, code)
			assert.Equal(t, tc.said, said)
			assert.Equal(t, tc.asked, asked, "asked for a message")
		})
	}

	open(t, dir, "end")
	d.waitFinished(t, 1)
	for name, interrupted := range map[string]int{"with no interrupt": never, "at an interrupt": before} {
		t.Run("of a job that has ended, "+name, func(t *testing.T) {
			code, said, asked := follow(t, syscall.EPIPE, false, interrupted)
			assert.Equal(t, 141, code)
			assert.Empty(t, said)
			assert.False(t, asked)
		})
	}
}

// An interrupt stops `logs` in the middle of a log, an ended job's too: it has
// no outcome to give.
func TestJobLogs_AnInterruptStopsThePrinting(t *testing.T) {
	d, dir := rejoinFixture(t)
	submitted(t, d, dir, "echo one", "one\n")
	d.waitFinished(t, 1)
	for _, follow := range []bool{false, true} {
		c, _ := editedClient(t, d, asItIs)
		_, err := c.awaitJob(1)
		require.NoError(t, err)
		var out bytes.Buffer
		require.NoError(t, c.logs(&out, 1, nil, follow))
		assert.Equal(t, "one\n", out.String())

		ctx, interrupt := context.WithCancel(context.Background())
		interrupt()
		c.ctx = ctx
		out.Reset()
		assert.ErrorIs(t, c.logs(&out, 1, nil, follow), context.Canceled, "follow %v", follow)
		assert.Empty(t, out.String())
	}
}

// A follower interrupted in a write that a slow reader held up may have missed
// its job's end, and the job may have left the list by then: the last line is
// how it ended, as its kept result says, not that it continues.
func TestJobRun_AnInterruptAfterTheJobLeftTheListGivesItsOutcome(t *testing.T) {
	d, dir := rejoinFixture(t)
	submitted(t, d, dir, "echo one; await end; exit 7", "one\n")
	c, errOut := editedClient(t, d, asItIs)
	var interrupt context.CancelFunc
	c.ctx, interrupt = context.WithCancel(context.Background())
	defer interrupt()
	_, err := c.awaitJob(1)
	require.NoError(t, err)
	out := &liveBuffer{hold: make(chan struct{}), held: make(chan struct{})}
	release := sync.OnceFunc(func() { close(out.hold) })
	defer release()
	ended := make(chan error, 1)

	go func() { ended <- c.follow(out, 1, func() os.Signal { return syscall.SIGINT }, &sched.Submit{}) }()
	select {
	case <-out.held:
	case <-time.After(30 * time.Second):
		require.Fail(t, "the follower copied nothing")
	}
	open(t, dir, "end")
	d.waitFinished(t, 1)
	d.leaves(t, 1)
	require.NoError(t, c.FlushForTest()) // the follower's client knows it too
	interrupt()
	release()

	select {
	case err = <-ended:
	case <-time.After(30 * time.Second):
		require.Fail(t, "the follower never ended")
	}
	assert.Equal(t, 130, exitCode(t, err))
	assert.Regexp(t, `^loom: job 1 failed in \S+ \(exit 7\)\n$`, errOut.String())
}

// A daemon that is there but answers nothing can't keep an interrupted follower:
// the request for a message and the wait for its answer have one bound.
func TestJobWait_AnInterruptOutlastsASilentDaemon(t *testing.T) {
	d, _, _ := waitingJobs(t)
	join, wait := Join, notifyWait
	t.Cleanup(func() { Join, notifyWait = join, wait })
	notifyWait = 200 * time.Millisecond
	for _, tc := range []struct {
		name string
		lost func(frame []byte, f rpc.Frame) bool
	}{
		{"that doesn't answer the request", func(_ []byte, f rpc.Frame) bool { return f.ID != 0 || f.Event != "" }},
		{"that sends no Reply after it", func(frame []byte, _ rpc.Frame) bool { return isEvent(frame, "Reply") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var silent atomic.Bool
			Join = func() (*rpc.Client, error) {
				a, b := net.Pipe()
				d.srv.Serve(a)
				return rpc.Dial(&frameEdit{ReadWriteCloser: b, edit: func(frame []byte) ([]byte, bool) {
					var f rpc.Frame
					if silent.Load() && assert.NoError(t, json.Unmarshal(frame, &f)) && tc.lost(frame, f) {
						return nil, false
					}
					return frame, false
				}})
			}
			f := newFollower(t).start("wait", "1")
			f.waitFor("up\n")
			silent.Store(true)
			f.sigs <- syscall.SIGTERM

			f.endsWith(143)
			assert.True(t, strings.HasSuffix(f.errOut.String(),
				"loom: no message was asked for: the daemon did not answer\nloom: job 1 continues (loom job wait 1 follows it again)\n"), "%s", f.errOut)
		})
	}
}

// The helps say what a last line can't tell an agent that stopped its
// follower's background task.
func TestJobHelp_SaysWhatAnInterruptLeaves(t *testing.T) {
	for _, c := range []*cobra.Command{newJobRunCmd(), newJobWaitCmd()} {
		for _, want := range []string{
			"An interrupt (Ctrl-C) or stopping its background task ends the follower, never the job: ",
			"loom job wait N follows it again, loom job cancel N cancels it.",
			"A restart of the loom daemon ends neither: the follower waits for the daemon and carries on.",
			"A Bash timeout can move the command to the background, where it goes on.",
		} {
			assert.Contains(t, c.Long, want, c.Name())
		}
		assert.NotContains(t, c.Long, "A timeout")
	}
	assert.Contains(t, newJobRunCmd().Long, "An interrupted follower asks for one when the job belongs to a session, "+
		"except inside a flow run or when the agent that submitted it takes none.")
	wait := newJobWaitCmd().Long
	for _, want := range []string{"exits with 75", "no message", "the end of its log",
		"exits with the job's code, or as above for a job that has none, also when the log can't be read, which it prints instead.",
		"An interrupted follower asks for a message with the result, which goes to the agent that submitted the job, " +
			"or to its session's main conversation when loom couldn't tell which; it asks for none inside a flow run, or when that agent takes none."} {
		assert.Contains(t, wait, want)
	}
	cancel := newJobCancelCmd().Long
	assert.Contains(t, cancel, "Jobs held after the cancelled one (--after) are cancelled with it.")
	assert.Contains(t, cancel, "The ID can be any session's job, so cancel only your own.")
}

// The end of a log that `wait --for` prints, and that a message carries, is cut
// at so many bytes too: asking for more lines may show no more of it.
func TestJobHelp_SaysWhatTheTailIsCutTo(t *testing.T) {
	for cmd, want := range map[*cobra.Command]string{
		newJobWaitCmd():   "With --for, the last `N` lines of the log to print, 0–200, within its last 4,000 bytes (loom job logs prints more)",
		newJobSubmitCmd(): "Lines of output the result message carries, 0–200, within the output's last 4,000 bytes (loom job logs prints more)",
	} {
		assert.Equal(t, want, cmd.Flags().Lookup("tail").Usage, cmd.Name())
	}
}

// The bullet both context files give an agent (in the tail they share), with
// the bullets nested under it, up to the next bullet of its own depth,
// tells it how to submit work and which flags claim resources. A flag renamed
// on the commands but not there would send agents to a command that refuses
// it, so every flag the bullet names must exist on both `submit` and
// `run`, but for `wait`'s --for. Neither file promises that builds and tests run directly, which the
// bullet contradicts (spec §8). The bullet also tells the agent that a
// job's message goes back to the subagent that submitted it (subagent job
// results spec §9).
func TestJobContext_NamesOnlyFlagsTheCommandsHave(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, session.WriteLoomContextFiles(dir, false))
	flagName := regexp.MustCompile(`--[a-z]+`)

	for _, name := range []string{"claude-loom-context.md", "claude-loom-context-workspace.md"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		text := string(b)
		start := strings.Index(text, "**Heavy work goes through loom's work queue.**")
		require.GreaterOrEqual(t, start, 0, "%s carries the paragraph", name)
		para, _, _ := strings.Cut(text[start:], "\n- ")
		assert.NotContains(t, text, "running builds and tests", name)

		assert.Contains(t, para, `loom job submit -d "<what>" -- <cmd>`, name)
		assert.Contains(t, para, `loom job run -d "<what>" -- <cmd>`, name)
		assert.Contains(t, para, "subagent", name)
		assert.Contains(t, para, "the message goes back to whoever did, a subagent included.", name)
		flags := flagName.FindAllString(para, -1)
		assert.ElementsMatch(t, []string{"--cpus", "--mem", "--io", "--exclusive", "--lock", "--local", "--remote", "--env", "--after", "--for"}, flags, name)
		assert.NotNil(t, newJobWaitCmd().Flags().Lookup("for"))
		flags = slices.DeleteFunc(flags, func(flag string) bool { return flag == "--for" })
		for _, flag := range flags {
			for _, command := range []*cobra.Command{newJobSubmitCmd(), newJobRunCmd()} {
				assert.NotNil(t, command.Flags().Lookup(strings.TrimPrefix(flag, "--")), "%s: loom job %s has no %s", name, command.Name(), flag)
			}
		}
	}
}

// submit's last line says a job that has already ended ended, not that it
// started: a start that failed or a cancel can land before the command
// returns.
func TestJobPrintPlacement_SaysHowAnEndedJobEnded(t *testing.T) {
	d := &client{}
	for _, tc := range []struct {
		name string
		view core.JobView
		want string
	}{
		{"running", core.JobView{ID: 4, State: sched.Running}, "job 4 started\n"},
		{"done", core.JobView{ID: 4, State: sched.Done, Exit: &sched.Exit{}}, "job 4 done\n"},
		{"cancelled", core.JobView{ID: 4, State: sched.Cancelled}, "job 4 cancelled\n"},
		{"lost", core.JobView{ID: 4, State: sched.Lost}, "job 4 lost\n"},
		{"failed", core.JobView{ID: 4, State: sched.Failed, Exit: &sched.Exit{Code: 3}}, "job 4 failed (exit 3)\n"},
		{"failed to start", core.JobView{ID: 4, State: sched.Failed, Failure: "its folder is gone"}, "job 4 failed (not started)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			d.printPlacement(&out, tc.view)
			assert.Equal(t, tc.want, out.String())
		})
	}
}

func TestJobList_ShowsUsualDurationsOverdueMarksAndForecasts(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	q := core.QueueView{Jobs: []core.JobView{
		{ID: 1, State: sched.Running, Description: "tests", Claim: sched.Claim{CPUs: 4, MemoryGB: 2}, Started: now.Add(-9 * time.Minute), Usual: 2 * time.Minute, OverdueAfter: 7 * time.Minute},
		{ID: 2, State: sched.Queued, Description: "build", Claim: sched.Claim{CPUs: 4, MemoryGB: 6}, Submitted: now, StartsAt: now.Add(3 * time.Minute), Waiting: "needs 4 cores (0 free)"},
	}}
	var out bytes.Buffer
	require.NoError(t, writeJobList(&out, q, false, now))
	assert.Regexp(t, `(?m)^1 +running +tests +- +4c/2G +9m0s +~2m overdue *$`, out.String())
	assert.Regexp(t, `(?m)^2 +queued +build +- +4c/6G +0s +- +starts ~3m · needs 4 cores \(0 free\)$`, out.String())
}

func TestOwnerText_NamesTheSubagent(t *testing.T) {
	assert.Equal(t, "-", ownerText(core.JobView{}))
	assert.Equal(t, "lto build", ownerText(core.JobView{Owner: 3, OwnerTitle: "lto build"}))
	assert.Equal(t, "lto build › ab91bd4", ownerText(core.JobView{Owner: 3, OwnerTitle: "lto build", Agent: "ab91bd4b710780552"}))
	assert.Equal(t, "#3 › ab91bd4", ownerText(core.JobView{Owner: 3, Agent: "ab91bd4b710780552"}))
}

// Inside a flow, a job asks for no message at any time: neither its submitter
// nor anybody else is woken by one. The marks of a loom session or a job alone
// say nothing of a flow.
func TestJobSubmission_AFlowsJobTakesNoMessages(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		flow bool
	}{
		{"no mark", nil, false},
		{"a flow agent", map[string]string{"LOOM_FLOW_AGENT": "verifier"}, true},
		{"a flow run's job", map[string]string{"LOOM_FLOW_RUN": "7"}, true},
		{"empty marks", map[string]string{"LOOM_FLOW_AGENT": "", "LOOM_FLOW_RUN": ""}, false},
		{"a session's job", map[string]string{"LOOM_LAUNCH": "L1", "LOOM_JOB": "9"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, value := range tc.env {
				t.Setenv(name, value)
			}
			for _, notify := range []bool{true, false} {
				f, c, args := parsedSubmit(t, "--", "true")
				sub, err := f.submission(c, args, notify, defaultTail)
				require.NoError(t, err)
				assert.Equal(t, tc.flow, sub.NoMessages)
				assert.Equal(t, notify && !tc.flow, sub.Notify)
				assert.Nil(t, sub.Caller, "a test's process is no Bash call of Claude's")
			}
		})
	}
}

// routedTo has the commands' daemon answer each submission with route, on a
// job of session 3 and agent, in state when it isn't "": what a daemon that
// serves the session would say.
func routedTo(t *testing.T, d *testDaemon, route core.JobRoute, agent string, state sched.State) {
	t.Helper()
	orig := Join
	t.Cleanup(func() { Join = orig })
	Join = func() (*rpc.Client, error) {
		a, b := net.Pipe()
		d.srv.Serve(a)
		return rpc.Dial(&frameEdit{ReadWriteCloser: b, edit: func(frame []byte) ([]byte, bool) {
			return editedEvent(t, frame, func(r *core.Reply) { r.Route = route }, func(j *core.JobView) {
				j.Owner, j.Agent = 3, agent
				if state != "" {
					j.State = state
				}
			}), false
		}})
	}
}

// editedEvent is frame with its Reply changed by reply, or each job of its
// QueueChanged by job; any other frame as it is.
func editedEvent(t *testing.T, frame []byte, reply func(*core.Reply), job func(*core.JobView)) []byte {
	var (
		f  rpc.Frame
		ev any
	)
	if !assert.NoError(t, json.Unmarshal(frame, &f)) {
		return frame
	}
	switch f.Event {
	case "Reply":
		var r core.Reply
		if !assert.NoError(t, json.Unmarshal(f.Data, &r)) {
			return frame
		}
		reply(&r)
		ev = r
	case "QueueChanged":
		var q core.QueueChanged
		if !assert.NoError(t, json.Unmarshal(f.Data, &q)) {
			return frame
		}
		for i := range q.View.Jobs {
			job(&q.View.Jobs[i])
		}
		ev = q
	default:
		return frame
	}
	var err error
	if f.Data, err = json.Marshal(ev); !assert.NoError(t, err) {
		return frame
	}
	edited, err := json.Marshal(f)
	assert.NoError(t, err)
	return append(edited, '\n')
}

// submit's last line says who will hear of the job, by its ID, and what to do
// when nobody is sure to: an agent often keeps only that line. It stays the
// last with a warning, for a held job and for one that has already ended.
func TestJobSubmit_ItsLastLineSaysWhoWillHear(t *testing.T) {
	const (
		toAgent  = "job %d's result comes back to this subagent (ab91bd4)"
		toMain   = "job %d's result comes to this session"
		unknown  = "job %[1]d's result comes to this session's main conversation: loom can't tell which agent submitted it, so a subagent follows it with loom job wait %[1]d --for 170"
		noAgent  = "no message comes to this agent: follow job %[1]d before you finish, with loom job wait %[1]d --for 170"
		noMod    = "no message can come now: this session's loom mod isn't connected; follow job %[1]d with loom job wait %[1]d --for 170"
		noOwner  = "no session to notify: follow it with loom job wait %d"
		agent    = "ab91bd4b710780552"
		launched = "a-launch-the-daemon-doesn't-serve" // so each submission has a warning too
	)
	d, dir := rejoinFixture(t)
	_, _, err := runJob(t, "submit", "-d", "hog", "--cpus", "1", "--mem", "1", "--no-notify", "--", "sh", "-c", jobScript("await end"), "sh", dir)
	require.NoError(t, err)
	t.Cleanup(func() { open(t, dir, "end") })
	last := sched.JobID(1)

	for _, tc := range []struct {
		name   string
		route  core.JobRoute
		agent  string
		launch string
		args   []string
		env    string
		want   string // "" for no such line
	}{
		{"a subagent's", core.RouteAgent, agent, launched, nil, "",
			toAgent + ": stay in your turn until then, with loom job wait %[1]d --for 170"},
		{"the main conversation's", core.RouteMain, "", launched, nil, "", toMain},
		{"the main conversation's, whatever the view says", core.RouteMain, agent, launched, nil, "", toMain},
		{"nobody's that loom can tell", core.RouteUnknown, "", launched, nil, "", unknown},
		{"a subagent's that the mod can't send to", core.RouteUnknown, agent, launched, nil, "", unknown},
		{"one that takes no messages", core.RouteNone, agent, launched, nil, "", noAgent},
		{"one whose mod is away", core.RouteNoMod, agent, launched, nil, "", noMod},
		{"a daemon that doesn't say, a subagent's", "", agent, launched, nil, "", toAgent},
		{"a daemon that doesn't say", "", "", launched, nil, "", toMain},
		{"a daemon that doesn't say, in a flow", "", "", launched, nil, "LOOM_FLOW_AGENT", noAgent},
		{"in a flow", core.RouteNone, "", launched, nil, "LOOM_FLOW_RUN", noAgent},
		{"--no-notify", "", agent, launched, []string{"--no-notify"}, "", ""},
		{"--no-notify in a flow", core.RouteNone, "", launched, []string{"--no-notify"}, "LOOM_FLOW_AGENT", ""},
		{"a plain shell", "", "", "", nil, "", noOwner},
		{"a plain shell with --no-notify", "", "", "", []string{"--no-notify"}, "", noOwner},
	} {
		for _, stands := range []struct {
			name, says string
			state      sched.State
			args       []string
		}{
			{"started", "", "", nil},
			{"held", " held: ", "", []string{"--after", "1"}},
			{"ended", " done", sched.Done, nil},
		} {
			t.Run(tc.name+", "+stands.name, func(t *testing.T) {
				routedTo(t, d, tc.route, tc.agent, stands.state)
				t.Setenv(claudemod.EnvLaunch, tc.launch)
				if tc.env != "" {
					t.Setenv(tc.env, "7")
				}
				args := append([]string{"submit", "-d", "x", "--cpus", "1", "--mem", "1"}, tc.args...)
				args = append(append(args, stands.args...), "--", "true")

				out, errOut, err := runJob(t, args...)
				last++

				require.NoError(t, err)
				assert.Contains(t, out, fmt.Sprintf("job %d%s", last, stands.says))
				if tc.launch != "" {
					assert.Contains(t, errOut, "loom: this shell's loom session", "with a warning")
				}
				if tc.want == "" {
					assert.NotRegexp(t, "result|message|follow", out)
					return
				}
				assert.True(t, strings.HasSuffix(out, "\n"+fmt.Sprintf(tc.want, last)+"\n"), "%s", out)
			})
		}
	}
}

// A job whose launch the daemon doesn't serve has no owner: the warning says
// so, and the last line promises nothing.
func TestResultRoute_AnUnknownLaunchHasTheWarningAlone(t *testing.T) {
	assert.Empty(t, resultRoute(sched.Submit{Launch: "L1", Notify: true}, core.JobView{ID: 1}, "", true))
}

// An interrupted follower's last line says how the job stands, whether a
// message comes and to whom, and what can be done with it. A job not seen yet
// has no view, only its ID.
func TestInterruptedLine(t *testing.T) {
	const agent = "ab91bd4b710780552"
	view := func(state sched.State, attempt int, agent string) core.JobView {
		return core.JobView{ID: 14, State: state, Attempt: attempt, Agent: agent}
	}
	for _, tc := range []struct {
		name       string
		view       core.JobView
		asked, run bool
		want       string
	}{
		{"run, queued", view(sched.Queued, 0, ""), true, true,
			"job 14 is still queued; a message will bring its result (loom job wait 14 follows it again, loom job cancel 14 cancels it)"},
		{"run, held", view(sched.Held, 0, ""), true, true,
			"job 14 is still held; a message will bring its result (loom job wait 14 follows it again, loom job cancel 14 cancels it)"},
		{"run, requeued", view(sched.Queued, 1, ""), true, true,
			"job 14 is queued again; a message will bring its result (loom job wait 14 follows it again, loom job cancel 14 cancels it)"},
		{"run, running", view(sched.Running, 0, ""), true, true,
			"job 14 continues; a message will bring its result (loom job wait 14 follows it again)"},
		{"run, running again", view(sched.Running, 1, ""), true, true,
			"job 14 continues; a message will bring its result (loom job wait 14 follows it again)"},
		{"run, not seen yet", core.JobView{ID: 14}, true, true,
			"job 14 continues; a message will bring its result (loom job wait 14 follows it again)"},
		{"wait, queued", view(sched.Queued, 0, ""), true, false,
			"job 14 is still queued; a message will bring its result to the main conversation of the session that submitted it (loom job wait 14 follows it again)"},
		{"wait, held", view(sched.Held, 0, ""), true, false,
			"job 14 is still held; a message will bring its result to the main conversation of the session that submitted it (loom job wait 14 follows it again)"},
		{"wait, requeued", view(sched.Queued, 2, ""), true, false,
			"job 14 is queued again; a message will bring its result to the main conversation of the session that submitted it (loom job wait 14 follows it again)"},
		{"wait, running", view(sched.Running, 0, ""), true, false,
			"job 14 continues; a message will bring its result to the main conversation of the session that submitted it (loom job wait 14 follows it again)"},
		{"wait, a subagent's", view(sched.Running, 0, agent), true, false,
			"job 14 continues; a message will bring its result to the subagent that submitted it (ab91bd4) (loom job wait 14 follows it again)"},
		{"run, a subagent's, queued", view(sched.Queued, 0, agent), true, true,
			"job 14 is still queued; a message will bring its result to this subagent (ab91bd4) (loom job wait 14 follows it again, loom job cancel 14 cancels it)"},
		{"run, a subagent's, running", view(sched.Running, 0, agent), true, true,
			"job 14 continues; a message will bring its result to this subagent (ab91bd4) (loom job wait 14 follows it again)"},
		{"run, no message, queued", view(sched.Queued, 0, agent), false, true,
			"job 14 is still queued (loom job wait 14 follows it again, loom job cancel 14 cancels it)"},
		{"run, no message, running", view(sched.Running, 0, agent), false, true,
			"job 14 continues (loom job wait 14 follows it again)"},
		{"wait, no message, queued", view(sched.Queued, 0, ""), false, false,
			"job 14 is still queued (loom job wait 14 follows it again)"},
	} {
		assert.Equal(t, tc.want, interruptedLine(tc.view, tc.asked, tc.run), tc.name)
	}
}

func TestJobSubmission_TheAfterFlag(t *testing.T) {
	f, c, args := parsedSubmit(t, "--after", "14", "--", "true")
	sub, err := f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Equal(t, sched.JobID(14), sub.After)

	f, c, args = parsedSubmit(t, "--", "true")
	sub, err = f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Zero(t, sub.After, "none")

	f, c, args = parsedSubmit(t, "--after", "0", "--", "true")
	_, err = f.submission(c, args, true, defaultTail)
	assert.EqualError(t, err, "--after is 0: it must be a job ID")
}

func TestJobSubmission_TheLockFlag(t *testing.T) {
	f, c, args := parsedSubmit(t, "--lock", "port:4300", "--lock", "port:4310", "--", "true")
	sub, err := f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Equal(t, []string{"port:4300", "port:4310"}, sub.Locks)

	f, c, args = parsedSubmit(t, "--", "true")
	sub, err = f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Empty(t, sub.Locks, "none")
}

func TestJobSubmission_ThePlacementFlags(t *testing.T) {
	f, c, args := parsedSubmit(t, "--remote", "--env", "RUST_LOG", "--env", "CI", "--", "true")
	sub, err := f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Equal(t, sched.PlaceRemote, sub.Placement)
	assert.Equal(t, []string{"RUST_LOG", "CI"}, sub.RemoteEnv)

	f, c, args = parsedSubmit(t, "--local", "--", "true")
	sub, err = f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Equal(t, sched.PlaceLocal, sub.Placement)
	assert.Empty(t, sub.RemoteEnv)

	f, c, args = parsedSubmit(t, "--", "true")
	sub, err = f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Empty(t, sub.Placement, "no flag: the workspace's setting decides")
	assert.Empty(t, sub.RemoteEnv)

	f, c, args = parsedSubmit(t, "--local", "--remote", "--", "true")
	_, err = f.submission(c, args, true, defaultTail)
	assert.EqualError(t, err, "--local and --remote can't both be given")

	f, c, args = parsedSubmit(t, "--env", "A=b", "--", "true")
	sub, err = f.submission(c, args, true, defaultTail)
	require.NoError(t, err)
	assert.Equal(t, []string{"A=b"}, sub.RemoteEnv, "sent as given: the daemon refuses a value, with its own text")
}

// Two jobs naming one lock take turns: the second queues behind the first,
// says why, and starts once the first has ended.
func TestJobSubmit_QueuesBehindAJobHoldingItsLock(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")

	out, _, err := runJob(t, "submit", "-d", "e2e a", "--cpus", "1", "--mem", "1", "--lock", "port:4300", "--", "sh", "-c", "echo up; exec sleep 60")
	require.NoError(t, err)
	assert.Contains(t, out, "job 1 started\n")
	d.waitLog(t, 1, "up")

	out, _, err = runJob(t, "submit", "-d", "e2e b", "--cpus", "1", "--mem", "1", "--lock", "port:4300", "--", "true")
	require.NoError(t, err)
	assert.Contains(t, out, "job 2 queued (1st in line, 1 running): waits for lock port:4300 (job 1)\n")

	_, _, err = runJob(t, "cancel", "1")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return d.job(2).State == sched.Done }, 20*time.Second, 50*time.Millisecond,
		"the lock's holder ended, so job 2 ran")
}

func TestJobSubmission_LocksAnOlderDaemonIgnored(t *testing.T) {
	sub := sched.Submit{Locks: []string{"port:4300"}}
	assert.True(t, locksIgnored(sub, core.JobView{ID: 5}), "a view without the locks: the daemon dropped them")
	assert.False(t, locksIgnored(sub, core.JobView{ID: 5, Locks: []string{"port:4300"}}))
	assert.False(t, locksIgnored(sched.Submit{}, core.JobView{ID: 5}), "no lock asked for")
}

func TestJobStartedLine_AReleasedJobCountsFromItsPrerequisitesEnd(t *testing.T) {
	t0 := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	v := core.JobView{ID: 15, After: 14, Submitted: t0, Ready: t0.Add(3 * time.Minute), Started: t0.Add(3*time.Minute + 2*time.Second)}
	assert.Equal(t, "job 15 started 2s after job 14 ended", startedLine(v))
	v.Ready = t0 // queued at once after a job already done
	assert.Equal(t, "job 15 started after 3m2s", startedLine(v))
	v.After, v.Ready = 0, time.Time{} // a record from an earlier build
	assert.Equal(t, "job 15 started after 3m2s", startedLine(v))
}

func TestJobList_ShowsAHeldJobAndWhatItRunsAfter(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	q := core.QueueView{Jobs: []core.JobView{
		{ID: 4, State: sched.Running, Description: "build", Claim: sched.Claim{CPUs: 4, MemoryGB: 6}, Submitted: now.Add(-5 * time.Minute), Started: now.Add(-3 * time.Minute)},
		{ID: 5, State: sched.Held, Description: "tests", After: 4, Claim: sched.Claim{CPUs: 2, MemoryGB: 2}, Submitted: now.Add(-2 * time.Minute), Waiting: "after job 4 (running)"},
	}}
	var out bytes.Buffer
	require.NoError(t, writeJobList(&out, q, false, now))
	assert.Regexp(t, `(?m)^5 +held +tests +- +2c/2G +2m0s +- +after job 4 \(running\)$`, out.String())
}

func TestJobBeliefCommand_NamesWhatItRunsAfter(t *testing.T) {
	v := sched.BeliefView{Belief: sched.Belief{Signature: sched.Signature{Command: []string{"cargo", "test"}}}}
	assert.Equal(t, "cargo test", beliefCommand(v))
	v.After = []string{"cargo", "test", "--no-run"}
	assert.Equal(t, "cargo test (after cargo test --no-run)", beliefCommand(v))
}

// The whole path through a daemon: a job submitted --after a running one is
// held, and its follower says so, then counts its start from the end of the
// job it waited on.
func TestJobSubmit_AfterHoldsTheJobUntilItsPrerequisiteIsDone(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	_, _, err := runJob(t, "submit", "-d", "build", "--no-notify", "--", "sh", "-c", "echo up; sleep 3")
	require.NoError(t, err)

	out, _, err := runJob(t, "submit", "-d", "tests", "--after", "1", "--", "sh", "-c", "echo ran")
	require.NoError(t, err)
	assert.Regexp(t, `^job 2 held: runs after job 1 \((queued|running)\)\n`, out)

	out, errOut, err := runJob(t, "wait", "2")
	require.NoError(t, err)
	assert.Equal(t, "ran\n", out)
	assert.Regexp(t, `(?s)loom: job 2 held: runs after job 1 \(running\)\n.*loom: job 2 started \d+s after job 1 ended\n.*loom: job 2 done in \S+ \(exit 0\)\n`, errOut)
	d.waitFinished(t, 1)
}

func TestJobRun_AJobWhosePrerequisiteFailsExits125(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	serveDaemon(t, "true")
	_, _, err := runJob(t, "submit", "-d", "build", "--no-notify", "--", "sh", "-c", "sleep 1; exit 3")
	require.NoError(t, err)

	_, errOut, err := runJob(t, "run", "-d", "tests", "--after", "1", "--", "true")

	assert.Equal(t, 125, exitCode(t, err))
	assert.Contains(t, errOut, "loom: job 2 was cancelled because job 1 failed (exit 3)\n")
	assert.NotRegexp(t, chainLine, errOut, "the job it ran after was not done")
}

// chainLine is what a `run --after 1` says of job 1, whose result nobody else
// is sent.
var chainLine = regexp.MustCompile(`(?m)^loom: Job 1 "build" was done in \S+\. Log: \S+/1/output\.log$`)

// saidChain asserts that the follower said chainLine want times.
func (f *followerRun) saidChain(want int) {
	f.t.Helper()
	assert.Len(f.t, chainLine.FindAllString(f.errOut.String(), -1), want, "%s", f.errOut)
}

// chainFixture is a daemon on which job 1, "build", runs until the test opens
// "built", with room beside it.
func chainFixture(t *testing.T) (*testDaemon, string) {
	t.Helper()
	d, dir := rejoinFixture(t)
	_, _, err := runJob(t, "submit", "-d", "build", "--cpus", "1", "--mem", "1", "--no-notify", "--", "sh", "-c", jobScript("echo up; await built"), "sh", dir)
	require.NoError(t, err)
	d.waitLog(t, 1, "up")
	return d, dir
}

// runAfter is the command line of a `run --after 1` of script on 4 cores.
func runAfter(dir, script string) []string {
	return []string{"run", "-d", "tests", "--after", "1", "--cpus", "4", "--mem", "1", "--", "sh", "-c", jobScript(script), "sh", dir}
}

// heldFollower is runAfter's command, stopped at its first line, which says
// that its job is held: it looks at nothing more until release.
func heldFollower(t *testing.T, args []string) (f *followerRun, release func()) {
	t.Helper()
	f = newFollower(t)
	f.errOut.hold, f.errOut.held = make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(f.errOut.hold) })
	f.start(args...)
	t.Cleanup(release) // before start's, which waits for the follower's end
	select {
	case <-f.errOut.held:
	case <-time.After(30 * time.Second):
		require.Fail(t, "the follower said nothing", "%s", f.all)
	}
	return f, release
}

// waitQueued waits until job id was released into the queue, where it stays.
func (d *testDaemon) waitQueued(t *testing.T, id sched.JobID) {
	t.Helper()
	require.Eventually(t, func() bool { return d.job(id).State == sched.Queued }, 30*time.Second, 20*time.Millisecond)
}

// A `run --after 1` sends no message, so its follower is who hears of job 1:
// once, at the first view of its own job that shows it released or ended.
func TestJobRun_AfterAJobSaysThatItWasDone(t *testing.T) {
	// hog leaves one core free until the test opens "hog".
	hog := func(t *testing.T, d *testDaemon, dir string) {
		t.Helper()
		_, _, err := runJob(t, "submit", "-d", "hog", "--cpus", "7", "--mem", "1", "--no-notify", "--", "sh", "-c", jobScript("echo up; await hog"), "sh", dir)
		require.NoError(t, err)
		d.waitLog(t, 2, "up")
	}
	t.Run("seen queued after its release", func(t *testing.T) {
		d, dir := chainFixture(t)
		hog(t, d, dir)
		f := newFollower(t).start(runAfter(dir, "exit 7")...)
		f.waitFor("loom: job 3 held: runs after job 1 (running)\n")
		f.saidChain(0)
		open(t, dir, "built")
		f.waitFor(`loom: Job 1 "build" was done in `)
		assert.Equal(t, sched.Queued, d.job(3).State, "before its own job starts")
		open(t, dir, "hog")
		f.endsWith(7)
		f.saidChain(1)
	})
	t.Run("started and ended between two looks", func(t *testing.T) {
		d, dir := chainFixture(t)
		f, release := heldFollower(t, runAfter(dir, "exit 7"))
		open(t, dir, "built")
		d.waitFinished(t, 2)
		release()
		f.endsWith(7)
		f.saidChain(1)
	})
	t.Run("both have left the list", func(t *testing.T) {
		d, dir := chainFixture(t)
		f, release := heldFollower(t, runAfter(dir, "echo out; exit 7"))
		open(t, dir, "built")
		d.waitFinished(t, 2)
		d.leaves(t, 1, 2)
		release()
		f.endsWith(7)
		assert.Equal(t, "out\n", f.out.String())
		f.saidChain(1)
	})
	t.Run("cancelled while queued after its release", func(t *testing.T) {
		d, dir := chainFixture(t)
		hog(t, d, dir)
		f, release := heldFollower(t, runAfter(dir, "exit 7"))
		open(t, dir, "built")
		d.waitQueued(t, 3)
		_, _, err := runJob(t, "cancel", "3")
		require.NoError(t, err)
		d.waitFinished(t, 3)
		release()
		f.endsWith(125)
		f.saidChain(1)
		assert.Contains(t, f.errOut.String(), "loom: job 3 was cancelled")
		open(t, dir, "hog")
	})
	t.Run("requeued later", func(t *testing.T) {
		d, dir := chainFixture(t)
		f := newFollower(t).start(runAfter(dir, "if [ ! -e second ]; then : > second; echo first; await never; fi; echo again; exit 7")...)
		f.waitFor("loom: job 2 held: ")
		open(t, dir, "built")
		f.waitFor("first\n")
		require.Eventually(t, func() bool { return d.loop.RequeueJobForTest(2, "memory ran short") }, 30*time.Second, 20*time.Millisecond)
		f.endsWith(7)
		assert.Equal(t, "first\nagain\n", f.out.String())
		assert.Contains(t, f.errOut.String(), "loom: job 2 requeued: memory ran short")
		f.saidChain(1)
	})
	t.Run("not by wait, on the same job", func(t *testing.T) {
		_, dir := chainFixture(t)
		args := append([]string{"submit", "--no-notify"}, runAfter(dir, "exit 7")[1:]...)
		_, _, err := runJob(t, args...)
		require.NoError(t, err)
		f := newFollower(t).start("wait", "2")
		f.waitFor("loom: job 2 held: ")
		open(t, dir, "built")
		f.endsWith(7)
		f.saidChain(0)
	})
	t.Run("not of a job that had already ended", func(t *testing.T) {
		d, dir := chainFixture(t)
		open(t, dir, "built")
		d.waitFinished(t, 1)
		f := newFollower(t).start(runAfter(dir, "exit 7")...)
		f.endsWith(7)
		f.saidChain(0)
	})
}

// The jobs before `run --after`'s own are said nearest first, and a gap ends
// them.
func TestJobRun_AfterAChainOfTwoSaysBoth(t *testing.T) {
	const link = `loom: Job 2 "link" was done in \S+\. Log: \S+/2/output\.log\n`
	for _, tc := range []struct {
		name, first string
		gone        bool
	}{
		{"both still there", `loom: Job 1 "build" was done in \S+\. Log: \S+/1/output\.log\n`, false},
		{"the first gone", `loom: Job 1, which came before it, is no longer listed\.\n`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir := chainFixture(t)
			_, _, err := runJob(t, "submit", "-d", "link", "--after", "1", "--cpus", "1", "--mem", "1", "--no-notify", "--", "true")
			require.NoError(t, err)
			f, release := heldFollower(t, []string{"run", "-d", "tests", "--after", "2", "--cpus", "1", "--mem", "1", "--", "sh", "-c", "exit 7"})
			open(t, dir, "built")
			d.waitFinished(t, 3)
			if tc.gone {
				d.leaves(t, 1, 2, 3)
				d.forget(t, 1)
			}
			release()

			f.endsWith(7)
			assert.Regexp(t, `(?m)^`+link+tc.first, f.errOut.String())
			assert.Equal(t, 2, strings.Count(f.errOut.String(), "loom: Job "), "%s", f.errOut)
		})
	}
}

func TestJobFollower_NoteAttempt(t *testing.T) {
	f := &jobFollower{started: true}
	assert.Empty(t, f.noteAttempt(core.JobView{ID: 7}), "the first view sets the attempt")
	assert.True(t, f.started)
	assert.Empty(t, f.noteAttempt(core.JobView{ID: 7}), "the same attempt says nothing")
	line := f.noteAttempt(core.JobView{ID: 7, Attempt: 1, LastRequeue: "memory ran short (1.2 GB free)"})
	assert.Equal(t, "job 7 requeued: memory ran short (1.2 GB free); following its next attempt", line)
	assert.False(t, f.started)
	assert.True(t, f.queued, "its next start is reported")
}

func TestJobFollower_BorrowLines(t *testing.T) {
	f := &jobFollower{}
	running := core.JobView{ID: 7, State: sched.Running, Borrower: true}
	assert.Empty(t, f.noteAttempt(running), "the first view sets the attempt")
	assert.Empty(t, f.noteLent(running))
	running.LentAt = time.Now()
	assert.Equal(t, "job 7 lent its memory back: paused", f.noteLent(running))
	assert.Empty(t, f.noteLent(running), "said once")
	running.LentAt = time.Time{}
	assert.Equal(t, "job 7 resumed", f.noteLent(running))
	lent := core.JobView{ID: 7, State: sched.Done, LentAt: time.Now()}
	assert.Empty(t, f.noteLent(lent), "only a running job")
	next := core.JobView{ID: 7, Attempt: 1, GaveBack: 1, LastRequeue: "it lent its memory back (1.0 GB free)"}
	assert.Equal(t, "job 7 restarted to lend memory back; following its next attempt", f.noteAttempt(next))
	again := core.JobView{ID: 7, Attempt: 2, GaveBack: 1, LastRequeue: "memory ran short (1.2 GB free)"}
	assert.Equal(t, "job 7 requeued: memory ran short (1.2 GB free); following its next attempt", f.noteAttempt(again),
		"the ladder's requeue after a give-back reads as the ladder's")
}

func TestJobFollower_NoteRung(t *testing.T) {
	f := &jobFollower{}
	running := core.JobView{ID: 7, State: sched.Running}
	assert.Empty(t, f.noteRung(running))
	running.Rung = sched.RungSqueezed
	assert.Equal(t, "job 7 squeezed: memory is short", f.noteRung(running))
	assert.Empty(t, f.noteRung(running), "said once")
	running.Rung = sched.RungPaused
	assert.Equal(t, "job 7 paused: memory is short", f.noteRung(running))
	running.Rung = ""
	assert.Equal(t, "job 7 resumed", f.noteRung(running))
	assert.Empty(t, f.noteRung(core.JobView{ID: 7, State: sched.Done, Rung: sched.RungPaused}), "only a running job")
}

func TestJobFollower_NoteNoRoom(t *testing.T) {
	f := &jobFollower{}
	why := "needs ~12 GB at its peak (the host leaves 8 with no job running)"
	queued := core.JobView{ID: 7, State: sched.Queued, Claim: sched.Claim{CPUs: 4, MemoryGB: 12}, Waiting: why}
	assert.Empty(t, f.noteAttempt(queued), "the first view sets the attempt")
	assert.Empty(t, f.noteNoRoom(queued), "a job that waits its turn")
	queued.NoRoom = true
	assert.Equal(t, "job 7 cannot start as it is: "+why+", and no running job's end changes that; "+
		"if the command needs less, cancel it (loom job cancel 7) and submit it again with --mem", f.noteNoRoom(queued))
	assert.Empty(t, f.noteNoRoom(queued), "said once")
	running := queued
	running.State = sched.Running
	assert.Empty(t, (&jobFollower{}).noteNoRoom(running), "only a queued job")
	next := queued
	next.Attempt = 1
	assert.NotEmpty(t, f.noteAttempt(next))
	assert.NotEmpty(t, f.noteNoRoom(next), "its next attempt says it again")
}

func TestJobFollower_PlaceLine(t *testing.T) {
	f := &jobFollower{}
	me := core.JobView{ID: 7, State: sched.Queued}
	q := core.QueueView{Jobs: []core.JobView{{ID: 3, State: sched.Running}, {ID: 5, State: sched.Queued}, me}}
	assert.Equal(t, "job 7 queued (2nd in line, 1 running)", f.placeLine(me, q))
	assert.Empty(t, f.placeLine(me, q), "said once while it holds")
	me.NoRoom = true
	assert.Empty(t, f.placeLine(me, q), "its place says nothing of when a job with no room starts")
	me.NoRoom = false
	assert.Equal(t, "job 7 queued (2nd in line, 1 running)", f.placeLine(me, q), "and is said again once it has room")
	q.Jobs[1].State = sched.Running
	assert.Equal(t, "job 7 queued (1st in line, 2 running)", f.placeLine(me, q))
}

func TestJobList_SaysWhichJobsExplore(t *testing.T) {
	now := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	q := core.QueueView{Jobs: []core.JobView{{ID: 7, State: sched.Running, Description: "nextest", Started: now.Add(-time.Minute),
		Claim: sched.Claim{CPUs: 4, MemoryGB: 4}, Spare: sched.Claim{CPUs: 2, MemoryGB: 2}, Explored: true}}}
	var out strings.Builder
	require.NoError(t, writeJobList(&out, q, false, now))
	assert.Contains(t, out.String(), "exploring 4 cores (was 2)")
}

func TestJobList_SaysWhichJobsTheOwnerPaused(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	q := core.QueueView{Jobs: []core.JobView{
		{ID: 7, State: sched.Running, Description: "nextest", Started: now.Add(-time.Hour), Claim: sched.Claim{CPUs: 4, MemoryGB: 4},
			PausedAt: now.Add(-time.Minute), PauseReclaimed: true},
		{ID: 8, State: sched.Running, Description: "clippy", Started: now.Add(-time.Hour), Claim: sched.Claim{CPUs: 4, MemoryGB: 4},
			PausedAt: now.Add(-time.Minute)},
		{ID: 9, State: sched.Queued, Description: "build", Submitted: now.Add(-time.Minute), Claim: sched.Claim{CPUs: 4, MemoryGB: 4},
			Parked: true, Waiting: sched.WaitParked},
	}}
	var out strings.Builder
	require.NoError(t, writeJobList(&out, q, false, now))
	lines := strings.Split(out.String(), "\n")
	find := func(id string) string {
		for _, l := range lines {
			if strings.HasPrefix(l, id+" ") {
				return l
			}
		}
		return ""
	}
	assert.True(t, strings.HasSuffix(strings.TrimSpace(find("7")), "paused by you"), find("7"))
	assert.Contains(t, find("8"), "paused by you, CPU only")
	assert.Contains(t, find("9"), "parked by you")
}
