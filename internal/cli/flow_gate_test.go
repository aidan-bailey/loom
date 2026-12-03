package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// launchVars are the variables that mark a process loom launched, in
// launchedByLoom's order.
var launchVars = []string{"LOOM_LAUNCH", "LOOM_FLOW_AGENT", "LOOM_FLOW_RUN", "LOOM_JOB", "LOOM_DAEMON_CHILD"}

// clearLaunchVars unsets (empties) the five variables for the test.
func clearLaunchVars(t *testing.T) {
	t.Helper()
	for _, v := range launchVars {
		t.Setenv(v, "")
	}
}

// sentWord is one call of the swapped sendGateWord.
type sentWord struct {
	target gateTarget
	key    string
	answer string
}

// gateEnv is a repository entered with t.Chdir, a daemon Join reaches (counted),
// and the two seams swapped: findGateTarget answers target, sendGateWord
// records its call and answers sendErr.
type gateEnv struct {
	joined  int
	finds   int
	sent    []sentWord
	target  gateTarget
	sendErr error
}

// gateRecord is a pipeline record p at state, plan docs/p.md.
func gateRecord(state string) *flowpipe.Record {
	return &flowpipe.Record{Schema: flowpipe.Schema, ID: "p", State: state, Plan: "docs/p.md", Title: "design"}
}

// gateFixture makes the repository and the seams; the pipeline's record is at
// state. daemon starts a daemon for Join, which the refusals before it must
// not reach.
func gateFixture(t *testing.T, state string, daemon bool) *gateEnv {
	t.Helper()
	clearLaunchVars(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	out, err := exec.Command("git", "init", "-q", dir).CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs"), 0o700))
	t.Chdir(dir)
	env := &gateEnv{target: gateTarget{ID: 4, Title: "design", Sum: core.FlowSummary{Summary: flowview.Summary{Plan: "docs/p.md", Pipeline: gateRecord(state)}}}}
	if daemon {
		serveDaemon(t, "claude")
	}
	origJoin := Join
	Join = func() (*rpc.Client, error) {
		env.joined++
		if origJoin == nil {
			return nil, errors.New("no daemon in this test")
		}
		return origJoin()
	}
	oldFind, oldSend := findGateTarget, sendGateWord
	findGateTarget = func(*client, string, string) (gateTarget, error) {
		env.finds++
		return env.target, nil
	}
	sendGateWord = func(_ *client, t gateTarget, key, answer string) error {
		env.sent = append(env.sent, sentWord{t, key, answer})
		return env.sendErr
	}
	t.Cleanup(func() { Join, findGateTarget, sendGateWord = origJoin, oldFind, oldSend })
	return env
}

// runGate runs `loom flow args…`.
func runGate(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newFlowCmd()
	var out, errOut strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestLaunchedByLoom(t *testing.T) {
	clearLaunchVars(t)
	name, set := launchedByLoom()
	assert.False(t, set)
	assert.Empty(t, name)

	for _, v := range launchVars {
		t.Run(v, func(t *testing.T) {
			clearLaunchVars(t)
			t.Setenv(v, "x")
			name, set := launchedByLoom()
			assert.True(t, set)
			assert.Equal(t, v, name)
		})
	}

	t.Setenv("LOOM_JOB", "7")
	t.Setenv("LOOM_FLOW_AGENT", "dev")
	name, set = launchedByLoom()
	assert.True(t, set)
	assert.Equal(t, "LOOM_FLOW_AGENT", name, "the earlier of the list")
}

func TestFlowGate_RefusedInsideAProcessLoomLaunched(t *testing.T) {
	cmds := [][]string{
		{"approve", "docs/p.md"},
		{"send-back", "docs/p.md", "--note", "Split story 2."},
		{"start", "docs/p.md"},
		{"cancel", "docs/p.md"},
	}
	for _, args := range cmds {
		for _, v := range launchVars {
			t.Run(args[0]+"/"+v, func(t *testing.T) {
				env := gateFixture(t, flowpipe.StateSubmitted, false)
				t.Setenv(v, "1")
				_, err := runGate(t, args...)
				var exit *ExitError
				require.ErrorAs(t, err, &exit)
				assert.Equal(t, 2, exit.Code)
				assert.Equal(t, "loom flow "+args[0]+": refused inside a process loom launched ($"+v+" is set); pass the gate from the board, the TUI, or a shell outside loom", exit.Msg)
				assert.Zero(t, env.joined, "the daemon is not joined")
				assert.Zero(t, env.finds)
				assert.Empty(t, env.sent)
			})
		}
	}

	// The sparing side: with the five unset the same command reaches the daemon.
	for _, args := range cmds {
		t.Run(args[0]+"/outside loom", func(t *testing.T) {
			env := gateFixture(t, flowpipe.StateSubmitted, true)
			_, err := runGate(t, args...)
			require.NoError(t, err)
			assert.Len(t, env.sent, 1)
		})
	}
}

func TestFlowGate_SendsTheRecordsCurrentKeyAndTheWord(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		args  []string
		word  string
		key   string
		out   string
	}{
		{"approve", flowpipe.StateSubmitted, []string{"approve", "docs/p.md"}, "approve", "gate:p:submitted",
			"approved docs/p.md: the session is paused and the draft engine started\n"},
		{"start", flowpipe.StateDrafted, []string{"start", "docs/p.md"}, "start", "gate:p:drafted", "started the run of docs/p.md\n"},
		{"cancel drafting", flowpipe.StateDrafting, []string{"cancel", "docs/p.md"}, "cancel", "gate:p:drafting", "cancelled docs/p.md\n"},
		{"cancel submitted", flowpipe.StateSubmitted, []string{"cancel", "docs/p.md"}, "cancel", "gate:p:submitted", "cancelled docs/p.md\n"},
		{"send-back", flowpipe.StateSubmitted, []string{"send-back", "docs/p.md", "--note", "Split story 2."}, "Split story 2.", "gate:p:submitted",
			"sent docs/p.md back to design: the record is removed\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := gateFixture(t, tc.state, true)
			out, err := runGate(t, tc.args...)
			require.NoError(t, err)
			assert.Equal(t, tc.out, out)
			require.Len(t, env.sent, 1)
			assert.Equal(t, tc.word, env.sent[0].answer)
			assert.Equal(t, core.InstanceID(4), env.sent[0].target.ID)
			assert.Equal(t, "p", env.sent[0].target.Sum.Pipeline.ID)
			assert.Equal(t, tc.key, env.sent[0].key)
		})
	}

	for _, state := range []string{flowpipe.StateEnded, flowpipe.StateCancelled} {
		t.Run("cancel "+state, func(t *testing.T) {
			env := gateFixture(t, state, true)
			out, err := runGate(t, "cancel", "docs/p.md")
			require.NoError(t, err)
			assert.Equal(t, "nothing to cancel: p is "+state+"\n", out)
			assert.Empty(t, env.sent)
		})
	}

	t.Run("a refusal", func(t *testing.T) {
		env := gateFixture(t, flowpipe.StateSubmitted, true)
		env.sendErr = errors.New("answer a flow of design: p's gate is gate:p:drafted, not gate:p:submitted; nothing was done")
		out, err := runGate(t, "approve", "docs/p.md")
		require.EqualError(t, err, "loom flow approve: answer a flow of design: p's gate is gate:p:drafted, not gate:p:submitted; nothing was done")
		var exit *ExitError
		assert.False(t, errors.As(err, &exit), "a plain error: exit 1")
		assert.Empty(t, out, "no success line")
	})
}

func TestGateKeyOf(t *testing.T) {
	for state, want := range map[string]string{
		flowpipe.StateSubmitted: "gate:p:submitted", flowpipe.StateDrafting: "gate:p:drafting",
		flowpipe.StateDrafted: "gate:p:drafted", flowpipe.StateRunning: "gate:p:running",
		flowpipe.StateEnded: "ended:p", flowpipe.StateCancelled: "gate:p:cancelled",
	} {
		assert.Equal(t, want, gateKeyOf(gateRecord(state)), state)
	}
}

// The default sendGateWord asks the daemon for the word and reports its Reply:
// a session the daemon does not serve is refused.
func TestSendGateWord_AsksTheDaemonAndReportsItsRefusal(t *testing.T) {
	clearLaunchVars(t)
	serveDaemon(t, "claude")
	target := gateTarget{ID: 999, Title: "gone", Sum: core.FlowSummary{Summary: flowview.Summary{Pipeline: gateRecord(flowpipe.StateSubmitted)}}}
	err := withDaemon(&cobra.Command{}, func(d *client) error { return sendGateWord(d, target, gateKeyOf(target.Sum.Pipeline), "approve") })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such session")
}

// The default findGateTarget reads the daemon's workspaces and views through
// the real client: a worktree no session holds is refused by name. Its flow
// read (ReadFlows, pickGateFlow's pick over a live flow) is not driven here:
// that needs a started session with a pipeline record, and pickGateFlow is
// tested on its own.
func TestFindGateTarget_RefusesAWorktreeNoSessionHolds(t *testing.T) {
	clearLaunchVars(t)
	serveDaemon(t, "claude")
	top := t.TempDir()
	err := withDaemon(&cobra.Command{}, func(d *client) error {
		_, err := findGateTarget(d, top, "docs/p.md")
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no session of the daemon has "+top+" as its worktree")
}

func TestFlowSendBack_RefusesANoteThatTheDaemonWouldTakeForAWord(t *testing.T) {
	for _, note := range []string{"approve", " Cancel ", "START", "done", "", " \n", strings.Repeat("n", flowpipe.MaxNote+1)} {
		env := gateFixture(t, flowpipe.StateSubmitted, true)
		_, err := runGate(t, "send-back", "docs/p.md", "--note", note)
		var exit *ExitError
		require.ErrorAs(t, err, &exit, "%q", cutNote(note))
		assert.Equal(t, 2, exit.Code)
		assert.True(t, strings.HasPrefix(exit.Msg, "loom flow send-back: "), exit.Msg)
		assert.Empty(t, env.sent)
		assert.Zero(t, env.joined, "the daemon is not joined")
	}
	for _, note := range []string{"approve this later", strings.Repeat("n", flowpipe.MaxNote)} {
		env := gateFixture(t, flowpipe.StateSubmitted, true)
		_, err := runGate(t, "send-back", "docs/p.md", "--note", note)
		require.NoError(t, err)
		require.Len(t, env.sent, 1)
		assert.Equal(t, note, env.sent[0].answer)
	}
}

func cutNote(s string) string {
	if len(s) > 20 {
		return s[:20]
	}
	return s
}

func TestPickGateSession_AndPickGateFlow(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "lnk")
	require.NoError(t, os.Symlink(top, link))
	other := t.TempDir()

	view := func(id core.InstanceID, path string, terminal bool) core.InstanceView {
		return core.InstanceView{ID: id, Title: "s", WorktreePath: path, IsWorkspaceTerminal: terminal}
	}

	got, err := pickGateSession([]core.InstanceView{view(1, other, false), view(2, link, false)}, top)
	require.NoError(t, err)
	assert.Equal(t, core.InstanceID(2), got.ID, "a worktree reached through a symlink matches")

	_, err = pickGateSession([]core.InstanceView{view(3, top, true)}, top)
	require.EqualError(t, err, "no session of the daemon has "+top+" as its worktree", "a workspace terminal is no session")

	_, err = pickGateSession(nil, top)
	require.EqualError(t, err, "no session of the daemon has "+top+" as its worktree")

	_, err = pickGateSession([]core.InstanceView{view(1, top, false), view(2, link, false)}, top)
	require.EqualError(t, err, "several sessions hold "+top+": name one by pausing the others")

	flow := func(plan string, rec *flowpipe.Record) core.FlowSummary {
		return core.FlowSummary{Summary: flowview.Summary{Plan: plan, Pipeline: rec}}
	}
	rec := gateRecord(flowpipe.StateSubmitted)
	live := []core.LiveFlow{
		{Instance: 9, Flow: flow("docs/p.md", rec)},                               // another session's
		{Instance: 2, Flow: flow("docs/q.md", rec)},                               // another plan's
		{Instance: 2, Flow: flow("docs/p.md", nil)},                               // no pipeline
		{Instance: 2, Flow: flow("docs/p.md", gateRecord(flowpipe.StateDrafted))}, // the right one
	}
	sum, err := pickGateFlow(live, 2, "docs/p.md")
	require.NoError(t, err)
	assert.Equal(t, flowpipe.StateDrafted, sum.Pipeline.State)

	_, err = pickGateFlow(live[:3], 2, "docs/p.md")
	require.EqualError(t, err, "docs/p.md has no pipeline in this worktree: loom flow submit docs/p.md starts one")
}
