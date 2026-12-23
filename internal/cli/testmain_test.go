package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/testenv"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/spf13/cobra"
)

// TestMain points LOOM_HOME and LOOM_GLOBAL_DIR at throwaway directories,
// so no test here can resolve the developer's real ~/.loom. Tests that
// need directories of their own still t.Setenv over them.
//
// It also points every tmux command at a private server for the whole
// run. A test daemon's background jobs (the launch watch, probes) outlive
// its loop's Stop and the test's own t.Setenv of the socket, so a job
// still running afterwards would otherwise reach the developer's default
// server, where loom's live sessions are.
func TestMain(m *testing.M) {
	// A job's runner here is this test binary (sched.TestRunner): when the
	// daemon starts it as a shim, hand over to the shim before anything else.
	sched.MaybeRunTestShim()
	// A test that needs `loom job` as a process of its own starts this binary.
	if sock := os.Getenv(envLoomOn); sock != "" {
		os.Exit(runLoomOn(sock))
	}
	// No test may replace this binary: a test that reaches the re-exec
	// without its own fake (fakeExec) is refused.
	execProcess = func(string, []string, []string) error { return errors.New("no exec in tests") }
	cleanup := testenv.MustIsolateLoomDirs()
	// Run straight from a Bash call of Claude's, a submission here would name
	// that call.
	_ = os.Unsetenv("CLAUDE_PID")
	sock := fmt.Sprintf("lt-cli-%d", os.Getpid())
	if err := os.Setenv(tmux.EnvTmuxSocket, sock); err != nil {
		fmt.Fprintf(os.Stderr, "set %s: %v\n", tmux.EnvTmuxSocket, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = tmux.CommandOnSocket(context.Background(), sock, "kill-server").Run()
	cleanup()
	os.Exit(code)
}

// envLoomOn names a daemon's socket: this binary, started with it, is `loom`
// (runLoomOn).
const envLoomOn = "LOOM_CLI_TEST_LOOM_ON"

// envLoomJoinsAfter is how long that `loom` takes to reach its daemon, as
// time.ParseDuration reads it; at once when it isn't set.
const envLoomJoinsAfter = "LOOM_CLI_TEST_JOINS_AFTER"

// runLoomOn runs this process's arguments as `loom` runs them, on the daemon
// that listens at sock, and returns the exit code.
func runLoomOn(sock string) int {
	Join = func() (*rpc.Client, error) {
		slow, _ := time.ParseDuration(os.Getenv(envLoomJoinsAfter))
		time.Sleep(slow)
		c, err := net.Dial("unix", sock)
		if err != nil {
			return nil, err
		}
		return rpc.Dial(c)
	}
	root := &cobra.Command{Use: "loom", SilenceUsage: true}
	root.AddCommand(newJobCmd())
	root.SetArgs(os.Args[1:])
	err := root.Execute()
	var exit *ExitError
	switch {
	case errors.As(err, &exit):
		return exit.Code
	case err != nil:
		return 1
	}
	return 0
}
