package costs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/account"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func win(pct float64, resets time.Time) *account.Window {
	return &account.Window{Pct: pct, ResetsAt: resets}
}

func TestStore_RoundTrips(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "usage")}
	a := []Sample{
		{At: minute(10), Available: true, FiveHour: win(12.5, minute(300)), SevenDay: nil},
		{At: minute(0), Available: false},
	}
	require.NoError(t, s.AppendSamples("default", a))
	require.NoError(t, s.AppendSamples("work", []Sample{{At: minute(5), Available: true, SevenDay: win(40, time.Time{})}}))
	require.NoError(t, s.AppendSamples("default", []Sample{{At: minute(5), Available: true, FiveHour: win(3, minute(300))}}))

	got, err := s.LoadSamples()
	require.NoError(t, err)
	assert.Equal(t, map[string][]Sample{
		"default": {a[1], {At: minute(5), Available: true, FiveHour: win(3, minute(300))}, a[0]},
		"work":    {{At: minute(5), Available: true, SevenDay: win(40, time.Time{})}},
	}, got, "per account, sorted by At")

	e := Ended{Account: "default", Session: 7, Title: "fix it", At: minute(60),
		Spend: []Spend{sp(minute(1).Add(30*time.Second), 1.25), sp(minute(2), 0.5)}}
	require.NoError(t, s.AppendEnded(e))
	ended, err := s.LoadEnded()
	require.NoError(t, err)
	assert.Equal(t, []Ended{e}, ended)

	info, err := os.Stat(s.Dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	for _, name := range []string{samplesFile, endedFile} {
		info, err := os.Stat(filepath.Join(s.Dir, name))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
		data, err := os.ReadFile(filepath.Join(s.Dir, name))
		require.NoError(t, err)
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			assert.True(t, strings.HasPrefix(line, `{"v":1,`), line)
		}
	}
}

func TestStore_LoadsNothingFromAMissingDir(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "none")}
	samples, err := s.LoadSamples()
	require.NoError(t, err)
	assert.Empty(t, samples)
	ended, err := s.LoadEnded()
	require.NoError(t, err)
	assert.Empty(t, ended)
}

func TestStore_UnreadLinesAreKeptAndBlockCompaction(t *testing.T) {
	for _, name := range []string{samplesFile, endedFile} {
		t.Run(name, func(t *testing.T) {
			s := Store{Dir: t.TempDir()}
			require.NoError(t, s.AppendSamples("a", []Sample{
				{At: minute(0), Available: true, FiveHour: win(1, time.Time{})},
				{At: minute(10), Available: true, FiveHour: win(2, time.Time{})},
			}))
			require.NoError(t, s.AppendEnded(Ended{Account: "a", Session: 1, At: minute(20), Spend: []Spend{sp(minute(5), 1)}}))
			path := filepath.Join(s.Dir, name)
			fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
			require.NoError(t, err)
			_, err = fh.WriteString("{not json\n" + `{"v":2,"account":"a","at":"2026-12-10T10:00:00Z"}` + "\n")
			require.NoError(t, err)
			require.NoError(t, fh.Close())
			before, err := os.ReadFile(path)
			require.NoError(t, err)

			samples, sErr := s.LoadSamples()
			ended, eErr := s.LoadEnded()
			assert.Len(t, samples["a"], 2, "the good lines still load")
			assert.Len(t, ended, 1)
			loadErr := sErr
			if name == endedFile {
				loadErr = eErr
			}
			assert.True(t, errors.Is(loadErr, ErrUnreadLines), "%v", loadErr)
			assert.Contains(t, loadErr.Error(), "2 in "+name)

			assert.Error(t, s.Compact(minute(15)), "a file with unread lines is never rewritten")
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after))
		})
	}
}

func TestStore_CompactPrunesBeforeTheLastSampleAtTheCutoff(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	require.NoError(t, s.AppendSamples("a", []Sample{
		{At: minute(0), Available: true, FiveHour: win(1, time.Time{})},
		{At: minute(10), Available: true, FiveHour: win(2, time.Time{})},
		{At: minute(20), Available: true, FiveHour: win(3, time.Time{})},
		{At: minute(30), Available: true, FiveHour: win(4, time.Time{})},
	}))
	require.NoError(t, s.AppendSamples("b", []Sample{
		{At: minute(40), Available: true, FiveHour: win(1, time.Time{})},
		{At: minute(50), Available: true, FiveHour: win(2, time.Time{})},
	}))
	require.NoError(t, s.AppendEnded(Ended{Account: "a", Session: 1, At: minute(60),
		Spend: []Spend{sp(minute(15), 1), sp(minute(20), 1), sp(minute(25), 1)}}))
	require.NoError(t, s.AppendEnded(Ended{Account: "a", Session: 2, At: minute(60), Spend: []Spend{sp(minute(5), 1)}}))
	require.NoError(t, s.AppendEnded(Ended{Account: "b", Session: 3, At: minute(60), Spend: []Spend{sp(minute(5), 1)}}))

	require.NoError(t, s.Compact(minute(25)))

	samples, err := s.LoadSamples()
	require.NoError(t, err)
	var ats []time.Time
	for _, smp := range samples["a"] {
		ats = append(ats, smp.At)
	}
	assert.Equal(t, []time.Time{minute(20), minute(30)}, ats, "a keeps its last sample at or before the cutoff and later")
	assert.Len(t, samples["b"], 2, "b has no sample at or before the cutoff: nothing of it goes")
	ended, err := s.LoadEnded()
	require.NoError(t, err)
	assert.Equal(t, []Ended{
		{Account: "a", Session: 1, At: minute(60), Spend: []Spend{sp(minute(25), 1)}},
		{Account: "b", Session: 3, At: minute(60), Spend: []Spend{sp(minute(5), 1)}},
	}, ended, "points at or before keep go, and an entry left with none")
}

func TestStore_CompactCollapsesRunsOfEqualSamples(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	same := func(at int) Sample {
		return Sample{At: minute(at), Available: true, FiveHour: win(5, minute(300)), SevenDay: win(9, time.Time{})}
	}
	other := Sample{At: minute(40), Available: true, FiveHour: win(5, minute(300))} // no 7-day window
	unavailable := same(50)
	unavailable.Available = false
	require.NoError(t, s.AppendSamples("a", []Sample{same(0), same(10), same(20), same(30), other, unavailable, same(60)}))

	require.NoError(t, s.Compact(minute(-1)))

	samples, err := s.LoadSamples()
	require.NoError(t, err)
	var ats []time.Time
	for _, smp := range samples["a"] {
		ats = append(ats, smp.At)
	}
	assert.Equal(t, []time.Time{minute(0), minute(30), minute(40), minute(50), minute(60)}, ats)

	path := filepath.Join(s.Dir, samplesFile)
	before, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, s.Compact(minute(-1)))
	after, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "nothing changed, so nothing is rewritten")
}

func TestStore_CompactLeavesTheEstimateUnchanged(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	r1, r2 := minute(300), minute(600)
	require.NoError(t, s.AppendSamples("a", []Sample{
		{At: minute(0), Available: true, FiveHour: win(1, r1), SevenDay: win(10, time.Time{})},
		{At: minute(10), Available: true, FiveHour: win(4, r1), SevenDay: win(11, time.Time{})},
		{At: minute(20), Available: true, FiveHour: win(4, r1), SevenDay: win(11, time.Time{})},
		{At: minute(30), Available: true, FiveHour: win(4, r1), SevenDay: win(11, time.Time{})},
		{At: minute(40), Available: true, FiveHour: win(9, r1), SevenDay: win(13, time.Time{})},
		{At: minute(50), Available: true},
		{At: minute(60), Available: true, FiveHour: win(2, r2), SevenDay: win(14, time.Time{})},
		{At: minute(70), Available: true, FiveHour: win(6, r2), SevenDay: win(15, time.Time{})},
	}))
	require.NoError(t, s.AppendEnded(Ended{Account: "a", Session: 1, At: minute(80),
		Spend: []Spend{sp(minute(5), 0.5), sp(minute(15), 0.25), sp(minute(35), 1), sp(minute(65), 0.5)}}))
	require.NoError(t, s.AppendEnded(Ended{Account: "a", Session: 2, At: minute(80), Spend: []Spend{sp(minute(8), 2)}}))
	live := map[string][]Spend{
		"x": {sp(minute(36), 0.5), sp(minute(55), 1), sp(minute(70), 0.25)},
		"y": {sp(minute(38), 1.5), sp(minute(66), 0.75)},
	}
	estimate := func() map[string]Plan {
		samples, err := s.LoadSamples()
		require.NoError(t, err)
		ended, err := s.LoadEnded()
		require.NoError(t, err)
		var gone []Spend
		for _, e := range ended {
			gone = append(gone, e.Spend...)
		}
		return SplitPlan(samples["a"], live, gone)
	}
	want := estimate()

	require.NoError(t, s.Compact(minute(35))) // at or before every live session's first spend

	samples, err := s.LoadSamples()
	require.NoError(t, err)
	require.Less(t, len(samples["a"]), 8, "the compaction dropped something")
	assert.Equal(t, want, estimate())
}

func TestBucket(t *testing.T) {
	samples := []time.Time{minute(10), minute(20), minute(30)}
	got := Bucket([]Spend{
		sp(minute(15), 0.25),
		sp(minute(12), 0.5),
		sp(minute(20), 1), // at a sample: the interval ending there
		sp(minute(25), 2),
		sp(minute(5), 4),  // before the first sample
		sp(minute(10), 8), // at the first sample: before it too
		sp(minute(31), 16),
		sp(minute(40), 32), // after the last sample: one point
	}, samples)
	assert.Equal(t, []Spend{
		sp(minute(10), 12),
		sp(minute(20), 1.75),
		sp(minute(25), 2),
		sp(minute(40), 48),
	}, got)
	assert.Empty(t, Bucket(nil, samples))
	assert.Equal(t, []Spend{sp(minute(40), 63)}, Bucket([]Spend{sp(minute(15), 31), sp(minute(40), 32)}, nil), "no sample: one point")
}

// TestBucket_KeepsTheSplitExact: the ended spend bucketed by the samples
// gives every live session the share the unbucketed spend gave, whichever
// window, after compaction too.
func TestBucket_KeepsTheSplitExact(t *testing.T) {
	samples := []Sample{
		{At: minute(0), Available: true, FiveHour: win(10, time.Time{}), SevenDay: win(1, time.Time{})},
		{At: minute(10), Available: true, FiveHour: win(14, time.Time{})},
		{At: minute(20), Available: true, FiveHour: win(20, time.Time{}), SevenDay: win(5, time.Time{})},
	}
	live := map[string][]Spend{"live": {sp(minute(5), 1), sp(minute(15), 3)}}
	ended := []Spend{sp(minute(9), 1), sp(minute(10), 2), sp(minute(11), 1), sp(minute(19), 1), sp(minute(25), 7)}
	var times []time.Time
	for _, s := range samples {
		times = append(times, s.At)
	}

	want := SplitPlan(samples, live, ended)
	got := SplitPlan(samples, live, Bucket(ended, times))
	assert.InDelta(t, *want["live"].FiveHour, *got["live"].FiveHour, 1e-12)
	assert.InDelta(t, *want["live"].SevenDay, *got["live"].SevenDay, 1e-12)
	assert.Len(t, Bucket(ended, times), 3)
}
