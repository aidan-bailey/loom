package web

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/testenv"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/tmux"
)

// TestMain points LOOM_HOME and LOOM_GLOBAL_DIR at throwaway directories, so
// no test here can resolve the developer's real ~/.loom, and every tmux
// command at a private server: the tests boot a model, whose background jobs
// outlive a test's own t.Setenv and must not reach the developer's default
// server, where loom's live sessions are.
func TestMain(m *testing.M) {
	// This binary is also the command of a worker test's job (gateArg) and the
	// shim of a job the queue runs here (sched.TestRunner): each is answered
	// before anything else runs. The gate comes first, since a job a shim
	// starts inherits the shim's environment marker.
	if len(os.Args) >= 3 && os.Args[1] == gateArg {
		os.Exit(runGate(os.Args[2:]))
	}
	sched.MaybeRunTestShim()
	cleanup := testenv.MustIsolateLoomDirs()
	sock := fmt.Sprintf("lt-web-%d", os.Getpid())
	if err := os.Setenv(tmux.EnvTmuxSocket, sock); err != nil {
		fmt.Fprintf(os.Stderr, "set %s: %v\n", tmux.EnvTmuxSocket, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = tmux.CommandOnSocket(context.Background(), sock, "kill-server").Run()
	cleanup()
	os.Exit(code)
}

// gateArg is the argument that makes this test binary a job's command for the
// worker tests: it says "up", records its pid when asked, and waits for a gate
// file to appear. A worker's job runs with an explicit PATH that holds no
// guaranteed sleep, so a job that waits is this binary and not a shell loop.
const gateArg = "loom-test-gate"

// runGate is the gate command's main: args are the gate file and, optionally,
// a file to write the process's pid to (before it says "up", so a test that has
// seen "up" can read it). It returns once the gate file exists, or exits 1 after two minutes so a
// job whose test failed first cannot run on forever.
func runGate(args []string) int {
	if len(args) >= 2 {
		if err := os.WriteFile(args[1], []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "gate:", err)
			return 2
		}
	}
	fmt.Println("up")
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(args[0]); err == nil {
			return 0
		}
		time.Sleep(20 * time.Millisecond)
	}
	fmt.Fprintln(os.Stderr, "gate: the gate file never appeared")
	return 1
}
