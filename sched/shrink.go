package sched

import (
	"math"
	"time"
)

// The shrink's rule: once a job has run shrinkAfter, its reservation halves
// every shrinkHalf, down to shrinkRoom times the most the job has used, with
// the margin.
const (
	shrinkAfter = 3 * time.Minute
	shrinkHalf  = 2 * time.Minute
	shrinkRoom  = 1.3
)

// Shrink is what running job rec's reservation of kb, its claim or its hold,
// counts at now: the longer the job runs without using it, the less, a typed
// claim's included, since a claim is a guess and what a job has used is not.
// It goes by the job's highest use so far, never its use now, which is low
// between two phases, and keeps room for the usual peak of b, rec's belief
// (nil for none). Any doubt about that highest use (shrinkable) leaves kb
// whole. t is rec's trace, nil for none.
func Shrink(rec Record, b *Belief, t *Trace, kb int64, p Policy, now time.Time) int64 {
	over := now.Sub(rec.Started) - shrinkAfter
	if over <= 0 || !shrinkable(rec, t, p, now) {
		return kb
	}
	usual, _ := UsualPeakKB(b)
	least := max(usual, WithMarginKB(int64(float64(rec.PeakRSSKB)*shrinkRoom)))
	halved := int64(float64(kb) * math.Exp2(-over.Seconds()/shrinkHalf.Seconds()))
	return min(kb, max(least, halved))
}

// shrinkable reports whether rec's PeakRSSKB is good evidence of what it
// needs, with the switch on: a job in its scope, sampled just now and with
// no gap, that no restarted daemon adopted (its earlier peak is lost) and
// nothing squeezed or froze (Laddered: its use was held down). A job on its
// last attempt runs at its full claim.
func shrinkable(rec Record, t *Trace, p Policy, now time.Time) bool {
	return p.ReleaseUnused && rec.Cgroup != "" && !rec.Adopted && !rec.Laddered && rec.Requeues < MaxRequeues &&
		rec.PeakRSSKB > 0 && t.Fresh(now) && !t.Incomplete
}
