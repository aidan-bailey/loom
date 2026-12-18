package landq

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

// sha is a valid commit whose last digits are n.
func sha(n int) string { return fmt.Sprintf("%040x", n) }

func addOne(t *testing.T, q *Queue, n int) Entry {
	t.Helper()
	e, existing, err := q.Add(Add{Commit: sha(n), Branch: fmt.Sprintf("b%d", n)}, t0)
	require.NoError(t, err)
	require.False(t, existing)
	return e
}

func setState(q *Queue, id int64, s State) {
	for i := range q.Entries {
		if q.Entries[i].ID == id {
			q.Entries[i].State = s
		}
	}
}

func TestLoadQueue_NoFileIsAnEmptyQueue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "land-queue.json")
	q, err := LoadQueue(path)
	require.NoError(t, err)
	assert.Equal(t, 1, q.Version)
	assert.EqualValues(t, 1, q.NextID)
	assert.Empty(t, q.Entries)
	assert.NoFileExists(t, path)
}

func TestLoadQueue_AFileItCannotReadIsAnErrorAndIsLeftAlone(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		newer         bool
	}{
		{"garbage", "\x00not json{", false},
		{"no version", `{"version":0}`, false},
		{"newer version", `{"version":2,"next_id":9}`, true},
		{"entries of the wrong shape", `{"version":1,"entries":{}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "land-queue.json")
			require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))
			q, err := LoadQueue(path)
			require.Error(t, err)
			assert.Equal(t, tc.newer, errors.Is(err, ErrQueueNewer))
			assert.Equal(t, 0, q.Version)
			got, rerr := os.ReadFile(path)
			require.NoError(t, rerr)
			assert.Equal(t, tc.content, string(got))
		})
	}
}

func TestSaveQueue_KeepsUnknownTopLevelKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "land-queue.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"version":1,"next_id":3,"entries":[],"future":{"a":1}}`), 0o600))
	q, err := LoadQueue(path)
	require.NoError(t, err)
	assert.EqualValues(t, 3, q.NextID)
	addOne(t, &q, 1)
	require.NoError(t, SaveQueue(path, q))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var top map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &top))
	assert.JSONEq(t, `{"a":1}`, string(top["future"]))

	// a clone carries them too, and a fresh queue writes none
	require.NoError(t, SaveQueue(path, q.Clone()))
	data, _ = os.ReadFile(path)
	assert.Contains(t, string(data), `"future"`)
}

func TestSaveQueue_WritesAnEmptyQueueWithAnEntriesList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "land-queue.json")
	require.NoError(t, SaveQueue(path, Queue{}))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"entries": []`)
	assert.Contains(t, string(data), `"version": 1`)
	q, err := LoadQueue(path)
	require.NoError(t, err)
	assert.EqualValues(t, 1, q.NextID)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSaveQueue_RoundTripsAnEntryWithItsChecksAndPacket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "land-queue.json")
	q := newQueue()
	e, _, err := q.Add(Add{Commit: sha(1), Branch: "feat", Key: "ADEVT-1", PullRequest: "weaver:pr/1", Owner: "tok", Packet: json.RawMessage(`{"a":[1,2]}`)}, t0)
	require.NoError(t, err)
	q.Entries[0].State = Landed
	q.Entries[0].Base = sha(2)
	q.Entries[0].Merge = sha(3)
	q.Entries[0].Selected = true
	q.Entries[0].Skipped = []string{"web"}
	q.Entries[0].LandedAt = t0.Add(time.Hour)
	q.Entries[0].OwnerCheckout = &CheckoutResult{Outcome: "behind", N: 2, Detail: "x"}
	q.Entries[0].BranchResult = &BranchResult{Deleted: true}
	q.Entries[0].Checks = []CheckRun{{
		Check: Check{
			Name: "race", Command: []string{"go", "test"}, Mem: 4, CPUs: 2, Locks: []string{"l"},
			Timeout: Duration(45 * time.Minute), When: When{PathsIgnore: []string{"docs/**"}}, FailurePattern: `(a)`,
		},
		Runs:        []Run{{Job: 7, Merge: sha(3), State: RunFailed, Exit: 1, Why: "failed (exit 1)", Started: t0, Ended: t0.Add(time.Minute)}},
		FirstTail:   []string{"l1", "l2"},
		FailedTests: []string{"TestA"},
	}}
	require.NoError(t, SaveQueue(path, q))
	got, err := LoadQueue(path)
	require.NoError(t, err)
	require.Len(t, got.Entries, 1)
	assert.Equal(t, q.Entries[0].Checks, got.Entries[0].Checks)
	assert.Equal(t, q.Entries[0].OwnerCheckout, got.Entries[0].OwnerCheckout)
	assert.Equal(t, q.Entries[0].BranchResult, got.Entries[0].BranchResult)
	assert.JSONEq(t, `{"a":[1,2]}`, string(got.Entries[0].Packet))
	assert.Equal(t, len(`{"a":[1,2]}`), got.Entries[0].PacketSize)
	assert.Equal(t, e.Notes, got.Entries[0].Notes)
	assert.True(t, q.Entries[0].LandedAt.Equal(got.Entries[0].LandedAt))
	assert.Equal(t, q.NextID, got.NextID)
	// the stored check's key names are the file's
	data, _ := os.ReadFile(path)
	assert.Contains(t, string(data), `"paths_ignore"`)
	assert.Contains(t, string(data), `"failure_pattern"`)
	assert.Contains(t, string(data), `"timeout": "45m0s"`)
}

func TestAdd_Validates(t *testing.T) {
	big := json.RawMessage(`"` + strings.Repeat("a", 256<<10) + `"`) // 256 KiB + 2
	for _, tc := range []struct {
		name string
		add  Add
		want string
	}{
		{"short commit", Add{Commit: "abc123", Branch: "b"}, "commit"},
		{"upper-case commit", Add{Commit: strings.ToUpper(sha(0xabc)), Branch: "b"}, "commit"},
		{"non-hex commit", Add{Commit: strings.Repeat("g", 40), Branch: "b"}, "commit"},
		{"no branch", Add{Commit: sha(1)}, "branch"},
		{"lower-case key", Add{Commit: sha(1), Branch: "b", Key: "adevt-1"}, "key"},
		{"key with no number", Add{Commit: sha(1), Branch: "b", Key: "ADEVT-"}, "key"},
		{"packet over 256 KiB", Add{Commit: sha(1), Branch: "b", Packet: big}, "packet"},
		{"packet that is no JSON", Add{Commit: sha(1), Branch: "b", Packet: json.RawMessage(`{nope`)}, "not valid JSON"},
		{"long pull_request", Add{Commit: sha(1), Branch: "b", PullRequest: strings.Repeat("p", 513)}, "pull_request"},
		{"pull_request with a newline", Add{Commit: sha(1), Branch: "b", PullRequest: "#1\nSigned-off-by: x"}, "pull_request: holds a control character"},
		{"pull_request with a carriage return", Add{Commit: sha(1), Branch: "b", PullRequest: "#1\r"}, "pull_request: holds a control character"},
		{"pull_request with a tab", Add{Commit: sha(1), Branch: "b", PullRequest: "#1\t2"}, "pull_request: holds a control character"},
		{"pull_request with a DEL", Add{Commit: sha(1), Branch: "b", PullRequest: "#1\x7f"}, "pull_request: holds a control character"},
		{"long owner", Add{Commit: sha(1), Branch: "b", Owner: strings.Repeat("o", 513)}, "owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newQueue()
			_, _, err := q.Add(tc.add, t0)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Empty(t, q.Entries)
			assert.EqualValues(t, 1, q.NextID, "a refusal spends no ID")
		})
	}
	// the bounds themselves are fine
	q := newQueue()
	edge := json.RawMessage(`"` + strings.Repeat("a", 256<<10-2) + `"`)
	e, _, err := q.Add(Add{Commit: sha(1), Branch: "b", Key: "A1-0", Packet: edge,
		PullRequest: strings.Repeat("p", 510) + "é", Owner: strings.Repeat("o", 512)}, t0)
	require.NoError(t, err)
	assert.Equal(t, 256<<10, e.PacketSize)
}

func TestAdd_ACommitWithALiveOrLandedEntryGetsThatEntryBack(t *testing.T) {
	for _, st := range []State{Queued, Merging, Checking, Pushing, Conflict, Failed, Landed} {
		t.Run(string(st), func(t *testing.T) {
			q := newQueue()
			first := addOne(t, &q, 1)
			setState(&q, first.ID, st)
			again, existing, err := q.Add(Add{Commit: first.Commit, Branch: "other"}, t0.Add(time.Hour))
			require.NoError(t, err)
			assert.True(t, existing)
			assert.Equal(t, first.ID, again.ID)
			assert.Equal(t, "b1", again.Branch)
			assert.Len(t, q.Entries, 1)
			assert.EqualValues(t, 2, q.NextID, "no ID was spent")
		})
	}
	q := newQueue()
	first := addOne(t, &q, 1)
	setState(&q, first.ID, Cancelled)
	again, existing, err := q.Add(Add{Commit: first.Commit, Branch: "b1"}, t0)
	require.NoError(t, err)
	assert.False(t, existing)
	assert.NotEqual(t, first.ID, again.ID)
	assert.Len(t, q.Entries, 2)
}

func TestAdd_OrdersByArrival(t *testing.T) {
	q := newQueue()
	a := addOne(t, &q, 1)
	b := addOne(t, &q, 2)
	assert.Less(t, a.Order, b.Order)
	next, ok := q.Next()
	require.True(t, ok)
	assert.Equal(t, a.ID, next.ID)
	assert.Equal(t, Queued, a.State)
	assert.Equal(t, t0, a.AddedAt)
	require.Len(t, a.Notes, 1)
	assert.Equal(t, "added", a.Notes[0].Text)

	p, _, err := q.Add(Add{Commit: sha(3), Branch: "b", Packet: json.RawMessage(`{"k":"v"}`)}, t0)
	require.NoError(t, err)
	assert.Equal(t, len(`{"k":"v"}`), p.PacketSize)
	assert.Equal(t, 0, a.PacketSize)
}

func TestRetry_PutsAStoppedEntryAtTheFront(t *testing.T) {
	q := newQueue()
	for i := 1; i <= 3; i++ {
		addOne(t, &q, i)
	}
	q.Entries[0] = Entry{
		ID: 1, Order: 1, Commit: sha(1), Branch: "b1", AddedAt: t0, State: Failed,
		Base: sha(8), Merge: sha(9), Selected: true, Skipped: []string{"web"},
		Checks:   []CheckRun{{Check: Check{Name: "race"}}},
		Restarts: 2, Errors: 1, LastError: "boom", CancelAsked: true,
		StopReason: "check failed", StopDetail: "race", EndedAt: t0,
		Notes: []Note{{At: t0, Text: "added"}},
	}
	require.NoError(t, q.Retry(1, t0.Add(time.Hour)))
	next, ok := q.Next()
	require.True(t, ok)
	assert.EqualValues(t, 1, next.ID)
	e, _ := q.Find(1)
	assert.Equal(t, Queued, e.State)
	assert.Zero(t, e.Base)
	assert.Zero(t, e.Merge)
	assert.Nil(t, e.Checks)
	assert.False(t, e.Selected)
	assert.Nil(t, e.Skipped)
	assert.Zero(t, e.Restarts)
	assert.Zero(t, e.Errors)
	assert.Zero(t, e.LastError)
	assert.False(t, e.CancelAsked)
	assert.Zero(t, e.StopReason)
	assert.Zero(t, e.StopDetail)
	assert.True(t, e.EndedAt.IsZero())
	assert.Equal(t, sha(1), e.Commit, "what the adder sent stays")
	assert.Equal(t, "retried", e.Notes[len(e.Notes)-1].Text)

	// two stopped entries retried one after the other: the later retry goes first
	setState(&q, 2, Conflict)
	require.NoError(t, q.Retry(2, t0))
	next, _ = q.Next()
	assert.EqualValues(t, 2, next.ID)
}

func TestRetry_RefusesAnythingButAStoppedEntry(t *testing.T) {
	for _, st := range []State{Queued, Merging, Checking, Pushing, Landed, Cancelled} {
		q := newQueue()
		addOne(t, &q, 1)
		setState(&q, 1, st)
		err := q.Retry(1, t0)
		require.Error(t, err, st)
		assert.Contains(t, err.Error(), string(st))
	}
	q := newQueue()
	assert.ErrorContains(t, q.Retry(9, t0), "no such entry")
	for _, st := range []State{Conflict, Failed} {
		addOne(t, &q, int(st[0]))
		setState(&q, q.Entries[len(q.Entries)-1].ID, st)
		assert.NoError(t, q.Retry(q.Entries[len(q.Entries)-1].ID, t0), st)
	}
}

func TestCancel_EndsAWaitingOrStoppedEntryAtOnceAndAsksForTheActiveOne(t *testing.T) {
	now := t0.Add(time.Hour)
	for _, st := range []State{Queued, Conflict, Failed} {
		q := newQueue()
		addOne(t, &q, 1)
		setState(&q, 1, st)
		require.NoError(t, q.Cancel(1, now), st)
		e, _ := q.Find(1)
		assert.Equal(t, Cancelled, e.State, st)
		assert.Equal(t, now, e.EndedAt, st)
		assert.False(t, e.CancelAsked, st)
		assert.True(t, e.Finished())
	}
	for _, st := range []State{Merging, Checking, Pushing} {
		q := newQueue()
		addOne(t, &q, 1)
		setState(&q, 1, st)
		require.NoError(t, q.Cancel(1, now), st)
		e, _ := q.Find(1)
		assert.Equal(t, st, e.State, st)
		assert.True(t, e.CancelAsked, st)
		assert.True(t, e.EndedAt.IsZero(), st)
	}
	for _, st := range []State{Landed, Cancelled} {
		q := newQueue()
		addOne(t, &q, 1)
		setState(&q, 1, st)
		err := q.Cancel(1, now)
		require.Error(t, err, st)
		assert.Contains(t, err.Error(), string(st))
	}
	q := newQueue()
	assert.ErrorContains(t, q.Cancel(4, now), "no such entry")
}

func landedEntry(id int64, ended time.Time) Entry {
	return Entry{ID: id, Order: id, State: Landed, EndedAt: ended,
		OwnerCheckout: &CheckoutResult{Outcome: "up_to_date"}, BranchResult: &BranchResult{Deleted: true}}
}

func TestPrune_DropsFinishedEntriesPast14DaysOrBeyond200(t *testing.T) {
	day := 24 * time.Hour
	q := Queue{Entries: []Entry{
		landedEntry(1, t0.Add(-15*day)),
		landedEntry(2, t0.Add(-13*day)),
		{ID: 3, State: Failed, EndedAt: t0.Add(-30 * day)},
		{ID: 4, State: Landed, EndedAt: t0.Add(-30 * day), OwnerCheckout: &CheckoutResult{Outcome: "up_to_date"}},
		{ID: 5, State: Cancelled, EndedAt: t0.Add(-20 * day)},
		{ID: 6, State: Queued, AddedAt: t0.Add(-40 * day)},
	}}
	q.Prune(t0)
	var ids []int64
	for _, e := range q.Entries {
		ids = append(ids, e.ID)
	}
	assert.Equal(t, []int64{2, 3, 4, 6}, ids)

	q = Queue{}
	for i := range 205 {
		q.Entries = append(q.Entries, landedEntry(int64(i+1), t0.Add(-time.Duration(205-i)*time.Minute)))
	}
	q.Entries = append(q.Entries, Entry{ID: 999, State: Failed, EndedAt: t0.Add(-time.Hour * 24 * 13)})
	q.Prune(t0)
	require.Len(t, q.Entries, 201)
	assert.EqualValues(t, 6, q.Entries[0].ID, "the 5 oldest go")
	assert.EqualValues(t, 999, q.Entries[200].ID, "an entry that is not finished stays beyond the cap")

	// nothing to drop leaves the slice alone
	q = Queue{Entries: []Entry{landedEntry(1, t0)}}
	q.Prune(t0)
	assert.Len(t, q.Entries, 1)
}

func TestAddNote_KeepsTheLast50(t *testing.T) {
	var e Entry
	for i := range 60 {
		e.AddNote(t0, fmt.Sprintf("n%d", i))
	}
	require.Len(t, e.Notes, 50)
	assert.Equal(t, "n10", e.Notes[0].Text)
	assert.Equal(t, "n59", e.Notes[49].Text)
}

func TestActiveAndNext(t *testing.T) {
	q := newQueue()
	for i := 1; i <= 4; i++ {
		addOne(t, &q, i)
	}
	_, ok := q.Active()
	assert.False(t, ok)

	setState(&q, 1, Conflict)
	setState(&q, 2, Failed)
	next, ok := q.Next()
	require.True(t, ok)
	assert.EqualValues(t, 3, next.ID, "next skips conflict and failed")

	setState(&q, 3, Landed)
	active, ok := q.Active()
	require.True(t, ok)
	assert.EqualValues(t, 3, active.ID, "a landed entry with no results is active")
	q.Entries[2].OwnerCheckout = &CheckoutResult{Outcome: "up_to_date"}
	active, ok = q.Active()
	require.True(t, ok, "one result is not enough")
	assert.EqualValues(t, 3, active.ID)
	q.Entries[2].BranchResult = &BranchResult{}
	_, ok = q.Active()
	assert.False(t, ok, "a finished entry is not active")

	for _, st := range []State{Merging, Checking, Pushing} {
		setState(&q, 4, st)
		active, ok = q.Active()
		require.True(t, ok, st)
		assert.EqualValues(t, 4, active.ID, st)
	}
	setState(&q, 3, Queued)
	setState(&q, 4, Cancelled)
	_, ok = q.Active()
	assert.False(t, ok)

	_, ok = (Queue{}).Next()
	assert.False(t, ok)
}

func TestNext_TakesTheLowestOrder(t *testing.T) {
	q := Queue{Entries: []Entry{
		{ID: 1, Order: 5, State: Queued}, {ID: 2, Order: -3, State: Queued}, {ID: 3, Order: -9, State: Failed},
	}}
	next, ok := q.Next()
	require.True(t, ok)
	assert.EqualValues(t, 2, next.ID)
}

func TestEntry_TipAndFinished(t *testing.T) {
	assert.Equal(t, "m", Entry{Merge: "m", Base: "b"}.Tip())
	assert.Equal(t, "b", Entry{Base: "b"}.Tip(), "a commit already on main has no merge")
	assert.False(t, Entry{State: Landed}.Finished())
	assert.False(t, Entry{State: Failed, EndedAt: t0}.Finished())
	assert.True(t, Entry{State: Cancelled}.Finished())
}

func TestClone_SharesNothingWithTheOriginal(t *testing.T) {
	q := newQueue()
	q.extra = map[string]json.RawMessage{"future": json.RawMessage(`1`)}
	addOne(t, &q, 1)
	q.Entries[0].Packet = json.RawMessage(`{"a":1}`)
	q.Entries[0].Skipped = []string{"x"}
	q.Entries[0].OwnerCheckout = &CheckoutResult{Outcome: "busy"}
	q.Entries[0].BranchResult = &BranchResult{Why: "w"}
	q.Entries[0].Checks = []CheckRun{{Check: Check{Command: []string{"a"}, Locks: []string{"l"}, When: When{Paths: []string{"p"}}},
		Runs: []Run{{Job: 1}}, FirstTail: []string{"t"}, FailedTests: []string{"f"}}}
	c := q.Clone()
	assert.Equal(t, q, c)

	c.Entries[0].Notes[0].Text = "changed"
	c.Entries[0].Packet[2] = 'z'
	c.Entries[0].Skipped[0] = "y"
	c.Entries[0].OwnerCheckout.Outcome = "x"
	c.Entries[0].BranchResult.Why = "x"
	c.Entries[0].Checks[0].Command[0] = "x"
	c.Entries[0].Checks[0].Locks[0] = "x"
	c.Entries[0].Checks[0].When.Paths[0] = "x"
	c.Entries[0].Checks[0].Runs[0].Job = 9
	c.Entries[0].Checks[0].FirstTail[0] = "x"
	c.Entries[0].Checks[0].FailedTests[0] = "x"
	c.extra["future"] = json.RawMessage(`2`)
	c.Entries = append(c.Entries, Entry{ID: 77})

	assert.Equal(t, "added", q.Entries[0].Notes[0].Text)
	assert.JSONEq(t, `{"a":1}`, string(q.Entries[0].Packet))
	assert.Equal(t, []string{"x"}, q.Entries[0].Skipped)
	assert.Equal(t, "busy", q.Entries[0].OwnerCheckout.Outcome)
	assert.Equal(t, "w", q.Entries[0].BranchResult.Why)
	cr := q.Entries[0].Checks[0]
	assert.Equal(t, []string{"a"}, cr.Command)
	assert.Equal(t, []string{"l"}, cr.Locks)
	assert.Equal(t, []string{"p"}, cr.When.Paths)
	assert.EqualValues(t, 1, cr.Runs[0].Job)
	assert.Equal(t, []string{"t"}, cr.FirstTail)
	assert.Equal(t, []string{"f"}, cr.FailedTests)
	assert.JSONEq(t, `1`, string(q.extra["future"]))
	assert.Len(t, q.Entries, 1)
}
