package core

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withMod has a daemon serve the mod for the test: Claude launches can have
// one (modLaunch).
func withMod(t *testing.T) {
	t.Helper()
	session.SetModSocket("/tmp/loom-test.mod.sock")
	t.Cleanup(func() { session.SetModSocket("") })
}

// adoptLaunch delivers a scan naming launch with its SessionStart at started,
// as a restored instance adopts its launch (startedInst's mock tmux prepares
// no hooks folder); a zero started is a launch whose hooks never report one.
// No session ID: a conversation change would save.
func adoptLaunch(t *testing.T, m *Model, inst *session.Instance, launch string, started time.Time) {
	t.Helper()
	var events []hooks.Event
	if !started.IsZero() {
		events = []hooks.Event{{Name: hooks.EventSessionStart, Source: "startup", At: started}}
	}
	m.Deliver(hookScanResults{results: []hookScanResult{{instance: inst, result: session.HookScanResult{
		LaunchID: launch, Replayed: true, Events: events,
	}}}})
	got, hooked := inst.HookLaunch()
	require.True(t, hooked)
	require.Equal(t, launch, got)
}

// modInst is a started Claude instance m holds, on launch L1, which reported
// its SessionStart just now.
func modInst(t *testing.T, m *Model, title string) *session.Instance {
	t.Helper()
	inst := activeInst(t, m, title)
	adoptLaunch(t, m, inst, "L1", time.Now())
	m.Drain()
	return inst
}

// relaunchableInst is a started Claude instance m holds, on a mock tmux
// session, whose Restart relaunches it with a new hooks launch
// (prepareHooks: it has a config dir). It is a workspace terminal, the one
// kind Restart serves, so the relaunch touches no worktree.
func relaunchableInst(t *testing.T, m *Model, title string) *session.Instance {
	t.Helper()
	return relaunchableInstIn(t, m, title, t.TempDir())
}

// relaunchableInstIn is relaunchableInst with configDir as its config dir:
// "" gives its launches no hooks, so no mod.
func relaunchableInstIn(t *testing.T, m *Model, title, configDir string) *session.Instance {
	t.Helper()
	inst, err := session.NewInstance(session.InstanceOptions{
		Title: title, Path: t.TempDir(), Program: "claude", ConfigDir: configDir, IsWorkspaceTerminal: true,
	})
	require.NoError(t, err)
	created := false
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			s := cmd.String()
			if strings.Contains(s, "has-session") && !created {
				return fmt.Errorf("session does not exist")
			}
			switch {
			case strings.Contains(s, "new-session"):
				created = true
			case strings.Contains(s, "kill-session"):
				created = false
			}
			return nil
		},
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return []byte(""), nil },
	}
	inst.SetTmuxSessionForTest(tmux.NewSessionWithDeps(title, "claude", runningPtyFactory{t: t, cmdExec: cmdExec}, cmdExec))
	require.NoError(t, inst.Start(true))
	hold(m, inst)
	return inst
}

func cliMessage(req ReqID, text string, wait bool) *modMessage {
	return &modMessage{text: text, display: text, origin: OriginCLI, req: req, wait: wait, queued: time.Now()}
}

// noticeFor is the Notice in events naming req, if any.
func noticeFor(events []Event, req ReqID) (Notice, bool) {
	for _, ev := range events {
		if n, ok := ev.(Notice); ok && n.Req == req {
			return n, true
		}
	}
	return Notice{}, false
}

// answers are the Answered events in out, in order.
func answers(out Out) []Answered {
	var as []Answered
	for _, ev := range out.Events {
		if a, ok := ev.(Answered); ok {
			as = append(as, a)
		}
	}
	return as
}

func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestMod_AMessageWaitsForItsModAndRepliesWhenQueued(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")

	m.enqueue(inst, cliMessage(5, "hello", false))
	assert.Empty(t, replies(m.Drain()), "no reply until the mod has queued it")

	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.modTick(time.Now()) // a tick between the hello and the first poll: the hello counts as heard
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: msgs[0].ID, Text: "hello"}, msgs[0])

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: msgs[0].ID}}, replies(m.Drain()))

	again, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Empty(t, again, "a queued message leaves the inbox")
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	assert.Empty(t, replies(m.Drain()), "a repeated report replies nothing more")
}

func TestMod_WaitHearsTheTurnsAnswer(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.enqueue(inst, cliMessage(5, "hello", true))
	msgs, _, _ := m.ModInbox("L1", "")
	id := msgs[0].ID

	require.NoError(t, m.ModEvents("L1", []ModEvent{
		{Kind: "queued", ID: id},
		{Kind: "started", ID: id, TurnID: "t1"},
		{Kind: "complete", ID: id, TurnID: "t1", Text: "hi back", Reason: "answer"},
	}))

	out := m.Drain()
	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: id}}, replies(out))
	assert.Contains(t, out.Events, Answered{Req: 5, ID: m.idOf(inst), Text: "hi back", Reason: "answer"})
}

// Claude merges the messages queued during one turn into the next turn, so
// the mod reports one turn for several messages: each waiter hears it.
func TestMod_MessagesMergedIntoOneTurnEachHearItsAnswer(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.enqueue(inst, cliMessage(5, "first", true))
	m.enqueue(inst, cliMessage(6, "second", true))
	msgs, _, _ := m.ModInbox("L1", "")
	require.Len(t, msgs, 2)
	a, b := msgs[0].ID, msgs[1].ID

	require.NoError(t, m.ModEvents("L1", []ModEvent{
		{Kind: "queued", ID: a},
		{Kind: "queued", ID: b},
		{Kind: "started", ID: a, TurnID: "t1"},
		{Kind: "started", ID: b, TurnID: "t1"},
	}))
	assert.Len(t, replies(m.Drain()), 2)
	require.NoError(t, m.ModEvents("L1", []ModEvent{
		{Kind: "complete", ID: a, TurnID: "t1", Text: "both done", Reason: "answer"},
		{Kind: "complete", ID: b, TurnID: "t1", Text: "both done", Reason: "answer"},
	}))

	id := m.idOf(inst)
	assert.Equal(t, []Answered{
		{Req: 5, ID: id, Text: "both done", Reason: "answer"},
		{Req: 6, ID: id, Text: "both done", Reason: "answer"},
	}, answers(m.Drain()))
}

func TestMod_AnUnknownLaunchIsRefused(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	modInst(t, m, "x")

	assert.ErrorIs(t, m.ModHello("L9", ModHello{}), ErrModUnknownLaunch)
	_, _, err := m.ModInbox("L9", "")
	assert.ErrorIs(t, err, ErrModUnknownLaunch)
	assert.ErrorIs(t, m.ModEvents("", nil), ErrModUnknownLaunch)
}

// A newer poll, and a new message, end a held poll (its channel closes).
func TestMod_APollIsWokenByAMessageAndSupersededByAPoll(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")

	_, first, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	_, second, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.True(t, closed(first), "a newer poll supersedes the held one")
	assert.False(t, closed(second))

	m.enqueue(inst, cliMessage(5, "hello", false))
	assert.True(t, closed(second), "a message wakes the held poll")
}

// Both sides of the grace: a pending launch inside it keeps its messages;
// past it, with no hello, a CLI message is refused and a script's is pasted.
func TestMod_PastTheGraceAModlessLaunchFallsBack(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	started := time.Now().Add(-time.Minute)
	adoptLaunch(t, m, inst, "L1", started)
	m.Drain()
	m.enqueue(inst, cliMessage(5, "from the cli", false))
	m.enqueue(inst, &modMessage{text: "from a script", asUser: true, origin: OriginScript, req: 6})

	m.modTick(started.Add(modGrace - time.Second))
	out := m.Drain()
	assert.Empty(t, replies(out), "inside the grace the launch is still pending")
	assert.Empty(t, out.Jobs)

	m.modTick(started.Add(modGrace))
	out = m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1, "the CLI message is refused at once; the script's is pasted by a job")
	assert.Equal(t, ReqID(5), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "launched before this daemon started and its loom mod has not said hello")
	require.Len(t, out.Jobs, 1, "the script's paste")
	assert.Empty(t, m.mods[inst].outbox) // read, not polled: a poll would prove a mod

	m.enqueue(inst, cliMessage(7, "later", false))
	rs = replies(m.Drain())
	require.Len(t, rs, 1, "an absent launch no mod has polled refuses a CLI message at once")
	assert.Equal(t, ReqID(7), rs[0].Req)
}

// A link judged silent while its mod still polls (the loop stalled past
// ModPollTimeout, say) is live again at its next poll: the mod says hello
// only after a failed call, so a hello alone would never revive it.
func TestMod_APollRevivesASilentLink(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.modTick(time.Now().Add(ModPollTimeout))
	m.enqueue(inst, cliMessage(5, "refused", false))
	require.Len(t, replies(m.Drain()), 1, "fixture: judged silent, absent")

	_, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	m.enqueue(inst, cliMessage(6, "delivered", false))

	assert.Empty(t, replies(m.Drain()), "live again: the message waits for the mod")
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "delivered", msgs[0].Text)
}

// The grace runs from when the daemon began serving the mod at the earliest
// (ModsServing, after its boot): a restarted daemon re-reads an old
// SessionStart, and a mod reconnects only once the socket listens, on its
// own backoff.
func TestMod_TheGraceRunsFromWhenTheDaemonServesTheMod(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	adoptLaunch(t, m, inst, "L1", time.Now().Add(-time.Hour))
	m.modsSince = time.Now().Add(-time.Minute) // booted a while before it listened
	m.enqueue(inst, cliMessage(5, "hello", false))
	m.Drain()
	serving := time.Now()

	m.ModsServing()

	m.modTick(serving.Add(modGrace - time.Second))
	assert.Empty(t, replies(m.Drain()), "inside the grace from the listen")
	m.modTick(time.Now().Add(modGrace))
	assert.Len(t, replies(m.Drain()), 1)
}

// A late hello brings an absent launch back: after a daemon restart the mod
// can reconnect after the grace. (A launch has a link only once a message or
// its mod names it, so the tick judges the grace after the first message.)
func TestMod_ALateHelloMakesTheLaunchLive(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	adoptLaunch(t, m, inst, "L1", time.Now().Add(-time.Minute))
	m.enqueue(inst, cliMessage(5, "refused", false))
	m.modTick(time.Now())
	require.Len(t, replies(m.Drain()), 1, "past the grace with no hello: absent")

	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.enqueue(inst, cliMessage(6, "delivered", false))
	assert.Empty(t, replies(m.Drain()), "live again: it waits for the mod")
	msgs, _, _ := m.ModInbox("L1", "")
	require.Len(t, msgs, 1)
	assert.Equal(t, "delivered", msgs[0].Text)
}

// A launch that can't have a mod is absent from the start: here no daemon
// serves the mod.
func TestMod_ALaunchWithoutAModIsAbsentAtOnce(t *testing.T) {
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	adoptLaunch(t, m, inst, "L1", time.Now())
	m.Drain()

	m.enqueue(inst, cliMessage(5, "hello", false))

	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assert.ErrorContains(t, rs[0].Err, "this loom daemon serves no loom mod")
}

// A restored instance before its first scan has launch "": pending, and the
// scan's launch is the same process, not a relaunch.
func TestMod_ARestoredLaunchIsAdoptedInPlace(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	m.enqueue(inst, cliMessage(5, "hello", false))
	assert.Empty(t, replies(m.Drain()), "pending until the scan names the launch")

	adoptLaunch(t, m, inst, "L1", time.Now())
	m.modTick(time.Now())
	assert.Empty(t, replies(m.Drain()), "the same launch: the message still waits")
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
}

// A restored launch no scan adopts has no hooks, so it never reports a
// SessionStart: its grace runs from the boot, and then it falls back.
func TestMod_AnUnadoptedRestoredLaunchsGraceRunsFromTheBoot(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	launch, _ := inst.HookLaunch()
	require.Empty(t, launch, "fixture: restored, never adopted")
	m.modsSince = time.Now()
	m.enqueue(inst, cliMessage(5, "from the cli", false))
	m.enqueue(inst, &modMessage{text: "from a script", origin: OriginScript, req: 6})

	m.modTick(m.modsSince.Add(modGrace - time.Second))
	out := m.Drain()
	assert.Empty(t, replies(out), "inside the grace it may still be adopted")
	assert.Empty(t, out.Jobs)

	m.modTick(m.modsSince.Add(modGrace))
	out = m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1, "the CLI message is refused; the script's is pasted by a job")
	assert.Equal(t, ReqID(5), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "launched before this daemon started and its loom mod has not said hello")
	assert.Len(t, out.Jobs, 1, "the script's paste")
}

// An adopted launch's grace runs from its own SessionStart when that is
// later than the boot: a launch made long after the boot gets its grace.
func TestMod_AnAdoptedLaunchsGraceRunsFromItsSessionStart(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	m.modsSince = time.Now().Add(-time.Hour)
	started := time.Now()
	adoptLaunch(t, m, inst, "L1", started)
	m.Drain()
	m.enqueue(inst, cliMessage(5, "hello", false))

	m.modTick(started.Add(modGrace - time.Second))
	assert.Empty(t, replies(m.Drain()), "inside its grace it waits for its mod")
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Len(t, msgs, 1)
}

// A restored launch of another program can't have the mod: absent at once,
// not pending until a grace.
func TestMod_ARestoredNonClaudeLaunchIsAbsentAtOnce(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := startedInst(t, "x", "aider")
	hold(m, inst)
	launch, _ := inst.HookLaunch()
	require.Empty(t, launch, "fixture: restored, never adopted")

	m.enqueue(inst, cliMessage(5, "hello", false))

	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assert.ErrorContains(t, rs[0].Err, "it runs aider, not Claude")
}

// A live mod that stops polling (its socket removed, its module unloaded,
// Claude's hooks worker gone) turns absent after ModPollTimeout: a message
// it never took falls back, one it took is never pasted (it may have reached
// Claude), and a turn's waiter hears the turn will not end. A hello brings
// it back.
func TestMod_ALiveModThatStopsPollingTurnsAbsent(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.mods[inst].heard = time.Now().Add(-time.Hour) // greeted long ago; only its polls keep it live
	m.enqueue(inst, cliMessage(5, "queued, waiting", true))
	m.enqueue(inst, &modMessage{text: "taken, never reported", origin: OriginScript, req: 6})
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	polled := time.Now()
	require.Len(t, msgs, 2)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	m.enqueue(inst, &modMessage{text: "never taken", origin: OriginScript, req: 7})
	m.enqueue(inst, cliMessage(8, "never taken either", false))
	m.Drain()

	m.modTick(polled.Add(ModPollTimeout - time.Second))
	out := m.Drain()
	assert.Empty(t, out.Events, "a mod that polled recently stays live")
	assert.Empty(t, out.Jobs)

	held := m.mods[inst].wake
	m.modTick(time.Now().Add(ModPollTimeout))
	out = m.Drain()
	rs := replies(out)
	require.Len(t, rs, 2)
	assert.Equal(t, ReqID(6), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "may or may not have reached Claude", "a message the mod took is never pasted")
	assert.Equal(t, ReqID(8), rs[1].Req)
	assert.ErrorContains(t, rs[1].Err, "the loom mod stopped answering")
	assert.Len(t, out.Jobs, 1, "the message the mod never took is pasted")
	n, ok := noticeFor(out.Events, 5)
	require.True(t, ok, "the waiter hears its turn will not end")
	assert.ErrorContains(t, n.Err, "the loom mod stopped answering before its turn ended")
	assert.True(t, closed(held), "a held poll ends")

	m.enqueue(inst, cliMessage(9, "refused", false))
	require.Len(t, replies(m.Drain()), 1, "absent: a CLI message is refused at once")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.enqueue(inst, cliMessage(10, "delivered", false))
	assert.Empty(t, replies(m.Drain()), "live again after a hello")
}

// A relaunch ends the old launch's link: what it held is refused or told its
// turn will not end, and the new launch starts pending, served under its own
// ID.
func TestMod_ARelaunchEndsTheOldLaunchsLink(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := relaunchableInst(t, m, "x")
	adoptLaunch(t, m, inst, "L1", time.Now())
	m.Drain()
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.enqueue(inst, cliMessage(5, "never queued", false))
	m.enqueue(inst, cliMessage(6, "queued, waiting", true))
	msgs, _, _ := m.ModInbox("L1", "")
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[1].ID}}))
	m.Drain()

	require.NoError(t, inst.Restart())
	next, hooked := inst.HookLaunch()
	require.True(t, hooked, "fixture: the relaunch prepared hooks")
	require.NotEqual(t, "L1", next)
	m.modTick(time.Now())

	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(5), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "the session relaunched before the message reached it")
	n, ok := noticeFor(out.Events, 6)
	require.True(t, ok)
	assert.ErrorContains(t, n.Err, "the session relaunched before its turn ended")

	m.enqueue(inst, cliMessage(7, "to the new launch", false))
	assert.Empty(t, replies(m.Drain()), "the new launch is pending")
	_, _, err := m.ModInbox("L1", "")
	assert.ErrorIs(t, err, ErrModUnknownLaunch, "the old launch is gone")
	got, _, err := m.ModInbox(next, "")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "to the new launch", got[0].Text)
}

func TestMod_AStoppedSessionRefusesWhatItHeld(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.enqueue(inst, cliMessage(5, "never queued", false))
	m.enqueue(inst, cliMessage(6, "queued, waiting", true))
	msgs, wake, _ := m.ModInbox("L1", "")
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[1].ID}}))
	m.Drain()

	require.NoError(t, inst.TransitionTo(session.Paused))
	m.modTick(time.Now())

	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(5), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "stopped before the message reached it")
	n, ok := noticeFor(out.Events, 6)
	require.True(t, ok, "the waiter hears its turn will not end")
	assert.ErrorContains(t, n.Err, "stopped before its turn ended")
	assert.True(t, closed(wake), "a held poll ends")
}

// A message the mod could not submit falls back as a modless launch's does;
// one Claude dropped after it was queued is reported to the waiter.
func TestMod_FailedMessages(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.enqueue(inst, cliMessage(5, "refused by claude", false))
	m.enqueue(inst, cliMessage(6, "dropped later", true))
	msgs, _, _ := m.ModInbox("L1", "")
	m.Drain()

	require.NoError(t, m.ModEvents("L1", []ModEvent{
		{Kind: "failed", ID: msgs[0].ID, Error: "no"},
		{Kind: "queued", ID: msgs[1].ID},
		{Kind: "failed", ID: msgs[1].ID, Error: "dropped: a Stop stands"},
	}))

	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 2)
	assert.Equal(t, ReqID(5), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "could not submit it: no")
	assert.Equal(t, Reply{Req: 6, ID: m.idOf(inst), Message: msgs[1].ID}, rs[1])
	n, ok := noticeFor(out.Events, 6)
	require.True(t, ok)
	assert.ErrorContains(t, n.Err, "dropped: a Stop stands")
}

// A mod's report wakes the client, which must drain the Reply it produced.
func TestLoop_AModReportWakesTheClient(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.enqueue(inst, cliMessage(5, "hello", false))
	m.Drain()
	l := StartForTest(m)
	t.Cleanup(l.Stop)
	msgs, _, err := l.ModInbox("L1", "")
	require.NoError(t, err)
	for len(l.Wakes()) > 0 {
		<-l.Wakes()
	}

	require.NoError(t, l.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))

	select {
	case <-l.Wakes():
	case <-time.After(5 * time.Second):
		t.Fatal("no wake after a mod's report")
	}
	assert.Len(t, replies(Out{Events: l.Sync()}), 1)
}

// A mod's call that queued no event wakes no client: polls come every few
// seconds per session, and a wake has the server diff every view.
func TestLoop_AnIdleModCallWakesNoClient(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	modInst(t, m, "x")
	l := StartForTest(m)
	t.Cleanup(l.Stop)
	for len(l.Wakes()) > 0 {
		<-l.Wakes()
	}

	require.NoError(t, l.ModHello("L1", ModHello{Mod: 1}))
	_, _, err := l.ModInbox("L1", "")
	require.NoError(t, err)
	require.NoError(t, l.ModEvents("L1", []ModEvent{{Kind: "started", ID: "m1", TurnID: "t1"}}))

	assert.Empty(t, l.Wakes(), "no wake waits")
}

func TestSend_AFramedCLIMessage(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")

	m.Send(m.idOf(inst), Message{Text: "status?", From: "po", Origin: OriginCLI}, 5)

	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "From po:\n\nstatus?", msgs[0].Text)
	assert.False(t, msgs[0].AsUser, "framed: the model knows it isn't the person")
}

// A CLI message from a launch the model serves is signed by the model with
// the sending session's title and workspace, whatever its From says; a
// workspace's main session signs as main; outside a served launch the
// sender's From stands.
func TestSend_ACLIMessageFromASessionIsSignedByTheModel(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	sender := activeInst(t, m, "beta")
	adoptLaunch(t, m, sender, "L2", time.Now())
	m.Drain()
	ws := m.holding(sender).Label()

	for _, tc := range []struct {
		name, launch, from, want string
		main                     bool
	}{
		{"a session", "L2", "alpha", "From beta (workspace " + ws + "):\n\nhi", false},
		{"a main session", "L2", "", "From main (workspace " + ws + "):\n\nhi", true},
		{"no launch", "", "po", "From po:\n\nhi", false},
		{"a launch no session holds", "gone", "po", "From po:\n\nhi", false},
	} {
		sender.IsWorkspaceTerminal = tc.main
		m.Send(m.idOf(inst), Message{Text: "hi", From: tc.from, Launch: tc.launch, Origin: OriginCLI}, 5)
		msgs, _, err := m.ModInbox("L1", "")
		require.NoError(t, err, tc.name)
		require.NotEmpty(t, msgs, tc.name)
		assert.Equal(t, tc.want, msgs[len(msgs)-1].Text, tc.name)
	}
}

// A slash command a session sends is not signed, so it isn't refused as
// one with a --from.
func TestSend_ASlashCommandFromASessionIsNotSigned(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Commands: []ModCommand{{Name: "compact", Source: "builtin"}}}))
	sender := activeInst(t, m, "beta")
	adoptLaunch(t, m, sender, "L2", time.Now())
	m.Drain()

	m.Send(m.idOf(inst), Message{Text: "/compact", Launch: "L2", Origin: OriginCLI}, 5)

	for _, r := range replies(m.Drain()) {
		assert.NoError(t, r.Err)
	}
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "compact", msgs[0].Command)
}

func TestSend_AScriptMessageIsThePersonsOwn(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")

	m.Send(m.idOf(inst), Message{Text: "go on", From: "ignored", Origin: OriginScript}, 5)

	msgs, _, _ := m.ModInbox("L1", "")
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: msgs[0].ID, Text: "go on", AsUser: true}, msgs[0])
}

func TestSend_RefusesTheDaemonsOwnOrigin(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	for _, o := range []Origin{OriginFirstPrompt, "", "other"} {
		m.Send(m.idOf(inst), Message{Text: "hi", Origin: o}, 5)
		rs := replies(m.Drain())
		require.Len(t, rs, 1, o)
		assert.ErrorIs(t, rs[0].Err, ErrRefused, o)
	}
	assert.Empty(t, m.mods, "nothing reaches the mod")
}

// Send with Wait hears the turn's end through the model's link, as a CLI's
// --wait does; a script's send never waits.
func TestSend_WaitHearsTheAnswer(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.Send(m.idOf(inst), Message{Text: "status?", Wait: true, Origin: OriginCLI}, 5)
	msgs, _, _ := m.ModInbox("L1", "")
	require.Len(t, msgs, 1)

	require.NoError(t, m.ModEvents("L1", []ModEvent{
		{Kind: "queued", ID: msgs[0].ID},
		{Kind: "complete", ID: msgs[0].ID, TurnID: "t1", Text: "fine", Reason: "answer"},
	}))

	out := m.Drain()
	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: msgs[0].ID}}, replies(out))
	assert.Equal(t, []Answered{{Req: 5, ID: m.idOf(inst), Text: "fine", Reason: "answer"}}, answers(out))
}

// The N flow's first prompt goes through the mod when the launch can have
// one, and the start's Started (carrying the Create's request) waits for it.
func TestDeliverStart_AFirstPromptGoesThroughTheMod(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := startedInst(t, "x", "claude")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	adoptLaunch(t, m, inst, "L1", time.Now())
	m.Drain()
	inst.SetPrompt("do the thing")

	m.Deliver(caused{req: 7, result: StartResult{Instance: inst, Owner: ws}})

	out := m.Drain()
	assert.Empty(t, inst.Prompt())
	for _, ev := range out.Events {
		_, isStarted := ev.(Started)
		assert.False(t, isStarted, "no Started until the mod has queued the prompt")
	}
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: msgs[0].ID, Text: "do the thing", AsUser: true}, msgs[0])

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	assert.Equal(t, []Event{Started{Req: 7, ID: m.idOf(inst), Title: "x", Owner: m.wsIDOf(ws), OwnerLabel: "a"}}, m.Drain().Events)
}

// Without a mod the first prompt is pasted by a job, as before.
func TestDeliverStart_AFirstPromptWithoutAModIsPasted(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := newInst(t, "x")
	inst.SetPrompt("do the thing")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	m.Deliver(StartResult{Instance: inst, Owner: ws})

	assert.Len(t, m.Drain().Jobs, 1, "the paste")
	assert.Empty(t, m.mods, "no link for a launch that can't have a mod")
}

// startedOf are the Started events in out naming req.
func startedOf(out Out, req ReqID) []Started {
	var ss []Started
	for _, ev := range out.Events {
		if s, ok := ev.(Started); ok && s.Req == req {
			ss = append(ss, s)
		}
	}
	return ss
}

// At a daemon stop the mod server has closed, so the links settle at once
// (ModsStop): a first prompt or a script's message the mod never took is
// pasted by a job, which the stop's quiesce waits for; one it took may have
// reached Claude, so a first prompt only finishes its start; a CLI message
// is refused; a turn's waiter hears it will not end. A start landing later
// in the stop pastes its prompt too.
func TestModsStop_SettlesWhatTheModsHeld(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := startedInst(t, "x", "claude")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	adoptLaunch(t, m, inst, "L1", time.Now())
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.enqueue(inst, &modMessage{text: "taken", asUser: true, origin: OriginFirstPrompt, cause: 7, owner: ws})
	m.enqueue(inst, cliMessage(5, "queued, waiting", true))
	msgs, _, _ := m.ModInbox("L1", "")
	require.Len(t, msgs, 2)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[1].ID}}))
	m.enqueue(inst, &modMessage{text: "never taken", asUser: true, origin: OriginFirstPrompt, cause: 8, owner: ws})
	m.enqueue(inst, &modMessage{text: "a script's", asUser: true, origin: OriginScript, req: 6})
	m.enqueue(inst, cliMessage(9, "a CLI's", false))
	m.Drain()

	m.ModsStop()

	out := m.Drain()
	assert.Len(t, startedOf(out, 7), 1, "the taken first prompt finishes its start, unpasted")
	assert.Empty(t, startedOf(out, 8), "the untaken one's Started follows its paste")
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(9), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "the loom daemon stopped")
	n, ok := noticeFor(out.Events, 5)
	require.True(t, ok, "the waiter hears its turn will not end")
	assert.ErrorContains(t, n.Err, "the loom daemon stopped")
	require.Len(t, out.Jobs, 2, "the untaken first prompt's paste and the script's")

	after := run(m, out)
	assert.Len(t, startedOf(after, 8), 1, "the paste finishes the start")
	assert.Equal(t, []Reply{{Req: 6, ID: m.idOf(inst)}}, replies(after), "the script's paste answers it")

	late := startedInst(t, "y", "claude")
	ws.add(late)
	adoptLaunch(t, m, late, "L2", time.Now())
	m.Drain()
	late.SetPrompt("a late start's")
	m.Deliver(caused{req: 10, result: StartResult{Instance: late, Owner: ws}})
	assert.Len(t, startedOf(run(m, m.Drain()), 10), 1, "a start landing after the stop pastes its prompt, and its paste finishes it")
	assert.Empty(t, m.mods[late].outbox, "nothing waits for a mod")

	_, _, err := m.ModInbox("L1", "") // a poll that crossed the server's close
	require.NoError(t, err)
	m.enqueue(inst, cliMessage(11, "after the stop", false))
	rs = replies(m.Drain())
	require.Len(t, rs, 1, "a poll revives no link once the daemon stops")
	assert.Equal(t, ReqID(11), rs[0].Req)

	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1})) // a hello that crossed it
	m.enqueue(inst, cliMessage(12, "after the stop", false))
	rs = replies(m.Drain())
	require.Len(t, rs, 1, "nor does a hello")
	assert.Equal(t, ReqID(12), rs[0].Req)
}

// A hooked launch that never reports its SessionStart (hooks turned off in
// Claude's settings, a trust prompt left to the person) is still starting
// only up to modStartCap from its link's creation: then it falls back, so a
// first prompt is pasted and its start finishes, and a CLI message is
// refused.
func TestMod_ALaunchThatNeverReportsItsStartFallsBackAfterTheCap(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := startedInst(t, "x", "claude")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	adoptLaunch(t, m, inst, "L1", time.Time{})
	m.Drain()
	inst.SetPrompt("do the thing")
	before := time.Now()
	m.Deliver(caused{req: 7, result: StartResult{Instance: inst, Owner: ws}})
	m.enqueue(inst, cliMessage(5, "from the cli", false))
	m.Drain()

	m.modTick(before.Add(modStartCap - time.Second))
	out := m.Drain()
	assert.Empty(t, replies(out), "inside the cap it is still starting")
	assert.Empty(t, startedOf(out, 7))
	assert.Empty(t, out.Jobs)

	m.modTick(time.Now().Add(modStartCap))
	out = m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1, "the CLI message is refused")
	assert.Equal(t, ReqID(5), rs[0].Req)
	assert.ErrorContains(t, rs[0].Err, "launched before this daemon started and its loom mod has not said hello")
	assert.Len(t, startedOf(run(m, out), 7), 1, "the first prompt is pasted, and its paste finishes the start")
}

// A CLI message reaches only Claude: another program is refused by name. A
// script's message to it is pasted, as SendPrompt does.
func TestSend_ACLIMessageToAnotherProgramIsRefusedByName(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := startedInst(t, "x", "aider --model sonnet")
	hold(m, inst)

	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginCLI}, 5)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assert.ErrorContains(t, rs[0].Err, "send to x: it runs aider, not Claude: loom session send reaches only Claude")
	assert.ErrorIs(t, rs[0].Err, ErrRefused)

	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginScript}, 6)
	out := m.Drain()
	assert.Empty(t, replies(out))
	assert.Len(t, out.Jobs, 1, "the script's paste")
}

// An empty CLI message is refused. A script's empty send_prompt pastes,
// pressing Enter, as it did before the mod: the Lua API keeps it, and the mod
// never sees it.
func TestSend_AnEmptyMessage(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	for _, text := range []string{"", " \n\t"} {
		m.Send(m.idOf(inst), Message{Text: text, Origin: OriginCLI}, 5)
		rs := replies(m.Drain())
		require.Len(t, rs, 1, "%q", text)
		assert.ErrorContains(t, rs[0].Err, "send to x: the message is empty")
		assert.ErrorIs(t, rs[0].Err, ErrRefused)

		m.Send(m.idOf(inst), Message{Text: text, Origin: OriginScript}, 6)
		out := m.Drain()
		assert.Empty(t, replies(out), "a script's is no refusal")
		require.Len(t, out.Jobs, 1, "its paste")
		assert.Equal(t, []Reply{{Req: 6, ID: m.idOf(inst)}}, replies(run(m, out)), "the paste answers it")
	}
	assert.Empty(t, m.mods, "nothing reaches the mod")
}

// A first prompt's start finishes once: a queued report that comes late,
// after the prompt fell back (the grace, the mod's silence) or after its link
// ended, starts nothing again.
func TestMod_AFirstPromptsLateQueuedStartsNothingTwice(t *testing.T) {
	start := func(t *testing.T, sessionStart time.Time) (*Model, *session.Instance, string) {
		t.Helper()
		withMod(t)
		m := NewForTest(Options{})
		ws := storedWorkspace(t, "a")
		inst := startedInst(t, "x", "claude")
		ws.add(inst)
		m.SetWorkspacesForTest(ws)
		adoptLaunch(t, m, inst, "L1", sessionStart)
		inst.SetPrompt("do the thing")
		m.Deliver(caused{req: 7, result: StartResult{Instance: inst, Owner: ws}})
		m.Drain()
		require.Len(t, m.mods[inst].outbox, 1)
		return m, inst, m.mods[inst].outbox[0].id
	}
	// settle runs what the model produced, its jobs too, and counts the
	// Started naming the Create.
	settle := func(m *Model) int {
		out := m.Drain()
		return len(startedOf(out, 7)) + len(startedOf(run(m, out), 7))
	}
	lateQueued := func(t *testing.T, m *Model, id string) {
		t.Helper()
		_ = m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: id}})
	}

	t.Run("after the grace", func(t *testing.T) {
		m, _, id := start(t, time.Now().Add(-time.Minute))
		m.modTick(time.Now())
		require.Equal(t, 1, settle(m), "fixture: its paste started it")
		lateQueued(t, m, id)
		assert.Zero(t, settle(m))
	})
	t.Run("after the mod went silent", func(t *testing.T) {
		m, _, id := start(t, time.Now())
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
		_, _, err := m.ModInbox("L1", "")
		require.NoError(t, err)
		m.modTick(time.Now().Add(ModPollTimeout))
		require.Equal(t, 1, settle(m), "fixture: the silence finished it, unpasted")
		lateQueued(t, m, id)
		assert.Zero(t, settle(m))
	})
	t.Run("after its link ended", func(t *testing.T) {
		m, inst, id := start(t, time.Now())
		require.NoError(t, inst.TransitionTo(session.Paused))
		m.modTick(time.Now())
		require.Equal(t, 1, settle(m), "fixture: the stop finished it")
		lateQueued(t, m, id)
		assert.Zero(t, settle(m))
	})
}

// A CLI message to a launch with no mod is refused saying why, and what to
// do: the daemon serves none, the session was launched before it had one (a
// pause and resume relaunches it with one), its launch has no hooks, or its
// Claude never said hello.
func TestMod_ARefusalSaysWhyTheLaunchHasNoMod(t *testing.T) {
	refusal := func(t *testing.T, m *Model, inst *session.Instance, now time.Time) error {
		t.Helper()
		m.enqueue(inst, cliMessage(5, "hi", false))
		m.modTick(now)
		rs := replies(m.Drain())
		require.Len(t, rs, 1)
		return rs[0].Err
	}

	t.Run("another program, where the daemon serves no mod", func(t *testing.T) {
		m := NewForTest(Options{})
		inst := startedInst(t, "x", "aider")
		hold(m, inst)
		assert.ErrorContains(t, refusal(t, m, inst, time.Now()), "send to x: it runs aider, not Claude")
	})
	t.Run("the daemon serves no mod", func(t *testing.T) {
		m := NewForTest(Options{})
		inst := activeInst(t, m, "x")
		assert.ErrorContains(t, refusal(t, m, inst, time.Now()), "send to x: this loom daemon serves no loom mod")
	})
	t.Run("launched before this daemon", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := activeInst(t, m, "x")
		adoptLaunch(t, m, inst, "L1", time.Now().Add(-time.Hour))
		require.Zero(t, inst.Launches(), "fixture: restored, not launched by this daemon")
		err := refusal(t, m, inst, time.Now())
		assert.ErrorContains(t, err, "send to x: it was launched before this daemon started and its loom mod has not said hello")
		assert.ErrorContains(t, err, "pause and resume it")
		assert.NotContains(t, err.Error(), "older loom", "a restart says nothing of who launched it")
	})
	t.Run("a launch without hooks", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := relaunchableInstIn(t, m, "x", "")
		require.NoError(t, inst.Restart())
		_, hooked := inst.HookLaunch()
		require.False(t, hooked, "fixture: no config dir, no hooks")
		assert.ErrorContains(t, refusal(t, m, inst, time.Now()), "send to x: it runs without loom's hooks")
	})
	t.Run("a launch whose Claude never said hello", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := relaunchableInst(t, m, "x")
		require.NoError(t, inst.Restart())
		_, hooked := inst.HookLaunch()
		require.True(t, hooked, "fixture: launched by this daemon, with the mod")
		assert.ErrorContains(t, refusal(t, m, inst, time.Now().Add(modStartCap+time.Second)), "send to x: its Claude runs without the loom mod (an older Claude, or the mod did not load)")
	})
}

// The newest mod wins: a poll from another poller than the latest hello's is
// refused (ErrModSuperseded) and changes nothing, so two pumps on one launch
// (a hot-reloaded module's old one still running) never wake each other. A
// mod that names no poller (an older one), or a link whose latest hello named
// none, is accepted as before.
func TestMod_ThePollerOfTheLatestHelloWins(t *testing.T) {
	t.Run("a superseded poll is refused and changes nothing", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := modInst(t, m, "x")
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "P1"}))
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "P2"}))
		_, held, err := m.ModInbox("L1", "P2")
		require.NoError(t, err)
		heard := m.mods[inst].heard

		msgs, wake, err := m.ModInbox("L1", "P1")

		assert.ErrorIs(t, err, ErrModSuperseded)
		assert.Nil(t, msgs)
		assert.Nil(t, wake)
		assert.False(t, closed(held), "the newest poller's held poll goes on")
		assert.Equal(t, heard, m.mods[inst].heard, "nor does it count as hearing from the mod")
		_, _, err = m.ModInbox("L1", "P2")
		assert.NoError(t, err)
		_, _, err = m.ModInbox("L1", "")
		assert.NoError(t, err, "a mod that names no poller is accepted")
	})
	t.Run("a hello that names no poller accepts any", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		modInst(t, m, "x")
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "P1"}))
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
		_, _, err := m.ModInbox("L1", "P9")
		assert.NoError(t, err)
	})
	t.Run("a superseded poll revives no silent link", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := modInst(t, m, "x")
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "P2"}))
		m.modTick(time.Now().Add(ModPollTimeout))
		_, _, err := m.ModInbox("L1", "P1")
		require.ErrorIs(t, err, ErrModSuperseded)
		m.enqueue(inst, cliMessage(5, "hi", false))
		assert.Len(t, replies(m.Drain()), 1, "still absent: refused")
	})
}

// After a daemon restart a launch's link is fresh, and every module instance
// still pumping says hello again on its own backoff, in either order: the one
// loaded last wins whichever hello lands last, and the stale one hears
// ErrModSuperseded, at its hello or its poll. A hello that names no load time
// (an older mod) is taken as before.
func TestMod_AfterARestartTheModLoadedLastWins(t *testing.T) {
	stale := ModHello{Mod: 1, Poller: "stale", Loaded: 1000}
	fresh := ModHello{Mod: 1, Poller: "fresh", Loaded: 2000}
	newestPolls := func(t *testing.T, m *Model) {
		t.Helper()
		_, _, err := m.ModInbox("L1", "fresh")
		assert.NoError(t, err, "the module loaded last polls")
		_, _, err = m.ModInbox("L1", "stale")
		assert.ErrorIs(t, err, ErrModSuperseded, "the stale one hears 409")
	}

	t.Run("the stale hello first", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		modInst(t, m, "x")
		require.NoError(t, m.ModHello("L1", stale))
		require.NoError(t, m.ModHello("L1", fresh))
		newestPolls(t, m)
	})
	t.Run("the stale hello last", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := modInst(t, m, "x")
		require.NoError(t, m.ModHello("L1", fresh))
		m.mods[inst].heard = time.Time{}
		assert.ErrorIs(t, m.ModHello("L1", stale), ErrModSuperseded)
		assert.True(t, m.mods[inst].heard.IsZero(), "a superseded hello records nothing")
		newestPolls(t, m)
	})
	t.Run("a hello with no load time", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		modInst(t, m, "x")
		require.NoError(t, m.ModHello("L1", fresh))
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "older"}), "an older mod's hello is taken")
		_, _, err := m.ModInbox("L1", "older")
		assert.NoError(t, err)
	})
}

// OriginWeb is the phone's reply: the person's own words with no "From" line,
// submitted through the mod as a script's message is.
func TestSend_AWebMessageIsThePersonsOwnWordsWithNoFromLine(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")

	m.Send(m.idOf(inst), Message{Text: "go on", From: "ignored", Origin: OriginWeb}, 5)

	assert.Empty(t, replies(m.Drain()), "the Reply comes once the mod has queued it")
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: msgs[0].ID, Text: "go on", AsUser: true}, msgs[0])
}

// refusalOf sends text from origin to inst and returns the refusal that
// answers it, checking that nothing is pasted in its place.
func refusalOf(t *testing.T, m *Model, inst *session.Instance, origin Origin, text string) error {
	t.Helper()
	m.Send(m.idOf(inst), Message{Text: text, Origin: origin}, 5)
	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1, "%s message %q", origin, text)
	require.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.Empty(t, out.Jobs, "a %s message is never pasted", origin)
	return rs[0].Err
}

// webMessage is the web app's message, as cliMessage is the CLI's.
func webMessage(req ReqID, text string) *modMessage {
	return &modMessage{text: text, display: text, asUser: true, origin: OriginWeb, req: req, queued: time.Now()}
}

// assertWebWords checks that err is a refusal worded for the phone, which shows
// the model's text as it is: exactly want, naming no `loom` command and no
// terminal to attach to.
func assertWebWords(t *testing.T, err error, want string) {
	t.Helper()
	assert.EqualError(t, err, want)
	assert.NotContains(t, err.Error(), "loom session", "the phone has no loom command to run")
	assert.NotContains(t, err.Error(), "attach", "the phone has no terminal to attach to")
}

// A web message is refused wherever a CLI message is, and unlike a script's it
// is never pasted into the pane instead. Each refusal reads in the web's own
// words, and the CLI's refusal beside it keeps its own.
func TestSend_AWebMessageIsRefusedWhereTheCLIsIsInItsOwnWords(t *testing.T) {
	t.Run("an empty message", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := modInst(t, m, "x")
		for _, text := range []string{"", " \n\t"} {
			assertWebWords(t, refusalOf(t, m, inst, OriginWeb, text), "send to x: there is nothing to send")
			assert.EqualError(t, refusalOf(t, m, inst, OriginCLI, text), "send to x: the message is empty")
		}
		assert.Empty(t, m.mods, "nothing reaches the mod")
	})
	t.Run("another program than Claude", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := startedInst(t, "x", "aider --model sonnet")
		hold(m, inst)

		assertWebWords(t, refusalOf(t, m, inst, OriginWeb, "hi"),
			"send to x: it runs aider, not Claude: only a Claude session takes a reply from the app")
		assert.EqualError(t, refusalOf(t, m, inst, OriginCLI, "hi"),
			"send to x: it runs aider, not Claude: loom session send reaches only Claude")
	})
	t.Run("a launch with no live mod", func(t *testing.T) {
		m := NewForTest(Options{}) // no withMod: the daemon serves none
		inst := activeInst(t, m, "x")

		assertWebWords(t, refusalOf(t, m, inst, OriginWeb, "hi"),
			"send to x: this loom daemon serves no loom mod, so it cannot deliver a reply")
		assert.EqualError(t, refusalOf(t, m, inst, OriginCLI, "hi"),
			"send to x: this loom daemon serves no loom mod (on Windows, or where its socket path would be too long): attach and type instead")
	})
}

// A web message to a launch with no mod is refused saying why, as the CLI's is
// (TestMod_ARefusalSaysWhyTheLaunchHasNoMod, which pins the CLI's words), in
// words for the phone: the same five causes, no `loom` command, no terminal to
// attach to. A session that predates the daemon is told to pause and resume
// it, which the app can do.
func TestMod_AWebRefusalSaysWhyTheLaunchHasNoMod(t *testing.T) {
	refusal := func(t *testing.T, m *Model, inst *session.Instance, now time.Time) error {
		t.Helper()
		m.enqueue(inst, webMessage(5, "hi"))
		m.modTick(now)
		rs := replies(m.Drain())
		require.Len(t, rs, 1)
		return rs[0].Err
	}

	t.Run("another program, where the daemon serves no mod", func(t *testing.T) {
		m := NewForTest(Options{})
		inst := startedInst(t, "x", "aider")
		hold(m, inst)
		assertWebWords(t, refusal(t, m, inst, time.Now()),
			"send to x: it runs aider, not Claude: only a Claude session takes a reply from the app")
	})
	t.Run("the daemon serves no mod", func(t *testing.T) {
		m := NewForTest(Options{})
		inst := activeInst(t, m, "x")
		assertWebWords(t, refusal(t, m, inst, time.Now()),
			"send to x: this loom daemon serves no loom mod, so it cannot deliver a reply")
	})
	t.Run("launched before this daemon", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := activeInst(t, m, "x")
		adoptLaunch(t, m, inst, "L1", time.Now().Add(-time.Hour))
		require.Zero(t, inst.Launches(), "fixture: restored, not launched by this daemon")
		assertWebWords(t, refusal(t, m, inst, time.Now()),
			"send to x: it was launched before this daemon started and its loom mod has not said hello: pause and resume it to relaunch it with the mod")
	})
	t.Run("a launch without hooks", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := relaunchableInstIn(t, m, "x", "")
		require.NoError(t, inst.Restart())
		_, hooked := inst.HookLaunch()
		require.False(t, hooked, "fixture: no config dir, no hooks")
		assertWebWords(t, refusal(t, m, inst, time.Now()),
			"send to x: it runs without loom's hooks, so it has no loom mod")
	})
	t.Run("a launch whose Claude never said hello", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := relaunchableInst(t, m, "x")
		require.NoError(t, inst.Restart())
		_, hooked := inst.HookLaunch()
		require.True(t, hooked, "fixture: launched by this daemon, with the mod")
		assertWebWords(t, refusal(t, m, inst, time.Now().Add(modStartCap+time.Second)),
			"send to x: its Claude runs without the loom mod (an older Claude, or the mod did not load)")
	})
}

// A web message a silent mod never took is refused in the mod's own words, as
// the CLI's is: only a launch with no mod and the daemon's stop have words of
// the web's own, so any other reason reaches the phone as the model gives it.
func TestMod_AWebMessageASilentModNeverTookIsRefusedAsTheCLIsIs(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.mods[inst].heard = time.Now().Add(-time.Hour) // greeted long ago; only its polls keep it live
	m.enqueue(inst, webMessage(5, "never taken"))
	m.Drain()

	m.modTick(time.Now())

	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(5), rs[0].Req)
	assertWebWords(t, rs[0].Err, "send to x: the loom mod stopped answering")
	assert.Empty(t, out.Jobs, "a web message is never pasted")
}

// A web message waiting for a mod that never took it is refused when the
// daemon stops, as a CLI message is, and not pasted: in the web's own words,
// beside the CLI's "the loom daemon stopped".
func TestModsStop_RefusesAWebMessageNoModTook(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.Send(m.idOf(inst), Message{Text: "from the phone", Origin: OriginWeb}, 5)
	m.Send(m.idOf(inst), Message{Text: "from the cli", Origin: OriginCLI}, 6)
	m.Drain()

	m.ModsStop()

	out := m.Drain()
	refusals := map[ReqID]error{}
	for _, r := range replies(out) {
		refusals[r.Req] = r.Err
	}
	require.Len(t, refusals, 2, "each is refused once")
	assertWebWords(t, refusals[5], "send to x: the loom daemon is stopping, so the message was not sent")
	assert.EqualError(t, refusals[6], "send to x: the loom daemon stopped")
	assert.Empty(t, out.Jobs, "neither message is pasted")
}

// outboxOf is what inst's link holds for its mod, nil with no link.
func outboxOf(m *Model, inst *session.Instance) []*modMessage {
	if l := m.mods[inst]; l != nil {
		return l.outbox
	}
	return nil
}

// A mode is refused where it can't hold: one Send doesn't know, any but the
// default for a slash command (Claude's command queue runs it once idle) or
// for an origin other than the web's and the CLI's, now (not built yet), and
// next_step to a live mod that doesn't report turns. Nothing reaches the mod.
func TestSend_RefusesAModeItCannotTake(t *testing.T) {
	for _, c := range []struct {
		name  string
		msg   Message
		hello ModHello
		want  string
	}{
		{"an unknown mode", Message{Text: "hi", Origin: OriginWeb, Mode: "soon"}, ModHello{Mod: 1, Turns: true}, `"soon" is not a send mode`},
		{"a slash command", Message{Text: "/compact", Origin: OriginCLI, Mode: SendNextStep}, ModHello{Mod: 1, Turns: true, Commands: []ModCommand{{Name: "compact", Source: "builtin"}}}, "a slash command"},
		{"a script's message", Message{Text: "hi", Origin: OriginScript, Mode: SendNextStep}, ModHello{Mod: 1, Turns: true}, "takes no send mode"},
		{"now", Message{Text: "hi", Origin: OriginWeb, Mode: SendNow}, ModHello{Mod: 1, Turns: true}, "now is not available yet"},
		{"next_step to an older mod", Message{Text: "hi", Origin: OriginWeb, Mode: SendNextStep}, ModHello{Mod: 1}, "its loom mod predates send modes: pause and resume it to relaunch it with the new mod"},
	} {
		t.Run(c.name, func(t *testing.T) {
			withMod(t)
			m := NewForTest(Options{})
			inst := modInst(t, m, "x")
			require.NoError(t, m.ModHello("L1", c.hello))
			m.Drain()

			m.Send(m.idOf(inst), c.msg, 5)

			rs := replies(m.Drain())
			require.Len(t, rs, 1)
			assert.ErrorIs(t, rs[0].Err, ErrRefused)
			if c.msg.Origin == OriginWeb {
				assertWebWords(t, rs[0].Err, "send to x: "+c.want)
			} else {
				assert.ErrorContains(t, rs[0].Err, c.want)
			}
			assert.Empty(t, outboxOf(m, inst), "nothing reaches the mod")
		})
	}
}

// A when_finished web message sent while the main turn runs is held: its
// sender hears at once (the turn may outlast the request), the mod is not
// handed it, and the turn's end hands it over with no second Reply.
func TestMod_AWhenFinishedMessageIsHeldWhileTheTurnRuns(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true, Busy: true, Turn: 1}))
	m.Drain()
	_, wake, err := m.ModInbox("L1", "")
	require.NoError(t, err)

	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb}, 5)

	require.Len(t, outboxOf(m, inst), 1)
	id := outboxOf(m, inst)[0].id
	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: id}}, replies(m.Drain()))
	assert.False(t, closed(wake), "a held message wakes no poll")
	msgs, wake, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Empty(t, msgs, "a held message is not offered")

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "turn", Busy: false, Turn: 2}}))
	assert.True(t, closed(wake), "the turn's end wakes the held poll")
	msgs, _, err = m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: id, Text: "hi", AsUser: true}, msgs[0])

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: id}}))
	assert.Empty(t, replies(m.Drain()), "its sender already heard")
}

// A next_step message goes to the mod at once, even while the turn runs,
// with the context the model reads after a tool result; its Reply comes on
// queued, as any offered message's does.
func TestMod_ANextStepMessageGoesAtOnceWithItsContext(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true, Busy: true, Turn: 1}))
	m.Drain()

	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb, Mode: SendNextStep}, 5)
	assert.Empty(t, replies(m.Drain()), "no Reply before queued")
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: msgs[0].ID, Text: "hi", AsUser: true, Mode: "next_step",
		Context: "The person sent this while you were working:\n\nhi"}, msgs[0])
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: msgs[0].ID}}, replies(m.Drain()))

	m.Send(m.idOf(inst), Message{Text: "hi", From: "a (workspace w)", Origin: OriginCLI, Mode: SendNextStep}, 6)
	msgs, _, err = m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "From a (workspace w):\n\nhi", msgs[0].Text)
	assert.Equal(t, "next_step", msgs[0].Mode)
	assert.Equal(t, "A message arrived while you were working:\n\nFrom a (workspace w):\n\nhi", msgs[0].Context)
}

// A mod that doesn't report turns gets a when_finished message at once, as
// before send modes, and its Reply comes on queued.
func TestMod_AnOlderModGetsWhenFinishedAtOnce(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	m.Drain()

	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb}, 5)
	assert.Empty(t, replies(m.Drain()))
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, ModMessage{ID: msgs[0].ID, Text: "hi", AsUser: true}, msgs[0])
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: msgs[0].ID}}, replies(m.Drain()))
}

// A next_step message enqueued before the hello, to a mod that turns out not
// to report turns, is refused at the poll and never handed over (nor
// pasted).
func TestMod_ANextStepMessageAPendingModCannotTakeIsRefusedAtThePoll(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb, Mode: SendNextStep}, 5)
	assert.Empty(t, replies(m.Drain()))

	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Empty(t, msgs)

	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.ErrorContains(t, rs[0].Err, "its loom mod predates send modes")
	assert.Empty(t, out.Jobs, "never pasted")
	assert.Empty(t, outboxOf(m, inst))
}

// A message enqueued while the mod is pending, whose hello then says the turn
// runs, is held, and its sender hears at once.
func TestMod_AHelloThatSaysBusyRepliesToWhatItHolds(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	m.enqueue(inst, webMessage(5, "hi"))
	assert.Empty(t, replies(m.Drain()))
	id := outboxOf(m, inst)[0].id

	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true, Busy: true, Turn: 1}))

	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: id}}, replies(m.Drain()))
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Empty(t, msgs, "held, not offered")
}

// The link keeps the turn state with the highest sequence: a poll's older
// busy report, arriving after a newer idle one, holds nothing again.
func TestMod_AStaleTurnReportDoesNotHoldAgain(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true, Busy: true, Turn: 1}))
	m.enqueue(inst, webMessage(5, "hi"))
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Empty(t, msgs)

	require.NoError(t, m.ModTurn("L1", "", false, 3))
	require.NoError(t, m.ModTurn("L1", "", true, 2))

	msgs, _, err = m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Len(t, msgs, 1, "the stale report holds nothing")
}

// A turn report that changes nothing pokes no poll and moves nothing for the
// clients; a busy flip moves the sends either way.
func TestMod_ATurnReportThatChangesNothingPokesNothing(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true, Busy: true, Turn: 1}))
	m.sendsMoved = false
	_, wake, err := m.ModInbox("L1", "")
	require.NoError(t, err)

	require.NoError(t, m.ModTurn("L1", "", true, 2))
	require.NoError(t, m.ModTurn("L1", "", false, 1))
	assert.False(t, closed(wake), "a report that changes nothing pokes no poll")
	assert.False(t, m.sendsMoved)

	require.NoError(t, m.ModTurn("L1", "", false, 3))
	assert.True(t, closed(wake))
	assert.True(t, m.sendsMoved)

	m.sendsMoved = false
	_, wake, err = m.ModInbox("L1", "")
	require.NoError(t, err)
	require.NoError(t, m.ModTurn("L1", "", true, 4))
	assert.False(t, closed(wake), "a turn's start releases nothing, so pokes no poll")
	assert.True(t, m.sendsMoved, "it may hold what waits, which clients see")
}

// A message a poll handed the mod while it was idle is not held when the
// turn starts before its queued report: the mod may have put it in Claude's
// queue already. It is offered again, and its Reply still comes on queued.
func TestMod_AnOfferedMessageIsNeverHeld(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true}))
	m.enqueue(inst, webMessage(5, "hi"))
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "turn", Busy: true, Turn: 1}}))

	assert.Empty(t, replies(m.Drain()), "not held, so no Reply at once")
	again, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Len(t, again, 1, "still offered")
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	assert.Equal(t, []Reply{{Req: 5, ID: m.idOf(inst), Message: msgs[0].ID}}, replies(m.Drain()))
}

// ModTurn looks the launch up as ModInbox does: an unknown launch and a
// superseded poller are refused, and the latter changes nothing.
func TestMod_ATurnReportFromASupersededPollerIsRefused(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "new", Turns: true, Busy: true, Turn: 1}))

	assert.ErrorIs(t, m.ModTurn("L9", "new", false, 2), ErrModUnknownLaunch)
	assert.ErrorIs(t, m.ModTurn("L1", "old", false, 2), ErrModSuperseded)
	assert.True(t, m.mods[inst].busy, "a superseded report changes nothing")
}

// A hello from a reloaded module (a new poller) starts the sequence again: a
// reload's first report, at a lower sequence than the old module's, is
// taken, and the old module's busy turn does not hold messages for good.
func TestMod_ANewPollerStartsTheTurnSequenceAgain(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "a", Turns: true, Busy: true, Turn: 9}))
	m.enqueue(inst, webMessage(5, "hi"))

	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "b", Turns: true}))

	msgs, _, err := m.ModInbox("L1", "b")
	require.NoError(t, err)
	assert.Len(t, msgs, 1, "the new module is idle")
	require.NoError(t, m.ModTurn("L1", "b", true, 1))
	assert.True(t, m.mods[inst].busy, "its sequence counts from the start")
}

// A busy flip wakes the client through modCall, as an ask moving does.
func TestLoop_ATurnFlipWakesTheClient(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true, Busy: true, Turn: 1}))
	l := StartForTest(m)
	t.Cleanup(l.Stop)
	for len(l.Wakes()) > 0 {
		<-l.Wakes()
	}

	require.NoError(t, l.ModTurn("L1", "", false, 2))

	select {
	case <-l.Wakes():
	case <-time.After(5 * time.Second):
		t.Fatal("no wake after a turn flip")
	}
}
