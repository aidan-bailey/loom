package core

import (
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// undeliveredOf is inst's undelivered list as a client sees it.
func undeliveredOf(t *testing.T, m *Model, inst *session.Instance) []UndeliveredView {
	t.Helper()
	v, ok := m.View(m.idOf(inst))
	require.True(t, ok)
	return v.Undelivered
}

// busyLink gives inst's launch L1 a live mod that reports turns, with its
// main turn running (sequence 1), and drains what that produced.
func busyLink(t *testing.T, m *Model, poller string) {
	t.Helper()
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: poller, Turns: true, Busy: true, Turn: 1}))
	m.Drain()
}

// keepFailed sets f as the one failed entry m keeps for the instance id.
func keepFailed(m *Model, id InstanceID, f failedSend) {
	if m.failedSends == nil {
		m.failedSends = map[InstanceID][]failedSend{}
	}
	m.failedSends[id] = []failedSend{f}
}

// noticesFor counts the Notices in events naming req.
func noticesFor(events []Event, req ReqID) int {
	n := 0
	for _, ev := range events {
		if no, ok := ev.(Notice); ok && no.Req == req {
			n++
		}
	}
	return n
}

// A next_step message is listed from the moment Send takes it, through its
// queued report, until its turn starts (or it is attached to a step): then
// it is in the transcript.
func TestUndelivered_ListsAMessageUntilItsTurnStarts(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	busyLink(t, m, "")

	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb, Mode: SendNextStep}, 5)
	require.Len(t, outboxOf(m, inst), 1)
	msg := outboxOf(m, inst)[0]
	want := []UndeliveredView{{ID: msg.id, Text: "hi", Mode: SendNextStep, Queued: msg.queued}}
	require.False(t, msg.queued.IsZero())
	assert.Equal(t, want, undeliveredOf(t, m, inst))

	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, want, undeliveredOf(t, m, inst), "offered, still unread")
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msg.id}}))
	assert.Equal(t, want, undeliveredOf(t, m, inst), "queued, still unread")

	m.sendsMoved = false
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "started", ID: msg.id, TurnID: "t1"}}))
	assert.Nil(t, undeliveredOf(t, m, inst), "its turn started: Claude has it")
	assert.True(t, m.sendsMoved, "the list moved, so clients wake")
}

// A message whose turn completes without a started report (merged into a
// turn the mod did not claim) leaves the list too.
func TestUndelivered_ACompleteTakesAMessageOff(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	busyLink(t, m, "")
	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginCLI, Mode: SendNextStep}, 5)
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	require.Len(t, undeliveredOf(t, m, inst), 1)

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "complete", ID: msgs[0].ID, Text: "done"}}))

	assert.Nil(t, undeliveredOf(t, m, inst))
}

// A when_finished message is listed as held while the main turn runs, and
// stops being held when the turn ends.
func TestUndelivered_AHeldMessageSaysHeld(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	busyLink(t, m, "")

	m.Send(m.idOf(inst), Message{Text: "later", Origin: OriginWeb}, 5)
	got := undeliveredOf(t, m, inst)
	require.Len(t, got, 1)
	assert.True(t, got[0].Held)
	assert.Equal(t, SendWhenFinished, got[0].Mode)
	assert.Equal(t, "later", got[0].Text)

	require.NoError(t, m.ModTurn("L1", "", false, 2))

	got = undeliveredOf(t, m, inst)
	require.Len(t, got, 1)
	assert.False(t, got[0].Held, "the turn ended: it goes now")
}

// The list holds what a person sent, as they wrote it: a CLI message without
// its "From" line, never a slash command, a job's notice or a script's
// message, and oldest first.
func TestUndelivered_ASlashCommandAndAJobNoticeAreNotListed(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true, Busy: true, Turn: 1,
		Commands: []ModCommand{{Name: "compact", Source: "builtin"}}}))
	m.Drain()

	m.Send(m.idOf(inst), Message{Text: "first", From: "me", Origin: OriginCLI}, 4)
	m.Send(m.idOf(inst), Message{Text: "/compact", Origin: OriginCLI}, 5)
	m.Send(m.idOf(inst), Message{Text: "a script's", Origin: OriginScript}, 6)
	m.enqueue(inst, &modMessage{text: "job 3 ended", origin: OriginJob})
	m.Send(m.idOf(inst), Message{Text: "second", Origin: OriginWeb}, 7)
	require.Len(t, outboxOf(m, inst), 5, "fixture: all five wait for the mod")

	got := undeliveredOf(t, m, inst)
	require.Len(t, got, 2)
	assert.Equal(t, "first", got[0].Text, "as the sender wrote it, oldest first")
	assert.Equal(t, "second", got[1].Text)
}

// A held message whose session stops stays listed, failed with the reason,
// for failedKeep; its sender, already answered, hears it by a Notice, never a
// second Reply. The tick drops it after failedKeep, waking the clients, even
// with no link left to settle.
func TestUndelivered_AStoppedSessionMarksWhatItHeldFailed(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	busyLink(t, m, "")
	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb}, 5)
	m.Send(m.idOf(inst), Message{Text: "and wait", Origin: OriginCLI, Wait: true}, 6)
	require.Len(t, replies(m.Drain()), 2, "fixture: both held, both answered")
	held := undeliveredOf(t, m, inst)
	require.Len(t, held, 2)

	require.NoError(t, inst.TransitionTo(session.Paused))
	m.modTick(time.Now())

	out := m.Drain()
	assert.Empty(t, replies(out), "no second Reply")
	n, ok := noticeFor(out.Events, 5)
	require.True(t, ok, "the web sender hears it failed")
	assertWebWords(t, n.Err, "send to x: the session stopped before the message reached it")
	assert.Equal(t, 1, noticesFor(out.Events, 6), "the waiting sender hears once")
	want := held[0]
	want.Held, want.Failed = false, "the session stopped before the message reached it"
	got := undeliveredOf(t, m, inst)
	require.Len(t, got, 2)
	assert.Equal(t, want, got[0])
	assert.Empty(t, outboxOf(m, inst), "never delivered later")

	m.modTick(time.Now().Add(failedKeep - time.Second))
	assert.Len(t, undeliveredOf(t, m, inst), 2, "kept for failedKeep")
	m.noWake = true
	m.modTick(time.Now().Add(failedKeep + time.Second))
	assert.Nil(t, undeliveredOf(t, m, inst), "then dropped")
	assert.False(t, m.noWake, "a dropped entry wakes the clients")

	require.Empty(t, m.mods, "fixture: no link is left")
	keepFailed(m, m.idOf(inst), failedSend{view: UndeliveredView{ID: "old", Failed: "gone"}, at: time.Now().Add(-failedKeep - time.Second)})
	m.HookTick()
	assert.Nil(t, undeliveredOf(t, m, inst), "the hook timer drops it with no link left")
}

// A mod that goes away (silent past ModPollTimeout) fails what it held and
// what it had queued but not started; a held sender already answered hears
// by a Notice, not a second Reply.
func TestUndelivered_AModThatGoesMarksWhatItHeldFailed(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	busyLink(t, m, "")
	m.Send(m.idOf(inst), Message{Text: "step", Origin: OriginCLI, Mode: SendNextStep, Wait: true}, 4)
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb}, 5)
	require.Len(t, replies(m.Drain()), 2)

	m.modTick(time.Now().Add(ModPollTimeout))

	out := m.Drain()
	assert.Empty(t, replies(out), "no second Reply")
	n, ok := noticeFor(out.Events, 5)
	require.True(t, ok)
	assertWebWords(t, n.Err, "send to x: the loom mod stopped answering")
	assert.Equal(t, 1, noticesFor(out.Events, 4), "the waiter of the queued one hears once")
	got := undeliveredOf(t, m, inst)
	require.Len(t, got, 2)
	assert.Equal(t, "the loom mod stopped answering before its turn ended", got[0].Failed)
	assert.Equal(t, "the loom mod stopped answering", got[1].Failed)
	assert.Empty(t, out.Jobs, "neither is pasted")
}

// A message the mod could not submit, and one Claude dropped after it was
// queued, are listed as failed with the reason.
func TestUndelivered_AFailedReportMarksTheMessageFailed(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true}))
	m.Send(m.idOf(inst), Message{Text: "one", Origin: OriginWeb}, 5)
	m.Send(m.idOf(inst), Message{Text: "two", Origin: OriginWeb}, 6)
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	m.Drain()

	require.NoError(t, m.ModEvents("L1", []ModEvent{
		{Kind: "failed", ID: msgs[0].ID, Error: "no"},
		{Kind: "queued", ID: msgs[1].ID},
		{Kind: "failed", ID: msgs[1].ID, Error: "dropped: a Stop stands"},
	}))

	got := undeliveredOf(t, m, inst)
	require.Len(t, got, 2)
	assert.Equal(t, "the loom mod could not submit it: no", got[0].Failed)
	assert.Equal(t, "Claude dropped a message loom delivered: dropped: a Stop stands", got[1].Failed)
}

// A queued entry that a turn which started after it completed without
// carrying is settled as lost lostAfter later, and its waiting sender told;
// one queued during the turn that ended is not.
func TestUndelivered_AnEntryNoTurnCarriedIsLost(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	busyLink(t, m, "")
	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginCLI, Mode: SendNextStep, Wait: true}, 7)
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}}))
	m.Drain()
	l := m.mods[inst]

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "turn", Busy: false, Turn: 2}}))
	m.modTick(l.turnEnded.Add(2 * lostAfter))
	require.Len(t, undeliveredOf(t, m, inst), 1)
	assert.Empty(t, undeliveredOf(t, m, inst)[0].Failed, "the turn it was queued in carries it to its end")

	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "turn", Busy: true, Turn: 3}, {Kind: "turn", Busy: false, Turn: 4}}))
	m.Drain()
	m.modTick(l.turnEnded.Add(lostAfter - time.Millisecond))
	assert.Empty(t, undeliveredOf(t, m, inst)[0].Failed, "not before lostAfter")
	assert.True(t, m.Drain().Empty())

	m.noWake = true
	m.modTick(l.turnEnded.Add(lostAfter))

	got := undeliveredOf(t, m, inst)
	require.Len(t, got, 1)
	assert.Equal(t, "loom lost track of it", got[0].Failed)
	out := m.Drain()
	assert.Empty(t, replies(out))
	n, ok := noticeFor(out.Events, 7)
	require.True(t, ok, "the waiting sender is told")
	assert.EqualError(t, n.Err, "send to x: loom lost track of it")
	assert.False(t, m.noWake)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "complete", ID: msgs[0].ID, Text: "late"}}))
	assert.Empty(t, answers(m.Drain()), "it was settled once")
}

// A mod reloaded mid-turn (a new poller) neither settles too early what
// Claude already queued, which the next turn carries (the old instance still
// reports its submits), nor leaves the old instance's kept next_step message
// unsettled: that is lost once the new instance has seen a turn start and
// end, and its waiting sender is told.
func TestUndelivered_AReloadedModsKeptMessageIsLostAfterTheNextTurn(t *testing.T) {
	for _, c := range []struct {
		name string
		busy bool // the new instance's hello says a turn runs
	}{
		{"the new instance says the turn runs", true},
		{"the new instance knows of no turn", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			withMod(t)
			m := NewForTest(Options{})
			inst := modInst(t, m, "x")
			require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "a", Turns: true, Turn: 1}))
			// Claude queues "behind" while idle, but a turn it doesn't
			// carry starts first (typed in the pane): the next one carries it.
			m.Send(m.idOf(inst), Message{Text: "behind", Origin: OriginWeb}, 5)
			msgs, _, err := m.ModInbox("L1", "a")
			require.NoError(t, err)
			behind := msgs[0].ID
			require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: behind}, {Kind: "turn", Busy: true, Turn: 2}}))
			// The old instance keeps "kept" for the running turn's next step.
			m.Send(m.idOf(inst), Message{Text: "kept", Origin: OriginCLI, Mode: SendNextStep, Wait: true}, 7)
			msgs, _, err = m.ModInbox("L1", "a")
			require.NoError(t, err)
			kept := msgs[0].ID
			require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: kept}}))
			m.Drain()
			l := m.mods[inst]
			reloaded := time.Now()

			require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "b", Turns: true, Busy: c.busy, Turn: 1}))
			m.modTick(reloaded.Add(2 * lostAfter))
			for _, u := range undeliveredOf(t, m, inst) {
				assert.Empty(t, u.Failed, "the reload ends no turn: %s", u.Text)
			}

			// The turn running at the reload ends (the new instance reports
			// it only when it knew of it), then the next starts, carrying
			// "behind", which the old instance claims, and ends.
			seq := int64(1)
			if c.busy {
				require.NoError(t, m.ModTurn("L1", "b", false, 2))
				require.NoError(t, m.ModTurn("L1", "b", true, 3))
				require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "started", ID: behind, TurnID: "t9"}}))
				m.modTick(l.turnEnded.Add(2 * lostAfter))
				got := undeliveredOf(t, m, inst)
				require.Len(t, got, 1)
				assert.Empty(t, got[0].Failed, "kept waits for a turn the new instance saw start")
				seq = 3
			} else {
				require.NoError(t, m.ModTurn("L1", "b", true, 2))
				require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "started", ID: behind, TurnID: "t9"}}))
				seq = 2
			}
			require.NoError(t, m.ModTurn("L1", "b", false, seq+1))
			m.Drain()
			m.modTick(l.turnEnded.Add(lostAfter))

			got := undeliveredOf(t, m, inst)
			require.Len(t, got, 1)
			assert.Equal(t, "kept", got[0].Text)
			assert.Equal(t, "loom lost track of it", got[0].Failed)
			n, ok := noticeFor(m.Drain().Events, 7)
			require.True(t, ok, "its --wait sender is not left hanging")
			assert.EqualError(t, n.Err, "send to x: loom lost track of it")
		})
	}
}

// Cancel takes a held message out of the outbox: it leaves the list at once
// (no failed entry), no poll hands it over later, and a sender waiting for
// its turn hears it was cancelled.
func TestCancelMessage_TakesAHeldMessageOut(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	busyLink(t, m, "")
	m.Send(m.idOf(inst), Message{Text: "wait", Origin: OriginCLI, Wait: true}, 6)
	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb}, 5)
	m.Drain()
	box := outboxOf(m, inst)
	require.Len(t, box, 2)
	waiting, web := box[0].id, box[1].id

	m.sendsMoved = false
	m.CancelMessage(m.idOf(inst), waiting, 9)

	out := m.Drain()
	assert.Equal(t, []Reply{{Req: 9, ID: m.idOf(inst)}}, replies(out))
	n, ok := noticeFor(out.Events, 6)
	require.True(t, ok, "the waiting sender hears")
	assert.EqualError(t, n.Err, "send to x: the message was cancelled before it was delivered")
	assert.True(t, m.sendsMoved)

	m.CancelMessage(m.idOf(inst), web, 10)
	out = m.Drain()
	assert.Equal(t, []Reply{{Req: 10, ID: m.idOf(inst)}}, replies(out))
	_, ok = noticeFor(out.Events, 5)
	assert.False(t, ok, "a sender that does not wait has nothing more to hear")
	assert.Nil(t, undeliveredOf(t, m, inst), "gone at once, not failed")

	require.NoError(t, m.ModTurn("L1", "", false, 2))
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	assert.Empty(t, msgs, "never delivered")
}

// Only a held message can be cancelled: one an inbox poll handed over (it
// may be in Claude's queue), one the mod queued, and an unknown ID are
// refused, in words for the phone, and the list is unchanged.
func TestCancelMessage_RefusesWhatIsNoLongerHeld(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true}))
	m.Send(m.idOf(inst), Message{Text: "offered", Origin: OriginWeb}, 5)
	m.Send(m.idOf(inst), Message{Text: "queued", Origin: OriginWeb}, 6)
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[1].ID}, {Kind: "turn", Busy: true, Turn: 1}}))
	m.Drain()
	keepFailed(m, m.idOf(inst), failedSend{view: UndeliveredView{ID: "f00d", Text: "lost", Failed: "gone"}, at: time.Now()})
	before := undeliveredOf(t, m, inst)
	require.Len(t, before, 3)

	for _, c := range []struct{ id, want string }{
		{msgs[0].ID, "cancel a message to x: the message was already handed to Claude"},
		{msgs[1].ID, "cancel a message to x: the message was already handed to Claude"},
		{"0123456789abcdef", "cancel a message to x: no message 0123456789abcdef waits to be delivered"},
		{"f00d", "cancel a message to x: the message already failed"},
	} {
		m.CancelMessage(m.idOf(inst), c.id, 9)
		rs := replies(m.Drain())
		require.Len(t, rs, 1)
		assert.ErrorIs(t, rs[0].Err, ErrRefused)
		assertWebWords(t, rs[0].Err, c.want)
	}
	assert.Equal(t, before, undeliveredOf(t, m, inst), "the list is unchanged, nothing failed")
	assert.Len(t, outboxOf(m, inst), 1, "the offered one still waits for its report")
}

// A message that is not held because the mod reports no turn running (it
// goes at the next poll) can't be cancelled either.
func TestCancelMessage_RefusesAMessageThatGoesAtOnce(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Turns: true}))
	m.Send(m.idOf(inst), Message{Text: "hi", Origin: OriginWeb}, 5)
	m.Drain()

	m.CancelMessage(m.idOf(inst), outboxOf(m, inst)[0].id, 9)

	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assertWebWords(t, rs[0].Err, "cancel a message to x: only a message waiting for the turn to end can be cancelled")
	assert.Len(t, outboxOf(m, inst), 1)
}
