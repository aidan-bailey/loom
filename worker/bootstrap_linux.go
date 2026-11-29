package worker

import (
	"os"
	"strings"
	"syscall"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/sched"
)

// pathState is what the bootstrap needs to know about a path: whether it is
// there, who owns it, whether it is a directory, and, for a directory,
// whether it has nothing in it.
type pathState struct {
	Exists bool
	UID    uint32
	Dir    bool
	Empty  bool
}

// bootHost is what the bootstrap asks of the machine it runs on. Production
// fills it with realHost; the tests fill it with a fake machine, so no test
// creates a user, makes /nix or installs anything.
type bootHost struct {
	// exec runs every command: the steps build the *exec.Cmd and never run it.
	exec internalexec.Executor
	// resolve finds a command's path along env's PATH, as the job's own
	// lookup does.
	resolve func(argv0 string, env []string, dir string) (string, error)
	// lookup is the user loomjob, when the machine has one.
	lookup func() (jobUser, bool)
	// state says what a path is, and read returns a file's contents.
	state func(path string) pathState
	read  func(path string) ([]byte, error)
}

// realHost is the machine the worker runs on.
func realHost() bootHost {
	return bootHost{
		exec:    internalexec.Default{},
		resolve: sched.ResolveCommand,
		lookup:  lookupJobUser,
		state:   statPath,
		read:    os.ReadFile,
	}
}

// statPath reports what path is. Anything it cannot stat is absent: a step
// that finds no sign of its result does it again, and does not guess.
func statPath(path string) pathState {
	fi, err := os.Stat(path)
	if err != nil {
		return pathState{}
	}
	st := pathState{Exists: true}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st.UID = sys.Uid
	}
	if fi.IsDir() {
		st.Dir = true
		entries, err := os.ReadDir(path)
		st.Empty = err == nil && len(entries) == 0
	}
	return st
}

// flakesEnabled reports whether a nix.conf turns on both nix-command and
// flakes. Nix takes the last experimental-features line, so that one decides;
// a commented line and another setting that mentions the words do not count.
func flakesEnabled(conf string) bool {
	var features []string
	for _, line := range strings.Split(conf, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(key) == "experimental-features" {
			features = strings.Fields(value)
		}
	}
	var command, flakes bool
	for _, f := range features {
		command = command || f == "nix-command"
		flakes = flakes || f == "flakes"
	}
	return command && flakes
}
