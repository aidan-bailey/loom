package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wqNoRoomModel is wqGreedyModel with 10 GB available (with job A's use,
// less the 4 GB reserve, a budget of 6 or 7 GB) and a session with a live
// mod on launch L1. submit queues a job from launch ("" for no session)
// whose command peaks at peakGB.
func wqNoRoomModel(t *testing.T) (m *Model, submit func(launch string, peakGB int64, argv ...string) sched.JobID) {
	t.Helper()
	withMod(t)
	m, _ = wqGreedyModel(t)
	// The session brings a Claude program, and with it the agent: off, so
	// that a job is sized from its runs at once.
	wqConfig(t, m, `{"cpus": 8, "memory_gb": 14, "io_jobs": 2, "agent": {"enabled": false}}`)
	wqAvailable(t, 10)
	modInst(t, m, "owner")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
	return m, func(launch string, peakGB int64, argv ...string) sched.JobID {
		sub := wqJob(t, argv...)
		sub.Launch = launch
		wqCurved(m, wqSigOf(t, sub.Argv, sub.Cwd), wqCurve(peakGB, 100, 60, 1, 200, 120), peakGB)
		id, _, err := m.submitJob(sub)
		require.NoError(t, err)
		return id
	}
}

// wqAvailable makes the host's MemAvailable gb GB until the test ends.
func wqAvailable(t *testing.T, gb int64) {
	t.Helper()
	prev := readMemAvailable
	readMemAvailable = func() (int64, error) { return gb << 20, nil }
	t.Cleanup(func() { readMemAvailable = prev })
}

// wqJobView is job id as a client sees it.
func wqJobView(t *testing.T, m *Model, id sched.JobID) JobView {
	t.Helper()
	for _, j := range m.Queue().Jobs {
		if j.ID == id {
			return j
		}
	}
	require.Failf(t, "no view", "job %d", id)
	return JobView{}
}

// wqInbox is what the mod on L1 is handed now, each message once: the mod
// reports each one queued, as it does once Claude has it.
func wqInbox(t *testing.T, m *Model) []ModMessage {
	t.Helper()
	msgs, _, err := m.ModInbox("L1", "")
	require.NoError(t, err)
	for _, msg := range msgs {
		require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msg.ID}}))
	}
	return msgs
}

// wqNoRoomSince moves back the moment job id was first left with no room.
func wqNoRoomSince(t *testing.T, m *Model, id sched.JobID, ago time.Duration) {
	t.Helper()
	st, ok := m.queue.noRoom[id]
	require.True(t, ok, "job %d has room", id)
	st.since = time.Now().Add(-ago)
	m.queue.noRoom[id] = st
}

func TestQueueNoRoom_TheOwnerIsToldOnceAJobHasHadNoRoomForAMinute(t *testing.T) {
	m, submit := wqNoRoomModel(t)
	b := submit("L1", 10, "sh", "-c", "sleep 30")
	require.Equal(t, sched.Queued, wqRecord(t, m, b).State)
	require.Contains(t, m.queue.waiting[b], "with no job running")
	assert.False(t, wqJobView(t, m, b).NoRoom, "the budget follows the host's memory, which dips for a pass or two")
	assert.Empty(t, wqInbox(t, m))

	wqNoRoomSince(t, m, b, noRoomAfter-10*time.Second)
	wqPass(t, m)
	assert.False(t, wqJobView(t, m, b).NoRoom, "not a minute yet")
	assert.Empty(t, wqInbox(t, m))

	wqNoRoomSince(t, m, b, noRoomAfter+time.Second)
	rev := m.queue.rev
	m.noteNoRoom([]sched.JobID{b}, m.queue.waiting, time.Now())
	assert.Greater(t, m.queue.rev, rev, "the queue is published again, so a follower learns of it")
	rev = m.queue.rev
	m.noteNoRoom([]sched.JobID{b}, m.queue.waiting, time.Now())
	assert.Equal(t, rev, m.queue.rev, "once, not at every pass")
	assert.True(t, wqJobView(t, m, b).NoRoom)
	msgs := wqInbox(t, m)
	require.Len(t, msgs, 1, "its submitter is told, though it asked for no message at the job's end")
	why := m.queue.waiting[b]
	require.Regexp(t, `^needs ~\d+ GB at its peak \(the host leaves \d+ with no job running\)$`, why)
	assert.Equal(t, fmt.Sprintf(`[loom] job %d "test job" cannot start as it is: %s, and no running job's end changes that; `+
		`if the command needs less, cancel it (loom job cancel %d) and submit it again with --mem`, b, why, b), msgs[0].Text)
	assert.False(t, msgs[0].AsUser)
	assert.Equal(t, sched.NoticeNone, wqRecord(t, m, b).Notice, "its end's message still comes")

	wqPass(t, m)
	wqPass(t, m)
	assert.Empty(t, wqInbox(t, m), "told once")
	assert.True(t, wqJobView(t, m, b).NoRoom)

	rev = m.queue.rev
	m.noteNoRoom(nil, m.queue.waiting, time.Now())
	assert.Greater(t, m.queue.rev, rev, "a job that has room again is published too")
	assert.False(t, wqJobView(t, m, b).NoRoom)
}

func TestQueueNoRoom_AJobThatWaitsItsTurnIsNotTold(t *testing.T) {
	m, submit := wqNoRoomModel(t)
	// A 5 GB peak, with its margin, fits the budget alone, but not beside
	// job A's forecast.
	m.queue.traces[1].Points[0].X = 10 // job A is before its 10 GB peak
	c := submit("L1", 5, "sh", "-c", "sleep 31")
	require.Equal(t, sched.Queued, wqRecord(t, m, c).State)
	require.Contains(t, m.queue.waiting[c], "forecast leaves")

	wqPass(t, m)
	assert.NotContains(t, m.queue.noRoom, c, "job A's end makes room for it")
	assert.False(t, wqJobView(t, m, c).NoRoom)
	assert.Empty(t, wqInbox(t, m))
}

func TestQueueNoRoom_RoomThatComesBackStartsTheMinuteAgain(t *testing.T) {
	m, submit := wqNoRoomModel(t)
	m.queue.traces[1].Points[0].X = 10 // job A is before its 10 GB peak, so B never starts beside it
	b := submit("L1", 10, "sh", "-c", "sleep 30")
	wqNoRoomSince(t, m, b, noRoomAfter-10*time.Second)

	// 20 GB available is a 16 GB budget: B fits it alone again.
	wqAvailable(t, 20)
	wqPass(t, m)
	require.Equal(t, sched.Queued, wqRecord(t, m, b).State)
	assert.NotContains(t, m.queue.noRoom, b)

	wqAvailable(t, 10)
	wqPass(t, m)
	require.Contains(t, m.queue.noRoom, b)
	assert.WithinDuration(t, time.Now(), m.queue.noRoom[b].since, 30*time.Second, "counted from when it lost its room again")
	assert.False(t, wqJobView(t, m, b).NoRoom)
	assert.Empty(t, wqInbox(t, m))
}

func TestQueueNoRoom_AToldJobIsNotToldAgainWhenItLosesItsRoomAgain(t *testing.T) {
	m, submit := wqNoRoomModel(t)
	m.queue.traces[1].Points[0].X = 10
	b := submit("L1", 10, "sh", "-c", "sleep 30")
	wqNoRoomSince(t, m, b, noRoomAfter+time.Second)
	wqPass(t, m)
	require.Len(t, wqInbox(t, m), 1)

	wqAvailable(t, 20)
	wqPass(t, m)
	require.Equal(t, sched.Queued, wqRecord(t, m, b).State)
	assert.False(t, wqJobView(t, m, b).NoRoom, "it has room again")

	wqAvailable(t, 10)
	wqPass(t, m)
	wqNoRoomSince(t, m, b, noRoomAfter+time.Second)
	wqPass(t, m)
	assert.True(t, wqJobView(t, m, b).NoRoom, "a follower's line is its own to repeat or not")
	assert.Empty(t, wqInbox(t, m), "one message a job")
}

func TestQueueNoRoom_AJobOfNoSessionIsShownAndNobodyIsTold(t *testing.T) {
	m, submit := wqNoRoomModel(t)
	b := submit("", 10, "sh", "-c", "sleep 30")
	require.Zero(t, wqRecord(t, m, b).Owner)
	wqNoRoomSince(t, m, b, noRoomAfter+time.Second)
	wqPass(t, m)
	assert.True(t, wqJobView(t, m, b).NoRoom)
	assert.Empty(t, wqInbox(t, m))
	assert.True(t, m.queue.noRoom[b].told, "settled: no later pass looks for its owner")
}

func TestQueueNoRoom_AnOwnerThatCantTakeItIsToldOnceItCan(t *testing.T) {
	m, submit := wqNoRoomModel(t)
	b := submit("L1", 10, "sh", "-c", "sleep 30")
	inst := m.ownerInst(InstanceID(wqRecord(t, m, b).Owner))
	require.NotNil(t, inst)
	require.NoError(t, inst.TransitionTo(session.Loading))
	wqNoRoomSince(t, m, b, noRoomAfter+time.Second)
	wqPass(t, m)
	assert.Empty(t, wqInbox(t, m), "a busy session's link is the old launch's")

	require.NoError(t, inst.TransitionTo(session.Running))
	wqPass(t, m)
	assert.Len(t, wqInbox(t, m), 1)
}

func TestQueueNoRoom_AJobThatLeftTheQueueIsForgotten(t *testing.T) {
	m, submit := wqNoRoomModel(t)
	b := submit("L1", 10, "sh", "-c", "sleep 30")
	wqNoRoomSince(t, m, b, noRoomAfter+time.Second)
	wqPass(t, m)
	require.True(t, wqJobView(t, m, b).NoRoom)

	m.CancelJob(b, CancelFromCLI, 0)
	wqPass(t, m)
	assert.NotContains(t, m.queue.noRoom, b)
	assert.False(t, wqJobView(t, m, b).NoRoom)

	// An entry that outlived its job's wait (a queue that is not ready runs
	// no pass to drop it) shows nothing.
	m.queue.noRoom[1] = noRoomState{shown: true}
	assert.False(t, wqJobView(t, m, 1).NoRoom, "job A runs")
}
