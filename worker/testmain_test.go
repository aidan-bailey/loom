//go:build linux

package worker

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/testenv"
	"github.com/aidan-bailey/loom/log"
)

// The tests run the test binary itself as the job: a helper mode picked by
// an environment variable the offer carries, so no test needs sleep, cat or
// any other tool the machine may lack.
const (
	helperEnv = "WORKER_TEST_HELPER"
	helperArg = "WORKER_TEST_ARG"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		os.Exit(runHelper(mode, os.Getenv(helperArg)))
	}
	cleanup := testenv.MustIsolateLoomDirs()
	_ = log.Initialize("", false)
	code := m.Run()
	log.Close()
	cleanup()
	os.Exit(code)
}

// runHelper is the job the tests run: it does what mode says, with arg, and
// returns the process's exit code. It reads os.Environ() to tell a test the
// environment its job was given.
func runHelper(mode, arg string) int {
	switch mode {
	case "echo":
		fmt.Println(arg)
		fmt.Fprintln(os.Stderr, "err:"+arg)
		return 0
	case "env":
		env := os.Environ()
		sort.Strings(env)
		for _, e := range env {
			fmt.Println(e)
		}
		return 0
	case "exit":
		code, _ := strconv.Atoi(arg)
		return code
	case "burn":
		for start := time.Now(); time.Since(start) < 200*time.Millisecond; {
		}
		return 0
	case "daemon":
		// Leaves a child that holds the job's output open, and ends. The
		// child leads a session of its own, as sccache's server does, so it
		// is outside the job's process group.
		child := exec.Command(os.Args[0])
		child.Env = []string{helperEnv + "=sleep"}
		child.Stdout = os.Stdout
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("child", child.Process.Pid)
		return 0
	case "sleep":
		time.Sleep(time.Hour)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
		return 2
	}
}
