package sched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// shrinkFixture is a contained job on a typed 10 GB claim that no run has
// measured, sampled just now and at most at 2 GB, under a policy that
// releases what a job leaves unused.
type shrinkFixture struct {
	rec Record
	b   *Belief
	t   *Trace
	p   Policy
}

// shrinkLeast is the least the fixture's job counts at: its 2 GB × 1.3, with
// the 15% margin.
const shrinkLeast int64 = 3135242

func newShrinkFixture() *shrinkFixture {
	return &shrinkFixture{
		rec: Record{ID: 1, State: Running, Cgroup: "/loom.slice/loom-ab-job-1-1.scope", Claim: Claim{CPUs: 2, MemoryGB: 10},
			Sources: ClaimSources{CPUs: SourceExplicit, Memory: SourceExplicit}, PeakRSSKB: 2 << 20},
		t: &Trace{Points: []TracePoint{{X: 5, RSSKB: 1 << 20, At: t0}}, Last: t0},
		p: Policy{ReleaseUnused: true},
	}
}

// after is what the job's 10 GB reservation counts at once it has run for ran.
func (f *shrinkFixture) after(ran time.Duration) int64 {
	f.rec.Started = t0.Add(-ran)
	return Shrink(f.rec, f.b, f.t, 10<<20, f.p, t0)
}

func TestShrink_FallsTowardsWhatTheJobHasUsed(t *testing.T) {
	for _, tc := range []struct {
		ran  time.Duration
		want int64
	}{
		{0, 10 << 20},
		{3 * time.Minute, 10 << 20},
		{5 * time.Minute, 5 << 20},
		{6 * time.Minute, 3707276}, // 10 GB ÷ 2^1.5
		{7 * time.Minute, shrinkLeast},
		{21 * 24 * time.Hour, shrinkLeast},
	} {
		assert.Equal(t, tc.want, newShrinkFixture().after(tc.ran), tc.ran.String())
	}
}

func TestShrink_FollowsTheJobsHighestUse(t *testing.T) {
	f := newShrinkFixture()
	f.rec.PeakRSSKB = 4 << 20
	assert.Equal(t, int64(6270485), f.after(20*time.Minute), "4 GB × 1.3 with the margin: a job that grows takes back what it needs")
	f.rec.PeakRSSKB = 8 << 20
	assert.Equal(t, int64(10<<20), f.after(20*time.Minute), "never above what it reserved")
}

func TestShrink_KeepsRoomForTheCommandsUsualPeak(t *testing.T) {
	f := newShrinkFixture()
	f.b = &Belief{Runs: []Run{{Outcome: OutcomeDone, PeakKB: 5 << 20}, {Outcome: OutcomeDone, PeakKB: 5 << 20}}}
	assert.Equal(t, shrinkLeast, f.after(20*time.Minute), "two runs say nothing of a usual one")
	f.b.Runs = append(f.b.Runs, f.b.Runs[0])
	assert.Equal(t, WithMarginKB(5<<20), f.after(20*time.Minute))
}

// Each doubt about what the job has used keeps its whole reservation.
func TestShrink_AnyDoubtKeepsTheReservation(t *testing.T) {
	for name, spoil := range map[string]func(f *shrinkFixture){
		"switched off":              func(f *shrinkFixture) { f.p.ReleaseUnused = false },
		"outside its scope":         func(f *shrinkFixture) { f.rec.Cgroup = "" },
		"adopted":                   func(f *shrinkFixture) { f.rec.Adopted = true },
		"laddered":                  func(f *shrinkFixture) { f.rec.Laddered = true },
		"at its last attempt":       func(f *shrinkFixture) { f.rec.Requeues = MaxRequeues },
		"never sampled":             func(f *shrinkFixture) { f.t = nil },
		"a stale sample":            func(f *shrinkFixture) { f.t.Last = t0.Add(-traceGap - time.Second) },
		"a gap between samples":     func(f *shrinkFixture) { f.t.Incomplete = true },
		"only ever sampled at 0 GB": func(f *shrinkFixture) { f.rec.PeakRSSKB = 0 },
	} {
		f := newShrinkFixture()
		spoil(f)
		assert.Equal(t, int64(10<<20), f.after(20*time.Minute), name)
	}
}

// The jobs beside each doubt, which do shrink.
func TestShrink_TheOtherSideOfEachDoubt(t *testing.T) {
	for name, adjust := range map[string]func(f *shrinkFixture){
		"a learned claim":         func(f *shrinkFixture) { f.rec.Sources = ClaimSources{CPUs: SourceLearned, Memory: SourceLearned} },
		"a borrower":              func(f *shrinkFixture) { f.rec.Borrower = true },
		"requeued once":           func(f *shrinkFixture) { f.rec.Requeues = MaxRequeues - 1 },
		"a sample 30 seconds old": func(f *shrinkFixture) { f.t.Last = t0.Add(-traceGap) },
	} {
		f := newShrinkFixture()
		adjust(f)
		assert.Equal(t, shrinkLeast, f.after(20*time.Minute), name)
	}
}
