package costs

import (
	"fmt"
	"sort"
	"time"

	"github.com/aidan-bailey/loom/account"
)

// Sample is one account usage probe as it is stored.
type Sample struct {
	At                 time.Time
	Available          bool
	FiveHour, SevenDay *account.Window
}

// resetSlack is how far resets_at must move forward between two samples to
// count as a reset: a real reset moves it by a whole window, and sub-minute
// jitter would otherwise re-credit the whole percentage.
const resetSlack = time.Minute

// SplitPlan estimates each session's share of the plan windows from one
// account's samples. Each rise of a window's percentage between two
// consecutive samples that have it is split across the sessions by their
// spend in that interval (after the first sample, up to and at the second).
// ended is killed sessions' spend: it counts in each interval's total and is
// credited to no one. A window no sample has is nil for every session; one
// some sample has is at least 0.
func SplitPlan[K comparable](samples []Sample, sessions map[K][]Spend, ended []Spend) map[K]Plan {
	byTime := func(s []Sample) func(i, j int) bool { return func(i, j int) bool { return s[i].At.Before(s[j].At) } }
	sorted := samples // the daemon's are sorted already: no copy then
	if !sort.SliceIsSorted(sorted, byTime(sorted)) {
		sorted = append([]Sample(nil), samples...)
		sort.SliceStable(sorted, byTime(sorted))
	}
	live := make([]keyed[K], 0, len(sessions))
	for k, s := range sessions {
		live = append(live, keyed[K]{k, newSpendLine(s)})
	}
	// A fixed order, not the map's: float sums in another order can differ
	// by an ulp, and a restart must give the same figures.
	sort.SliceStable(live, func(i, j int) bool { return fmt.Sprint(live[i].key) < fmt.Sprint(live[j].key) })
	gone := newSpendLine(ended)

	fiveHour := splitWindow(sorted, func(s Sample) *account.Window { return s.FiveHour }, live, gone)
	sevenDay := splitWindow(sorted, func(s Sample) *account.Window { return s.SevenDay }, live, gone)
	out := make(map[K]Plan, len(sessions))
	for k := range sessions {
		var p Plan
		if fiveHour != nil {
			v := fiveHour[k]
			p.FiveHour = &v
		}
		if sevenDay != nil {
			v := sevenDay[k]
			p.SevenDay = &v
		}
		out[k] = p
	}
	return out
}

// splitWindow is one window's shares, nil when no sample has the window.
// samples are sorted by time. The walk starts at the last sample with the
// window before the earliest live spend: an interval ending before it holds
// no live spend and credits no one, so skipping it changes no share, and
// the walk is bounded by the live sessions' lifetimes, not by how many
// samples the daemon has kept.
func splitWindow[K comparable](samples []Sample, window func(Sample) *account.Window, live []keyed[K], gone spendLine) map[K]float64 {
	type point struct {
		at time.Time
		w  account.Window
	}
	has := false
	for _, s := range samples {
		if window(s) != nil {
			has = true
			break
		}
	}
	if !has {
		return nil
	}
	shares := make(map[K]float64, len(live))
	for _, s := range live {
		shares[s.key] = 0
	}
	var earliest time.Time
	for _, s := range live {
		if len(s.line.at) > 0 && (earliest.IsZero() || s.line.at[0].Before(earliest)) {
			earliest = s.line.at[0]
		}
	}
	if earliest.IsZero() {
		return shares // no live spend: nothing to credit
	}
	// The first sample at or after the earliest spend, then back to the
	// last one before it that has the window: the interval (a, b] holding
	// the earliest spend starts there.
	start := sort.Search(len(samples), func(i int) bool { return !samples[i].At.Before(earliest) })
	for start > 0 {
		start--
		if window(samples[start]) != nil {
			break
		}
	}
	var points []point
	for _, s := range samples[start:] {
		if w := window(s); w != nil {
			points = append(points, point{s.At, *w})
		}
	}
	spent := make([]float64, len(live))
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		var reset bool
		if !a.w.ResetsAt.IsZero() && !b.w.ResetsAt.IsZero() {
			reset = b.w.ResetsAt.Sub(a.w.ResetsAt) > resetSlack
		} else {
			reset = b.w.Pct < a.w.Pct
		}
		rise := b.w.Pct - a.w.Pct
		if reset {
			rise = b.w.Pct
		}
		if rise <= 0 {
			continue
		}
		total := gone.between(a.at, b.at)
		for j, s := range live {
			spent[j] = s.line.between(a.at, b.at)
			total += spent[j]
		}
		if total <= 0 {
			continue // no spend to split it by: unassigned
		}
		for j, s := range live {
			shares[s.key] += rise * spent[j] / total
		}
	}
	return shares
}

// keyed is one session's spend line.
type keyed[K comparable] struct {
	key  K
	line spendLine
}

// spendLine is spend sorted by time with prefix sums, for summing an
// interval in O(log n).
type spendLine struct {
	at  []time.Time
	sum []float64 // sum[i] is the spend of the first i points
}

func newSpendLine(spend []Spend) spendLine {
	s := append([]Spend(nil), spend...)
	sort.SliceStable(s, func(i, j int) bool { return s[i].At.Before(s[j].At) })
	l := spendLine{at: make([]time.Time, len(s)), sum: make([]float64, len(s)+1)}
	for i, p := range s {
		l.at[i] = p.At
		l.sum[i+1] = l.sum[i] + p.USD
	}
	return l
}

// between is the spend with from < At <= to.
func (l spendLine) between(from, to time.Time) float64 {
	upTo := func(t time.Time) int { // the count of points at or before t
		return sort.Search(len(l.at), func(i int) bool { return l.at[i].After(t) })
	}
	return l.sum[upTo(to)] - l.sum[upTo(from)]
}
