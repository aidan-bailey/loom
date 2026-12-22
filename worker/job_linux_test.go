package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

func TestCurrentUser(t *testing.T) {
	u, err := currentUser()
	require.NoError(t, err)
	assert.Equal(t, uint32(os.Geteuid()), u.UID)
	assert.Equal(t, uint32(os.Getegid()), u.GID)
	assert.NotEmpty(t, u.Name)
	assert.True(t, filepath.IsAbs(u.Home), "the home %q is a path", u.Home)
}

func newTestSpool(t *testing.T, limit int64) *spool {
	t.Helper()
	sp, err := newSpool(filepath.Join(t.TempDir(), "spool"), limit)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sp.close() })
	return sp
}

func TestSpool_WritesAndReadsBack(t *testing.T) {
	sp := newTestSpool(t, 1<<20)

	n, err := sp.Write([]byte("hello "))
	require.NoError(t, err)
	assert.Equal(t, 6, n)
	_, err = sp.Write([]byte("world"))
	require.NoError(t, err)

	assert.Equal(t, int64(11), sp.Size())
	got, err := sp.Output(0, 100)
	require.NoError(t, err)
	assert.Equal(t, "hello world", string(got))
	got, err = sp.Output(6, 3)
	require.NoError(t, err)
	assert.Equal(t, "wor", string(got), "the length bounds the read")
	for _, off := range []int64{11, 50} {
		got, err = sp.Output(off, 5)
		require.NoError(t, err, "offset %d", off)
		assert.Empty(t, got, "at or past the end is empty, not an error")
	}
	_, err = sp.Output(-1, 5)
	assert.Error(t, err, "a negative offset")

	file, err := os.Stat(sp.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), file.Mode().Perm())
	dir, err := os.Stat(filepath.Dir(sp.path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
}

func TestSpool_TheCapKeepsTheFirstBytesAndStopsOnce(t *testing.T) {
	sp := newTestSpool(t, 10)
	var stops []string
	sp.onStop = func(reason string) { stops = append(stops, reason) }

	n, err := sp.Write([]byte("0123456789"))
	require.NoError(t, err)
	assert.Equal(t, 10, n)
	assert.Empty(t, stops, "filling the spool exactly is not past it")

	n, err = sp.Write([]byte("abc"))
	require.NoError(t, err, "a full spool still takes the bytes, so the job's pipe keeps draining")
	assert.Equal(t, 3, n)
	_, err = sp.Write([]byte("def"))
	require.NoError(t, err)

	assert.Equal(t, []string{"the log spool is full"}, stops, "it stops the job once")
	assert.Equal(t, int64(10), sp.Size())
	got, err := sp.Output(0, 100)
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(got))
}

func TestSpool_AWriteThatStraddlesTheCapKeepsWhatFits(t *testing.T) {
	sp := newTestSpool(t, 10)
	var stops []string
	sp.onStop = func(reason string) { stops = append(stops, reason) }

	_, err := sp.Write([]byte("01234567"))
	require.NoError(t, err)
	n, err := sp.Write([]byte("abcdef"))
	require.NoError(t, err)
	assert.Equal(t, 6, n, "the copier is told every byte was taken")

	assert.Equal(t, int64(10), sp.Size())
	got, err := sp.Output(0, 100)
	require.NoError(t, err)
	assert.Equal(t, "01234567ab", string(got))
	assert.Equal(t, []string{"the log spool is full"}, stops)
}

func TestSpool_AWriteErrorStopsTheJobAndKeepsDraining(t *testing.T) {
	sp := newTestSpool(t, 1<<20)
	var stops []string
	sp.onStop = func(reason string) { stops = append(stops, reason) }
	require.NoError(t, sp.f.Close()) // the disk went away under it

	n, err := sp.Write([]byte("lost"))
	require.NoError(t, err, "the copier must not stop reading the pipe")
	assert.Equal(t, 4, n)
	require.Len(t, stops, 1)
	assert.True(t, strings.HasPrefix(stops[0], "the log spool failed: "), stops[0])
	_, err = sp.Write([]byte("more"))
	require.NoError(t, err)
	assert.Len(t, stops, 1, "it stops the job once")
}

func TestSpool_ReadsWhileItIsWritten(t *testing.T) {
	sp := newTestSpool(t, 1<<20)
	const chunks = 200
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < chunks; i++ {
			_, _ = sp.Write([]byte("0123456789"))
		}
	}()

	var got []byte
	deadline := time.Now().Add(20 * time.Second)
	for int64(len(got)) < chunks*10 {
		require.True(t, time.Now().Before(deadline), "the reader never caught up")
		b, err := sp.Output(int64(len(got)), 64)
		require.NoError(t, err)
		got = append(got, b...)
	}
	<-done
	assert.Equal(t, strings.Repeat("0123456789", chunks), string(got))
	assert.Equal(t, int64(chunks*10), sp.Size())
}

func TestSpool_RefusesAnExistingSpool(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	first, err := newSpool(dir, 10)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.close() })

	_, err = newSpool(dir, 10)
	assert.Error(t, err, "another run's output is neither appended to nor truncated")
}

// testUser is the current user with a temporary home, so a test never reads
// or writes the developer's own.
func testUser(t *testing.T) jobUser {
	t.Helper()
	u, err := currentUser()
	require.NoError(t, err)
	u.Home = t.TempDir()
	return u
}

// helperOffer is an offer whose argv is this test binary, run in helper mode.
func helperOffer(t *testing.T, mode, arg string, env ...string) wire.Offer {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return wire.Offer{
		Job:     12,
		Attempt: 3,
		Repo:    "repo-1234abcd",
		Argv:    []string{exe},
		Env:     append([]string{helperEnv + "=" + mode, helperArg + "=" + arg}, env...),
	}
}

// launchIn runs o in dir as u, through the production environment and spool.
func launchIn(t *testing.T, u jobUser, dir string, o wire.Offer) *jobRun {
	t.Helper()
	sp := newTestSpool(t, 1<<20)
	return launch(u, dir, o.Argv, jobEnv(u, o, runtime.NumCPU()), sp, o)
}

func launchHelper(t *testing.T, o wire.Offer) *jobRun {
	t.Helper()
	return launchIn(t, testUser(t), t.TempDir(), o)
}

func waitDone(t *testing.T, run *jobRun) wire.Exit {
	t.Helper()
	select {
	case <-run.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the job did not end within 30s")
	}
	return run.Exit()
}

func outputOf(t *testing.T, run *jobRun) string {
	t.Helper()
	b, err := run.Output(0, 1<<20)
	require.NoError(t, err)
	return string(b)
}

func TestJobUser_CredentialOnlyForAnotherUser(t *testing.T) {
	cur, err := currentUser()
	require.NoError(t, err)
	assert.True(t, cur.isCurrent())
	assert.Nil(t, cur.credential(), "this very user needs none: a non-root process that sets one fails")

	other := cur
	other.UID, other.GID = cur.UID+1, cur.GID+1
	assert.False(t, other.isCurrent())
	cred := other.credential()
	require.NotNil(t, cred)
	assert.Equal(t, other.UID, cred.Uid)
	assert.Equal(t, other.GID, cred.Gid)
	assert.Empty(t, cred.Groups, "the job gets none of root's groups")

	sameUser := cur
	sameUser.GID = cur.GID + 1
	assert.False(t, sameUser.isCurrent(), "the group counts too")
	otherUser := cur
	otherUser.UID = cur.UID + 1
	assert.False(t, otherUser.isCurrent(), "and so does the user")
}

func TestJobEnv_TheBaseThenTheOffersThenTheWorkersHints(t *testing.T) {
	u := jobUser{Name: "loomjob", UID: 1001, GID: 1001, Home: "/home/loomjob"}
	o := wire.Offer{Job: 12, Env: []string{
		"CARGO_TERM_COLOR=never", "CARGO_BUILD_JOBS=99", "RUST_TEST_THREADS=1", "LOOM_JOB=5", "LOOM_JOB_CPUS=9", "LANG=en_GB.UTF-8",
	}}

	env := jobEnv(u, o, 4)

	for _, want := range []string{
		"HOME=/home/loomjob", "USER=loomjob", "LOGNAME=loomjob", "SHELL=/bin/sh", "LANG=C.UTF-8", "TMPDIR=/tmp",
	} {
		assert.Contains(t, env, want, "the base")
	}
	var path, lang string
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			path = v
		}
		if v, ok := strings.CutPrefix(e, "LANG="); ok {
			lang = v
		}
	}
	assert.True(t, strings.HasPrefix(path, "/home/loomjob/.nix-profile/bin:"), "the Nix profile comes first in %q", path)
	assert.Equal(t, "en_GB.UTF-8", lang, "the offer's entries come after the base's")
	assert.Contains(t, env, "CARGO_TERM_COLOR=never")
	assert.Contains(t, env, "CARGO_BUILD_JOBS=99", "a hint the offer carries is kept, as it is locally")
	assert.NotContains(t, env, "CARGO_BUILD_JOBS=4")
	assert.Contains(t, env, "RUST_TEST_THREADS=1", "a submitter's serial suite stays serial")
	assert.NotContains(t, env, "RUST_TEST_THREADS=4")
	assert.Contains(t, env, "MAKEFLAGS=-j4", "a hint the offer lacks is this machine's")
	assert.Contains(t, env, "NEXTEST_TEST_THREADS=4")
	assert.Contains(t, env, "LOOM_JOB=12")
	assert.NotContains(t, env, "LOOM_JOB=5", "the job's own ID replaces an inherited one")
	assert.Contains(t, env, "LOOM_JOB_CPUS=4", "the cores this machine gives it")
	assert.NotContains(t, env, "LOOM_JOB_CPUS=9", "never the submitting job's")
}

func TestLaunch_RunsTheArgvAndSpoolsBothStreams(t *testing.T) {
	run := launchHelper(t, helperOffer(t, "echo", "hello"))

	exit := waitDone(t, run)

	assert.Equal(t, 0, exit.Code)
	const want = "hello\nerr:hello\n"
	assert.Equal(t, want, outputOf(t, run))
	assert.Equal(t, int64(len(want)), run.Size())
}

func TestLaunch_TheExitCarriesTheCodeAndTheUsage(t *testing.T) {
	exit := waitDone(t, launchHelper(t, helperOffer(t, "exit", "7")))
	assert.Equal(t, 7, exit.Code)
	assert.Empty(t, exit.Signal)
	assert.Empty(t, exit.Error)
	assert.Equal(t, int64(12), exit.Job)
	assert.Equal(t, 3, exit.Attempt)

	exit = waitDone(t, launchHelper(t, helperOffer(t, "burn", "")))
	assert.Equal(t, 0, exit.Code)
	assert.Greater(t, exit.CPUSeconds, 0.0)
	assert.Greater(t, exit.MaxRSSKB, int64(0))
	assert.GreaterOrEqual(t, exit.WallSeconds, 0.19, "the helper runs for 200 ms")
}

func TestLaunch_AProcessThatKeepsTheOutputOpenDoesNotHoldTheJob(t *testing.T) {
	// The helper's child leads a session of its own, outside the job's group
	// (as sccache's server does), so only the pipe ties it to the job.
	start := time.Now()
	run := launchHelper(t, helperOffer(t, "daemon", ""))

	exit := waitDone(t, run)

	assert.Equal(t, 0, exit.Code)
	assert.Empty(t, exit.Error, "the job ended cleanly: only its child kept the pipe")
	assert.GreaterOrEqual(t, time.Since(start), outputDrain, "the pipe is given its drain time first")
	var pid int
	out := outputOf(t, run)
	_, err := fmt.Sscanf(out, "child %d", &pid)
	require.NoError(t, err, out)
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
}

func TestLaunch_ACommandThatCannotStartEndsAtOnceWithCode127(t *testing.T) {
	o := helperOffer(t, "echo", "x")
	o.Argv = []string{"no-such-tool-for-the-worker"}

	run := launchHelper(t, o)

	select {
	case <-run.Done():
	default:
		t.Fatal("a job that could not start is done at once")
	}
	exit := run.Exit()
	assert.Equal(t, 127, exit.Code)
	assert.Contains(t, exit.Error, "no-such-tool-for-the-worker")
	assert.Equal(t, int64(12), exit.Job)
	assert.Empty(t, outputOf(t, run))
}

func TestLaunch_FindsTheCommandOnTheJobsPath(t *testing.T) {
	u := testUser(t)
	bin := filepath.Join(u.Home, ".nix-profile", "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "jobtool"), []byte("#!/bin/sh\necho ran\n"), 0o755))
	t.Setenv("PATH", "") // the worker's own PATH finds nothing: only the job's counts
	o := helperOffer(t, "echo", "x")
	o.Argv = []string{"jobtool"}

	run := launchIn(t, u, t.TempDir(), o)

	exit := waitDone(t, run)
	assert.Equal(t, 0, exit.Code, exit.Error)
	assert.Equal(t, "ran\n", outputOf(t, run))
}

func TestLaunch_TheJobSeesOnlyTheBaseTheOfferAndTheHints(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-secret")
	t.Setenv("LOOM_TUNNEL_TOKEN", "bearer-secret")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent")
	u := testUser(t)
	o := helperOffer(t, "env", "", "CARGO_TERM_COLOR=never")
	run := launchIn(t, u, t.TempDir(), o)

	exit := waitDone(t, run)

	require.Equal(t, 0, exit.Code, exit.Error)
	out := outputOf(t, run)
	for _, secret := range []string{"ANTHROPIC_API_KEY", "LOOM_TUNNEL_TOKEN", "SSH_AUTH_SOCK", "sk-secret", "bearer-secret"} {
		assert.NotContains(t, out, secret)
	}
	allowed := map[string]bool{helperEnv: true, helperArg: true, "CARGO_TERM_COLOR": true}
	for _, e := range append(baseEnv(u), sched.Hints(nil, 1, 1)...) {
		name, _, _ := strings.Cut(e, "=")
		allowed[name] = true
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, _, _ := strings.Cut(line, "=")
		assert.True(t, allowed[name], "the job saw %q", line)
	}
	assert.Contains(t, out, fmt.Sprintf("CARGO_BUILD_JOBS=%d\n", runtime.NumCPU()))
	assert.Contains(t, out, "LOOM_JOB=12\n")
	assert.Contains(t, out, "HOME="+u.Home+"\n")
}

// processState is the state letter of process pid in /proc, or "" when it is
// gone.
func processState(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return ""
	}
	return s[i+2 : i+3]
}

// processGone reports whether pid is gone or only a zombie nobody has reaped.
func processGone(pid int) bool {
	state := processState(pid)
	return state == "" || state == "Z" || state == "X"
}

// waitForOutput waits until the job's output holds want.
func waitForOutput(t *testing.T, run *jobRun, want string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if out := outputOf(t, run); strings.Contains(out, want) {
			return out
		}
		require.True(t, time.Now().Before(deadline), "the job never printed %q", want)
		time.Sleep(20 * time.Millisecond)
	}
}

// recordSignals swaps the group-signal seam for one that records what is
// sent and still sends it.
func recordSignals(t *testing.T) func() []syscall.Signal {
	t.Helper()
	var mu sync.Mutex
	var sent []syscall.Signal
	orig := signalGroup
	signalGroup = func(pgid int, sig syscall.Signal) error {
		mu.Lock()
		sent = append(sent, sig)
		mu.Unlock()
		return orig(pgid, sig)
	}
	t.Cleanup(func() { signalGroup = orig })
	return func() []syscall.Signal {
		mu.Lock()
		defer mu.Unlock()
		return append([]syscall.Signal(nil), sent...)
	}
}

func setEscalation(t *testing.T, d time.Duration) {
	t.Helper()
	orig := escalateAfter
	escalateAfter = d
	t.Cleanup(func() { escalateAfter = orig })
}

func TestJobRun_CancelSignalsTheWholeGroup(t *testing.T) {
	setEscalation(t, 300*time.Millisecond)
	run := launchHelper(t, helperOffer(t, "group", ""))
	t.Cleanup(run.kill)
	out := waitForOutput(t, run, "child ")
	var pid int
	_, err := fmt.Sscanf(out, "child %d", &pid)
	require.NoError(t, err, out)
	require.False(t, processGone(pid), "the grandchild is running")

	run.Cancel()

	exit := waitDone(t, run)
	assert.Equal(t, "SIGTERM", exit.Signal)
	assert.Equal(t, -1, exit.Code)
	assert.Empty(t, exit.Error, "a cancel has no reason of its own")
	require.Eventually(t, func() bool { return processGone(pid) }, 10*time.Second, 50*time.Millisecond,
		"the grandchild shares the job's group, so the signal reaches it")
}

func TestJobRun_AJobThatIgnoresTermIsKilledAfterTheEscalation(t *testing.T) {
	sent := recordSignals(t)
	setEscalation(t, time.Second)
	run := launchHelper(t, helperOffer(t, "trap", ""))
	t.Cleanup(run.kill)
	waitForOutput(t, run, "ready\n")

	run.Cancel()

	select {
	case <-run.Done():
		t.Fatal("the job ended before the escalation: SIGTERM alone must not have killed it")
	case <-time.After(200 * time.Millisecond):
	}
	assert.Equal(t, []syscall.Signal{syscall.SIGTERM}, sent(), "SIGKILL waits for the escalation")
	exit := waitDone(t, run)
	assert.Equal(t, "SIGKILL", exit.Signal)
	assert.Equal(t, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}, sent())
}

func TestJobRun_WallTimeEndsWithTheLeaderNotTheEscalationWait(t *testing.T) {
	setEscalation(t, 2*time.Second)
	run := launchHelper(t, helperOffer(t, "grouptrap", ""))
	t.Cleanup(run.kill)
	out := waitForOutput(t, run, "child ")
	var pid int
	_, err := fmt.Sscanf(out, "child %d", &pid)
	require.NoError(t, err, out)
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})

	run.Cancel()
	exit := waitDone(t, run)

	assert.Equal(t, "SIGTERM", exit.Signal, "the leader died of the first signal")
	assert.Less(t, exit.WallSeconds, 1.0, "the job ended at the leader's exit; the wait for the escalation's SIGKILL is not its runtime")
}

func TestJobRun_ASecondCancelSignalsOnce(t *testing.T) {
	sent := recordSignals(t)
	setEscalation(t, time.Hour)
	run := launchHelper(t, helperOffer(t, "trap", ""))
	t.Cleanup(run.kill)
	waitForOutput(t, run, "ready\n")

	run.Cancel()
	run.Cancel()

	assert.Equal(t, []syscall.Signal{syscall.SIGTERM}, sent())
}

func TestJobRun_AGroupMemberThatIgnoresTermDoesNotOutliveACancel(t *testing.T) {
	sent := recordSignals(t)
	setEscalation(t, time.Second)
	run := launchHelper(t, helperOffer(t, "grouptrap", ""))
	t.Cleanup(run.kill)
	out := waitForOutput(t, run, "child ")
	var pid int
	_, err := fmt.Sscanf(out, "child %d", &pid)
	require.NoError(t, err, out)
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
	require.False(t, processGone(pid), "the grandchild is running")

	run.Cancel()

	time.Sleep(300 * time.Millisecond)
	select {
	case <-run.Done():
		t.Fatal("the job ended before the escalation: its leader died of SIGTERM, but a member of the group did not")
	default:
	}
	assert.False(t, processGone(pid), "the grandchild ignores SIGTERM and runs until the escalation")
	exit := waitDone(t, run)
	assert.Equal(t, "SIGTERM", exit.Signal, "the leader died of the first signal")
	require.Eventually(t, func() bool { return processGone(pid) }, 10*time.Second, 50*time.Millisecond,
		"the escalation's SIGKILL reached the grandchild although the leader was already a zombie")
	assert.Equal(t, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}, sent())
}

func TestJobRun_ANormalEndKillsWhatTheJobLeftInItsGroup(t *testing.T) {
	sent := recordSignals(t)
	run := launchHelper(t, helperOffer(t, "leftover", ""))

	exit := waitDone(t, run)

	require.Equal(t, 0, exit.Code, exit.Error)
	var pid int
	out := outputOf(t, run)
	_, err := fmt.Sscanf(out, "child %d", &pid)
	require.NoError(t, err, out)
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
	require.Eventually(t, func() bool { return processGone(pid) }, 10*time.Second, 50*time.Millisecond,
		"the job's child shared its group and must not run on into the next job")
	assert.Equal(t, []syscall.Signal{syscall.SIGKILL}, sent(), "one SIGKILL, and no SIGTERM: nobody stopped the job")
}

func TestJobRun_NothingIsSignalledOnceTheLeaderIsReaped(t *testing.T) {
	sent := recordSignals(t)
	run := launchHelper(t, helperOffer(t, "exit", "0"))
	waitDone(t, run)
	before := sent()

	run.Cancel()
	run.kill()

	assert.Equal(t, before, sent(), "the leader is reaped, so its group's ID may belong to another process now")
}

func TestWaitUntilExited_LeavesTheZombieForWait(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.Command(exe)
	cmd.Env = []string{helperEnv + "=exit", helperArg + "=3"}
	require.NoError(t, cmd.Start())

	waitUntilExited(cmd.Process.Pid)

	assert.Equal(t, "Z", processState(cmd.Process.Pid), "ended but not reaped: its ID cannot name another process yet")
	err = cmd.Wait()
	var ee *exec.ExitError
	require.ErrorAs(t, err, &ee, "Wait still gets the status")
	assert.Equal(t, 3, ee.ExitCode())
}

func TestJobRun_TheCapEndsAJobAndSaysSo(t *testing.T) {
	setEscalation(t, 300*time.Millisecond)
	run := launchHelper(t, helperOffer(t, "sleep", ""))
	t.Cleanup(run.kill)

	run.armCap(300*time.Millisecond, time.Now())

	exit := waitDone(t, run)
	assert.Equal(t, "the job passed the 300ms cap", exit.Error)
	assert.Equal(t, "SIGTERM", exit.Signal)
}

func TestJobRun_ACapOfZeroIsNoCap(t *testing.T) {
	setEscalation(t, 300*time.Millisecond)
	run := launchHelper(t, helperOffer(t, "sleep", ""))
	t.Cleanup(run.kill)

	run.armCap(0, time.Now().Add(-time.Hour)) // a cap that would be long past, were it one

	time.Sleep(200 * time.Millisecond)
	select {
	case <-run.Done():
		t.Fatal("a cap of zero must not end the job")
	default:
	}
	run.Cancel()
	assert.Empty(t, waitDone(t, run).Error, "a cancel is not a cap")
}

func TestJobRun_TheFirstStopKeepsItsReason(t *testing.T) {
	setEscalation(t, 500*time.Millisecond)
	run := launchHelper(t, helperOffer(t, "trap", ""))
	t.Cleanup(run.kill)
	waitForOutput(t, run, "ready\n")

	run.Cancel()
	run.armCap(time.Millisecond, time.Now().Add(-time.Hour)) // the cap fires at once, after the cancel

	exit := waitDone(t, run)
	assert.Empty(t, exit.Error, "the cancel came first")
	assert.Equal(t, "SIGKILL", exit.Signal)
}

func TestCapText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		90 * time.Minute:       "90m",
		time.Minute:            "1m",
		2 * time.Second:        "2s",
		300 * time.Millisecond: "300ms",
	} {
		assert.Equal(t, want, capText(d), d.String())
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := internalexec.GitCommand(context.Background(), dir, args...).CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// jobFixture is a submitter's repo and a worker's directories: what a
// startJob call needs.
type jobFixture struct {
	t        *testing.T
	src      string
	user     jobUser
	stateDir string
	workDir  string
	spool    string
	snap     remote.Snapshot

	mu      sync.Mutex
	fetched []string
}

// newFixture makes a repo whose first commit holds files, and a job user,
// work directory and spool directory that do not exist yet.
func newFixture(t *testing.T, files map[string]string) *jobFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	src := t.TempDir()
	runGit(t, "", "init", "-q", "-b", "main", src)
	writeFiles(t, src, files)
	runGit(t, src, "add", "-A")
	runGit(t, src, "commit", "-q", "-m", "first")
	stateDir := t.TempDir()
	return &jobFixture{
		t:        t,
		src:      src,
		user:     testUser(t),
		stateDir: stateDir,
		workDir:  filepath.Join(t.TempDir(), "work"),
		spool:    filepath.Join(stateDir, "spool"),
	}
}

// snapshot takes the snapshot of the tree as it is now, against the commit
// the worker holds (have, "" for none).
func (f *jobFixture) snapshot(have string) {
	f.t.Helper()
	snap, err := remote.TakeSnapshot(context.Background(), f.src, have, nil, filepath.Join(f.t.TempDir(), "source"))
	require.NoError(f.t, err)
	f.snap = snap
}

// offer is the offer for the current snapshot: a helper job in folder.
func (f *jobFixture) offer(mode, arg, folder string, env ...string) wire.Offer {
	o := helperOffer(f.t, mode, arg, env...)
	o.Commit, o.Folder, o.Bundle = f.snap.Commit, folder, f.snap.Bundle != ""
	return o
}

// fetch is the callback startJob is given: it copies the snapshot's part to
// dst, as the daemon's download would (a new file, 0600, never through a
// link), and notes which part it was.
func (f *jobFixture) fetch(part, dst string) error {
	f.mu.Lock()
	f.fetched = append(f.fetched, part)
	f.mu.Unlock()
	from := f.snap.Patch
	if part == "bundle" {
		from = f.snap.Bundle
	}
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	// As the daemon's download does it: a new file, never through a link.
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := out.Write(b); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func (f *jobFixture) parts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.fetched...)
}

func (f *jobFixture) start(o wire.Offer, jobCap time.Duration) (*jobRun, error) {
	return startJob(context.Background(), f.user, f.stateDir, f.workDir, f.spool, o, jobCap, f.fetch)
}

func (f *jobFixture) checkout(o wire.Offer) string { return filepath.Join(f.workDir, o.Repo) }

func TestStartJob_AppliesTheSnapshotAndRunsInTheMappedFolder(t *testing.T) {
	f := newFixture(t, map[string]string{"sub/dir/file.txt": "committed\n", "other.txt": "x\n"})
	writeFiles(t, f.src, map[string]string{"sub/dir/file.txt": "dirty\n", "sub/dir/new.txt": "fresh\n"})
	f.snapshot("")
	o := f.offer("inspect", "file.txt,new.txt", "sub/dir")

	run, err := f.start(o, time.Hour)

	require.NoError(t, err)
	exit := waitDone(t, run)
	require.Equal(t, 0, exit.Code, exit.Error)
	wantDir, err := filepath.EvalSymlinks(filepath.Join(f.checkout(o), "sub", "dir"))
	require.NoError(t, err)
	assert.Equal(t, "cwd="+wantDir+"\nfile.txt=dirty\nnew.txt=fresh\n", outputOf(t, run))
	assert.Equal(t, []string{"bundle", "patch"}, f.parts())
	held, err := remote.HeldCommit(context.Background(), f.checkout(o), nil)
	require.NoError(t, err)
	assert.Equal(t, f.snap.Commit, held)
	assert.NoDirExists(t, f.spool+".src", "what it downloaded is removed")
	assert.NoDirExists(t, filepath.Join(f.workDir, ".source"), "and nothing was downloaded under the work directory")
	assert.DirExists(t, filepath.Join(f.checkout(o), ".git"), "the checkout stays for the next job")
}

func TestStartJob_AJobOnACheckoutThatHoldsTheCommitFetchesNoBundle(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	first := f.offer("exit", "0", "")
	require.True(t, first.Bundle)
	run, err := f.start(first, time.Hour)
	require.NoError(t, err)
	waitDone(t, run)
	assert.Equal(t, []string{"bundle", "patch"}, f.parts())

	f.spool = filepath.Join(t.TempDir(), "spool") // the next job's own
	f.snapshot(f.snap.Commit)                     // the worker holds it now
	second := f.offer("inspect", "a.txt", "")
	second.Attempt = 4
	require.False(t, second.Bundle)
	run, err = f.start(second, time.Hour)

	require.NoError(t, err)
	exit := waitDone(t, run)
	require.Equal(t, 0, exit.Code, exit.Error)
	assert.Contains(t, outputOf(t, run), "a.txt=one\n")
	assert.Equal(t, []string{"bundle", "patch", "patch"}, f.parts(), "the second job fetched only the patch")
}

func TestStartJob_RefusesAnOfferItCannotRunBeforeTouchingAnything(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	cases := map[string]func(*wire.Offer){
		"no command":              func(o *wire.Offer) { o.Argv = nil },
		"a repo key with a slash": func(o *wire.Offer) { o.Repo = "a/b" },
		"a repo key of two dots":  func(o *wire.Offer) { o.Repo = ".." },
		"a repo key of one dot":   func(o *wire.Offer) { o.Repo = "." },
		"an empty repo key":       func(o *wire.Offer) { o.Repo = "" },
		"a folder that climbs":    func(o *wire.Offer) { o.Folder = "../x" },
		"an absolute folder":      func(o *wire.Offer) { o.Folder = "/etc" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			o := f.offer("echo", "x", "")
			mutate(&o)

			run, err := f.start(o, time.Hour)

			require.Error(t, err)
			assert.Nil(t, run)
			assert.Empty(t, f.parts(), "nothing was fetched")
			assert.NoDirExists(t, f.workDir, "no work directory was made")
			assert.NoDirExists(t, f.spool, "and no spool")
		})
	}
}

func TestStartJob_AFolderTheCommitLacksIsRefusedAndTheDownloadsGo(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	o := f.offer("echo", "x", "no/such/dir")

	run, err := f.start(o, time.Hour)

	require.Error(t, err)
	assert.Nil(t, run)
	assert.Contains(t, err.Error(), "no/such/dir")
	assert.NoDirExists(t, f.spool+".src")
	assert.NoDirExists(t, f.spool)
}

func TestStartJob_AFailedFetchIsTheRefusalAndLeavesNothingBehind(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	o := f.offer("echo", "x", "")
	down := func(part, dst string) error { return errors.New("tunnel down") }

	run, err := startJob(context.Background(), f.user, f.stateDir, f.workDir, f.spool, o, time.Hour, down)

	require.Error(t, err)
	assert.Nil(t, run)
	assert.Contains(t, err.Error(), "fetch the bundle: tunnel down")
	assert.NoDirExists(t, f.spool+".src")
	assert.NoDirExists(t, f.spool)
}

func TestStartJob_PreparingIsCappedAndACancelIsNotTheCap(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	o := f.offer("echo", "x", "")
	// Each case has its own spool, and releases its fetch before the next: an
	// abandoned fetch keeps its download directory until it returns.
	stuckFetch := func(t *testing.T) func(part, dst string) error {
		release := make(chan struct{})
		t.Cleanup(func() {
			close(release)
			require.Eventually(t, func() bool { _, err := os.Stat(f.spool + ".src"); return err != nil }, 5*time.Second, 10*time.Millisecond)
		})
		return func(part, dst string) error { <-release; return nil }
	}

	t.Run("the cap", func(t *testing.T) {
		stuck := stuckFetch(t)
		f.spool = filepath.Join(t.TempDir(), "spool")
		orig := prepareLimit
		prepareLimit = 200 * time.Millisecond
		t.Cleanup(func() { prepareLimit = orig })

		_, err := startJob(context.Background(), f.user, f.stateDir, f.workDir, f.spool, o, time.Hour, stuck)

		require.Error(t, err)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Contains(t, err.Error(), "preparing took longer than 200ms")
	})
	t.Run("a cancel", func(t *testing.T) {
		stuck := stuckFetch(t)
		f.spool = filepath.Join(t.TempDir(), "spool")
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)

		_, err := startJob(ctx, f.user, f.stateDir, f.workDir, f.spool, o, time.Hour, stuck)

		require.Error(t, err)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Contains(t, err.Error(), "preparing was cancelled")
		assert.NotContains(t, err.Error(), "took longer")
	})
}

func TestStartJob_AFetchThePreparingCapAbandonedIsWaitedForBeforeTheDownloadDirectoryGoes(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	orig := prepareLimit
	prepareLimit = 100 * time.Millisecond
	t.Cleanup(func() { prepareLimit = orig })
	release := make(chan struct{})
	late := func(part, dst string) error {
		<-release
		return f.fetch(part, dst) // writes its part after the cap
	}

	begin := time.Now()
	run, err := startJob(context.Background(), f.user, f.stateDir, f.workDir, f.spool, f.offer("echo", "x", ""), time.Hour, late)

	require.Error(t, err)
	assert.Nil(t, run)
	assert.Less(t, time.Since(begin), 2*time.Second, "startJob returns at the cap, not when the fetch does")
	assert.DirExists(t, f.spool+".src", "the fetch may still write into it")
	close(release)
	require.Eventually(t, func() bool { _, err := os.Stat(f.spool + ".src"); return err != nil }, 5*time.Second, 10*time.Millisecond,
		"the directory goes once the fetch has returned")
	assert.NoFileExists(t, filepath.Join(f.spool+".src", bundleName), "and no part is left")
	assert.Equal(t, []string{"bundle"}, f.parts(), "the abandoned fetch wrote its part, and nothing fetched after it")
}

// fakeDirenv stands in for direnv: it logs each call and, for exec, runs the
// command with DIRENV_FAKE set.
const fakeDirenv = `#!/bin/sh
printf '%s|%s\n' "$PWD" "$*" >> "$HOME/direnv.log"
case "$1" in
allow)
	if [ -f "$HOME/direnv.blocked" ]; then
		echo "blocked by policy" >&2
		exit 1
	fi
	exit 0
	;;
exec)
	shift 2
	DIRENV_FAKE=1
	export DIRENV_FAKE
	exec "$@"
	;;
esac
`

// direnvCalls is the subcommand of each call the fake direnv logged.
func direnvCalls(t *testing.T, home string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, "direnv.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		_, args, _ := strings.Cut(line, "|")
		calls = append(calls, strings.Fields(args)[0])
	}
	return calls
}

func TestStartJob_DirenvRunsOnlyWhenThereIsOneAndAnEnvrc(t *testing.T) {
	cases := []struct {
		name                  string
		envrc, direnv, blocks bool
		wantCalls             []string
		wantUnderDirenv       bool
		wantNote              string
	}{
		{"direnv and an .envrc: allowed, then the job runs under direnv exec", true, true, false, []string{"allow", "exec"}, true, ""},
		{"no direnv on the machine: the job runs unchanged and says nothing", true, false, false, nil, false, ""},
		{"no .envrc: direnv is left alone", false, true, false, nil, false, ""},
		{"a direnv allow that fails is said in the output and the job runs unchanged", true, true, true, []string{"allow"}, false,
			"loom worker: direnv allow: blocked by policy\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"sub/a.txt": "a\n"}
			if tc.envrc {
				files[".envrc"] = "export FOO=1\n" // at the root: the job's folder is below it
			}
			f := newFixture(t, files)
			f.snapshot("")
			if tc.direnv {
				bin := filepath.Join(f.user.Home, ".nix-profile", "bin")
				require.NoError(t, os.MkdirAll(bin, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(bin, "direnv"), []byte(fakeDirenv), 0o755))
			}
			if tc.blocks {
				require.NoError(t, os.WriteFile(filepath.Join(f.user.Home, "direnv.blocked"), nil, 0o644))
			}
			var env []string
			if !tc.direnv {
				// The job user's PATH is its own profile alone, so a direnv
				// the machine itself has cannot run in this case.
				env = append(env, "PATH="+filepath.Join(f.user.Home, ".nix-profile", "bin"))
			}
			o := f.offer("env", "", "sub", env...)

			run, err := f.start(o, time.Hour)

			require.NoError(t, err)
			exit := waitDone(t, run)
			require.Equal(t, 0, exit.Code, exit.Error)
			out := outputOf(t, run)
			assert.Equal(t, tc.wantUnderDirenv, strings.Contains(out, "DIRENV_FAKE=1"), out)
			assert.Equal(t, tc.wantNote != "", strings.HasPrefix(out, "loom worker:"), out)
			if tc.wantNote != "" {
				assert.True(t, strings.HasPrefix(out, tc.wantNote), out)
			}
			assert.Equal(t, tc.wantCalls, direnvCalls(t, f.user.Home))
		})
	}
}

func TestStartJob_TheCapsClockStartsAtTheCall(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	slow := func(part, dst string) error {
		time.Sleep(300 * time.Millisecond)
		return f.fetch(part, dst)
	}
	o := f.offer("nap", "50", "")

	run, err := startJob(context.Background(), f.user, f.stateDir, f.workDir, f.spool, o, 100*time.Millisecond, slow)

	require.NoError(t, err)
	exit := waitDone(t, run)
	assert.Equal(t, "the job passed the 100ms cap", exit.Error, "preparing counts against the cap")

	f.spool = filepath.Join(t.TempDir(), "spool")
	o.Attempt = 9
	run, err = f.start(o, 0)
	require.NoError(t, err)
	exit = waitDone(t, run)
	assert.Equal(t, 0, exit.Code, "a cap of zero is no cap")
	assert.Empty(t, exit.Error)
}

func TestStartJob_TheSpoolCapKillsTheJob(t *testing.T) {
	setEscalation(t, 300*time.Millisecond)
	orig := spoolLimit
	spoolLimit = 4096
	t.Cleanup(func() { spoolLimit = orig })
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")

	run, err := f.start(f.offer("flood", "", ""), time.Hour)

	require.NoError(t, err)
	exit := waitDone(t, run)
	assert.Equal(t, "the log spool is full", exit.Error)
	assert.Equal(t, "SIGTERM", exit.Signal)
	assert.Equal(t, int64(4096), run.Size())
	got, err := run.Output(0, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("x", 4096), string(got))
}

func TestStartJob_DownloadsGoToAFreshDirectoryBesideTheSpoolThatNobodyElseCanWrite(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	var dirs []string
	var modes []os.FileMode
	look := func(part, dst string) error {
		dir := filepath.Dir(dst)
		fi, err := os.Stat(dir)
		if err != nil {
			return err
		}
		dirs, modes = append(dirs, dir), append(modes, fi.Mode().Perm())
		return f.fetch(part, dst)
	}

	run, err := startJob(context.Background(), f.user, f.stateDir, f.workDir, f.spool, f.offer("exit", "0", ""), time.Hour, look)

	require.NoError(t, err)
	waitDone(t, run)
	require.Len(t, dirs, 2)
	for i, dir := range dirs {
		assert.Equal(t, f.spool+".src", dir, "beside the spool")
		assert.False(t, strings.HasPrefix(dir, f.workDir+string(filepath.Separator)), "never under the work directory, which the job user writes")
		assert.Zero(t, modes[i]&0o022, "no one but the worker may write it")
	}
}

func TestStartJob_AnExistingDownloadDirectoryIsRefusedAndNothingIsWrittenThroughIt(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	o := f.offer("echo", "x", "")
	t.Run("a link the job user planted", func(t *testing.T) {
		elsewhere := t.TempDir()
		require.NoError(t, os.Symlink(elsewhere, f.spool+".src"))
		t.Cleanup(func() { _ = os.Remove(f.spool + ".src") })

		run, err := f.start(o, time.Hour)

		require.Error(t, err)
		assert.Nil(t, run)
		assert.Contains(t, err.Error(), "make the download directory")
		assert.Empty(t, f.parts(), "nothing was downloaded")
		entries, err := os.ReadDir(elsewhere)
		require.NoError(t, err)
		assert.Empty(t, entries, "the link's target was not written to")
		target, err := os.Readlink(f.spool + ".src")
		require.NoError(t, err, "the planted link is not the worker's to remove")
		assert.Equal(t, elsewhere, target)
	})
	t.Run("a directory that is already there", func(t *testing.T) {
		require.NoError(t, os.Mkdir(f.spool+".src", 0o700))
		planted := filepath.Join(f.spool+".src", "head.bundle")
		require.NoError(t, os.WriteFile(planted, []byte("planted\n"), 0o600))

		run, err := f.start(o, time.Hour)

		require.Error(t, err)
		assert.Nil(t, run)
		assert.Empty(t, f.parts(), "nothing was downloaded")
		b, readErr := os.ReadFile(planted)
		require.NoError(t, readErr, "what was there is left as it was")
		assert.Equal(t, "planted\n", string(b))
	})
}

func TestStartJob_APartThatTurnsOutToBeALinkIsRefusedAndItsTargetIsLeftAlone(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	secret := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("keep\n"), 0o600))
	plant := func(part, dst string) error { return os.Symlink(secret, dst) }

	run, err := startJob(context.Background(), f.user, f.stateDir, f.workDir, f.spool, f.offer("echo", "x", ""), time.Hour, plant)

	require.Error(t, err)
	assert.Nil(t, run)
	assert.Contains(t, err.Error(), "share the bundle with the job user")
	fi, statErr := os.Stat(secret)
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "the link's target was not made readable by anyone")
	b, readErr := os.ReadFile(secret)
	require.NoError(t, readErr)
	assert.Equal(t, "keep\n", string(b))
	assert.NoDirExists(t, f.spool+".src", "the link is removed by name and the directory with it")
}

func TestShareFile_MakesAWorkerFileReadableAndRefusesWhatIsNotOne(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "part")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	require.NoError(t, os.Chmod(file, 0o600))

	require.NoError(t, shareFile(file))

	fi, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), fi.Mode().Perm(), "the job user can read it, not write it")

	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(file, link))
	require.NoError(t, os.Chmod(file, 0o600))
	assert.Error(t, shareFile(link), "a link is not followed")
	fi, err = os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "the link's target keeps its mode")

	assert.Error(t, shareFile(dir), "a directory is not a part")
	assert.Error(t, shareFile(filepath.Join(dir, "absent")))
}

// openTop is a temp directory that every user can enter, and its parent, which
// the testing package makes 0700, too: the walk goes up to the root.
func openTop(t *testing.T) string {
	t.Helper()
	top := t.TempDir()
	require.NoError(t, os.Chmod(top, 0o755))
	require.NoError(t, os.Chmod(filepath.Dir(top), 0o755))
	return top
}

// skipIfClosedAbove skips a test whose walk goes above top's parent when a
// directory there is closed to others: allowTraverse walks to the root and
// refuses such a directory (the refusal is its behaviour, tested elsewhere),
// and the test's temp dir lies under it, so a job user who is not this
// process's own could not reach the temp dir at all. /run/user/<uid> is closed
// so, and the Nix sandbox's /build probably is. A runner whose temp dir is
// under /tmp runs every case. Nothing above top's parent is ever changed.
func skipIfClosedAbove(t *testing.T, top string) {
	t.Helper()
	real, err := filepath.EvalSymlinks(top)
	require.NoError(t, err)
	for dir := filepath.Dir(filepath.Dir(real)); ; dir = filepath.Dir(dir) {
		fi, err := os.Stat(dir)
		require.NoError(t, err)
		if fi.Mode().Perm()&0o001 == 0 {
			t.Skipf("%s is closed to other users, so a job user who is not this process's own can't reach a temp dir under it", dir)
		}
		if dir == filepath.Dir(dir) {
			return
		}
	}
}

// otherUser is a job user that is not this process's own, by IDs alone.
func otherUser(t *testing.T) jobUser {
	t.Helper()
	u := testUser(t)
	u.UID, u.GID = u.UID+1, u.GID+1
	return u
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	require.NoError(t, err)
	return fi.Mode().Perm()
}

func TestAllowTraverse_OpensEachWorkerDirectoryAtOrBelowTheStateDirThatOthersCannotEnter(t *testing.T) {
	top := openTop(t)
	skipIfClosedAbove(t, top)
	open := filepath.Join(top, "open")
	state := filepath.Join(open, "state")
	mid := filepath.Join(state, "mid")
	leaf := filepath.Join(mid, "spool")
	require.NoError(t, os.MkdirAll(leaf, 0o700))
	require.NoError(t, os.Chmod(open, 0o755))
	require.NoError(t, os.Chmod(state, 0o750))
	require.NoError(t, os.Chmod(mid, 0o755))
	require.NoError(t, os.Chmod(leaf, 0o770))
	u := otherUser(t)

	require.NoError(t, allowTraverse(u, leaf, state))

	assert.Equal(t, os.FileMode(0o771), modeOf(t, leaf), "only the execute bit for others is added")
	assert.Equal(t, os.FileMode(0o751), modeOf(t, state), "the state directory itself is the walk's last change")
	assert.Equal(t, os.FileMode(0o755), modeOf(t, mid), "a directory others can already enter is left as it is")
	assert.Equal(t, os.FileMode(0o755), modeOf(t, open))
	assert.Equal(t, os.FileMode(0o755), modeOf(t, top))

	require.NoError(t, allowTraverse(u, leaf, state), "a chain already open is not an error")
	assert.Equal(t, os.FileMode(0o771), modeOf(t, leaf))
}

func TestAllowTraverse_RefusesAnAncestorAboveTheStateDirThatTheJobUserCannotEnterAndNeverChangesIt(t *testing.T) {
	top := openTop(t)
	outer := filepath.Join(top, "outer")
	state := filepath.Join(outer, "state")
	leaf := filepath.Join(state, "spool")
	require.NoError(t, os.MkdirAll(leaf, 0o700))
	require.NoError(t, os.Chmod(outer, 0o700))
	require.NoError(t, os.Chmod(state, 0o750))

	err := allowTraverse(otherUser(t), leaf, state)

	require.Error(t, err)
	assert.Contains(t, err.Error(), outer, "the refusal names the directory")
	assert.Equal(t, os.FileMode(0o700), modeOf(t, outer), "an ancestor above the state directory is never changed")
}

func TestAllowTraverse_AnAncestorTheJobUserCanEnterByGroupOrByBeingTheWorkersOwnUserIsLeftAlone(t *testing.T) {
	top := openTop(t)
	outer := filepath.Join(top, "outer")
	state := filepath.Join(outer, "state")
	leaf := filepath.Join(state, "spool")
	require.NoError(t, os.MkdirAll(leaf, 0o700))
	require.NoError(t, os.Chmod(state, 0o755))
	self, err := currentUser()
	require.NoError(t, err)

	t.Run("the group bit for the job user's group", func(t *testing.T) {
		skipIfClosedAbove(t, top) // the walk goes on above top; the own-user case below changes and checks nothing
		require.NoError(t, os.Chmod(outer, 0o710))
		u := self
		u.UID = self.UID + 1 // another user, in this directory's group
		require.NoError(t, allowTraverse(u, leaf, state))
		assert.Equal(t, os.FileMode(0o710), modeOf(t, outer), "it passes by its group's bit and is left alone")
	})
	t.Run("the worker's own user as job user (--no-bootstrap)", func(t *testing.T) {
		require.NoError(t, os.Chmod(outer, 0o700))
		require.NoError(t, os.Chmod(state, 0o700))
		require.NoError(t, os.Chmod(leaf, 0o700))

		require.NoError(t, allowTraverse(self, leaf, state))

		assert.Equal(t, os.FileMode(0o700), modeOf(t, outer), "no mode is changed anywhere")
		assert.Equal(t, os.FileMode(0o700), modeOf(t, state), "not even below the state directory")
		assert.Equal(t, os.FileMode(0o700), modeOf(t, leaf))
	})
}

func TestStartJob_ARunAsTheWorkersOwnUserRunsBelowA0700DirectoryAndChangesNoMode(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	outer := t.TempDir()
	require.NoError(t, os.Chmod(outer, 0o700))
	f.stateDir = filepath.Join(outer, "state")
	f.spool = filepath.Join(f.stateDir, "spool")
	require.NoError(t, os.Mkdir(f.stateDir, 0o700))

	run, err := f.start(f.offer("exit", "0", ""), time.Hour)

	require.NoError(t, err)
	exit := waitDone(t, run)
	assert.Equal(t, 0, exit.Code, exit.Error)
	assert.Equal(t, os.FileMode(0o700), modeOf(t, outer))
	assert.Equal(t, os.FileMode(0o700), modeOf(t, f.stateDir))
}

func TestAsJobUser_GitRunsWithTheJobUsersEnvironmentAndKeepsItsLocalePins(t *testing.T) {
	t.Setenv("HOME", "/root")
	t.Setenv("XDG_CONFIG_HOME", "/root/.config")
	t.Setenv("GIT_DIR", "/elsewhere/.git")
	t.Setenv("ANTHROPIC_API_KEY", "sk-secret")
	t.Setenv("LC_ALL", "en_US.UTF-8")
	u := testUser(t)
	work := t.TempDir()

	c := internalexec.GitCommand(context.Background(), "", "init", "x")
	c.Env = append(c.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_INDEX_FILE=/tmp/idx") // what runGitTo's callers append before prep
	asJobUser(u, work)(c)

	assert.Contains(t, c.Env, "HOME="+u.Home)
	assert.NotContains(t, c.Env, "HOME=/root")
	assert.Contains(t, c.Env, "LC_MESSAGES=C", "GitCommand's pin survives, so git's messages stay English")
	assert.Contains(t, c.Env, "LC_CTYPE=en_US.UTF-8", "and so does a category it re-pinned")
	for _, e := range c.Env {
		for _, name := range []string{"XDG_CONFIG_HOME", "GIT_DIR", "ANTHROPIC_API_KEY", "LC_ALL"} {
			assert.False(t, strings.HasPrefix(e, name+"="), "the worker's own %s reached git", name)
		}
	}
	assert.Equal(t, []string{"GIT_OPTIONAL_LOCKS=0", "GIT_INDEX_FILE=/tmp/idx"}, c.Env[len(c.Env)-2:], "what the caller appended after GitCommand's environment is kept, last, where it wins")
	assert.Equal(t, work, c.Dir, "git must not inherit a working directory the job user may not read")
	assert.Nil(t, c.SysProcAttr, "this very user needs no credential")

	other := u
	other.UID, other.GID = u.UID+1, u.GID+1
	c = internalexec.GitCommand(context.Background(), "", "init", "x")
	asJobUser(other, work)(c)
	require.NotNil(t, c.SysProcAttr)
	require.NotNil(t, c.SysProcAttr.Credential)
	assert.Equal(t, other.UID, c.SysProcAttr.Credential.Uid)
	assert.Equal(t, other.GID, c.SysProcAttr.Credential.Gid)
}

func TestAsJobUser_GitIsFoundOnTheJobUsersPath(t *testing.T) {
	u := testUser(t)
	bin := filepath.Join(u.Home, ".nix-profile", "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	jobGit := filepath.Join(bin, "git")
	require.NoError(t, os.WriteFile(jobGit, []byte("#!/bin/sh\n"), 0o755))
	t.Setenv("PATH", "") // the worker's own PATH has no git
	work := t.TempDir()

	other := u
	other.UID, other.GID = u.UID+1, u.GID+1
	c := internalexec.GitCommand(context.Background(), "", "status")
	require.Error(t, c.Err, "the worker's PATH finds no git")
	asJobUser(other, work)(c)
	assert.Equal(t, jobGit, c.Path, "git as the job user's own PATH finds it")
	assert.NoError(t, c.Err, "the worker's failed lookup does not stop the command")

	c = internalexec.GitCommand(context.Background(), "", "status")
	asJobUser(u, work)(c)
	assert.Equal(t, "git", c.Path, "this very user's command is left as GitCommand built it")
	assert.Error(t, c.Err)
}
