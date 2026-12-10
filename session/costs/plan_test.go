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
