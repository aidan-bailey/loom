//go:build !windows

package cli

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The real notifySignals (the other tests replace it) catches each signal
// that interrupts a follower sent to the process (a stopped call sends
// SIGTERM), instead of letting it kill the follower; the stop it returns
// releases the handler.
func TestNotifySignals_CatchesTheInterruptSignals(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			sigs, stop := notifySignals()
			defer stop()

			require.NoError(t, syscall.Kill(syscall.Getpid(), sig))

			select {
			case got := <-sigs:
				assert.Equal(t, sig, got)
			case <-time.After(10 * time.Second):
				t.Fatalf("%v never reached the channel", sig)
			}
		})
	}
}

// envFollowStdout names the directory in which TestJobWait_OnAClosedPipe has
// its child follow a job on its own stdout.
const envFollowStdout = "LOOMCLITEST_FOLLOW_STDOUT"

// Go ends a process that writes to a closed pipe on fd 1, which no writer of a
// test's own does: here `wait` runs in a child whose stdout is a pipe, and
// says in files how it ended. An interrupt within the grace is answered; with
// none the command ends silently with 141.
func TestJobWait_OnAClosedPipe(t *testing.T) {
	if dir := os.Getenv(envFollowStdout); dir != "" {
		followOnStdout(t, dir)
		return
	}
	for _, tc := range []struct {
		name string
		sig  os.Signal
		code string
		last string
	}{
		{"with no interrupt", nil, "141", ""},
		{"and an interrupt", syscall.SIGTERM, "143", "loom: job 1 continues (loom job wait 1 follows it again)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Cleanup(func() { open(t, dir, "end") })
			exe, err := os.Executable()
			require.NoError(t, err)
			r, w, err := os.Pipe()
			require.NoError(t, err)
			defer r.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			var errOut bytes.Buffer
			child := exec.CommandContext(ctx, exe, "-test.run=^TestJobWait_OnAClosedPipe$")
			child.Env = append(os.Environ(), envFollowStdout+"="+dir)
			child.Stdout, child.Stderr = w, &errOut
			if tc.sig != nil {
				child.Env = append(child.Env, envFollowStdout+"_GRACE=30s")
			}
			require.NoError(t, child.Start())
			w.Close()
			line, err := bufio.NewReader(r).ReadString('\n')
			require.NoError(t, err, "%s", &errOut)
			require.Equal(t, "one\n", line)

			r.Close()
			open(t, dir, "more")
			if tc.sig != nil {
				require.Eventually(t, func() bool { _, err := os.Stat(filepath.Join(dir, "wrote")); return err == nil }, 30*time.Second, 10*time.Millisecond)
				time.Sleep(5 * logPoll) // the child has met the closed pipe, and waits or is dead
				require.NoError(t, child.Process.Signal(tc.sig))
			}
			err = child.Wait()

			require.NoError(t, err, "the child outlives its stdout: %s", &errOut)
			code, err := os.ReadFile(filepath.Join(dir, "code"))
			require.NoError(t, err)
			assert.Equal(t, tc.code, string(code))
			said, err := os.ReadFile(filepath.Join(dir, "said"))
			require.NoError(t, err)
			// How the job was sized is said after the first copy, which meets the
			// closed pipe itself when it is slow enough to read "two" as well.
			assert.Equal(t, tc.last, strings.TrimPrefix(string(said), "loom: sized 4c/6G (default)\n"))
		})
	}
}

// followOnStdout is TestJobWait_OnAClosedPipe's child.
func followOnStdout(t *testing.T, dir string) {
	if s := os.Getenv(envFollowStdout + "_GRACE"); s != "" {
		grace, err := time.ParseDuration(s)
		require.NoError(t, err)
		pipeGrace = grace
	}
	d, _ := rejoinFixture(t)
	submitted(t, d, dir, "echo one; await more; echo two; : > wrote; await end", "one\n")
	t.Cleanup(func() { open(t, dir, "end") })
	root := newJobCmd()
	var errOut bytes.Buffer
	root.SetOut(os.Stdout)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs([]string{"wait", "1"})

	code := exitCode(t, root.Execute())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "said"), errOut.Bytes(), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "code"), []byte(strconv.Itoa(code)), 0o600))
	signal.Ignore(syscall.SIGPIPE) // the test's own PASS goes to the same closed pipe
}
