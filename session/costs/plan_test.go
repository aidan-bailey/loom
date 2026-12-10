package costs

import (
	"math"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/account"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

func minute(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }

// five is a sample with only the 5-hour window.
func five(at time.Time, pct float64, resets time.Time) Sample {
	return Sample{At: at, Available: true, FiveHour: &account.Window{Pct: pct, ResetsAt: resets}}
}

func sp(at time.Time, usd float64) Spend { return Spend{At: at, USD: usd} }

func fiveOf(t *testing.T, plans map[string]Plan, k string) float64 {
	t.Helper()
	p, ok := plans[k]
	require.True(t, ok, k)
	require.NotNil(t, p.FiveHour, k)
	return *p.FiveHour
}

var resets = minute(300)

func TestSplitPlan_SplitsARiseBySpend(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 10, resets), five(minute(10), 18, resets)},
		map[string][]Spend{"a": {sp(minute(2), 1), sp(minute(5), 2)}, "b": {sp(minute(7), 1)}}, nil)
	assert.Equal(t, 6.0, fiveOf(t, got, "a"))
	assert.Equal(t, 2.0, fiveOf(t, got, "b"))
	assert.Nil(t, got["a"].SevenDay, "no sample has the 7-day window")
}

func TestSplitPlan_AResetCreditsTheLaterPercentage(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 70, resets), five(minute(10), 10, resets.Add(5*time.Hour))},
		map[string][]Spend{"a": {sp(minute(5), 1)}}, nil)
	assert.Equal(t, 10.0, fiveOf(t, got, "a"))
}

func TestSplitPlan_ASampleWithNoResetsAt(t *testing.T) {
	spend := map[string][]Spend{"a": {sp(minute(5), 1)}}
	fell := SplitPlan([]Sample{five(minute(0), 70, resets), five(minute(10), 10, time.Time{})}, spend, nil)
	assert.Equal(t, 10.0, fiveOf(t, fell, "a"), "a fall without resets_at is a reset")
	rose := SplitPlan([]Sample{five(minute(0), 10, time.Time{}), five(minute(10), 25, resets)}, spend, nil)
	assert.Equal(t, 15.0, fiveOf(t, rose, "a"), "a rise without resets_at is the plain difference")
}

func TestSplitPlan_ANegativeRiseWithoutAResetCountsZero(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 40, resets), five(minute(10), 30, resets)},
		map[string][]Spend{"a": {sp(minute(5), 1)}}, nil)
	assert.Equal(t, 0.0, fiveOf(t, got, "a"))
}

func TestSplitPlan_AnIntervalWithNoSpendIsUnassigned(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 10, resets), five(minute(10), 20, resets), five(minute(20), 23, resets)},
		map[string][]Spend{"a": {sp(minute(15), 1)}}, nil)
	assert.Equal(t, 3.0, fiveOf(t, got, "a"), "the first rise is nobody's; the next is still credited")
}

func TestSplitPlan_AGapIsSplitBySpendInsideIt(t *testing.T) {
	gap := Sample{At: minute(10), Available: true} // no 5-hour window
	got := SplitPlan([]Sample{five(minute(0), 10, resets), gap, five(minute(20), 14, resets)},
		map[string][]Spend{"a": {sp(minute(5), 1)}, "b": {sp(minute(15), 3)}}, nil)
	assert.Equal(t, 1.0, fiveOf(t, got, "a"))
	assert.Equal(t, 3.0, fiveOf(t, got, "b"))
}

func TestSplitPlan_SpendAtASampleBelongsToTheIntervalEndingThere(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 10, resets), five(minute(10), 14, resets), five(minute(20), 20, resets)},
		map[string][]Spend{"a": {sp(minute(10), 1)}, "b": {sp(minute(0), 5), sp(minute(20), 1)}}, nil)
	assert.Equal(t, 4.0, fiveOf(t, got, "a"), "a's spend at 10 is in (0, 10]")
	assert.Equal(t, 6.0, fiveOf(t, got, "b"), "b's spend at 0 is in no interval; its spend at 20 in (10, 20]")
}

func TestSplitPlan_EndedSpendTakesItsPartOfTheTotal(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 10, resets), five(minute(10), 14, resets)},
		map[string][]Spend{"a": {sp(minute(5), 1)}}, []Spend{sp(minute(6), 1)})
	assert.Equal(t, 2.0, fiveOf(t, got, "a"))
}

func TestSplitPlan_ResetsAtJitterIsNotAReset(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 40, resets), five(minute(10), 42, resets.Add(30*time.Second))},
		map[string][]Spend{"a": {sp(minute(5), 1)}}, nil)
	assert.Equal(t, 2.0, fiveOf(t, got, "a"))
}

func TestSplitPlan_ASumCanPass100(t *testing.T) {
	samples := []Sample{
		five(minute(0), 0, resets), five(minute(10), 90, resets),
		five(minute(20), 80, resets.Add(5*time.Hour)), // a reset: 80 more
	}
	got := SplitPlan(samples, map[string][]Spend{"a": {sp(minute(5), 1), sp(minute(15), 1)}}, nil)
	assert.Equal(t, 170.0, fiveOf(t, got, "a"))
}

func TestSplitPlan_NoSampleOfAWindowIsNil(t *testing.T) {
	seven := Sample{At: minute(0), Available: true, SevenDay: &account.Window{Pct: 5}}
	got := SplitPlan([]Sample{seven}, map[string][]Spend{"a": nil, "b": {sp(minute(1), 1)}}, nil)
	for _, k := range []string{"a", "b"} {
		assert.Nil(t, got[k].FiveHour, k)
		require.NotNil(t, got[k].SevenDay, k)
		assert.Equal(t, 0.0, *got[k].SevenDay, "%s: one sample is a window with nothing to split yet", k)
	}
	assert.Empty(t, SplitPlan(nil, map[string][]Spend{}, nil))
}

func TestSplitPlan_IsBitEqualAcrossCalls(t *testing.T) {
	samples := []Sample{five(minute(0), 1.3, resets), five(minute(10), 7.9, resets), five(minute(20), 13.7, resets)}
	sessions := map[int][]Spend{}
	for k := 0; k < 40; k++ {
		sessions[k] = []Spend{sp(minute(1+k%9), 0.1*float64(k+1)), sp(minute(11+k%7), 1.0/3+0.7*float64(k))}
	}
	ended := []Spend{sp(minute(4), 0.7), sp(minute(15), 1.0/3)}
	want := SplitPlan(samples, sessions, ended)
	for i := 0; i < 50; i++ {
		got := SplitPlan(samples, sessions, ended)
		for k, p := range want {
			require.Equal(t, math.Float64bits(*p.FiveHour), math.Float64bits(*got[k].FiveHour), "call %d, session %d", i, k)
		}
	}
}

// TestSplitPlan_LeadingSamplesChangeNothing: samples before any live spend
// (with resets, falls and a missing window just before the spend) leave
// every share bit-equal, so the walk may start where the spend does.
func TestSplitPlan_LeadingSamplesChangeNothing(t *testing.T) {
	base := []Sample{
		{At: minute(0), Available: true, FiveHour: win(10, resets), SevenDay: win(3, time.Time{})},
		{At: minute(8), Available: true, SevenDay: win(4, time.Time{})}, // no 5-hour: the walk steps back past it
		{At: minute(10), Available: true, FiveHour: win(18, resets), SevenDay: win(5, time.Time{})},
		{At: minute(20), Available: true, FiveHour: win(30, resets)},
		{At: minute(30), Available: true, FiveHour: win(31, resets), SevenDay: win(9, time.Time{})},
	}
	live := map[string][]Spend{
		"a": {sp(minute(9), 0.3), sp(minute(10), 1), sp(minute(25), 0.7)},
		"b": {sp(minute(15), 2), sp(minute(29), 0.1)},
	}
	ended := []Spend{sp(minute(-500), 4), sp(minute(12), 0.5)}
	var leading []Sample
	for i := 0; i < 2000; i++ {
		at := minute(-2000 + i)
		s := Sample{At: at, Available: true, FiveHour: win(float64(i%97), minute(-2000+i-i%300+300))}
		if i%7 == 0 {
			s.SevenDay = win(float64(i%50), time.Time{})
		}
		if i%11 == 0 {
			s.FiveHour = nil
		}
		leading = append(leading, s)
	}

	want := SplitPlan(base, live, ended)
	got := SplitPlan(append(leading, base...), live, ended)
	for _, k := range []string{"a", "b"} {
		require.NotNil(t, want[k].FiveHour)
		require.NotNil(t, want[k].SevenDay)
		assert.Equal(t, *want[k].FiveHour, *got[k].FiveHour, k)
		assert.Equal(t, *want[k].SevenDay, *got[k].SevenDay, k)
	}
	assert.Positive(t, *got["a"].FiveHour, "the interval holding the earliest spend is still credited")
}

// A sample exactly at the earliest spend: the interval ending there holds it.
func TestSplitPlan_ASampleAtTheEarliestSpendKeepsItsInterval(t *testing.T) {
	samples := []Sample{five(minute(-50), 2, resets), five(minute(0), 10, resets), five(minute(10), 18, resets), five(minute(20), 30, resets)}
	got := SplitPlan(samples, map[string][]Spend{"a": {sp(minute(10), 1)}, "b": {sp(minute(15), 1)}}, nil)
	assert.Equal(t, 8.0, fiveOf(t, got, "a"))
	assert.Equal(t, 12.0, fiveOf(t, got, "b"))
}

func TestSplitPlan_NoLiveSpendIsZeroWhereAWindowHasSamples(t *testing.T) {
	got := SplitPlan([]Sample{five(minute(0), 1, resets), five(minute(10), 9, resets)}, map[string][]Spend{"a": nil}, []Spend{sp(minute(5), 1)})
	assert.Equal(t, 0.0, fiveOf(t, got, "a"))
	assert.Nil(t, got["a"].SevenDay)
}

// BenchmarkSplitPlan_NinetyDaysOfSamples is a steady daemon's pass for one
// account: 90 days of 2-minute samples and 50 sessions spending over the
// last day.
func BenchmarkSplitPlan_NinetyDaysOfSamples(b *testing.B) {
	end := t0
	var samples []Sample
	for i := 0; i < 90*720; i++ {
		at := end.Add(-time.Duration(90*720-i) * 2 * time.Minute)
		samples = append(samples, Sample{At: at, Available: true, FiveHour: win(float64(i%100), at.Truncate(5*time.Hour).Add(5*time.Hour)), SevenDay: win(float64(i%100)/7, time.Time{})})
	}
	sessions := map[int][]Spend{}
	for k := 0; k < 50; k++ {
		for j := 0; j < 500; j++ {
			sessions[k] = append(sessions[k], sp(end.Add(-time.Duration(j*170+k)*time.Second), 0.01))
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		SplitPlan(samples, sessions, nil)
	}
}
