package core

import (
	"time"

	"github.com/aidan-bailey/loom/sched"
)

// kbPerGB is a GB in KB.
const kbPerGB = 1 << 20

// usualOf is a job's usual duration at its claimed cores, and whether it has
// one (the view's forecast and greedy admission share it).
func (m *Model) usualOf(r sched.Record) (time.Duration, bool) {
	q := m.queue
	u, _, n, src := sched.Usual(q.beliefOf(r.Signature), q.poolOf(r.Signature), r.Claim.CPUs)
	return u, n > 0 || src == sched.DurationPrior
}

// greedyInputs is what greedy admission needs now (cgroup spec §7), and
// false in fallback mode or when the host's memory can't be read. It reads
// MemAvailable fresh (a /proc file, no process), since an idle queue has no
// pass to read it.
func (m *Model) greedyInputs(p sched.Policy, now time.Time) (sched.Greedy, bool) {
	q := m.queue
	if q.containWhy(p) != "" {
		return sched.Greedy{}, false
	}
	avail, err := readMemAvailable()
	if err != nil || avail <= 0 {
		return sched.Greedy{}, false
	}
	fallback := m.hostUsual()
	expect := func(r sched.Record) time.Duration {
		if d, ok := m.usualOf(r); ok && d > 0 {
			return d
		}
		return fallback
	}
	g := sched.Greedy{Running: map[sched.JobID]sched.Prediction{}, Used: map[sched.JobID]int64{}, Limits: m.queue.limits}
	var used int64
	for i := range q.store.Jobs {
		rec := q.store.Jobs[i]
		// The fit counts no agent or run job, so their memory, already gone
		// from MemAvailable, is no room either; nor a job a worker holds,
		// which uses none of this host's.
		if rec.State != sched.Running || sched.Unclaimed(rec.Kind) || rec.Remote() {
			continue
		}
		used += q.usage[rec.ID].RSSKB
		if u, ok := q.usage[rec.ID]; ok {
			g.Used[rec.ID] = u.RSSKB
		}
		g.Running[rec.ID] = m.predictRunning(rec, now, expect)
	}
	g.BudgetKB = sched.Budget(used, avail, p)
	g.Tight = sched.Tight(avail, int64(p.ReserveGB)*kbPerGB)
	g.Holdoff = m.ladderHoldoff()
	g.Predict = func(r sched.Record, start time.Time) sched.Prediction { return m.predictNew(r, start, expect) }
	if q.slice != nil {
		g.CPUPressure = q.slice.CPUPressure
	}
	return g, true
}

// predictRunning is a running job's prediction from now (cgroup spec §7.2):
// a contained job whose command has curves follows them from its progress;
// any other counts flat at its hold or claim, less what it has gone without
// using (sched.Shrink), until its expected end, usually at its command's
// usual peak (withUsualPeak); and a job using more than predicted counts
// flat at its use plus the margin, and one using less at least that usually
// (usual plus one worst spec).
func (m *Model) predictRunning(rec sched.Record, now time.Time, expect func(sched.Record) time.Duration) sched.Prediction {
	q := m.queue
	if rec.Paused() {
		// Flat at its use until the owner resumes it (job controls spec
		// §7.2); its claim before a sample.
		used := q.usage[rec.ID].RSSKB
		if used <= 0 {
			used = int64(rec.Claim.MemoryGB) * kbPerGB
		}
		return sched.PausedPrediction(used, now)
	}
	// A lent job's progress stood still while it was frozen (memory
	// borrowing spec §6.4), and a paused one's (job controls spec §7.3).
	end := rec.Started.Add(expect(rec) + rec.LentFor(now) + rec.PausedFor(now))
	if !end.After(now) {
		end = now.Add(time.Minute)
	}
	var pred sched.Prediction
	ok := false
	tr, b := q.traces[rec.ID], q.beliefOf(rec.Signature)
	if rec.Cgroup != "" && !rec.Adopted && rec.Rung == "" && rec.Requeues < sched.MaxRequeues && tr != nil && len(tr.Points) > 0 {
		pred, ok = sched.Predict(sched.CurvedRuns(b), tr.Points[len(tr.Points)-1].X, now)
	}
	if !ok {
		gb := rec.Claim.MemoryGB
		if h, held := q.holding[rec.ID]; held {
			gb = h.MemoryGB
		}
		kb := sched.Shrink(rec, b, tr, int64(gb)*kbPerGB, q.policy, now)
		pred = m.withUsualPeak(rec, sched.Flat(kb, now, end))
	}
	if use := sched.WithMarginKB(q.usage[rec.ID].RSSKB); use > pred.At(now) {
		pred = sched.Flat(use, now, later(end, pred.End()))
	} else {
		pred = pred.UsualAtLeast(use)
	}
	return pred
}

// predictNew is a job's prediction from start: its command's curves, or flat
// at its claim for its expected duration, usually at its command's usual
// peak (withUsualPeak).
func (m *Model) predictNew(r sched.Record, start time.Time, expect func(sched.Record) time.Duration) sched.Prediction {
	if r.Requeues < sched.MaxRequeues {
		if pred, ok := sched.Predict(sched.CurvedRuns(m.queue.beliefOf(r.Signature)), 0, start); ok {
			return pred
		}
	}
	return m.withUsualPeak(r, sched.Flat(int64(r.Claim.MemoryGB)*kbPerGB, start, start.Add(expect(r))))
}

// withUsualPeak is flat prediction p with its usual level at the usual peak
// of r's own runs (sched.UsualPeakKB; usual plus one worst spec), or p as it
// is for a job with none, one the ladder holds, and one requeued
// MaxRequeues times, which runs at its full claim.
func (m *Model) withUsualPeak(r sched.Record, p sched.Prediction) sched.Prediction {
	if r.Rung != "" || r.Requeues >= sched.MaxRequeues {
		return p
	}
	if kb, ok := sched.UsualPeakKB(m.queue.beliefOf(r.Signature)); ok {
		return p.UsualAtMost(kb)
	}
	return p
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
