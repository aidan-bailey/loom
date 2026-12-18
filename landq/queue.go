package landq

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/aidan-bailey/loom/config"
)

// QueueFile is the queue's file, under the workspace's config dir
// ({repo}/.loom).
const QueueFile = "land-queue.json"

// queueVersion is the version of land-queue.json this build reads and writes.
const queueVersion = 1

// ErrQueueNewer wraps LoadQueue's error for a file a newer loom wrote.
var ErrQueueNewer = errors.New("land-queue.json is from a newer loom")

// Bounds of the queue file.
const (
	maxPacketBytes  = 256 << 10
	maxOpaqueBytes  = 512
	maxNotes        = 50
	finishedKeepFor = 14 * 24 * time.Hour
	finishedKeepMax = 200
)

var (
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	keyPattern    = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
)

// State is where an entry is in its land.
type State string

// The states an entry moves through: queued, merging, checking, pushing,
// landed. Conflict and failed are stops that wait for a retry or a cancel;
// cancelled is an end.
const (
	Queued    State = "queued"
	Merging   State = "merging"
	Checking  State = "checking"
	Pushing   State = "pushing"
	Landed    State = "landed"
	Conflict  State = "conflict"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

// RunState is where one run of a check is.
type RunState string

// The states of a check's run.
const (
	RunWaiting RunState = "waiting" // held or queued in the work queue
	RunRunning RunState = "running"
	RunPassed  RunState = "passed"
	RunFailed  RunState = "failed"
)

// Queue is land-queue.json. Unknown top-level keys of the file are kept and
// written back. A Queue shares its slices and map with its copies: Clone
// before handing one to another goroutine.
type Queue struct {
	Version int     `json:"version"`
	NextID  int64   `json:"next_id"`
	Entries []Entry `json:"entries"`

	extra map[string]json.RawMessage
}

// Entry is one commit's land: what the adder sent, how far the land has got,
// the checks and how it ended.
type Entry struct {
	ID          int64           `json:"id"`
	Order       int64           `json:"order"`
	Commit      string          `json:"commit"`
	Branch      string          `json:"branch"`
	Key         string          `json:"key,omitempty"`
	PullRequest string          `json:"pull_request,omitempty"`
	Packet      json.RawMessage `json:"packet,omitempty"`
	PacketSize  int             `json:"packet_size,omitempty"`
	Owner       string          `json:"owner,omitempty"`
	AddedAt     time.Time       `json:"added_at"`

	State       State  `json:"state"`
	Base        string `json:"base,omitempty"`
	Merge       string `json:"merge,omitempty"`
	Restarts    int    `json:"restarts,omitempty"`
	Errors      int    `json:"errors,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	CancelAsked bool   `json:"cancel_asked,omitempty"`

	Selected bool       `json:"selected,omitempty"`
	Checks   []CheckRun `json:"checks,omitempty"`
	Skipped  []string   `json:"skipped,omitempty"`

	StopReason    string          `json:"stop_reason,omitempty"`
	StopDetail    string          `json:"stop_detail,omitempty"`
	LandedAt      time.Time       `json:"landed_at,omitzero"`
	EndedAt       time.Time       `json:"ended_at,omitzero"`
	OwnerCheckout *CheckoutResult `json:"owner_checkout,omitempty"`
	BranchResult  *BranchResult   `json:"branch_result,omitempty"`
	Notes         []Note          `json:"notes,omitempty"`
}

// CheckRun is a selected check, stored whole, with its runs.
type CheckRun struct {
	Check
	Runs        []Run    `json:"runs,omitempty"` // one per attempt, at most two
	FirstTail   []string `json:"first_tail,omitempty"`
	FailedTests []string `json:"failed_tests,omitempty"`
}

// Run is one attempt at a check.
type Run struct {
	Job      int64     `json:"job"`
	Merge    string    `json:"merge"` // the merge commit this run checked
	State    RunState  `json:"state"`
	Exit     int       `json:"exit,omitempty"`
	Why      string    `json:"why,omitempty"` // "failed (exit 1)", "was lost", "timed out"
	TimedOut bool      `json:"timed_out,omitempty"`
	Started  time.Time `json:"started,omitzero"`
	Ended    time.Time `json:"ended,omitzero"`
}

// CheckoutResult is what the after-step did to the owner's checkout of the
// base branch. Outcome: fast_forwarded, ref_moved, up_to_date, behind,
// diverged, busy, no_local_branch, error. N counts lands behind or commits
// diverged.
type CheckoutResult struct {
	Outcome string `json:"outcome"`
	N       int    `json:"n,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// BranchResult is what the after-step did to the landed branch.
type BranchResult struct {
	Deleted bool   `json:"deleted"`
	Why     string `json:"why,omitempty"`
}

// Note is one line of an entry's bounded event log.
type Note struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Add is what a caller sends to put a commit in the queue.
type Add struct {
	Commit      string          `json:"commit"`
	Branch      string          `json:"branch"`
	Key         string          `json:"key,omitempty"`
	PullRequest string          `json:"pull_request,omitempty"`
	Owner       string          `json:"owner,omitempty"`
	Packet      json.RawMessage `json:"packet,omitempty"`
}

// newQueue is the empty queue a missing file stands for.
func newQueue() Queue {
	return Queue{Version: queueVersion, NextID: 1, Entries: []Entry{}}
}

// LoadQueue reads the queue at path; with no file it returns an empty queue.
// It never writes. A file that can't be read or decoded, has no version, or
// has a newer one than this build's (found before the rest is decoded,
// wrapping ErrQueueNewer) is an error and is left as it is: acting without
// the queue would land commits twice or lose the order.
func LoadQueue(path string) (Queue, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newQueue(), nil
	}
	if err != nil {
		return Queue{}, fmt.Errorf("read %s: %w", path, err)
	}
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return Queue{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if head.Version > queueVersion {
		return Queue{}, fmt.Errorf("%s has version %d, this loom reads up to %d: %w", path, head.Version, queueVersion, ErrQueueNewer)
	}
	if head.Version < 1 {
		return Queue{}, fmt.Errorf("%s has version %d: it must be at least 1", path, head.Version)
	}
	var q Queue
	if err := json.Unmarshal(data, &q); err != nil {
		return Queue{}, fmt.Errorf("parse %s: %w", path, err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return Queue{}, fmt.Errorf("parse %s: %w", path, err)
	}
	for k, v := range top {
		if isQueueKey(k) {
			continue
		}
		if q.extra == nil {
			q.extra = map[string]json.RawMessage{}
		}
		q.extra[k] = v
	}
	if q.NextID < 1 {
		q.NextID = 1
	}
	if q.Entries == nil {
		q.Entries = []Entry{}
	}
	return q, nil
}

// isQueueKey reports whether k is one of the keys Queue decodes itself
// (encoding/json matches keys without regard to case).
func isQueueKey(k string) bool {
	for _, known := range []string{"version", "next_id", "entries"} {
		if strings.EqualFold(k, known) {
			return true
		}
	}
	return false
}

// SaveQueue writes q to path atomically (mode 0600, the directory made with
// mode 0700 when absent), through config.AtomicWriteFile. It stamps the
// version, writes [] for no entries, and writes the unknown top-level keys
// LoadQueue found back unchanged.
func SaveQueue(path string, q Queue) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	entries := q.Entries
	if entries == nil {
		entries = []Entry{}
	}
	nextID := q.NextID
	if nextID < 1 {
		nextID = 1
	}
	top := make(map[string]json.RawMessage, len(q.extra)+3)
	maps.Copy(top, q.extra)
	for k, v := range map[string]any{"version": queueVersion, "next_id": nextID, "entries": entries} {
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("encode %s: %w", QueueFile, err)
		}
		top[k] = raw
	}
	data, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", QueueFile, err)
	}
	return config.AtomicWriteFile(path, append(data, '\n'), 0o600)
}

// Clone returns a deep copy, so a tick's snapshot and the model's own queue
// never share an entry's slice, pointer or the unknown keys.
func (q Queue) Clone() Queue {
	c := Queue{Version: q.Version, NextID: q.NextID, Entries: make([]Entry, len(q.Entries))}
	for i, e := range q.Entries {
		c.Entries[i] = e.clone()
	}
	if q.extra != nil {
		c.extra = maps.Clone(q.extra)
	}
	return c
}

func (e Entry) clone() Entry {
	e.Packet = slices.Clone(e.Packet)
	e.Skipped = slices.Clone(e.Skipped)
	e.Notes = slices.Clone(e.Notes)
	if e.Checks != nil {
		checks := make([]CheckRun, len(e.Checks))
		for i, c := range e.Checks {
			c.Command = slices.Clone(c.Command)
			c.Locks = slices.Clone(c.Locks)
			c.When.Paths = slices.Clone(c.When.Paths)
			c.When.PathsIgnore = slices.Clone(c.When.PathsIgnore)
			c.Runs = slices.Clone(c.Runs)
			c.FirstTail = slices.Clone(c.FirstTail)
			c.FailedTests = slices.Clone(c.FailedTests)
			checks[i] = c
		}
		e.Checks = checks
	}
	if e.OwnerCheckout != nil {
		r := *e.OwnerCheckout
		e.OwnerCheckout = &r
	}
	if e.BranchResult != nil {
		r := *e.BranchResult
		e.BranchResult = &r
	}
	return e
}

// Find returns the entry with id.
func (q Queue) Find(id int64) (Entry, bool) {
	if i := q.index(id); i >= 0 {
		return q.Entries[i], true
	}
	return Entry{}, false
}

func (q Queue) index(id int64) int {
	return slices.IndexFunc(q.Entries, func(e Entry) bool { return e.ID == id })
}

// Active returns the entry being worked on: one in merging, checking or
// pushing, or a landed one whose after-steps are still pending.
func (q Queue) Active() (Entry, bool) {
	for _, e := range q.Entries {
		switch e.State {
		case Merging, Checking, Pushing:
			return e, true
		case Landed:
			if !e.Finished() {
				return e, true
			}
		}
	}
	return Entry{}, false
}

// Next returns the queued entry with the lowest Order (the lowest ID among
// equals). Entries stopped in conflict or failed are out of the line.
func (q Queue) Next() (Entry, bool) {
	var best Entry
	found := false
	for _, e := range q.Entries {
		if e.State != Queued {
			continue
		}
		if !found || e.Order < best.Order || (e.Order == best.Order && e.ID < best.ID) {
			best, found = e, true
		}
	}
	return best, found
}

// Add queues a commit and returns its entry. A commit that already has an
// entry in any state but cancelled gets that entry back with existing true, so
// a caller that retries an add never queues a commit twice. A refusal changes
// nothing and spends no ID.
func (q *Queue) Add(a Add, now time.Time) (e Entry, existing bool, err error) {
	switch {
	case !commitPattern.MatchString(a.Commit):
		return Entry{}, false, fmt.Errorf("commit: %q is not a full SHA of 40 lower-case hex digits", a.Commit)
	case a.Branch == "":
		return Entry{}, false, errors.New("branch: required")
	case a.Key != "" && !keyPattern.MatchString(a.Key):
		return Entry{}, false, fmt.Errorf("key: %q does not match %s", a.Key, keyPattern)
	case len(a.Packet) > maxPacketBytes:
		return Entry{}, false, fmt.Errorf("packet: %d bytes, the limit is %d", len(a.Packet), maxPacketBytes)
	case len(a.Packet) > 0 && !json.Valid(a.Packet):
		return Entry{}, false, errors.New("packet: not valid JSON")
	case len(a.PullRequest) > maxOpaqueBytes:
		return Entry{}, false, fmt.Errorf("pull_request: %d bytes, the limit is %d", len(a.PullRequest), maxOpaqueBytes)
	case strings.ContainsFunc(a.PullRequest, unicode.IsControl):
		return Entry{}, false, errors.New("pull_request: holds a control character, which would break the merge message's trailers")
	case len(a.Owner) > maxOpaqueBytes:
		return Entry{}, false, fmt.Errorf("owner: %d bytes, the limit is %d", len(a.Owner), maxOpaqueBytes)
	}
	for _, old := range q.Entries {
		if old.Commit == a.Commit && old.State != Cancelled {
			return old, true, nil
		}
	}
	id := q.NextID
	if id < 1 {
		id = 1
	}
	q.NextID = id + 1
	e = Entry{
		ID:          id,
		Order:       id,
		Commit:      a.Commit,
		Branch:      a.Branch,
		Key:         a.Key,
		PullRequest: a.PullRequest,
		Packet:      slices.Clone(a.Packet),
		PacketSize:  len(a.Packet),
		Owner:       a.Owner,
		AddedAt:     now,
		State:       Queued,
	}
	e.AddNote(now, "added")
	q.Entries = append(q.Entries, e)
	return e, false, nil
}

// Retry puts a stopped (conflict or failed) entry at the front of the line,
// with its progress cleared: it starts again from the base as it is now.
func (q *Queue) Retry(id int64, now time.Time) error {
	i := q.index(id)
	if i < 0 {
		return fmt.Errorf("entry %d: no such entry", id)
	}
	e := &q.Entries[i]
	if e.State != Conflict && e.State != Failed {
		return fmt.Errorf("entry %d is %s: only a conflict or failed entry can be retried", id, e.State)
	}
	front := e.Order
	for _, o := range q.Entries {
		front = min(front, o.Order)
	}
	e.Order = front - 1
	e.State = Queued
	e.Base, e.Merge = "", ""
	e.Restarts, e.Errors, e.LastError = 0, 0, ""
	e.CancelAsked = false
	e.Selected, e.Checks, e.Skipped = false, nil, nil
	e.StopReason, e.StopDetail = "", ""
	e.EndedAt = time.Time{}
	e.AddNote(now, "retried")
	return nil
}

// Cancel ends a queued, conflict or failed entry at once. A merging, checking
// or pushing entry keeps its state and is asked to stop: the loop that owns
// the action ends it when the action returns.
func (q *Queue) Cancel(id int64, now time.Time) error {
	i := q.index(id)
	if i < 0 {
		return fmt.Errorf("entry %d: no such entry", id)
	}
	e := &q.Entries[i]
	switch e.State {
	case Queued, Conflict, Failed:
		e.State = Cancelled
		e.EndedAt = now
		e.AddNote(now, "cancelled")
	case Merging, Checking, Pushing:
		e.CancelAsked = true
		e.AddNote(now, "cancel asked")
	default:
		return fmt.Errorf("entry %d is %s: it can't be cancelled", id, e.State)
	}
	return nil
}

// Prune drops finished entries that ended more than 14 days before now, then
// the oldest finished entries beyond the newest 200. An entry that is not
// finished is never dropped.
func (q *Queue) Prune(now time.Time) {
	drop := map[int64]bool{}
	var recent []Entry // finished and within the 14 days
	for _, e := range q.Entries {
		switch {
		case !e.Finished():
		case now.Sub(e.endedAt()) > finishedKeepFor:
			drop[e.ID] = true
		default:
			recent = append(recent, e)
		}
	}
	if over := len(recent) - finishedKeepMax; over > 0 {
		slices.SortStableFunc(recent, func(a, b Entry) int { return a.endedAt().Compare(b.endedAt()) })
		for _, e := range recent[:over] {
			drop[e.ID] = true
		}
	}
	if len(drop) > 0 {
		q.Entries = slices.DeleteFunc(q.Entries, func(e Entry) bool { return drop[e.ID] })
	}
}

// endedAt is when a finished entry ended, falling back to its landing and its
// adding for a record that lacks the time.
func (e Entry) endedAt() time.Time {
	switch {
	case !e.EndedAt.IsZero():
		return e.EndedAt
	case !e.LandedAt.IsZero():
		return e.LandedAt
	}
	return e.AddedAt
}

// Finished reports whether the entry is over: cancelled, or landed with both
// after-steps (the owner's checkout and the branch) recorded.
func (e Entry) Finished() bool {
	return e.State == Cancelled || (e.State == Landed && e.OwnerCheckout != nil && e.BranchResult != nil)
}

// Tip is the commit the base branch points at once the entry has landed: its
// merge commit, or the base itself for a commit that was already on main.
func (e Entry) Tip() string {
	if e.Merge != "" {
		return e.Merge
	}
	return e.Base
}

// AddNote appends a line to the entry's event log, keeping the last 50.
func (e *Entry) AddNote(now time.Time, text string) {
	e.Notes = append(e.Notes, Note{At: now, Text: text})
	if len(e.Notes) > maxNotes {
		e.Notes = slices.Clone(e.Notes[len(e.Notes)-maxNotes:])
	}
}
