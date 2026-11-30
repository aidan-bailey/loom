package core

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

// outputLen is the bytes of output the daemon holds for job id: the length of
// its output.log, 0 when it has none.
func (m *Model) outputLen(id sched.JobID) int64 {
	info, err := os.Stat(filepath.Join(m.queue.jobDir(id), sched.LogFile))
	if err != nil {
		return 0
	}
	return info.Size()
}

// WorkerReport handles a frame a worker sent after its hello, on connection
// conn (Core.WorkerReport), and answers with the frames to send back. A frame
// from any connection but the worker's current one (an older one a newer
// replaced, or one the model has no hello of) changes nothing and is refused,
// which ends that connection. A frame that names a job is fenced
// (fenced): a stale one is answered with a cancel and changes nothing. Refused
// for a worker that said no hello, a frame that is invalid or is no report (a
// hello, or one of the daemon's own types), and an unknown state. A chunk is
// appended to the job's log and acknowledged; an exit is recorded and settles
// the job. Loop goroutine only.
func (m *Model) WorkerReport(worker string, conn uint64, frame wire.Frame, req ReqID) {
	e := m.workers[worker]
	if e == nil {
		m.refuse(req, 0, fmt.Errorf("worker %s has said no hello", worker))
		return
	}
	if conn != e.Conn {
		m.refuse(req, 0, fmt.Errorf("worker %s: connection %d is not its current connection %d", worker, conn, e.Conn))
		return
	}
	if err := frame.Validate(); err != nil {
		m.refuse(req, 0, err)
		return
	}
	now := m.remote.clock()
	var frames []wire.Frame
	switch frame.Type {
	case wire.TypeState:
		if err := m.reportState(e, *frame.State, now); err != nil {
			m.refuse(req, 0, err)
			return
		}
	case wire.TypeAccepted:
		frames = m.reportAccepted(e, *frame.Accepted)
	case wire.TypeStarted:
		frames = m.reportStarted(e, *frame.Started, now)
	case wire.TypeRefused:
		frames = m.reportRefused(e, *frame.Refused, now)
	case wire.TypeChunk:
		frames = m.reportChunk(e, *frame.Chunk)
	case wire.TypeExit:
		var err error
		if frames, err = m.reportExit(e, *frame.Exit, now); err != nil {
			m.refuse(req, 0, err)
			return
		}
	case wire.TypeLeaving:
		e.Left, e.Idle = true, false
		log.For("remote").Info("worker.leaving", "worker", worker, "reason", frame.Leaving.Reason)
	default:
		m.refuse(req, 0, fmt.Errorf("a %q frame is not a report", frame.Type))
		return
	}
	m.reply(req, Reply{WorkerFrames: frames})
}

// fenced is the store index of the job a report names, when it is Running on
// worker at that attempt; otherwise -1 and the frames that answer the report:
// a cancel for that attempt, which makes the worker drop it.
func (m *Model) fenced(worker string, job int64, attempt int) (int, []wire.Frame) {
	if i, ok := m.currentAttempt(worker, job, attempt); ok {
		return i, nil
	}
	log.For("remote").Info("worker.stale_report", "worker", worker, "job", job, "attempt", attempt)
	return -1, []wire.Frame{{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: job, Attempt: attempt}}}
}

// reportState applies a worker's state frame: idle takes it into the pool
// (when it is connected and holds no job and has neither left nor started
// draining: a late frame of a connection that ended makes it no candidate) and
// runs an admission pass, since a queued job may be waiting for it;
// bootstrapping takes no offer; draining takes none until the worker
// reconnects.
func (m *Model) reportState(e *workerEntry, s wire.State, now time.Time) error {
	switch s.State {
	case wire.StateIdle:
		if e.Job == 0 && e.Connected && !e.Left && !e.Draining {
			if !e.Idle {
				e.IdleSince = now
			}
			e.Idle = true
		}
	case wire.StateBootstrapping:
		e.Idle = false
	case wire.StateDraining:
		e.Idle, e.Draining = false, true
	default:
		return fmt.Errorf("unknown worker state %q", s.State)
	}
	log.For("remote").Info("worker.state", "worker", e.ID, "state", s.State, "reason", s.Reason)
	if s.State == wire.StateIdle {
		m.admitJobs()
	}
	return nil
}

// reportAccepted notes that the worker accepted its offer.
func (m *Model) reportAccepted(e *workerEntry, ref wire.JobRef) []wire.Frame {
	if _, stale := m.fenced(e.ID, ref.Job, ref.Attempt); stale != nil {
		return stale
	}
	e.Accepted = true
	return nil
}

// reportStarted notes that the job's process started on the worker: when, in
// the record, which is saved, and the job's own output.log is made empty, as a
// shim makes its own, so a follower finds it, and the worker's head for the
// job's repo becomes the job's commit. A second started moves nothing.
func (m *Model) reportStarted(e *workerEntry, ref wire.JobRef, now time.Time) []wire.Frame {
	i, stale := m.fenced(e.ID, ref.Job, ref.Attempt)
	if stale != nil {
		return stale
	}
	q := m.queue
	rec := &q.store.Jobs[i]
	e.Accepted, e.Started = true, true
	if !rec.RemoteStarted.IsZero() {
		return nil
	}
	rec.RemoteStarted = now
	// The worker has the job's commit checked out now: the next job of this
	// repo is snapshotted against it, so it ships what changed since rather
	// than the whole history.
	if t, err := remoteTargetOf(*rec, q.jobDir(rec.ID)); err != nil {
		log.For("remote").Warn("worker.head_unknown", "worker", e.ID, "job", int64(rec.ID), "err", err)
	} else if rec.RemoteCommit != "" {
		if e.Heads == nil {
			e.Heads = map[string]string{}
		}
		e.Heads[t.repo] = rec.RemoteCommit
	}
	path := filepath.Join(q.jobDir(rec.ID), sched.LogFile)
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err != nil {
		log.For("remote").Warn("worker.log_create_failed", "job", int64(rec.ID), "err", err)
	} else if err := f.Close(); err != nil {
		log.For("remote").Warn("worker.log_close_failed", "job", int64(rec.ID), "err", err)
	}
	q.moved()
	m.saveQueueQuiet("started")
	return nil
}

// reportRefused takes the job off the worker and sends it back to local, with
// the worker's reason in its note. The worker is left not idle (sendLocal): it
// refused because it is short of disk or still preparing, and says state idle
// itself when it can take a job, so the pass that follows doesn't hand it the
// next one at once. A refusal after the job started is not believed and
// changes nothing: the job may be running there, and a second run here would
// run it twice; the worker's own failures end it through its exit or Story 8's
// timers.
func (m *Model) reportRefused(e *workerEntry, r wire.Refused, now time.Time) []wire.Frame {
	i, stale := m.fenced(e.ID, r.Job, r.Attempt)
	if stale != nil {
		return stale
	}
	if !m.queue.store.Jobs[i].RemoteStarted.IsZero() {
		log.For("remote").Warn("worker.refusal_after_start", "worker", e.ID, "job", r.Job, "reason", r.Reason)
		return nil
	}
	note := "worker " + e.ID + " refused it"
	if r.Reason != "" {
		note += ": " + r.Reason
	}
	m.sendLocal(i, note, now, false)
	return nil
}

// appendOutput appends data, which starts at byte offset of the job's output,
// to the log at path, which it makes (mode 0600, as a shim's is) when it is
// absent, and returns the length the log has after. What the log already holds
// is not written again: a chunk wholly inside it adds nothing and an
// overlapping one only its new bytes. A chunk that starts past the end of the
// log is not written: the gap would put the output in the wrong place.
func appendOutput(path string, offset int64, data []byte) (have int64, err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	have = info.Size()
	if offset > have || offset+int64(len(data)) <= have {
		return have, nil
	}
	n, err := f.Write(data[have-offset:])
	return have + int64(n), err
}

// reportChunk appends a chunk of the job's output to its output.log at the
// chunk's offset and answers with an ack at the length the daemon holds. A
// write that fails is logged and answered with the length the daemon still
// holds, so the worker sends it again.
func (m *Model) reportChunk(e *workerEntry, c wire.Chunk) []wire.Frame {
	i, stale := m.fenced(e.ID, c.Job, c.Attempt)
	if stale != nil {
		return stale
	}
	id := m.queue.store.Jobs[i].ID
	have, err := appendOutput(filepath.Join(m.queue.jobDir(id), sched.LogFile), c.Offset, c.Data)
	if err != nil {
		log.For("remote").Warn("worker.chunk_failed", "worker", e.ID, "job", int64(id), "offset", c.Offset, "err", err)
	}
	return []wire.Frame{{Type: wire.TypeAck, Ack: &wire.Ack{Job: c.Job, Attempt: c.Attempt, Offset: have}}}
}

// reportExit records a worker's report that the job ended. exit.json is
// written first, through sched.WriteExit as the shim writes it: when that fails
// nothing else changes and the request is refused, so the worker, which keeps
// its exit until it is acknowledged, sends it again. Then the worker is freed,
// before the job settles, so the dependents the settle releases find it idle
// and, with its prerequisite's affinity, go to it; and the job settles as a
// local end does (settleGone, with the exit as what its pass observed), which
// ends it cancelled when a cancel was asked for, failed for a non-zero code, a
// signal or the worker's own error, and done otherwise. The worker's Error is
// exit.json's and the exit record's Error only for a job that never reported
// started (it could not start); for one that did it is the record's Failure,
// so a job stopped at the cap or for a full spool does not read as one that
// could not start. The ack carries the output the daemon holds, measured
// before the settle, and Exit.
func (m *Model) reportExit(e *workerEntry, x wire.Exit, now time.Time) ([]wire.Frame, error) {
	i, stale := m.fenced(e.ID, x.Job, x.Attempt)
	if stale != nil {
		return stale, nil
	}
	q := m.queue
	id := q.store.Jobs[i].ID
	exit := sched.Exit{Code: x.Code, Signal: x.Signal, Ended: now, MaxRSSKB: x.MaxRSSKB, Error: x.Error, CPUSeconds: x.CPUSeconds}
	started := !q.store.Jobs[i].RemoteStarted.IsZero()
	if started {
		// The worker's error for a job that ran (the cap, a full spool) is why
		// it was stopped, not a failure to start: an exit's Error reads as the
		// second (startFailed), so it goes to the record's Failure instead.
		exit.Error = ""
	}
	if err := sched.WriteExit(q.jobDir(id), exit); err != nil {
		return nil, fmt.Errorf("record job %d's exit: %w", id, err)
	}
	// The wall time is logged, not kept: the record's own start and end give it.
	log.For("remote").Info("worker.exit", "worker", e.ID, "job", int64(id), "code", x.Code, "signal", x.Signal, "wall_seconds", x.WallSeconds)
	offset := m.outputLen(id)
	m.freeWorker(e.ID, id, now)
	m.stopSnapshot(id)
	if started {
		q.store.Jobs[i].Failure = x.Error
	}
	m.settleGone(i, jobObs{id: id, gone: true, exit: &exit}, now)
	m.afterSettle()
	return []wire.Frame{{Type: wire.TypeAck, Ack: &wire.Ack{Job: x.Job, Attempt: x.Attempt, Offset: offset, Exit: true}}}, nil
}
