package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/worker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runWorker runs `loom worker args…` on a fresh command tree (newWorkerCmd),
// so no flag carries over from another test.
func runWorker(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := newWorkerCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

// enrollTokenLine is the line `enroll` prints the token on: the expiry as
// HH:MM, then the token.
var enrollTokenLine = regexp.MustCompile(`(?m)^Enrollment token \(single use, expires (\d\d:\d\d)\): (\S+)$`)

// withWebOrigin gives the test daemon the origin enrolling needs: the web
// settings are kept while the web is off, and no layer need serve.
func withWebOrigin(t *testing.T, d *testDaemon) {
	t.Helper()
	require.NoError(t, d.loop.ConfigureWeb("127.0.0.1:7420", "https://loom.example.com"))
}

func TestWorkerEnroll_PrintsTheTokenAndTheWorkersCommand(t *testing.T) {
	d := webDaemon(t)
	withWebOrigin(t, d)

	out, _, err := runWorker(t, "enroll")

	require.NoError(t, err)
	m := enrollTokenLine.FindStringSubmatch(out)
	require.NotNil(t, m, "no token line in %q", out)
	expires, token := m[1], m[2]
	assert.Contains(t, out, "On the worker, as root: loom worker --daemon https://loom.example.com --join "+token+"\n")

	at, err := time.ParseInLocation("15:04", expires, time.Local)
	require.NoError(t, err)
	want := time.Now().Add(core.EnrollmentTTL)
	diff := (at.Hour()*60 + at.Minute()) - (want.Hour()*60 + want.Minute())
	diff = (diff+1440+720)%1440 - 720 // the shortest way round the clock
	assert.LessOrEqual(t, diff, 2, "it expires ten minutes from now")
	assert.GreaterOrEqual(t, diff, -2)

	raw, err := base64.RawURLEncoding.DecodeString(token)
	require.NoError(t, err)
	require.Len(t, raw, 32)
	assert.True(t, d.loop.EnrollmentPending(sha256.Sum256(raw)), "the daemon holds the token the command printed")
}

func TestWorkerEnroll_PassesTheDaemonsRefusalOnWhenTheWebHasNoOrigin(t *testing.T) {
	webDaemon(t) // the web is never configured

	out, _, err := runWorker(t, "enroll")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "set the web origin first: loom web enable --listen <addr> --origin <url>")
	assert.Empty(t, out, "no token, no command line")
}

func TestWorkerEnroll_PassesTheDaemonsRefusalOnWhenFourWait(t *testing.T) {
	d := webDaemon(t)
	withWebOrigin(t, d)
	for i := 0; i < core.MaxPendingEnrollments; i++ {
		_, _, err := runWorker(t, "enroll")
		require.NoError(t, err)
	}

	out, _, err := runWorker(t, "enroll")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "4 enrollments are already pending")
	assert.Empty(t, out)
}

func TestWorkerEnroll_TakesNoArguments(t *testing.T) {
	d := webDaemon(t)
	withWebOrigin(t, d)

	_, _, err := runWorker(t, "enroll", "extra")

	assert.Error(t, err)
}

// stubWorker replaces what `loom worker` asks of the machine and of Run: the
// platform, the user's ID and Run's answer. It returns what Run was given.
func stubWorker(t *testing.T, goos string, euid int, result error) *[]worker.Options {
	t.Helper()
	var calls []worker.Options
	oldRun, oldOS, oldEUID, oldBuild := workerRun, workerOS, workerEUID, Build
	workerRun = func(_ context.Context, o worker.Options) error {
		calls = append(calls, o)
		return result
	}
	workerOS, workerEUID = goos, func() int { return euid }
	Build = "loom-test-build"
	t.Cleanup(func() { workerRun, workerOS, workerEUID, Build = oldRun, oldOS, oldEUID, oldBuild })
	return &calls
}

func TestWorker_RunsWithItsFlagsAndTheBuild(t *testing.T) {
	calls := stubWorker(t, "linux", 0, nil)

	_, _, err := runWorker(t, "--daemon", "https://loom.example.com", "--join", "tok", "--state-dir", "/s", "--work-dir", "/w")

	require.NoError(t, err)
	require.Len(t, *calls, 1, "root needs no --no-bootstrap")
	assert.Equal(t, worker.Options{Daemon: "https://loom.example.com", Token: "tok", StateDir: "/s", WorkDir: "/w", Build: "loom-test-build"}, (*calls)[0])
}

func TestWorker_NeedsRootUnlessItIsToldNotToBootstrap(t *testing.T) {
	calls := stubWorker(t, "linux", 1000, nil)

	_, _, err := runWorker(t, "--daemon", "https://loom.example.com", "--join", "tok")

	require.EqualError(t, err, "run as root, or pass --no-bootstrap")
	assert.Empty(t, *calls)

	_, _, err = runWorker(t, "--daemon", "https://loom.example.com", "--join", "tok", "--no-bootstrap")

	require.NoError(t, err)
	require.Len(t, *calls, 1)
	assert.True(t, (*calls)[0].NoBootstrap)
}

func TestWorker_OffLinuxItSaysSoBeforeAnythingElse(t *testing.T) {
	calls := stubWorker(t, "darwin", 501, nil)

	_, _, err := runWorker(t, "--daemon", "https://loom.example.com")

	require.ErrorIs(t, err, worker.ErrUnsupported)
	assert.Equal(t, "workers run only on Linux", err.Error(), "not the root refusal, though the user is not root and has no --no-bootstrap")
	assert.Empty(t, *calls)
}

func TestWorker_NeedsTheDaemonsAddress(t *testing.T) {
	calls := stubWorker(t, "linux", 0, nil)

	_, _, err := runWorker(t, "--join", "tok")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--daemon is required")
	assert.Empty(t, *calls)
}

func TestWorker_PassesRunsErrorOn(t *testing.T) {
	stubWorker(t, "linux", 0, errors.New("bootstrap failed: no network"))

	_, _, err := runWorker(t, "--daemon", "https://loom.example.com", "--join", "tok")

	assert.EqualError(t, err, "bootstrap failed: no network")
}

func TestWorker_AnInterruptEndsItQuietly(t *testing.T) {
	stubWorker(t, "linux", 0, fmt.Errorf("stopped: %w", context.Canceled))

	_, stderr, err := runWorker(t, "--daemon", "https://loom.example.com", "--join", "tok")

	require.NoError(t, err)
	assert.Contains(t, stderr, "loom worker: stopped")
}

func TestWorker_ASignalCancelsRunAndHandsTheSignalsBackSoASecondOneEndsTheProcess(t *testing.T) {
	stubWorker(t, "linux", 0, nil)
	var signals []os.Signal
	var arrives context.CancelFunc
	stopped := make(chan struct{})
	var once sync.Once
	oldNotify := workerNotify
	t.Cleanup(func() { workerNotify = oldNotify })
	// A signal context whose cancel is the signal arriving, and whose stop is
	// what signal.NotifyContext's is: it hands the signals back to the default.
	workerNotify = func(parent context.Context, sig ...os.Signal) (context.Context, context.CancelFunc) {
		signals = append(signals, sig...)
		ctx, cancel := context.WithCancel(parent)
		arrives = cancel
		return ctx, func() {
			once.Do(func() { close(stopped) })
			cancel()
		}
	}
	workerRun = func(ctx context.Context, _ worker.Options) error {
		require.NotNil(t, arrives, "Run's context comes from the signal context")
		arrives()
		<-ctx.Done()
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			t.Error("stop was not called once the first signal had arrived: a second Ctrl-C would be swallowed while the job is killed")
		}
		return ctx.Err()
	}

	_, stderr, err := runWorker(t, "--daemon", "https://loom.example.com", "--join", "tok")

	require.NoError(t, err)
	assert.Contains(t, stderr, "loom worker: stopped")
	assert.ElementsMatch(t, []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}, signals, "a hangup kills a worker by default and leaves its job running, so it is caught too")
}

func TestWorker_TheFlagsAreNotEnrollsFlags(t *testing.T) {
	_, _, err := runWorker(t, "enroll", "--daemon", "https://loom.example.com")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown flag")
}
