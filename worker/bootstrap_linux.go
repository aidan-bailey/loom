package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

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

const (
	// bootstrapCap is the whole bootstrap's time, and stepWaitDelay how long a
	// step may hold the bootstrap after it was killed: an installer's
	// grandchild that keeps the output pipe open would otherwise hold it for
	// good.
	bootstrapCap  = 20 * time.Minute
	stepWaitDelay = 10 * time.Second
	// jobAccount is the user jobs run as, and nixRoot is where Nix keeps its
	// store: the single-user install needs the whole directory to be the
	// job user's.
	jobAccount = "loomjob"
	nixRoot    = "/nix"
	// nixInstallURL is the installer; nixFeatures is the line nix.conf gets.
	nixInstallURL = "https://nixos.org/nix/install"
	nixFeatures   = "experimental-features = nix-command flakes"
)

// nixInstallScript downloads the installer to a temporary file, then runs it:
// piping curl into sh would report success for a failed download, since the
// shell has no pipefail. The file is removed on the way out. The installer's
// URL is $1. --no-daemon is the single-user install, --no-channel-add skips
// the channel download the flake workflow never uses, and --no-modify-profile
// leaves the user's shell files alone: a job's environment is built, not
// sourced.
const nixInstallScript = `set -e
f=$(mktemp)
trap 'rm -f "$f"' EXIT
curl -fsSL -o "$f" "$1"
sh "$f" --no-daemon --no-channel-add --no-modify-profile
`

// nixConfScript appends the line $2 to the nix.conf in the directory $1,
// making the directory first. It is run as the job user, so the file is its.
const nixConfScript = `mkdir -p "$1" && printf '%s\n' "$2" >> "$1/nix.conf"`

// rootEnv is the whole environment of a command run as root: a PATH that has
// the sbin directories useradd lives in, and nothing else of the worker's
// own, which holds its credential and the tunnel's settings.
func rootEnv() []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LANG=C.UTF-8",
		"TMPDIR=/tmp",
	}
}

// bootstrapLimit is the cap the bootstrap runs under; the tests lower it.
var bootstrapLimit = bootstrapCap

// bootstrapper runs the steps against a host. doing says what the running
// step is, for the failure text of a cap.
type bootstrapper struct {
	h     bootHost
	say   func(string)
	u     jobUser
	doing string
}

// bootstrapNow is the seam `resolveUser` calls, so a test of it never creates
// a user on the machine it runs on.
var bootstrapNow = bootstrap

// bootstrap makes the machine ready to run jobs: the user loomjob, Nix and
// direnv in its profile. It returns the job user. Each step is skipped when
// its result is there, and reports progress when it starts. A failure's text
// is `bootstrap failed: <reason>`.
func bootstrap(ctx context.Context, progress func(string)) (jobUser, error) {
	return bootstrapOn(ctx, realHost(), progress)
}

// bootstrapOn is bootstrap on a host, which is what the tests give it.
func bootstrapOn(ctx context.Context, h bootHost, progress func(string)) (jobUser, error) {
	if progress == nil {
		progress = func(string) {}
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, bootstrapLimit)
	defer cancel()
	b := &bootstrapper{h: h, say: progress}
	err := b.steps(ctx)
	switch {
	case err == nil:
		return b.u, nil
	case parent.Err() != nil:
		// Stopped from outside (the worker was told to quit), which is not the
		// cap; the wrapped error lets the caller tell.
		return jobUser{}, fmt.Errorf("bootstrap failed: stopped while %s: %w", b.doing, parent.Err())
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return jobUser{}, fmt.Errorf("bootstrap failed: passed the %s cap while %s", capText(bootstrapLimit), b.doing)
	}
	return jobUser{}, fmt.Errorf("bootstrap failed: %w", err)
}

// steps runs each step that is not already done, in order, and stops at the
// first failure.
func (b *bootstrapper) steps(ctx context.Context) error {
	for _, s := range []struct {
		doing, done, fail string
		have              func() bool
		build             func(context.Context) error
	}{
		{"creating the user " + jobAccount, "the user " + jobAccount + " exists", "create the user " + jobAccount, b.haveUser, b.makeUser},
		{"creating " + nixRoot + " for " + jobAccount, nixRoot + " is owned by " + jobAccount, "create " + nixRoot + " for " + jobAccount, b.haveNixDir, b.makeNixDir},
		{"installing Nix", "Nix is installed", "install Nix", b.haveNix, b.makeNix},
		{"enabling flakes", "flakes are enabled", "enable flakes", b.haveConf, b.makeConf},
		{"installing direnv", "direnv is installed", "install direnv", b.haveDirenv, b.makeDirenv},
	} {
		if s.have() {
			b.say(s.done)
			continue
		}
		b.doing = s.doing
		b.say(s.doing)
		if err := s.build(ctx); err != nil {
			return fmt.Errorf("%s: %w", s.fail, err)
		}
	}
	return nil
}

// haveUser is true when the account exists and its home is a directory it
// owns: an account whose home is missing (useradd made the account and then
// failed to make the directory, or someone else made the account) would pass
// every later step's check and fail the Nix install with a missing directory.
func (b *bootstrapper) haveUser() bool {
	u, ok := b.h.lookup()
	if !ok || b.homeProblem(u) != nil {
		return false
	}
	b.u = u
	return true
}

// homeProblem is nil when u's home is a directory that u owns.
func (b *bootstrapper) homeProblem(u jobUser) error {
	if st := b.h.state(u.Home); !st.Exists || !st.Dir || st.UID != u.UID {
		return fmt.Errorf("%s's home %s is missing or not its own", jobAccount, u.Home)
	}
	return nil
}

// makeUser creates the account when the machine has none, then checks what it
// made, since useradd's exit code does not say that the home exists. An
// account that is already there with a bad home is named and left alone:
// useradd would only say that it exists.
func (b *bootstrapper) makeUser(ctx context.Context) error {
	u, ok := b.h.lookup()
	if !ok {
		if err := b.run(ctx, false, "useradd", "--create-home", "--user-group", "--shell", "/bin/sh", jobAccount); err != nil {
			return err
		}
		if u, ok = b.h.lookup(); !ok {
			return errors.New("the account is still missing afterwards")
		}
	}
	if err := b.homeProblem(u); err != nil {
		return err
	}
	b.u = u
	return nil
}

func (b *bootstrapper) haveNixDir() bool {
	st := b.h.state(nixRoot)
	return st.Exists && st.UID == b.u.UID
}

// makeNixDir hands /nix to the job user. A /nix that has something in it and
// belongs to someone else is another Nix install's (a multi-user one, say),
// and is never taken over.
func (b *bootstrapper) makeNixDir(ctx context.Context) error {
	if st := b.h.state(nixRoot); st.Exists && !st.Empty {
		return fmt.Errorf("%s exists and is not empty, and belongs to uid %d, not to %s (uid %d): move it away, or install Nix by hand and pass --no-bootstrap",
			nixRoot, st.UID, jobAccount, b.u.UID)
	}
	return b.run(ctx, false, "install", "-d", "-o", strconv.FormatUint(uint64(b.u.UID), 10), "-g", strconv.FormatUint(uint64(b.u.GID), 10), "-m", "0755", nixRoot)
}

func (b *bootstrapper) nixBin(name string) string {
	return filepath.Join(b.u.Home, ".nix-profile", "bin", name)
}

func (b *bootstrapper) haveNix() bool { return b.h.state(b.nixBin("nix")).Exists }

func (b *bootstrapper) makeNix(ctx context.Context) error {
	return b.run(ctx, true, "sh", "-c", nixInstallScript, "sh", nixInstallURL)
}

func (b *bootstrapper) confDir() string { return filepath.Join(b.u.Home, ".config", "nix") }

func (b *bootstrapper) haveConf() bool {
	data, err := b.h.read(filepath.Join(b.confDir(), "nix.conf"))
	return err == nil && flakesEnabled(string(data))
}

func (b *bootstrapper) makeConf(ctx context.Context) error {
	return b.run(ctx, true, "sh", "-c", nixConfScript, "sh", b.confDir(), nixFeatures)
}

func (b *bootstrapper) haveDirenv() bool { return b.h.state(b.nixBin("direnv")).Exists }

func (b *bootstrapper) makeDirenv(ctx context.Context) error {
	return b.run(ctx, true, "nix", "profile", "install", "nixpkgs#direnv")
}

// run runs argv to its end, as the job user when asUser is set and as root
// otherwise, and returns its failure with the tail of its output. The
// environment is built here: rootEnv's, or the job user's base, whose PATH
// has the Nix profile first. A command is looked up along that PATH.
func (b *bootstrapper) run(ctx context.Context, asUser bool, argv ...string) error {
	env, dir := rootEnv(), "/"
	if asUser {
		env, dir = baseEnv(b.u), b.u.Home
	}
	path, err := b.h.resolve(argv[0], env, dir)
	if err != nil {
		return fmt.Errorf("%s is not installed: %w", argv[0], err)
	}
	c := exec.CommandContext(ctx, path, argv[1:]...)
	c.Args[0] = argv[0]
	c.Env, c.Dir = env, dir
	// Each command leads its own process group, and the cap kills the group:
	// an installer starts curl, tar and a shell, and killing only the leader
	// leaves them running under a worker that has reported a failure. The
	// group's ID is the leader's pid. exec does not promise that the leader is
	// unreaped when it calls Cancel (Wait can reap it just before it hears of
	// the context), so the group may be gone already: ESRCH is then the step's
	// end, which exec ignores as os.ErrProcessDone. A group keeps its ID while
	// any member lives, and a reused pid would have to lead a group of its own
	// within that gap, so no other group is signalled in practice.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if asUser {
		c.SysProcAttr.Credential = b.u.credential()
	}
	c.Cancel = func() error {
		if c.Process == nil {
			return nil
		}
		err := sched.SignalGroup(c.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	c.WaitDelay = stepWaitDelay
	out, err := b.h.exec.CombinedOutput(c)
	if err != nil {
		if tail := outputTail(out); tail != "" {
			return fmt.Errorf("%w: %s", err, tail)
		}
		return err
	}
	return nil
}

// outputTail is the end of a command's output on one line, which is where
// its reason is: at most 300 bytes, with a leading "..." when it is cut.
func outputTail(out []byte) string {
	s := strings.Join(strings.Fields(string(out)), " ")
	if len(s) > 300 {
		s = "..." + strings.ToValidUTF8(s[len(s)-300:], "")
	}
	return s
}
