package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStatPath(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	require.NoError(t, os.Mkdir(empty, 0o755))
	full := filepath.Join(dir, "full")
	require.NoError(t, os.Mkdir(full, 0o755))
	file := filepath.Join(full, "f")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	uid := uint32(os.Geteuid())

	assert.Equal(t, pathState{Exists: true, UID: uid, Dir: true, Empty: true}, statPath(empty))
	assert.Equal(t, pathState{Exists: true, UID: uid, Dir: true}, statPath(full), "a directory with an entry is not empty")
	assert.Equal(t, pathState{Exists: true, UID: uid}, statPath(file), "a file is not a directory, empty or not")
	assert.Equal(t, pathState{}, statPath(filepath.Join(dir, "missing")))
}

func TestFlakesEnabled(t *testing.T) {
	for _, tc := range []struct {
		name, conf string
		want       bool
	}{
		{"empty", "", false},
		{"both", "experimental-features = nix-command flakes\n", true},
		{"either order", "experimental-features = flakes nix-command\n", true},
		{"no spaces", "experimental-features=nix-command flakes", true},
		{"only one", "experimental-features = nix-command\n", false},
		{"commented out", "# experimental-features = nix-command flakes\n", false},
		{"another setting", "max-jobs = 4\nsubstituters = nix-command flakes\n", false},
		{"among others", "max-jobs = 4\nexperimental-features = nix-command flakes ca-derivations\n", true},
		{"the last one wins", "experimental-features = nix-command flakes\nexperimental-features = nix-command\n", false},
		{"a later one adds", "experimental-features = nix-command\nexperimental-features = nix-command flakes\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, flakesEnabled(tc.conf))
		})
	}
}

// The fake machine: a bare Linux box, as far as the bootstrap can tell. It
// runs no command: it records each one and applies what the real command
// would leave behind, which the steps then find.
const (
	fakeUID  = 4242
	fakeHome = "/home/loomjob"
)

var (
	fakeUser  = jobUser{Name: "loomjob", UID: fakeUID, GID: fakeUID, Home: fakeHome}
	nixBin    = filepath.Join(fakeHome, ".nix-profile", "bin", "nix")
	direnvBin = filepath.Join(fakeHome, ".nix-profile", "bin", "direnv")
	nixConf   = filepath.Join(fakeHome, ".config", "nix", "nix.conf")

	// bootSteps are the steps' names in the order they run: the command each
	// one runs, or "nix" for its install, "conf" for flakes and "direnv".
	bootSteps = []string{"useradd", "install", "nix", "conf", "direnv"}
)

// bootCall is one command the bootstrap ran, as the fake saw it.
type bootCall struct {
	Argv      []string
	Env       []string
	Dir       string
	Cred      *syscall.Credential
	Pgid      bool
	WaitDelay time.Duration
}

type fakeBoot struct {
	t     *testing.T
	users map[string]jobUser
	paths map[string]pathState
	files map[string]string
	calls []bootCall

	// fail is the output of the failing command of a step, by step.
	fail map[string]string
	// missing is the commands the machine has not installed.
	missing map[string]bool
	// hook runs, by step, instead of the fake effect.
	hook map[string]func(c *exec.Cmd) ([]byte, error)
}

func newFakeBoot(t *testing.T) *fakeBoot {
	return &fakeBoot{
		t:       t,
		users:   map[string]jobUser{},
		paths:   map[string]pathState{},
		files:   map[string]string{},
		fail:    map[string]string{},
		missing: map[string]bool{},
		hook:    map[string]func(c *exec.Cmd) ([]byte, error){},
	}
}

// doneBoot is a machine the bootstrap has already run on.
func doneBoot(t *testing.T) *fakeBoot {
	f := newFakeBoot(t)
	for _, s := range bootSteps {
		f.set(s, true)
	}
	return f
}

// set puts a step's result on the machine, or takes it off.
func (f *fakeBoot) set(step string, done bool) {
	switch step {
	case "useradd":
		if done {
			f.users[jobAccount] = fakeUser
			f.paths[fakeHome] = pathState{Exists: true, UID: fakeUID, Dir: true}
		} else {
			delete(f.users, jobAccount)
			delete(f.paths, fakeHome)
		}
	case "install":
		if done {
			f.paths[nixRoot] = pathState{Exists: true, UID: fakeUID, Empty: true}
		} else {
			delete(f.paths, nixRoot)
		}
	case "nix":
		if done {
			f.paths[nixBin] = pathState{Exists: true, UID: fakeUID}
		} else {
			delete(f.paths, nixBin)
		}
	case "conf":
		if done {
			f.files[nixConf] = "experimental-features = nix-command flakes\n"
		} else {
			delete(f.files, nixConf)
		}
	case "direnv":
		if done {
			f.paths[direnvBin] = pathState{Exists: true, UID: fakeUID}
		} else {
			delete(f.paths, direnvBin)
		}
	}
}

// stepOf names the step a command belongs to.
func stepOf(c *exec.Cmd) string {
	switch c.Args[0] {
	case "useradd", "install":
		return c.Args[0]
	case "nix":
		return "direnv"
	case "sh":
		switch c.Args[2] {
		case nixInstallScript:
			return "nix"
		case nixConfScript:
			return "conf"
		}
	}
	return "unknown"
}

func (f *fakeBoot) Run(c *exec.Cmd) error { _, err := f.CombinedOutput(c); return err }

func (f *fakeBoot) Output(c *exec.Cmd) ([]byte, error) { return f.CombinedOutput(c) }

func (f *fakeBoot) CombinedOutput(c *exec.Cmd) ([]byte, error) {
	call := bootCall{
		Argv:      append([]string(nil), c.Args...),
		Env:       append([]string(nil), c.Env...),
		Dir:       c.Dir,
		WaitDelay: c.WaitDelay,
	}
	if c.SysProcAttr != nil {
		call.Cred, call.Pgid = c.SysProcAttr.Credential, c.SysProcAttr.Setpgid
	}
	f.calls = append(f.calls, call)
	step := stepOf(c)
	if hook := f.hook[step]; hook != nil {
		return hook(c)
	}
	if out, bad := f.fail[step]; bad {
		return []byte(out), errors.New("exit status 1")
	}
	switch step {
	case "useradd":
		f.set("useradd", true)
	case "install":
		uid, err := strconv.Atoi(c.Args[3])
		require.NoError(f.t, err)
		f.paths[nixRoot] = pathState{Exists: true, UID: uint32(uid), Empty: true}
	case "nix", "direnv":
		f.set(step, true)
	case "conf":
		path := filepath.Join(c.Args[4], "nix.conf")
		f.files[path] += c.Args[5] + "\n"
	}
	return nil, nil
}

func (f *fakeBoot) host() bootHost {
	return bootHost{
		exec: f,
		resolve: func(argv0 string, _ []string, _ string) (string, error) {
			if f.missing[argv0] {
				return "", errors.New("not found")
			}
			return "/fake/bin/" + argv0, nil
		},
		lookup: func() (jobUser, bool) {
			u, ok := f.users[jobAccount]
			return u, ok
		},
		state: func(path string) pathState { return f.paths[path] },
		read: func(path string) ([]byte, error) {
			s, ok := f.files[path]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(s), nil
		},
	}
}

// bootstrapped runs the bootstrap on f, collecting the progress it reports.
func bootstrapped(t *testing.T, f *fakeBoot) (jobUser, []string, error) {
	t.Helper()
	var said []string
	u, err := bootstrapOn(context.Background(), f.host(), func(s string) { said = append(said, s) })
	return u, said, err
}

// envNames is the names of the entries of an environment.
func envNames(env []string) []string {
	var names []string
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		names = append(names, name)
	}
	return names
}

var (
	doingText = map[string]string{
		"useradd": "creating the user loomjob",
		"install": "creating /nix for loomjob",
		"nix":     "installing Nix",
		"conf":    "enabling flakes",
		"direnv":  "installing direnv",
	}
	doneText = map[string]string{
		"useradd": "the user loomjob exists",
		"install": "/nix is owned by loomjob",
		"nix":     "Nix is installed",
		"conf":    "flakes are enabled",
		"direnv":  "direnv is installed",
	}
)

func TestBootstrap_BuildsEverythingOnABareMachine(t *testing.T) {
	t.Setenv("LOOM_WORKER_SECRET", "hunter2")
	f := newFakeBoot(t)

	u, said, err := bootstrapped(t, f)

	require.NoError(t, err)
	assert.Equal(t, fakeUser, u)
	var wantSaid []string
	for _, s := range bootSteps {
		wantSaid = append(wantSaid, doingText[s])
	}
	assert.Equal(t, wantSaid, said)
	require.Len(t, f.calls, 5)
	assert.Equal(t, []string{"useradd", "--create-home", "--user-group", "--shell", "/bin/sh", "loomjob"}, f.calls[0].Argv)
	assert.Equal(t, []string{"install", "-d", "-o", "4242", "-g", "4242", "-m", "0755", "/nix"}, f.calls[1].Argv)
	assert.Equal(t, []string{"sh", "-c", nixInstallScript, "sh", "https://nixos.org/nix/install"}, f.calls[2].Argv)
	assert.Equal(t, []string{"sh", "-c", nixConfScript, "sh", fakeHome + "/.config/nix", "experimental-features = nix-command flakes"}, f.calls[3].Argv)
	assert.Equal(t, []string{"nix", "profile", "install", "nixpkgs#direnv"}, f.calls[4].Argv)
	assert.Contains(t, nixInstallScript, "--no-daemon", "single-user, as the spec says")
	assert.True(t, flakesEnabled(f.files[nixConf]), "the conf the fake holds turns flakes on")

	for i, c := range f.calls {
		assert.NotEmpty(t, c.Env, "call %d: a nil Env is the worker's own environment, with its credential", i)
		for _, e := range c.Env {
			assert.NotContains(t, e, "hunter2", "call %d", i)
		}
		if i < 2 {
			assert.Nil(t, c.Cred, "call %d runs as root", i)
			assert.Equal(t, "/", c.Dir)
			assert.ElementsMatch(t, []string{"PATH", "LANG", "TMPDIR"}, envNames(c.Env))
			continue
		}
		require.NotNil(t, c.Cred, "call %d runs as loomjob", i)
		assert.Equal(t, uint32(fakeUID), c.Cred.Uid)
		assert.Equal(t, uint32(fakeUID), c.Cred.Gid)
		assert.Equal(t, fakeHome, c.Dir)
		assert.ElementsMatch(t, []string{"HOME", "USER", "LOGNAME", "SHELL", "PATH", "LANG", "TMPDIR"}, envNames(c.Env))
		assert.Contains(t, c.Env, "HOME="+fakeHome)
	}
}

func TestBootstrap_SkipsEachStepAlreadyDone(t *testing.T) {
	t.Run("all done", func(t *testing.T) {
		f := doneBoot(t)

		u, said, err := bootstrapped(t, f)

		require.NoError(t, err)
		assert.Equal(t, fakeUser, u)
		assert.Empty(t, f.calls, "nothing is run twice")
		var want []string
		for _, s := range bootSteps {
			want = append(want, doneText[s])
		}
		assert.Equal(t, want, said)
	})
	for _, missing := range bootSteps {
		t.Run("only "+missing+" missing", func(t *testing.T) {
			f := doneBoot(t)
			f.set(missing, false)

			u, said, err := bootstrapped(t, f)

			require.NoError(t, err)
			assert.Equal(t, fakeUser, u)
			require.Len(t, f.calls, 1, "exactly the missing step runs")
			assert.Equal(t, missing, stepOf(&exec.Cmd{Args: f.calls[0].Argv}))
			var want []string
			for _, s := range bootSteps {
				if s == missing {
					want = append(want, doingText[s])
				} else {
					want = append(want, doneText[s])
				}
			}
			assert.Equal(t, want, said)
		})
	}
}

func TestBootstrap_AStepThatFailsIsTheReasonAndStopsTheRest(t *testing.T) {
	f := newFakeBoot(t)
	f.fail["nix"] = "curl: (6) Could not resolve host:\n  nixos.org\n"

	_, said, err := bootstrapped(t, f)

	assert.EqualError(t, err, "bootstrap failed: install Nix: exit status 1: curl: (6) Could not resolve host: nixos.org")
	require.Len(t, f.calls, 3, "the user, /nix and the install that failed; no flakes and no direnv")
	assert.Equal(t, "installing Nix", said[len(said)-1])
}

func TestBootstrap_AToolTheMachineLacksIsNamed(t *testing.T) {
	f := newFakeBoot(t)
	f.missing["useradd"] = true

	_, _, err := bootstrapped(t, f)

	assert.EqualError(t, err, "bootstrap failed: create the user loomjob: useradd is not installed")
	assert.Empty(t, f.calls)
}

func TestBootstrap_AnAccountThatIsStillMissingAfterUseraddIsAFailure(t *testing.T) {
	f := newFakeBoot(t)
	f.hook["useradd"] = func(*exec.Cmd) ([]byte, error) { return nil, nil }

	_, _, err := bootstrapped(t, f)

	assert.EqualError(t, err, "bootstrap failed: create the user loomjob: the account is still missing afterwards")
	assert.Len(t, f.calls, 1)
}

func TestBootstrap_AnAccountWhoseHomeIsMissingOrNotItsOwnIsNamed(t *testing.T) {
	const want = "bootstrap failed: create the user loomjob: loomjob's home /home/loomjob is missing or not its own"
	for _, tc := range []struct {
		name string
		home pathState
	}{
		{"missing", pathState{}},
		{"owned by someone else", pathState{Exists: true, UID: fakeUID + 1, Dir: true}},
		{"a file", pathState{Exists: true, UID: fakeUID}},
	} {
		t.Run("an existing account, home "+tc.name, func(t *testing.T) {
			f := doneBoot(t)
			f.paths[fakeHome] = tc.home

			_, _, err := bootstrapped(t, f)

			assert.EqualError(t, err, want)
			assert.Empty(t, f.calls, "useradd is not run over an account that exists")
		})
	}
	t.Run("an account useradd made without a home", func(t *testing.T) {
		f := newFakeBoot(t)
		f.hook["useradd"] = func(*exec.Cmd) ([]byte, error) {
			f.users[jobAccount] = fakeUser
			return nil, nil
		}

		_, _, err := bootstrapped(t, f)

		assert.EqualError(t, err, want)
		assert.Len(t, f.calls, 1, "nothing runs as an account with no home")
	})
}

func TestBootstrap_AnExistingNixDirectoryOfAnotherOwnerIsNotTaken(t *testing.T) {
	t.Run("not empty", func(t *testing.T) {
		f := doneBoot(t)
		f.paths[nixRoot] = pathState{Exists: true, UID: 0, Empty: false}

		_, _, err := bootstrapped(t, f)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "bootstrap failed: create /nix for loomjob: /nix exists and is not empty")
		assert.Contains(t, err.Error(), "uid 0")
		assert.Empty(t, f.calls, "nothing was taken over")
	})
	t.Run("empty", func(t *testing.T) {
		f := doneBoot(t)
		f.paths[nixRoot] = pathState{Exists: true, UID: 0, Empty: true}

		_, _, err := bootstrapped(t, f)

		require.NoError(t, err)
		require.Len(t, f.calls, 1)
		assert.Equal(t, "install", f.calls[0].Argv[0], "an empty directory is handed over")
	})
}

func TestOutputTail(t *testing.T) {
	assert.Equal(t, "a b c", outputTail([]byte("a\n b\tc \n")))
	assert.Equal(t, "", outputTail(nil))
	long := outputTail([]byte(strings.Repeat("x", 1000) + " end"))
	assert.True(t, strings.HasPrefix(long, "..."))
	assert.True(t, strings.HasSuffix(long, "xxx end"), "it keeps the end, where the reason is")
	assert.LessOrEqual(t, len(long), 303)
}
