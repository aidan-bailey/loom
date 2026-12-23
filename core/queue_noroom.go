package core

import (
	"fmt"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
)

// noRoomAfter is how long a queued job must have had no room on the host,
// without a break, before its submitter is told (JobView.NoRoom, which the
// follower says, and the owner's message): the budget follows the host's
// available memory, which dips for a pass or two.
const noRoomAfter = time.Minute

// noRoomState is a queued job an admission pass left with no room
// (sched.Decision.NoRoom), or one whose owner was told while it had none.
type noRoomState struct {
	since time.Time // since when it has had none, without a break; zero while it has room
	shown bool      // it has had none for noRoomAfter: the view's NoRoom
	told  bool      // its owner was sent the message, or there is no one to send it to
}

// noteNoRoom records the queued jobs the pass at now left with no room (ids,
// sched.Decision.NoRoom; why is the pass's reasons). A job that has had none
// for noRoomAfter without a break is shown as such (JobView.NoRoom) and its
// owner is told, once a job: an owner that can't take the message now is
// tried again at the next pass. A job that has room again keeps only that
// its owner was told, and one that left the queue is forgotten. Such a job
// is never the head and holds no one back (sched.admitWith), so without
// this its submitter waits on a start that no job's end brings (feedback
// thread 23).
func (m *Model) noteNoRoom(ids []sched.JobID, why map[sched.JobID]string, now time.Time) {
	q := m.queue
	next := make(map[sched.JobID]noRoomState, len(ids))
	for _, id := range ids {
		st := q.noRoom[id]
		if st.since.IsZero() {
			st.since = now
		}
		was := st.shown
		st.shown = now.Sub(st.since) >= noRoomAfter
		if st.shown != was {
			q.moved()
		}
		if st.shown && !st.told {
			st.told = m.tellNoRoom(id, why[id])
		}
		next[id] = st
	}
	for id, st := range q.noRoom {
		if _, still := next[id]; still {
			continue
		}
		if st.shown {
			q.moved()
		}
		if i := q.index(id); st.told && i >= 0 && q.store.Jobs[i].State == sched.Queued {
			next[id] = noRoomState{told: true}
		}
	}
	q.noRoom = next
}

// tellNoRoom sends job id's owner (or the subagent that submitted it) the
// message of a job with no room, and reports whether the telling is settled:
// it was sent, the job has no owner to send it to, or its submitter takes no
// messages (sched.NoticeUnwanted). It asks nothing of
// Record.Notify, which is about the job's end: the usual submitter here
// follows the job (`loom job run`) from a call whose output nobody reads
// until it ends. Like sendRequeueNotice it records no fate on the job, so
// the end's message still comes.
func (m *Model) tellNoRoom(id sched.JobID, why string) bool {
	q := m.queue
	i := q.index(id)
	if i < 0 || q.store.Jobs[i].Owner == 0 || q.store.Jobs[i].Notice == sched.NoticeUnwanted {
		return true
	}
	rec := q.store.Jobs[i]
	inst, busy := m.noticeTarget(InstanceID(rec.Owner))
	if busy != "" {
		return false
	}
	text := fmt.Sprintf("[loom] job %d %q %s", rec.ID, rec.Description, sched.NoRoomAdvice(rec.ID, rec.Claim, why))
	m.enqueue(inst, &modMessage{text: text, origin: OriginJob, agent: rec.Agent})
	log.For("core").Info("queue.no_room_told", "job", int64(id), "why", why)
	return true
}
