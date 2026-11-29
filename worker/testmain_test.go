//go:build linux

package worker

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strconv"
	"strings"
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
	case "trap":
		// Catches SIGTERM, so only SIGKILL ends it.
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		fmt.Println("ready")
		for range ch {
		}
		return 0
	case "group":
		// A child in the same process group.
		child := exec.Command(os.Args[0])
		child.Env = []string{helperEnv + "=sleep"}
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("child", child.Process.Pid)
		time.Sleep(time.Hour)
		return 0
	case "leftover":
		// A child in the same process group, left running as the job ends.
		child := exec.Command(os.Args[0])
		child.Env = []string{helperEnv + "=sleep"}
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("child", child.Process.Pid)
		return 0
	case "grouptrap":
		// A child in the same process group that ignores SIGTERM, once it
		// says it is ready. This process ends on SIGTERM.
		child := exec.Command(os.Args[0])
		child.Env = []string{helperEnv + "=trap"}
		out, err := child.StdoutPipe()
		if err == nil {
			err = child.Start()
		}
		if err == nil {
			_, err = bufio.NewReader(out).ReadString('\n')
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("child", child.Process.Pid)
		time.Sleep(time.Hour)
		return 0
	case "nap":
		ms, _ := strconv.Atoi(arg)
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return 0
	case "flood":
		buf := []byte(strings.Repeat("x", 4096))
		for {
			if _, err := os.Stdout.Write(buf); err != nil {
				return 1
			}
		}
	case "inspect":
		wd, _ := os.Getwd()
		fmt.Println("cwd=" + wd)
		for _, name := range strings.Split(arg, ",") {
			b, err := os.ReadFile(name)
			if err != nil {
				fmt.Println(name + "=<" + err.Error() + ">")
				continue
			}
			fmt.Println(name + "=" + strings.TrimSuffix(string(b), "\n"))
		}
		return 0
	case "emit":
		// One write, so a test sees the output as one chunk.
		_, _ = os.Stdout.WriteString(arg)
		return 0
	case "bytes":
		n, _ := strconv.Atoi(arg)
		_, _ = os.Stdout.WriteString(strings.Repeat("x", n))
		return 0
	case "pid":
		fmt.Println("pid=" + strconv.Itoa(os.Getpid()))
		time.Sleep(time.Hour)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
		return 2
	}
}
