package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// landGit runs git in dir and returns its output, trimmed.
func landGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// landCommit commits a file called name in dir, one the repository ignores
// too, and returns the new tip.
func landCommit(t *testing.T, dir, name string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("the branch's "+name), 0o644))
	landGit(t, dir, "add", "-f", name)
	landGit(t, dir, "commit", "-q", "--no-verify", "-m", "add "+name)
	return landGit(t, dir, "rev-parse", "HEAD")
}

// landing is a live workspace ws-a with a started session "alpha" whose
// branch holds one commit of its own, tip, seen from outside loom: no
// variable of a launch, and no $TMUX, so what tmux would answer is not asked.
type landing struct {
	d          *testDaemon
	repo, tree string
	tip        string
}

// startLanding builds a landing; edit changes the workspace's config and
// before its repository, both before the daemon boots.
func startLanding(t *testing.T, edit func(*config.Config), before func(repo string)) landing {
	t.Helper()
	clearLaunchVars(t)
	isolateWorkspaces(t)
	agent := fakeAgent(t, "claude.ai")
	ws := liveWorkspace(t, "ws-a", agent, edit)
	if before != nil {
		before(ws.Path)
	}
	d := serveDaemonLive(t, agent)
	enclosedBy(t, "loom_x", nil)
	t.Setenv("TMUX", "")
	_, _, err := runSession(t, "", "new", "alpha", "-w", "ws-a")
	require.NoError(t, err)
	v, ok := d.view(t, "ws-a", "alpha")
	require.True(t, ok)
	return landing{d: d, repo: ws.Path, tree: v.WorktreePath, tip: landCommit(t, v.WorktreePath, "a.txt")}
}

// base is where the repository's branch name is.
func (l landing) base(t *testing.T, name string) string {
	t.Helper()
	return landGit(t, l.repo, "rev-parse", "refs/heads/"+name)
}

// awaitHead waits until the daemon has read alpha's tip into its view.
func (l landing) awaitHead(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		v, _ := l.d.view(t, "ws-a", "alpha")
		return v.Head == l.tip
	}, 10*time.Second, 20*time.Millisecond)
}

// noJoin fails the test when a command joins the daemon, with every sign of
// loom around the process cleared.
func noJoin(t *testing.T) {
	t.Helper()
	clearLaunchVars(t)
	t.Setenv("TMUX", "")
	orig := Join
	t.Cleanup(func() { Join = orig })
	Join = func() (*rpc.Client, error) {
		t.Error("the daemon was joined")
		return nil, errors.New("no daemon here")
	}
}

// enclosedBy puts the process in a tmux session called name, or in one tmux
// can't name (err).
func enclosedBy(t *testing.T, name string, err error) {
	t.Helper()
	t.Setenv("TMUX", "/tmp/tmux-0/test,1,0")
	orig := enclosingSession
	t.Cleanup(func() { enclosingSession = orig })
	enclosingSession = func() (string, error) { return name, err }
}

// daemonIsOlder has OlderDaemon answer older until the test ends.
func daemonIsOlder(t *testing.T, older string) {
	t.Helper()
	orig := OlderDaemon
	t.Cleanup(func() { OlderDaemon = orig })
	OlderDaemon = func(*rpc.Client) string { return older }
}

// requireUsage requires that err is a refusal of the command line, exit 2,
// saying msg.
func requireUsage(t *testing.T, err error, msg string) {
	t.Helper()
	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 2, exit.Code)
	assert.Equal(t, msg, exit.Msg)
}

const (
	someSHA       = "0123456789abcdef0123456789abcdef01234567"
	needsHeadText = `inside loom, land names the commit to land: pass --head with the full SHA you tested (note it when you test; "$(git rev-parse HEAD)" names whatever is newest)`
	nobodyText    = "nobody asked for this landing: loom session land doesn't run in a flow agent, a flow run or a command the daemon runs"
)

func TestSessionLand_MovesTheBaseThenSaysItIsThere(t *testing.T) {
	trunk := "trunk"
	for _, tc := range []struct {
		name   string
		base   string
		edit   func(*config.Config)
		before func(t *testing.T, repo string)
	}{
		{name: "the base is checked out", base: "main"},
		{name: "the base is checked out nowhere", base: "main", before: func(t *testing.T, repo string) { landGit(t, repo, "checkout", "-q", "--detach") }},
		{name: "the base has another name", base: trunk, edit: func(c *config.Config) { c.BaseBranch = trunk },
			before: func(t *testing.T, repo string) { landGit(t, repo, "branch", "-m", "main", trunk) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := startLanding(t, tc.edit, func(repo string) {
				if tc.before != nil {
					tc.before(t, repo)
				}
			})
			require.NotEqual(t, l.tip, l.base(t, tc.base))

			out, errOut, err := runSession(t, "", "land", "alpha", "-w", "ws-a")

			require.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("Landed \"alpha\" on %s at %s in ws-a (nothing was pushed)\n", tc.base, l.tip), out)
			assert.NotContains(t, errOut, "land queue", "the workspace has none")
			assert.Equal(t, l.tip, l.base(t, tc.base))

			out, _, err = runSession(t, "", "land", "alpha", "-w", "ws-a", "--head", l.tip)

			require.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("\"alpha\" is already on %s in ws-a; nothing changed\n", tc.base), out)
			assert.Equal(t, l.tip, l.base(t, tc.base))
		})
	}
}

// Each refusal is the daemon's own reason, exit 1, and leaves the base and
// the owner's files as they were.
func TestSessionLand_ARefusalMovesNothing(t *testing.T) {
	l := startLanding(t, nil, func(repo string) {
		require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("secret.env\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(repo, "secret.env"), []byte("the owner's"), 0o600))
	})
	before := l.base(t, "main")
	refused := func(want string, args ...string) {
		t.Helper()
		out, _, err := runSession(t, "", append([]string{"land", "-w", "ws-a"}, args...)...)
		require.Error(t, err)
		var exit *ExitError
		assert.False(t, errors.As(err, &exit), "exit 1, not a usage error")
		assert.Contains(t, err.Error(), want)
		assert.Empty(t, out)
		assert.Equal(t, before, l.base(t, "main"))
	}

	refused(`ws-a: no session "alph"`, "alph")

	stray := filepath.Join(l.tree, "stray.txt")
	require.NoError(t, os.WriteFile(stray, []byte("x"), 0o644))
	refused("land alpha: the worktree has 1 uncommitted file: commit them first", "alpha")
	require.NoError(t, os.Remove(stray))

	tip := landCommit(t, l.tree, "secret.env")
	refused("land alpha: the branch moved since it was reviewed: its tip is "+tip[:12]+", not "+l.tip[:12], "alpha", "--head", l.tip)

	refused("secret.env", "alpha", "--head", tip)
	b, err := os.ReadFile(filepath.Join(l.repo, "secret.env"))
	require.NoError(t, err)
	assert.Equal(t, "the owner's", string(b))
	assert.NoFileExists(t, filepath.Join(l.repo, "a.txt"))

	before = landCommit(t, l.repo, "theirs.txt")
	refused("land alpha: the branch is behind main: merge main into the session first", "alpha")
}

// Two records share a title, as an older loom could leave them: --id lands
// the one it names.
func TestSessionLand_TheIDPicksAmongSessionsTitledAlike(t *testing.T) {
	clearLaunchVars(t)
	isolateWorkspaces(t)
	agent := fakeAgent(t, "claude.ai")
	ws := liveWorkspace(t, "ws-a", agent, nil)
	base := landGit(t, ws.Path, "rev-parse", "HEAD")
	tree := filepath.Join(t.TempDir(), "twin")
	landGit(t, ws.Path, "worktree", "add", "-q", "-b", "me/twin", tree)
	tip := landCommit(t, tree, "a.txt")
	records := fmt.Sprintf(`{"instances":[`+
		`{"title":"twin","status":3,"program":"true","created_at":"2026-01-01T00:00:00Z","worktree":{"worktree_path":"/tmp/wt-twin"}},`+
		`{"title":"twin","path":%[1]q,"status":3,"program":%[2]q,"branch":"me/twin","created_at":"2026-01-02T00:00:00Z",`+
		`"worktree":{"repo_path":%[1]q,"worktree_path":%[3]q,"session_name":"twin","branch_name":"me/twin","base_commit_sha":%[4]q}}]}`,
		ws.Path, agent, tree, base)
	require.NoError(t, os.WriteFile(filepath.Join(config.WorkspaceConfigDir(&ws), config.StateFileName), []byte(records), 0o644))
	d := serveDaemonLive(t, agent)
	var live, paused core.InstanceID
	for _, v := range d.client.Views(d.workspace(t, "ws-a").ID) {
		switch {
		case v.IsWorkspaceTerminal:
		case v.WorktreePath == tree:
			live = v.ID
		default:
			paused = v.ID
		}
	}
	require.NotZero(t, live)
	require.NotZero(t, paused)
	id := func(i core.InstanceID) string { return strconv.FormatUint(uint64(i), 10) }
	_, _, err := runSession(t, "", "resume", "twin", "-w", "ws-a", "--id", id(live))
	require.NoError(t, err)

	_, _, err = runSession(t, "", "land", "twin", "-w", "ws-a")
	require.ErrorContains(t, err, `2 sessions are titled "twin"`)
	_, _, err = runSession(t, "", "land", "twin", "-w", "ws-a", "--id", id(paused))
	require.ErrorContains(t, err, "the session is not running (Paused)")
	assert.Equal(t, base, landGit(t, ws.Path, "rev-parse", "main"))

	out, _, err := runSession(t, "", "land", "twin", "-w", "ws-a", "--id", id(live))
	require.NoError(t, err)
	assert.Contains(t, out, `Landed "twin" on main at `+tip)
	assert.Equal(t, tip, landGit(t, ws.Path, "rev-parse", "main"))
}

// insides are the ways a process is inside loom.
var insides = []struct {
	name string
	set  func(t *testing.T)
}{
	{"a launch", func(t *testing.T) { t.Setenv(claudemod.EnvLaunch, "l1") }},
	{"a job", func(t *testing.T) { t.Setenv("LOOM_JOB", "7") }},
	{"a loom_ tmux session", func(t *testing.T) { enclosedBy(t, "loom_x", nil) }},
	{"a claudesquad_ tmux session", func(t *testing.T) { enclosedBy(t, "claudesquad_x", nil) }},
	{"a tmux that doesn't answer", func(t *testing.T) { enclosedBy(t, "mine", errors.New("timed out")) }},
	{"a tmux that names no session", func(t *testing.T) { enclosedBy(t, "", nil) }},
}

func TestSessionLand_InsideLoomItMustNameTheCommit(t *testing.T) {
	for _, in := range insides {
		t.Run(in.name, func(t *testing.T) {
			noJoin(t)
			in.set(t)
			_, _, err := runSession(t, "", "land", "alpha", "-w", "ws-a")
			requireUsage(t, err, needsHeadText)
		})
	}
}

// The other side: inside loom a named commit lands, and the owner's own tmux
// session, or none, needs none named (none is
// TestSessionLand_MovesTheBaseThenSaysItIsThere).
func TestSessionLand_WhatInsideLoomLetsThrough(t *testing.T) {
	l := startLanding(t, nil, nil)
	for _, in := range insides {
		t.Run(in.name, func(t *testing.T) {
			in.set(t)
			tip := landCommit(t, l.tree, "more-"+strings.ReplaceAll(in.name, " ", "-"))
			_, _, err := runSession(t, "", "land", "alpha", "-w", "ws-a", "--head", tip)
			require.NoError(t, err)
			assert.Equal(t, tip, l.base(t, "main"))
		})
	}
	t.Run("the owner's tmux session", func(t *testing.T) {
		enclosedBy(t, "mine", nil)
		tip := landCommit(t, l.tree, "mine")
		_, _, err := runSession(t, "", "land", "alpha", "-w", "ws-a")
		require.NoError(t, err)
		assert.Equal(t, tip, l.base(t, "main"))
	})
}

func TestSessionLand_TheHeadIsAFullSHA(t *testing.T) {
	for _, head := range []string{"abc123", "", "HEAD", strings.ToUpper(someSHA)} {
		for _, inside := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q inside=%t", head, inside), func(t *testing.T) {
				noJoin(t)
				if inside {
					t.Setenv(claudemod.EnvLaunch, "l1")
				}
				_, _, err := runSession(t, "", "land", "alpha", "-w", "ws-a", "--head", head)
				requireUsage(t, err, fmt.Sprintf("--head takes a full commit SHA, not %q", head))
			})
		}
	}
}

func TestSessionLand_IsRefusedWhereNobodyAsked(t *testing.T) {
	for _, name := range []string{"LOOM_FLOW_AGENT", "LOOM_FLOW_RUN", config.EnvDaemonChild} {
		for _, args := range [][]string{nil, {"--head", someSHA}, {"--head", "abc123"}} {
			t.Run(name+" "+strings.Join(args, " "), func(t *testing.T) {
				noJoin(t)
				t.Setenv(name, "1")
				_, _, err := runSession(t, "", append([]string{"land", "alpha", "-w", "ws-a"}, args...)...)
				requireUsage(t, err, nobodyText)
			})
		}
	}
}

const olderText = "the loom daemon is 0.13.0, older than this loom (0.14.0)"

// What a daemon from before this hello field overwrites is the owner's: here
// it is asked for nothing, with a head to compare or without, whatever its
// views carry.
func TestSessionLand_ADaemonThatOverwritesIgnoredFilesIsSentNothing(t *testing.T) {
	l := startLanding(t, nil, nil)
	l.awaitHead(t)
	before := l.base(t, "main")
	keeps := Join
	l.d.saysNothingOfWork(t)
	const does = ": its landing overwrites ignored files of yours at paths the branch tracks, and it may ignore --head. " +
		"Nothing was sent: restart the daemon from outside loom, then land"

	for _, older := range []struct{ describes, want string }{
		{olderText, olderText + does},
		{"", "the loom daemon is older than this loom" + does},
	} {
		daemonIsOlder(t, older.describes)
		for _, args := range [][]string{nil, {"--head", l.tip}} {
			out, _, err := runSession(t, "", append([]string{"land", "alpha", "-w", "ws-a"}, args...)...)
			require.EqualError(t, err, older.want)
			var exit *ExitError
			assert.False(t, errors.As(err, &exit), "exit 1")
			assert.Empty(t, out)
		}
	}
	OlderDaemon = nil
	_, _, err := runSession(t, "", "land", "alpha", "-w", "ws-a")
	require.EqualError(t, err, "the loom daemon is older than this loom"+does, "no describer set")
	// A landing that was sent would still be under way.
	assert.Never(t, func() bool { return l.base(t, "main") != before }, time.Second, 50*time.Millisecond)

	// The other side: an older build whose hello says so lands.
	Join = keeps
	daemonIsOlder(t, olderText)
	_, _, err = runSession(t, "", "land", "alpha", "-w", "ws-a", "--head", l.tip)
	require.NoError(t, err)
	assert.Equal(t, l.tip, l.base(t, "main"))
}

func TestSessionList_JSONNamesTheCommitToLand(t *testing.T) {
	l := startLanding(t, nil, nil)
	l.awaitHead(t)

	out, _, err := runSession(t, "", "list", "-w", "ws-a", "--json")

	require.NoError(t, err)
	var rows []sessionJSON
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, l.tip, rows[0].Head)
}

func TestSessionLand_AnInterruptEndsTheWaitNotTheLanding(t *testing.T) {
	dir := t.TempDir()
	began, done := filepath.Join(dir, "began"), filepath.Join(dir, "done")
	l := startLanding(t, nil, func(repo string) {
		hook := fmt.Sprintf("#!/bin/sh\ntouch '%s'\nsleep 2\ntouch '%s'\n", began, done)
		require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "hooks", "post-merge"), []byte(hook), 0o755))
	})
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil && !exists(began) {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()

	cmd := newSessionCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"land", "alpha", "-w", "ws-a", "--head", l.tip})
	err := cmd.ExecuteContext(ctx)

	require.EqualError(t, err, "stopped waiting: the landing was sent and may still move the workspace's base branch")
	var exit *ExitError
	assert.False(t, errors.As(err, &exit), "exit 1")
	assert.Empty(t, out.String())
	assert.False(t, exists(done), "the wait ended before the hook did")
	require.Eventually(t, func() bool { return exists(done) }, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, l.tip, l.base(t, "main"))
	v, _ := l.d.view(t, "ws-a", "alpha")
	assert.Equal(t, session.Running, v.Status)
}

// An interrupt from before the request, while the daemon starts, sends none.
func TestSessionLand_AnInterruptBeforeTheRequestSendsNothing(t *testing.T) {
	l := startLanding(t, nil, nil)
	before := l.base(t, "main")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cmd := newSessionCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"land", "alpha", "-w", "ws-a", "--head", l.tip})
	err := cmd.ExecuteContext(ctx)

	require.EqualError(t, err, "interrupted: nothing was sent, so nothing landed")
	assert.Empty(t, out.String())
	// A landing that was sent would still be under way.
	assert.Never(t, func() bool { return l.base(t, "main") != before }, time.Second, 50*time.Millisecond)
}

// With the land queue on, local commits origin lacks hold the owner's
// checkout back, so a landing that made some says so.
func TestSessionLand_ALandQueueIsMentionedWhenTheBaseMoved(t *testing.T) {
	on := true
	startLanding(t, func(c *config.Config) { c.LandQueue = &on }, nil)
	const note = "note: this workspace has a land queue, so main here now holds commits origin lacks, until they reach it\n"

	out, errOut, err := runSession(t, "", "land", "alpha", "-w", "ws-a")
	require.NoError(t, err)
	assert.Contains(t, errOut, note)
	assert.NotContains(t, out, "note:")

	_, errOut, err = runSession(t, "", "land", "alpha", "-w", "ws-a")
	require.NoError(t, err)
	assert.NotContains(t, errOut, "note:", "it was already there")
}
