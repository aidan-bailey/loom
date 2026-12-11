package core

import (
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// interruptible is a started Claude instance m holds, on launch L1, whose mod
// said hello and can interrupt.
func interruptible(t *testing.T, m *Model, title string) *session.Instance {
	t.Helper()
	inst := modInst(t, m, title)
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Interrupt: true}))
	return inst
}

// interruptMsg is the one interrupt L1's inbox hands out.
func interruptMsg(t *testing.T, m *Model) ModMessage {
	t.Helper()
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.True(t, msgs[0].Interrupt)
	return msgs[0]
}

// refusalsByReq maps each reply in rs to its error's text, failing on a reply
// that carries none.
func refusalsByReq(t *testing.T, rs []Reply) map[ReqID]string {
	t.Helper()
	got := map[ReqID]string{}
	for _, r := range rs {
		require.Error(t, r.Err, "req %d", r.Req)
		assert.ErrorIs(t, r.Err, ErrRefused)
		got[r.Req] = r.Err.Error()
	}
	return got
}

func TestInterrupt_Refusals(t *testing.T) {
	// Each case builds a model and its instance, and names the launch whose
	// inbox would hold the interrupt ("": none the mod can poll).
	cases := []struct {
		name  string
		build func(t *testing.T) (*Model, *session.Instance, string)
		want  string
	}{
		{"a loading session", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := interruptible(t, m, "x")
			require.NoError(t, inst.TransitionTo(session.Loading))
			return m, inst, "L1"
		}, "interrupt x: the session is busy (starting, resuming or pausing): interrupt again once it runs"},
		{"another program", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := startedInst(t, "x", "aider --model sonnet")
			hold(m, inst)
			return m, inst, ""
		}, "interrupt x: it runs aider, not Claude: only a Claude session's turn can be interrupted"},
		{"the daemon serves no mod", func(t *testing.T) (*Model, *session.Instance, string) {
			m := NewForTest(Options{})
			return m, activeInst(t, m, "x"), ""
		}, "interrupt x: this loom daemon serves no loom mod, so it cannot interrupt a turn"},
		{"launched before this daemon", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := activeInst(t, m, "x")
			adoptLaunch(t, m, inst, "L1", time.Now().Add(-time.Hour))
			require.Zero(t, inst.Launches(), "fixture: restored, not launched by this daemon")
			return m, inst, "L1"
		}, "interrupt x: it was launched before this daemon started and its loom mod has not said hello: pause and resume it to relaunch it with the mod"},
		{"a launch without hooks", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := relaunchableInstIn(t, m, "x", "")
			require.NoError(t, inst.Restart())
			_, hooked := inst.HookLaunch()
			require.False(t, hooked, "fixture: no config dir, no hooks")
			return m, inst, ""
		}, "interrupt x: it runs without loom's hooks, so it has no loom mod"},
		{"a pending link", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := relaunchableInst(t, m, "x")
			require.NoError(t, inst.Restart())
			launch, hooked := inst.HookLaunch()
			require.True(t, hooked, "fixture: launched by this daemon, with the mod")
			return m, inst, launch
		}, "interrupt x: its loom mod has not said hello yet (the session is still starting): interrupt again once it runs"},
		{"an absent link", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := relaunchableInst(t, m, "x")
			require.NoError(t, inst.Restart())
			launch, hooked := inst.HookLaunch()
			require.True(t, hooked, "fixture: launched by this daemon, with the mod")
			m.linkFor(inst)
			m.modTick(time.Now().Add(modStartCap + modGrace))
			require.Equal(t, modAbsent, m.mods[inst].live, "fixture: past the grace with no hello")
			m.Drain()
			return m, inst, launch
		}, "interrupt x: its Claude runs without the loom mod (an older Claude, or the mod did not load)"},
		{"a live mod that cannot interrupt", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := modInst(t, m, "x")
			require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
			return m, inst, "L1"
		}, "interrupt x: its loom mod is older than this daemon and cannot interrupt a turn: pause and resume it to relaunch it with a loom mod that can"},
		{"an open question", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := interruptible(t, m, "x")
			require.NoError(t, m.ModAsk("L1", "", questionAsk("q1")))
			return m, inst, "L1"
		}, "interrupt x: it is asking something: answer that instead"},
		{"a subagent's open permission ask", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := interruptible(t, m, "x")
			require.NoError(t, m.ModAsk("L1", "", permissionAsk("p1", "agent-1")))
			return m, inst, "L1"
		}, "interrupt x: it is asking something: answer that instead"},
		{"a prompting session with no ask", func(t *testing.T) (*Model, *session.Instance, string) {
			withMod(t)
			m := NewForTest(Options{})
			inst := interruptible(t, m, "x")
			require.NoError(t, inst.TransitionTo(session.Prompting))
			return m, inst, "L1"
		}, "interrupt x: it is asking something: answer that instead"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, inst, launch := tc.build(t)
			m.Drain()
			m.Interrupt(m.idOf(inst), 5)
			out := m.Drain()
			rs := replies(out)
			require.Len(t, rs, 1)
			assert.Equal(t, ReqID(5), rs[0].Req)
			assert.ErrorIs(t, rs[0].Err, ErrRefused)
			assert.EqualError(t, rs[0].Err, tc.want)
			assert.False(t, rs[0].Interrupted)
			assert.Empty(t, out.Jobs, "nothing is pasted")
			if l := m.mods[inst]; l != nil {
				assert.Empty(t, l.outbox, "nothing waits for the mod")
			}
			if launch != "" {
				msgs, _, err := m.ModInbox(launch, "")
				require.NoError(t, err)
				assert.Empty(t, msgs, "the inbox hands out nothing")
			}
		})
	}

	t.Run("a live, capable mod with no ask takes it", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := interruptible(t, m, "x")
		require.NoError(t, inst.TransitionTo(session.Running)) // a turn runs
		m.Interrupt(m.idOf(inst), 5)
		out := m.Drain()
		assert.Empty(t, replies(out), "the Reply waits for the outcome")
		assert.Empty(t, out.Jobs)
		msg := interruptMsg(t, m)
		assert.Equal(t, "", msg.Text)
		assert.NotEmpty(t, msg.ID)
	})
}

func TestInterrupt_AnAbortedTurnRepliesInterruptedAndRecordsWhen(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	id := m.idOf(inst)
	m.Interrupt(id, 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msg.ID}}))
	assert.Empty(t, replies(m.Drain()), "queued is not the outcome")
	assert.True(t, m.viewOf(inst).Interrupted.IsZero())

	complete := ModEvent{Kind: "complete", ID: msg.ID, TurnID: "t1", Reason: "aborted"}
	require.NoError(t, m.ModEvents("L1", []ModEvent{complete}))
	out := m.Drain()
	assert.Equal(t, []Reply{{Req: 5, ID: id, Interrupted: true}}, replies(out))
	assert.Empty(t, answers(out))
	assert.WithinDuration(t, time.Now(), m.viewOf(inst).Interrupted, time.Second)

	require.NoError(t, m.ModEvents("L1", []ModEvent{complete}))
	out = m.Drain()
	assert.Empty(t, replies(out), "a repeated report settles nothing twice")
	assert.Empty(t, out.Events)
}

func TestInterrupt_NoTurnRepliesNotInterruptedAndRecordsNothing(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	id := m.idOf(inst)
	m.Interrupt(id, 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msg.ID}, {Kind: "complete", ID: msg.ID, Reason: "idle"}}))
	out := m.Drain()
	assert.Equal(t, []Reply{{Req: 5, ID: id}}, replies(out))
	_, ok := noticeFor(out.Events, 5)
	assert.False(t, ok, "no subagent works, so there is nothing to say")
	assert.True(t, m.viewOf(inst).Interrupted.IsZero())
}

func TestInterrupt_NoTurnWithASubagentWorkingSaysSo(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	m.Deliver(hookScanResults{results: []hookScanResult{{instance: inst, result: explorerResult("L1", true)}}})
	require.Len(t, inst.Subagents(), 1)
	require.False(t, inst.Subagents()[0].Idle, "fixture: the subagent works")
	m.Drain()
	id := m.idOf(inst)
	m.Interrupt(id, 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msg.ID}, {Kind: "complete", ID: msg.ID, Reason: "idle"}}))
	out := m.Drain()

	noticeAt, replyAt := -1, -1
	for i, ev := range out.Events {
		switch e := ev.(type) {
		case Notice:
			if e.Req == 5 {
				noticeAt = i
				assert.Equal(t, Notice{Req: 5, Info: "x had no turn running; its subagents are still working and will report when they finish"}, e)
			}
		case Reply:
			if e.Req == 5 {
				replyAt = i
				assert.Equal(t, Reply{Req: 5, ID: id}, e)
			}
		}
	}
	require.NotEqual(t, -1, noticeAt, "the notice says why nothing changed")
	require.NotEqual(t, -1, replyAt)
	assert.Less(t, noticeAt, replyAt, "the notice comes before the Reply")
}

func TestInterrupt_AFailedAbortIsRefusedInClaudesWords(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	m.Interrupt(m.idOf(inst), 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msg.ID}, {Kind: "failed", ID: msg.ID, Error: "no such turn"}}))
	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(5), rs[0].Req)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.EqualError(t, rs[0].Err, "interrupt x: Claude would not interrupt the turn: no such turn")
	assert.Empty(t, out.Jobs, "nothing is pasted")
	_, ok := noticeFor(out.Events, 0)
	assert.False(t, ok, "no notice for every client either")
	assert.True(t, m.viewOf(inst).Interrupted.IsZero())
}

func TestInterrupt_AnUnknownOutcomeIsRefused(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	m.Interrupt(m.idOf(inst), 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msg.ID}, {Kind: "complete", ID: msg.ID, Reason: "later"}}))
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.EqualError(t, rs[0].Err, `interrupt x: the loom mod answered "later", which this daemon does not know`)
	assert.True(t, m.viewOf(inst).Interrupted.IsZero())
}

func TestInterrupt_QueuesBehindASend(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	id := m.idOf(inst)
	m.Send(id, Message{Text: "hi", Origin: OriginCLI}, 4)
	m.Interrupt(id, 5)
	require.Empty(t, replies(m.Drain()))

	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	assert.Equal(t, "hi", msgs[0].Text, "the send goes first")
	assert.False(t, msgs[0].Interrupt)
	assert.True(t, msgs[1].Interrupt, "the interrupt goes behind it")

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}, {Kind: "queued", ID: msgs[1].ID}}))
	assert.Equal(t, []Reply{{Req: 4, ID: id, Message: msgs[0].ID}}, replies(m.Drain()), "the send replies at once; the interrupt waits for its outcome")
}

// An interrupt goes to the mod while the main turn runs, past a when_finished
// message the turn holds: the interrupt is what ends that turn, and the idle
// report after it releases the held message.
func TestInterrupt_IsNeverHeldBehindARunningTurn(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Interrupt: true, Turns: true, Busy: true, Turn: 1}))
	id := m.idOf(inst)
	m.Send(id, Message{Text: "hi", Origin: OriginWeb}, 4)
	m.Interrupt(id, 5)
	m.Drain()

	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1, "the turn holds the message, not the interrupt")
	assert.True(t, msgs[0].Interrupt)

	require.NoError(t, m.ModEvents("L1", []ModEvent{
		{Kind: "queued", ID: msgs[0].ID},
		{Kind: "complete", ID: msgs[0].ID, TurnID: "t1", Reason: "aborted"},
		{Kind: "turn", Busy: false, Turn: 2},
	}))
	assert.Equal(t, []Reply{{Req: 5, ID: id, Interrupted: true}}, replies(m.Drain()))
	msgs, _, err = m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1, "the turn's end releases the held message")
	assert.Equal(t, "hi", msgs[0].Text)
	assert.False(t, msgs[0].Interrupt)
}

func TestInterrupt_AnOutcomeWhoseQueuedReportWasLostStillSettles(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	id := m.idOf(inst)
	m.Interrupt(id, 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "complete", ID: msg.ID, TurnID: "t1", Reason: "aborted"}}))
	assert.Equal(t, []Reply{{Req: 5, ID: id, Interrupted: true}}, replies(m.Drain()))
	assert.Empty(t, m.mods[inst].outbox)
	assert.Empty(t, m.mods[inst].turning)
}

func TestInterrupt_AnEndedLinkRefusesItsInterrupt(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := interruptible(t, m, "x")
	id := m.idOf(inst)
	m.Interrupt(id, 5)
	m.Interrupt(id, 6)
	msgs, wake, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[1].ID}}))
	require.Empty(t, replies(m.Drain()))

	require.NoError(t, inst.TransitionTo(session.Paused))
	m.modTick(time.Now())

	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 2, "each is refused once")
	assert.Equal(t, map[ReqID]string{
		5: "interrupt x: the session stopped before the interrupt reached it",
		6: "interrupt x: the session stopped before Claude said whether a turn was cut",
	}, refusalsByReq(t, rs))
	for _, ev := range out.Events {
		_, isNotice := ev.(Notice)
		assert.False(t, isNotice, "the Reply was owed, so no Notice: %#v", ev)
	}
	assert.Empty(t, out.Jobs, "nothing is pasted")
	assert.True(t, closed(wake), "a held poll ends")
}

func TestInterrupt_AModThatGoesAwayRefusesItsInterrupt(t *testing.T) {
	// fill leaves one interrupt in each place modGone settles: 5 awaiting
	// its outcome, 6 offered, 7 never offered.
	fill := func(t *testing.T) (*Model, *session.Instance) {
		withMod(t)
		m := NewForTest(Options{})
		inst := interruptible(t, m, "x")
		id := m.idOf(inst)
		m.Interrupt(id, 5)
		m.Interrupt(id, 6)
		msgs, _, err := m.ModInbox("L1", "")
		require.NoError(t, err)
		require.Len(t, msgs, 2)
		require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
		m.Interrupt(id, 7)
		require.Empty(t, replies(m.Drain()))
		return m, inst
	}
	check := func(t *testing.T, out Out, took string) {
		t.Helper()
		rs := replies(out)
		require.Len(t, rs, 3, "each is refused once")
		assert.Equal(t, map[ReqID]string{
			5: "interrupt x: " + took + " before Claude said whether a turn was cut",
			6: "interrupt x: " + took + " after it took the interrupt, which may or may not have cut the turn",
			7: "interrupt x: " + took + " before the interrupt reached it",
		}, refusalsByReq(t, rs))
		for _, ev := range out.Events {
			_, isNotice := ev.(Notice)
			assert.False(t, isNotice, "the Reply was owed, so no Notice: %#v", ev)
		}
		assert.Empty(t, out.Jobs, "nothing is pasted")
	}

	t.Run("the mod stops answering", func(t *testing.T) {
		m, _ := fill(t)
		m.modTick(time.Now().Add(ModPollTimeout))
		check(t, m.Drain(), "the loom mod stopped answering")
	})
	t.Run("the daemon stops", func(t *testing.T) {
		m, _ := fill(t)
		m.ModsStop()
		check(t, m.Drain(), modsStoppedWhy)
	})
}

func TestInterrupt_ARelaunchClearsTheRecord(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := relaunchableInst(t, m, "x")
	adoptLaunch(t, m, inst, "L1", time.Now())
	m.Drain()
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Interrupt: true}))
	m.Interrupt(m.idOf(inst), 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "complete", ID: msg.ID, TurnID: "t1", Reason: "aborted"}}))
	require.Len(t, replies(m.Drain()), 1)
	require.False(t, m.viewOf(inst).Interrupted.IsZero(), "fixture: the first launch's turn was cut")

	require.NoError(t, inst.Restart())
	next, hooked := inst.HookLaunch()
	require.True(t, hooked, "fixture: the relaunch prepared hooks")
	require.NotEqual(t, "L1", next)
	m.modTick(time.Now())
	m.Drain()

	assert.True(t, m.viewOf(inst).Interrupted.IsZero(), "a new launch has cut no turn")
}

// cutOnce makes inst's mod report an aborted turn and returns the time the
// view then shows.
func cutOnce(t *testing.T, m *Model, inst *session.Instance) time.Time {
	t.Helper()
	m.Interrupt(m.idOf(inst), 5)
	msg := interruptMsg(t, m)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "complete", ID: msg.ID, TurnID: "t1", Reason: "aborted"}}))
	require.Len(t, replies(m.Drain()), 1)
	at := m.viewOf(inst).Interrupted
	require.False(t, at.IsZero(), "fixture: the turn was cut")
	return at
}

func TestInterruptedAt_ASessionPausedOrRelaunchedShowsNoTimeBeforeAnyHookTick(t *testing.T) {
	t.Run("an ordinary session carries the time", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := interruptible(t, m, "x")
		at := cutOnce(t, m, inst)
		assert.Equal(t, at, m.viewOf(inst).Interrupted)
	})
	t.Run("paused", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := interruptible(t, m, "x")
		cutOnce(t, m, inst)

		require.NoError(t, inst.TransitionTo(session.Paused))

		assert.True(t, m.viewOf(inst).Interrupted.IsZero(), "a paused session shows no cut turn, with no tick between")
	})
	t.Run("relaunched", func(t *testing.T) {
		withMod(t)
		m := NewForTest(Options{})
		inst := relaunchableInst(t, m, "x")
		adoptLaunch(t, m, inst, "L1", time.Now())
		m.Drain()
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Interrupt: true}))
		cutOnce(t, m, inst)

		require.NoError(t, inst.Restart())
		next, hooked := inst.HookLaunch()
		require.True(t, hooked, "fixture: the relaunch prepared hooks")
		require.NotEqual(t, "L1", next)

		assert.True(t, m.viewOf(inst).Interrupted.IsZero(), "the new launch has cut no turn, with no tick between")
	})
}
