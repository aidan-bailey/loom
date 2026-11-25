package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/app"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/cli"
	"github.com/aidan-bailey/loom/internal/daemon"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeDaemons is a daemonLink over scripted daemons: each dial reaches the
// current one, whose hello is builds[0] and whose pid is fakePID plus the
// stops so far, until a stop replaces it with the next. It records the
// dials and their spawn flags, the stops, and the pids the stops named.
type fakeDaemons struct {
	t       *testing.T
	builds  []rpc.Hello
	dials   int
	spawns  []bool
	stops   int
	stopped []int
	clients []*rpc.Client
	// guarded lists the tmux servers mayReplace was asked about.
	guarded []string
	stderr  bytes.Buffer
}

// fakePID is the first scripted daemon's pid.
const fakePID = 4000

func (f *fakeDaemons) link(own rpc.Hello, refusal error) daemonLink {
	return daemonLink{
		own: own,
		dial: func(spawn bool) (*rpc.Client, rpc.Hello, int, error) {
			f.dials++
			f.spawns = append(f.spawns, spawn)
			c, _, stop, err := rpc.InProcessForTest(core.NewForTest(core.Options{}))
			require.NoError(f.t, err)
			f.t.Cleanup(stop)
			f.clients = append(f.clients, c)
			return c, f.builds[0], fakePID + f.stops, nil
		},
		stop: func(pid int) error {
			f.stops++
			f.stopped = append(f.stopped, pid)
			f.builds = f.builds[1:]
			return nil
		},
		mayReplace: func(daemonTmux string) error {
			f.guarded = append(f.guarded, daemonTmux)
			return refusal
		},
		say: sayTo(&f.stderr),
	}
}

// TestJoin_TheNewerSideWins: the same build is used as it is; a newer
// daemon is refused (this loom must be upgraded); an older one is stopped
// and replaced with this build, but never from inside a loom session, where
// a loom under development would replace the user's daemon.
func TestJoin_TheNewerSideWins(t *testing.T) {
	ours := rpc.Hello{Exe: "ours", Version: "0.13.0", Build: "v0.13.0 abc", Tmux: "/srv/ours.sock"}
	older := rpc.Hello{Exe: "older", Version: "0.12.0", Build: "v0.12.0 def", Tmux: "/srv/older.sock"}
	newer := rpc.Hello{Exe: "newer", Version: "0.14.0", Build: "v0.14.0 123"}

	t.Run("the same build", func(t *testing.T) {
		f := &fakeDaemons{t: t, builds: []rpc.Hello{ours}}
		c, err := f.link(ours, nil).join(true)
		require.NoError(t, err)
		assert.Same(t, f.clients[0], c)
		assert.Zero(t, f.stops)
		assert.Empty(t, f.stderr.String())
	})

	t.Run("an older daemon is replaced", func(t *testing.T) {
		f := &fakeDaemons{t: t, builds: []rpc.Hello{older, ours}}
		link := f.link(ours, nil)
		stop := link.stop
		link.stop = func(pid int) error {
			assert.Equal(t, "loom: replacing the loom daemon (0.12.0 (v0.12.0 def)) with this build…\n", f.stderr.String(),
				"said before the stop, which can take a while")
			return stop(pid)
		}
		c, err := link.join(true)
		require.NoError(t, err)
		assert.Equal(t, 1, f.stops)
		assert.Equal(t, []int{fakePID}, f.stopped, "stopped the daemon it dialed and compared, by its pid")
		assert.Equal(t, 2, f.dials, "dialed again: Connect starts this build")
		assert.Same(t, f.clients[1], c)
		assert.Error(t, f.clients[0].FlushForTest(), "the old daemon's client was closed")
		assert.Equal(t, []string{"/srv/older.sock"}, f.guarded, "asked about the old daemon's tmux server")
	})

	t.Run("a newer daemon is refused", func(t *testing.T) {
		f := &fakeDaemons{t: t, builds: []rpc.Hello{newer}}
		_, err := f.link(ours, nil).join(true)
		require.Error(t, err)
		assert.Equal(t, "the loom daemon is 0.14.0 (v0.14.0 123), newer than this loom (0.13.0 (v0.13.0 abc)): upgrade loom, or run `loom serve stop`", err.Error())
		assert.Zero(t, f.stops)
	})

	t.Run("inside loom, a subcommand uses an older daemon as it is", func(t *testing.T) {
		t.Cleanup(func() { tmux.UseServer("") })
		f := &fakeDaemons{t: t, builds: []rpc.Hello{older, ours}}
		refusal := errors.New("this loom runs in loom's tmux session loom_agent, on the daemon's tmux server")
		link := f.link(ours, refusal)
		link.useOlder = true
		c, err := link.join(true)
		require.NoError(t, err, "a rebuild must not stop every session's commands")
		assert.Same(t, f.clients[0], c, "the older daemon's client")
		require.NoError(t, c.FlushForTest(), "still open")
		assert.Zero(t, f.stops, "the user's daemon is never stopped")
		assert.Equal(t, 1, f.dials)
		assert.Equal(t, "loom: using the loom daemon as it is (0.12.0 (v0.12.0 def), older than this loom, 0.13.0 (v0.13.0 abc)): "+
			"a loom inside loom never replaces it; it upgrades when restarted from outside loom\n", f.stderr.String())
		args := tmux.Command(context.Background(), "list-sessions").Args
		assert.Equal(t, []string{"tmux", "-u", "-S", "/srv/older.sock", "list-sessions"}, args, "pinned to the daemon's server")
	})

	t.Run("inside loom, the TUI refuses an older daemon", func(t *testing.T) {
		f := &fakeDaemons{t: t, builds: []rpc.Hello{older, ours}}
		refusal := errors.New("this loom runs in loom's tmux session loom_agent, on the daemon's tmux server")
		_, err := f.link(ours, refusal).join(true)
		require.Error(t, err)
		assert.ErrorIs(t, err, refusal)
		assert.Equal(t, "the loom daemon is 0.12.0 (v0.12.0 def), older than this loom (0.13.0 (v0.13.0 abc)), and "+
			"this loom runs in loom's tmux session loom_agent, on the daemon's tmux server: a loom inside loom never "+
			"replaces the daemon; run the new loom outside loom, or stop the daemon deliberately first (`loom serve stop`)", err.Error())
		assert.Zero(t, f.stops, "the user's daemon is never stopped")
		assert.Error(t, f.clients[0].FlushForTest(), "its client was closed")
		assert.Empty(t, f.stderr.String(), "nothing used, nothing replaced")
	})

	t.Run("inside loom, an older daemon of another protocol is refused", func(t *testing.T) {
		refusal := errors.New("this loom runs in loom's tmux session loom_agent, on the daemon's tmux server")
		var stderr bytes.Buffer
		link := daemonLink{
			own: ours,
			dial: func(bool) (*rpc.Client, rpc.Hello, int, error) {
				peer := older
				peer.Protocol = rpc.Protocol - 1
				return nil, older, fakePID, &rpc.MismatchError{Peer: &peer}
			},
			stop:       func(int) error { t.Error("stopped the user's daemon"); return nil },
			mayReplace: func(string) error { return refusal },
			say:        sayTo(&stderr),
			useOlder:   true,
		}
		_, err := link.join(true)
		require.Error(t, err)
		assert.ErrorIs(t, err, refusal)
		assert.Equal(t, "the loom daemon is 0.12.0 (v0.12.0 def), older than this loom (0.13.0 (v0.13.0 abc)) and speaks another protocol, and "+
			"this loom runs in loom's tmux session loom_agent, on the daemon's tmux server: a loom inside loom never "+
			"replaces the daemon; run the new loom outside loom, or stop the daemon deliberately first (`loom serve stop`)", err.Error())
		assert.NotContains(t, err.Error(), tmux.EnvTmuxSocket, "another tmux server changes nothing")
		assert.Empty(t, stderr.String(), "nothing used, nothing replaced")
	})

	t.Run("a daemon that stays older after its replacement", func(t *testing.T) {
		f := &fakeDaemons{t: t, builds: []rpc.Hello{older, older}}
		_, err := f.link(ours, nil).join(true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "even after replacing it")
		assert.Equal(t, 1, f.stops, "replaced once, not in a loop")
	})
}

// TestOlderDaemon: a daemon older than this loom is described, so a method
// only this build knows explains its failure; the same build and a newer
// one are not.
func TestOlderDaemon(t *testing.T) {
	for _, tc := range []struct {
		name  string
		peer  func(rpc.Hello) rpc.Hello
		older bool
	}{
		{"the same build", func(h rpc.Hello) rpc.Hello { return h }, false},
		{"an older release", func(h rpc.Hello) rpc.Hello { h.Exe, h.Version = "older", "0.0.1"; return h }, true},
		{"a newer release", func(h rpc.Hello) rpc.Hello { h.Exe, h.Version = "newer", "999.0.0"; return h }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := olderThanSelf(tc.peer(rpc.Self()))
			if !tc.older {
				assert.Empty(t, got)
				return
			}
			assert.Contains(t, got, "the loom daemon is 0.0.1")
			assert.Contains(t, got, ", older than this loom (")
		})
	}
}

// TestJoin_AnotherProtocol: a daemon of another protocol can't be talked
// to, but its hello still tells its build: an older one is replaced, and
// one from before servers said hello first counts as older.
func TestJoin_AnotherProtocol(t *testing.T) {
	ours := rpc.Hello{Protocol: rpc.Protocol, Exe: "ours", Version: "0.13.0"}
	for _, tc := range []struct {
		name string
		peer *rpc.Hello
	}{
		{"an older daemon", &rpc.Hello{Protocol: rpc.Protocol - 1, Exe: "older", Version: "0.12.0"}},
		{"a daemon that sent no hello", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dials, stops := 0, 0
			var replacement *rpc.Client
			link := daemonLink{
				own: ours,
				dial: func(bool) (*rpc.Client, rpc.Hello, int, error) {
					dials++
					if stops == 0 {
						var peer rpc.Hello
						if tc.peer != nil {
							peer = *tc.peer
						}
						return nil, peer, fakePID, &rpc.MismatchError{Peer: tc.peer}
					}
					c, _, stop, err := rpc.InProcessForTest(core.NewForTest(core.Options{}))
					require.NoError(t, err)
					t.Cleanup(stop)
					replacement = c
					return c, ours, fakePID + 1, nil
				},
				stop: func(pid int) error {
					assert.Equal(t, fakePID, pid, "the daemon of another protocol it dialed")
					stops++
					return nil
				},
				mayReplace: func(string) error { return nil },
				say:        func(string) {},
			}
			c, err := link.join(true)
			require.NoError(t, err)
			assert.Same(t, replacement, c)
			assert.Equal(t, 1, stops)
		})
	}

	t.Run("any other dial error is the join's", func(t *testing.T) {
		boom := errors.New("the loom daemon did not start")
		link := daemonLink{
			own:        ours,
			dial:       func(bool) (*rpc.Client, rpc.Hello, int, error) { return nil, rpc.Hello{}, 0, boom },
			stop:       func(int) error { t.Error("stopped"); return nil },
			mayReplace: func(string) error { return nil },
			say:        func(string) {},
		}
		_, err := link.join(true)
		assert.ErrorIs(t, err, boom)
	})
}

// TestJoin_PinsTheDaemonsTmuxServer: once joined, every tmux command this
// process runs goes to the daemon's server, whatever its environment
// says: the daemon's sessions are there.
func TestJoin_PinsTheDaemonsTmuxServer(t *testing.T) {
	t.Setenv(tmux.EnvTmuxSocket, "elsewhere")
	t.Cleanup(func() { tmux.UseServer("") })
	ours := rpc.Hello{Exe: "ours", Version: "0.13.0", Tmux: "/srv/daemon.sock"}
	f := &fakeDaemons{t: t, builds: []rpc.Hello{ours}}
	_, err := f.link(ours, nil).join(true)
	require.NoError(t, err)
	args := tmux.Command(context.Background(), "list-sessions").Args
	assert.True(t, slices.Equal([]string{"tmux", "-u", "-S", "/srv/daemon.sock", "list-sessions"}, args), "got %q", args)
}

// TestReplaceGuard: a loom inside loom never replaces the daemon its
// session runs on, whatever server its own environment names; a sandbox
// replaces its own daemon, on the sandbox's server.
func TestReplaceGuard(t *testing.T) {
	const (
		users   = "/tmp/tmux-1000/default"
		sandbox = "/tmp/tmux-1000/loomdev-demo"
	)
	// A socket reached through a symlinked directory: tmux resolves its
	// socket dir, a daemon may not have.
	real := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(real, "default"), nil, 0o600))
	link := filepath.Join(t.TempDir(), "tmp")
	require.NoError(t, os.Symlink(real, link))

	inSession := func(name string) func() (string, error) {
		return func() (string, error) { return name, nil }
	}
	noAnswer := func() (string, error) { return "", errors.New("tmux display-message: timed out") }
	for _, tc := range []struct {
		name       string
		env        map[string]string
		enclosing  func() (string, error)
		daemonTmux string
		refuses    string
	}{
		{name: "outside tmux", daemonTmux: users,
			enclosing: func() (string, error) { t.Error("asked for no session"); return "", nil }},
		{name: "started by the daemon, outside tmux", env: map[string]string{config.EnvDaemonChild: "1"},
			enclosing: func() (string, error) { t.Error("asked for no session"); return "", nil }, daemonTmux: users,
			refuses: "this loom was started by the daemon"},
		{name: "in an agent's pane, on the daemon's server", env: map[string]string{"TMUX": users + ",1234,0"},
			enclosing: inSession("loom_agent"), daemonTmux: users,
			refuses: "this loom runs in loom's tmux session loom_agent, on the daemon's tmux server"},
		{name: "in an agent's pane, another tmux server named", env: map[string]string{"TMUX": users + ",1234,0", tmux.EnvTmuxSocket: "x"},
			enclosing: inSession("loom_agent"), daemonTmux: users,
			refuses: "this loom runs in loom's tmux session loom_agent, on the daemon's tmux server"},
		{name: "in an agent's pane, another global dir named", env: map[string]string{"TMUX": users + ",1234,0", config.EnvGlobalDir: "/elsewhere"},
			enclosing: inSession("loom_agent"), daemonTmux: users,
			refuses: "this loom runs in loom's tmux session loom_agent, on the daemon's tmux server"},
		{name: "in a claude-squad session", env: map[string]string{"TMUX": users + ",1234,0"},
			enclosing: inSession("claudesquad_agent"), daemonTmux: users,
			refuses: "this loom runs in loom's tmux session claudesquad_agent, on the daemon's tmux server"},
		{name: "the daemon's server spelled otherwise", env: map[string]string{"TMUX": "/tmp//tmux-1000/./default,1234,0"},
			enclosing: inSession("loom_agent"), daemonTmux: users,
			refuses: "on the daemon's tmux server"},
		{name: "the daemon's server through a symlink", env: map[string]string{"TMUX": filepath.Join(real, "default") + ",1234,0"},
			enclosing: inSession("loom_agent"), daemonTmux: filepath.Join(link, "default"),
			refuses: "on the daemon's tmux server"},
		{name: "a session it can't name, on the daemon's server", env: map[string]string{"TMUX": users + ",1234,0"},
			enclosing: noAnswer, daemonTmux: users,
			refuses: "this loom runs inside tmux on the daemon's tmux server, in a session it could not name (tmux display-message: timed out)"},
		{name: "a session of the user's own, on the daemon's server", env: map[string]string{"TMUX": users + ",1234,0"},
			enclosing: inSession("work"), daemonTmux: users},
		{name: "a sandbox: its daemon on its own server", env: map[string]string{"TMUX": users + ",1234,0", tmux.EnvTmuxSocket: "loomdev-demo", config.EnvGlobalDir: "/sandbox/global"},
			enclosing: inSession("loom_agent"), daemonTmux: sandbox},
		{name: "a daemon that named no server", env: map[string]string{"TMUX": users + ",1234,0"},
			enclosing: inSession("loom_agent"),
			refuses:   "this loom runs in loom's tmux session loom_agent, and the daemon did not name its tmux server"},
		{name: "a sandbox's daemon that named no server", env: map[string]string{"TMUX": users + ",1234,0", config.EnvGlobalDir: "/sandbox/global"},
			enclosing: inSession("loom_agent")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			err := replaceGuard(getenv, tc.enclosing, tc.daemonTmux)
			if tc.refuses == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.refuses)
		})
	}
}

// TestHandshake_IsBounded: a daemon that accepts the connection but never
// says hello fails the handshake when its bound passes, rather than hang
// loom; once the client is up, the bound is lifted, or it would end the
// connection.
func TestHandshake_IsBounded(t *testing.T) {
	t.Run("a daemon that never answers", func(t *testing.T) {
		ours, theirs := net.Pipe()
		t.Cleanup(func() { theirs.Close() })
		go func() { _, _ = io.Copy(io.Discard, theirs) }() // reads the hello, answers nothing
		done := make(chan error, 1)
		go func() {
			_, err := handshake(ours, 50*time.Millisecond, "")
			done <- err
		}()
		select {
		case err := <-done:
			assert.Error(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("the handshake outlived its bound")
		}
	})

	t.Run("a daemon that answers", func(t *testing.T) {
		loop := core.StartForTest(core.NewForTest(core.Options{}))
		srv := rpc.NewServer(loop)
		t.Cleanup(func() { srv.Close(); loop.Stop() })
		ours, theirs := net.Pipe()
		srv.Serve(theirs)
		c, err := handshake(ours, 50*time.Millisecond, "")
		require.NoError(t, err)
		t.Cleanup(func() { c.Close() })
		time.Sleep(200 * time.Millisecond)
		assert.NoError(t, c.FlushForTest(), "the connection outlives the handshake's bound")
	})
}

// TestJoin_SpawnFlag: the first dial starts a daemon only when the caller
// lets it (a TUI waiting after a graceful stop does not); the dial after
// stopping an older daemon always does, since this build must start its
// replacement.
func TestJoin_SpawnFlag(t *testing.T) {
	ours := rpc.Hello{Exe: "ours", Version: "0.13.0"}
	older := rpc.Hello{Exe: "older", Version: "0.12.0"}
	for _, spawn := range []bool{true, false} {
		t.Run(fmt.Sprintf("spawn=%v, the same build", spawn), func(t *testing.T) {
			f := &fakeDaemons{t: t, builds: []rpc.Hello{ours}}
			_, err := f.link(ours, nil).join(spawn)
			require.NoError(t, err)
			assert.Equal(t, []bool{spawn}, f.spawns)
		})
		t.Run(fmt.Sprintf("spawn=%v, an older daemon replaced", spawn), func(t *testing.T) {
			f := &fakeDaemons{t: t, builds: []rpc.Hello{older, ours}}
			_, err := f.link(ours, nil).join(spawn)
			require.NoError(t, err)
			assert.Equal(t, []bool{spawn, true}, f.spawns, "the replacement is started by this build")
		})
	}
}

// TestJoin_ANewerDaemonIsNewerDaemonError: a newer daemon's refusal keeps
// its message, and matches app.ErrDaemonNewer, which makes a rejoining TUI
// exit; main reads its build back (errors.As) to say who replaced it.
func TestJoin_ANewerDaemonIsNewerDaemonError(t *testing.T) {
	ours := rpc.Hello{Exe: "ours", Version: "0.13.0", Build: "v0.13.0 abc"}
	newer := rpc.Hello{Exe: "newer", Version: "0.14.0", Build: "v0.14.0 123"}
	f := &fakeDaemons{t: t, builds: []rpc.Hello{newer}}
	_, err := f.link(ours, nil).join(false)
	require.Error(t, err)
	assert.ErrorIs(t, err, app.ErrDaemonNewer)
	assert.Equal(t, "the loom daemon is 0.14.0 (v0.14.0 123), newer than this loom (0.13.0 (v0.13.0 abc)): upgrade loom, or run `loom serve stop`", err.Error())
	var nd *newerDaemonError
	require.ErrorAs(t, err, &nd)
	assert.Equal(t, newer, nd.peer)

	t.Run("a subcommand reads the daemon's build from it", func(t *testing.T) {
		var refusal cli.NewerDaemon
		require.ErrorAs(t, err, &refusal, "internal/cli's rejoin re-executes the daemon's build from it")
		peer, name := refusal.NewerDaemon()
		assert.Equal(t, newer, peer)
		assert.Equal(t, "0.14.0 (v0.14.0 123)", name)
	})

	t.Run("a rejoin passes it on", func(t *testing.T) {
		f := &fakeDaemons{t: t, builds: []rpc.Hello{newer}}
		_, err := rejoinWith(f.link(ours, nil), false)
		assert.ErrorIs(t, err, app.ErrDaemonNewer)
	})
}

// TestJoin_ANewerDaemonSaysWhatSetsItApart pins the 2026-11-01 log: a
// daemon newer only by its protocol was refused with "the loom daemon is
// 0.14.0 ((devel)), newer than this loom (0.14.0 ((devel)))", two names
// that read as one build. The message now names the fields the comparison
// decided on, and no longer doubles the parentheses of Go's "(devel)".
func TestJoin_ANewerDaemonSaysWhatSetsItApart(t *testing.T) {
	ours := rpc.Hello{Exe: "ours", Version: "0.14.0", Build: "(devel)", Protocol: 7}
	newer := rpc.Hello{Exe: "newer", Version: "0.14.0", Build: "(devel)", Protocol: 8}
	f := &fakeDaemons{t: t, builds: []rpc.Hello{newer}}

	_, err := f.link(ours, nil).join(false)

	require.Error(t, err)
	assert.ErrorIs(t, err, app.ErrDaemonNewer)
	assert.Equal(t, "the loom daemon is 0.14.0 (devel) [protocol 8], newer than this loom (0.14.0 (devel) [protocol 7]): upgrade loom, or run `loom serve stop`", err.Error())
}

// TestDescribeBuilds: builds that read differently keep their plain names;
// ones that read alike gain what differs, in the order CompareBuilds
// decides it.
func TestDescribeBuilds(t *testing.T) {
	base := rpc.Hello{Version: "0.14.0", Build: "(devel)", Protocol: 7}
	cases := []struct {
		name         string
		a, b         rpc.Hello
		wantA, wantB string
	}{
		{"different releases", rpc.Hello{Version: "0.13.0", Build: "v0.13.0 abc"}, rpc.Hello{Version: "0.14.0", Build: "v0.14.0 123"}, "0.13.0 (v0.13.0 abc)", "0.14.0 (v0.14.0 123)"},
		{"protocol", base, rpc.Hello{Version: "0.14.0", Build: "(devel)", Protocol: 8}, "0.14.0 (devel) [protocol 7]", "0.14.0 (devel) [protocol 8]"},
		{"commit time", rpc.Hello{Version: "0.14.0", Build: "(devel)", Time: "2026-11-01T10:00:00Z"}, rpc.Hello{Version: "0.14.0", Build: "(devel)"}, "0.14.0 (devel) [commit 2026-11-01T10:00:00Z]", "0.14.0 (devel) [no commit time]"},
		{"modified tree", rpc.Hello{Version: "0.14.0", Build: "(devel)", Modified: true}, rpc.Hello{Version: "0.14.0", Build: "(devel)"}, "0.14.0 (devel) [modified]", "0.14.0 (devel) [clean]"},
		{"executable time", rpc.Hello{Version: "0.14.0", Build: "(devel)", ExeTime: "2026-11-01T10:00:00Z"}, rpc.Hello{Version: "0.14.0", Build: "(devel)", ExeTime: "2026-11-02T10:00:00Z"}, "0.14.0 (devel) [built 2026-11-01T10:00:00Z]", "0.14.0 (devel) [built 2026-11-02T10:00:00Z]"},
		{"nothing differs", base, base, "0.14.0 (devel)", "0.14.0 (devel)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotA, gotB := describeBuilds(c.a, c.b)
			assert.Equal(t, c.wantA, gotA)
			assert.Equal(t, c.wantB, gotB)
		})
	}
}

// TestRejoin_IsQuiet: a rejoin runs under the TUI, which holds the screen,
// so it writes nothing to stderr: its dial says nothing while it waits for
// a daemon still starting, and a replacement is announced to say (the
// banner) instead.
func TestRejoin_IsQuiet(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	globalDir := os.Getenv(config.EnvGlobalDir)

	t.Run("its dial says nothing while it waits", func(t *testing.T) {
		// A daemon that took the lock and has not yet said where it
		// listens: the dial polls it until its bound passes, well past the
		// moment a startup join would say it waits.
		holdLock(t, daemon.Record{PID: os.Getpid(), Build: "booting"})
		var err error
		out := captureStderr(t, func() {
			_, _, _, err = tuiLink(globalDir, true, func(string) {}).dial(false)
		})
		require.Error(t, err)
		assert.Empty(t, out)
	})

	t.Run("say hears the replacement", func(t *testing.T) {
		ours := rpc.Hello{Exe: "ours", Version: "0.13.0"}
		older := rpc.Hello{Exe: "older", Version: "0.12.0", Build: "v0.12.0 def"}
		f := &fakeDaemons{t: t, builds: []rpc.Hello{older, ours}}
		var heard []string
		link := tuiLink(globalDir, true, func(s string) { heard = append(heard, s) })
		fake := f.link(ours, nil)
		link.own, link.dial, link.stop, link.mayReplace = fake.own, fake.dial, fake.stop, fake.mayReplace
		var err error
		out := captureStderr(t, func() { _, err = rejoinWith(link, false) })
		require.NoError(t, err)
		assert.Equal(t, []string{"replacing the loom daemon (0.12.0 (v0.12.0 def)) with this build…"}, heard)
		assert.Empty(t, out)
		assert.Empty(t, f.stderr.String())
	})
}

// captureStderr runs f with os.Stderr a pipe, and returns what f wrote to
// it.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	f()
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(out)
}

// TestDaemonLinks_NameTheirRole: a CLI command dials the daemon as one
// (rpc.RoleCLI), so the daemon sends it none of another client's request's
// notices; the TUI's join and rejoin name no role, an ordinary client. A
// fake daemon reads the hello and hangs up, so each dial fails after its
// hello went out, and none spawns a daemon.
func TestDaemonLinks_NameTheirRole(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	globalDir := os.Getenv(config.EnvGlobalDir)
	// A short path: a socket's is capped at 108 bytes.
	sockDir, err := os.MkdirTemp("", "lr")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "d.sock")
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	roles := make(chan string, 1)
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			var f rpc.Frame
			if json.NewDecoder(nc).Decode(&f) == nil && f.Hello != nil {
				roles <- f.Hello.Role
			}
			nc.Close()
		}
	}()
	holdLock(t, daemon.Record{PID: os.Getpid(), Socket: sock, Build: "fake"})

	for _, tc := range []struct {
		name string
		link daemonLink
		role string
	}{
		{"a CLI command", cliLink(globalDir), rpc.RoleCLI},
		{"the TUI's join", tuiLink(globalDir, false, func(string) {}), ""},
		{"the TUI's rejoin", tuiLink(globalDir, true, func(string) {}), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := tc.link.dial(false)
			require.Error(t, err, "the fake daemon answers no hello")
			select {
			case got := <-roles:
				assert.Equal(t, tc.role, got)
			case <-time.After(5 * time.Second):
				t.Fatal("no hello reached the daemon")
			}
		})
	}
}
