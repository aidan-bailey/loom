package worker

import (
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
		"CARGO_TERM_COLOR=never", "CARGO_BUILD_JOBS=99", "RUST_TEST_THREADS=1", "LOOM_JOB=5", "LANG=en_GB.UTF-8",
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
