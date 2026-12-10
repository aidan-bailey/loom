package costs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/aidan-bailey/loom/account"
)

const (
	samplesFile  = "samples.jsonl"
	endedFile    = "ended.jsonl"
	storeVersion = 1
)

// ErrUnreadLines is returned, wrapped with a count, by a load that skipped
// lines it couldn't decode or that a newer loom wrote. The good lines are
// still returned, and Compact refuses to rewrite the file.
var ErrUnreadLines = errors.New("costs: lines left unread")

// Store persists account usage samples and killed sessions' spend under
// Dir (<global dir>/usage), as JSON lines.
type Store struct{ Dir string }

// Ended is a killed session's spend, bucketed by its account's sample
// intervals (Bucket).
type Ended struct {
	Account string
	Session int64 // the InstanceID it had
	Title   string
	At      time.Time // when it was recorded
	Spend   []Spend   // one point per sample interval that had spend, stamped with its last request
}

type windowLine struct {
	Pct      float64 `json:"pct"`
	ResetsAt string  `json:"resets_at"` // RFC 3339, "" when none
}

type sampleLine struct {
	V         int         `json:"v"`
	Account   string      `json:"account"`
	At        time.Time   `json:"at"`
	Available bool        `json:"available"`
	FiveHour  *windowLine `json:"five_hour"`
	SevenDay  *windowLine `json:"seven_day"`
}

type endedLine struct {
	V       int       `json:"v"`
	Account string    `json:"account"`
	Session int64     `json:"session"`
	Title   string    `json:"title"`
	At      time.Time `json:"at"`
	Spend   [][2]any  `json:"spend"`
}

// AppendSamples appends account's samples to samples.jsonl.
func (s Store) AppendSamples(acct string, samples []Sample) error {
	var buf bytes.Buffer
	for _, smp := range samples {
		b, err := json.Marshal(sampleLineOf(acct, smp))
		if err != nil {
			return fmt.Errorf("costs: encode sample: %w", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return s.appendLines(samplesFile, buf.Bytes())
}

// LoadSamples reads samples.jsonl: each account's samples sorted by At. A
// missing file is no samples. Lines it can't read are skipped and reported
// as ErrUnreadLines beside the rest.
func (s Store) LoadSamples() (map[string][]Sample, error) {
	recs, err := s.readSamples()
	out := map[string][]Sample{}
	for _, r := range recs {
		out[r.account] = append(out[r.account], r.sample)
	}
	for _, list := range out {
		sort.SliceStable(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })
	}
	return out, err
}

// AppendEnded appends e to ended.jsonl.
func (s Store) AppendEnded(e Ended) error {
	b, err := json.Marshal(endedLineOf(e))
	if err != nil {
		return fmt.Errorf("costs: encode ended session: %w", err)
	}
	return s.appendLines(endedFile, append(b, '\n'))
}

// LoadEnded reads ended.jsonl in file order. A missing file is none. Lines
// it can't read are skipped and reported as ErrUnreadLines beside the rest.
func (s Store) LoadEnded() ([]Ended, error) {
	var out []Ended
	unread, err := s.readLines(endedFile, func(line []byte) bool {
		e, ok := decodeEnded(line)
		if ok {
			out = append(out, e)
		}
		return ok
	})
	if err != nil {
		return out, err
	}
	return out, unreadError(unread, endedFile)
}

// Compact drops what no estimate from cutoff on can read and rewrites both
// files. Per account, keep is the time of the latest sample at or before
// cutoff (none: nothing of that account is dropped); its samples before keep
// go, as do its ended spend points at or before keep and ended entries left
// with none. Then a sample equal to both its neighbours (Available, and each
// window's presence, Pct and ResetsAt) goes: both intervals it bounds rise
// by 0. A file is rewritten, atomically, only when something changed, and
// never while either file has lines Load couldn't read. It reads, then
// renames over, the files, so it must not run concurrently with
// AppendSamples or AppendEnded: an append in between would be lost.
func (s Store) Compact(cutoff time.Time) error {
	samples, err := s.readSamples()
	if err != nil {
		return fmt.Errorf("costs: compact: %w", err)
	}
	ended, err := s.LoadEnded()
	if err != nil {
		return fmt.Errorf("costs: compact: %w", err)
	}

	byAccount := map[string][]int{} // indexes into samples, sorted by At
	for i, r := range samples {
		byAccount[r.account] = append(byAccount[r.account], i)
	}
	drop := make([]bool, len(samples))
	keepAt := map[string]time.Time{}
	for acct, idx := range byAccount {
		sort.SliceStable(idx, func(a, b int) bool { return samples[idx[a]].sample.At.Before(samples[idx[b]].sample.At) })
		var keep time.Time
		found := false
		for _, i := range idx {
			if at := samples[i].sample.At; !at.After(cutoff) {
				keep, found = at, true
			}
		}
		if found {
			keepAt[acct] = keep
			for _, i := range idx {
				if samples[i].sample.At.Before(keep) {
					drop[i] = true
				}
			}
		}
		var left []int
		for _, i := range idx {
			if !drop[i] {
				left = append(left, i)
			}
		}
		for j := 1; j+1 < len(left); j++ {
			mid := samples[left[j]].sample
			if sameSample(samples[left[j-1]].sample, mid) && sameSample(mid, samples[left[j+1]].sample) {
				drop[left[j]] = true
			}
		}
	}

	samplesChanged := false
	var sampleBuf bytes.Buffer
	for i, r := range samples {
		if drop[i] {
			samplesChanged = true
			continue
		}
		b, err := json.Marshal(sampleLineOf(r.account, r.sample))
		if err != nil {
			return fmt.Errorf("costs: compact: %w", err)
		}
		sampleBuf.Write(b)
		sampleBuf.WriteByte('\n')
	}

	endedChanged := false
	var endedBuf bytes.Buffer
	for _, e := range ended {
		if keep, ok := keepAt[e.Account]; ok {
			var kept []Spend
			for _, p := range e.Spend {
				if p.At.After(keep) {
					kept = append(kept, p)
				}
			}
			if len(kept) != len(e.Spend) {
				endedChanged = true
				e.Spend = kept
			}
			if len(kept) == 0 {
				endedChanged = true
				continue
			}
		}
		b, err := json.Marshal(endedLineOf(e))
		if err != nil {
			return fmt.Errorf("costs: compact: %w", err)
		}
		endedBuf.Write(b)
		endedBuf.WriteByte('\n')
	}

	if samplesChanged {
		if err := s.replace(samplesFile, sampleBuf.Bytes()); err != nil {
			return err
		}
	}
	if endedChanged {
		if err := s.replace(endedFile, endedBuf.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// Bucket sums spend by the intervals between boundaries (the account's
// sample times, sorted ascending): one point per interval that had spend,
// stamped with its last request and holding its spend summed, in time
// order. An interval is (a, b], so spend at a sample's time belongs to the
// interval ending there; spend at or before the first boundary is one
// point, and spend after the last another. Every window's samples are a
// subset of the account's, and later samples come after the spend, so a
// point stays in the interval its requests were in for every window and
// SplitPlan credits it as it did the requests.
func Bucket(spend []Spend, boundaries []time.Time) []Spend {
	s := append([]Spend(nil), spend...)
	sort.SliceStable(s, func(i, j int) bool { return s[i].At.Before(s[j].At) })
	interval := func(at time.Time) int { // the count of boundaries before at
		return sort.Search(len(boundaries), func(i int) bool { return !boundaries[i].Before(at) })
	}
	var out []Spend
	last := -1
	for _, p := range s {
		k := interval(p.At)
		if n := len(out); n > 0 && k == last {
			out[n-1].At = p.At
			out[n-1].USD += p.USD
			continue
		}
		out = append(out, p)
		last = k
	}
	return out
}

func sameSample(a, b Sample) bool {
	return a.Available == b.Available && sameWindow(a.FiveHour, b.FiveHour) && sameWindow(a.SevenDay, b.SevenDay)
}

func sameWindow(a, b *account.Window) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Pct == b.Pct && a.ResetsAt.Equal(b.ResetsAt)
}

type sampleRec struct {
	account string
	sample  Sample
}

func (s Store) readSamples() ([]sampleRec, error) {
	var out []sampleRec
	unread, err := s.readLines(samplesFile, func(line []byte) bool {
		r, ok := decodeSample(line)
		if ok {
			out = append(out, r)
		}
		return ok
	})
	if err != nil {
		return out, err
	}
	return out, unreadError(unread, samplesFile)
}

func unreadError(n int, name string) error {
	if n == 0 {
		return nil
	}
	return fmt.Errorf("%w: %d in %s", ErrUnreadLines, n, name)
}

// readLines calls each on every line of the file (a blank one aside) and
// counts those it refuses. A missing file has no lines.
func (s Store) readLines(name string, each func([]byte) bool) (int, error) {
	data, err := os.ReadFile(filepath.Join(s.Dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("costs: read %s: %w", name, err)
	}
	unread := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, len(data)+1)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if !each(line) {
			unread++
		}
	}
	return unread, sc.Err()
}

func (s Store) appendLines(name string, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("costs: make %s: %w", s.Dir, err)
	}
	fh, err := os.OpenFile(filepath.Join(s.Dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("costs: append to %s: %w", name, err)
	}
	if _, err := fh.Write(data); err != nil {
		fh.Close()
		return fmt.Errorf("costs: append to %s: %w", name, err)
	}
	if err := fh.Close(); err != nil {
		return fmt.Errorf("costs: append to %s: %w", name, err)
	}
	return nil
}

// replace writes data to a temp file beside name and renames it over name.
func (s Store) replace(name string, data []byte) error {
	tmp, err := os.CreateTemp(s.Dir, name+".*.tmp")
	if err != nil {
		return fmt.Errorf("costs: rewrite %s: %w", name, err)
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("costs: rewrite %s: %w", name, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("costs: rewrite %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("costs: rewrite %s: %w", name, err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.Dir, name)); err != nil {
		return fmt.Errorf("costs: rewrite %s: %w", name, err)
	}
	return nil
}

func windowLineOf(w *account.Window) *windowLine {
	if w == nil {
		return nil
	}
	l := &windowLine{Pct: w.Pct}
	if !w.ResetsAt.IsZero() {
		l.ResetsAt = w.ResetsAt.Format(time.RFC3339Nano)
	}
	return l
}

func (l *windowLine) window() (*account.Window, bool) {
	if l == nil {
		return nil, true
	}
	w := &account.Window{Pct: l.Pct}
	if l.ResetsAt != "" {
		at, err := time.Parse(time.RFC3339Nano, l.ResetsAt)
		if err != nil {
			return nil, false
		}
		w.ResetsAt = at
	}
	return w, true
}

func sampleLineOf(acct string, s Sample) sampleLine {
	return sampleLine{V: storeVersion, Account: acct, At: s.At, Available: s.Available,
		FiveHour: windowLineOf(s.FiveHour), SevenDay: windowLineOf(s.SevenDay)}
}

func decodeSample(line []byte) (sampleRec, bool) {
	var l sampleLine
	if json.Unmarshal(line, &l) != nil || l.V != storeVersion {
		return sampleRec{}, false
	}
	five, ok1 := l.FiveHour.window()
	seven, ok2 := l.SevenDay.window()
	if !ok1 || !ok2 {
		return sampleRec{}, false
	}
	return sampleRec{l.Account, Sample{At: l.At, Available: l.Available, FiveHour: five, SevenDay: seven}}, true
}

func endedLineOf(e Ended) endedLine {
	l := endedLine{V: storeVersion, Account: e.Account, Session: e.Session, Title: e.Title, At: e.At,
		Spend: make([][2]any, 0, len(e.Spend))}
	for _, p := range e.Spend {
		l.Spend = append(l.Spend, [2]any{p.At.Format(time.RFC3339Nano), p.USD})
	}
	return l
}

func decodeEnded(line []byte) (Ended, bool) {
	var l struct {
		V       int                  `json:"v"`
		Account string               `json:"account"`
		Session int64                `json:"session"`
		Title   string               `json:"title"`
		At      time.Time            `json:"at"`
		Spend   [][2]json.RawMessage `json:"spend"`
	}
	if json.Unmarshal(line, &l) != nil || l.V != storeVersion {
		return Ended{}, false
	}
	e := Ended{Account: l.Account, Session: l.Session, Title: l.Title, At: l.At}
	for _, p := range l.Spend {
		var at time.Time
		var usd float64
		if json.Unmarshal(p[0], &at) != nil || json.Unmarshal(p[1], &usd) != nil {
			return Ended{}, false
		}
		e.Spend = append(e.Spend, Spend{At: at, USD: usd})
	}
	return e, true
}
