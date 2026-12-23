package watch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/config"
)

// MemoryFile is the watcher's memory, under the workspace's config dir
// ({repo}/.loom): what it has nudged, settled and escalated (spec §6).
const MemoryFile = "watch.json"

// memoryVersion is the version of watch.json this build reads and writes.
const memoryVersion = 1

// errMemoryNewer wraps LoadMemory's error for a file a newer loom wrote.
var errMemoryNewer = errors.New("watch.json is from a newer loom")

// Memory is watch.json: the counts the watcher must not lose, or it would
// re-nudge and re-escalate. Keys of PRs and Issues are GitHub numbers, which
// mean something in one repository only: Repo is that repository as gh names
// it (HOST/OWNER/NAME), "" while none is recorded.
// Unknown top-level keys of the file are kept and written back. A Memory
// shares its maps with its copies: Clone before handing one to another
// goroutine.
type Memory struct {
	Version int                 `json:"version"`
	Repo    string              `json:"repo"`
	PRs     map[int]PRMemory    `json:"prs"`
	Issues  map[int]IssueMemory `json:"issues"`

	extra map[string]json.RawMessage
}

// PRMemory is what the watcher did on one PR. Nudges are keyed by kind and
// counted for the PR's life. Settled marks a PR closed unmerged that the
// watcher has already escalated for, or one it closed itself. ResumeFailed
// is set while every resume of the PR has failed (spec §4.5), nil otherwise.
type PRMemory struct {
	Nudges       map[string]NudgeRecord `json:"nudges,omitempty"`
	Settled      bool                   `json:"settled"`
	ResumeFailed *ResumeFailure         `json:"resume_failed,omitempty"`
}

// ResumeFailure is when a PR's resumes began failing, and why the last one
// failed.
type ResumeFailure struct {
	Since  time.Time `json:"since"`
	Reason string    `json:"reason"`
}

// NudgeRecord is the nudges of one kind on one PR: how many, and the key and
// time of the last (the repeat guard's inputs, spec §4.3).
type NudgeRecord struct {
	N   int       `json:"n"`
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

// IssueMemory is what the watcher knows of one issue: whether it escalated,
// the fingerprint of the issue's body and trusted comments it last saw, and
// the reason of the escalation whose comment was posted (spec §4.4: a failed
// label is retried without commenting again), "" for none.
type IssueMemory struct {
	Escalated *Escalation `json:"escalated,omitempty"`
	Seen      string      `json:"seen,omitempty"`
	Commented string      `json:"commented,omitempty"`
}

// Escalation records when, and why, the watcher escalated an issue.
type Escalation struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// Empty reports whether m remembers nothing of any PR or issue.
func (m Memory) Empty() bool { return len(m.PRs) == 0 && len(m.Issues) == 0 }

// newMemory is the empty memory a missing file stands for.
func newMemory() Memory {
	return Memory{Version: memoryVersion, PRs: map[int]PRMemory{}, Issues: map[int]IssueMemory{}}
}

// LoadMemory reads the memory at path; with no file it returns empty memory.
// It never writes. A file that can't be read or decoded, has no version, or
// has a newer one than this build's (found before the rest is decoded,
// wrapping errMemoryNewer) is an error and is left as it is: acting without
// the counts would re-nudge and re-escalate.
func LoadMemory(path string) (Memory, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newMemory(), nil
	}
	if err != nil {
		return Memory{}, fmt.Errorf("read %s: %w", path, err)
	}
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return Memory{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if head.Version > memoryVersion {
		return Memory{}, fmt.Errorf("%s has version %d, this loom reads up to %d: %w", path, head.Version, memoryVersion, errMemoryNewer)
	}
	if head.Version < 1 {
		return Memory{}, fmt.Errorf("%s has version %d: it must be at least 1", path, head.Version)
	}
	var m Memory
	if err := json.Unmarshal(data, &m); err != nil {
		return Memory{}, fmt.Errorf("parse %s: %w", path, err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return Memory{}, fmt.Errorf("parse %s: %w", path, err)
	}
	for k, v := range top {
		if isMemoryKey(k) {
			continue
		}
		if m.extra == nil {
			m.extra = map[string]json.RawMessage{}
		}
		m.extra[k] = v
	}
	if m.PRs == nil {
		m.PRs = map[int]PRMemory{}
	}
	if m.Issues == nil {
		m.Issues = map[int]IssueMemory{}
	}
	return m, nil
}

// isMemoryKey reports whether k is one of the keys Memory decodes itself
// (encoding/json matches keys without regard to case).
func isMemoryKey(k string) bool {
	for _, known := range []string{"version", "repo", "prs", "issues"} {
		if strings.EqualFold(k, known) {
			return true
		}
	}
	return false
}

// SaveMemory writes m to path atomically (mode 0600, the directory made with
// mode 0700 when absent), through config.AtomicWriteFile. It stamps the
// version, writes {} for a nil map, leaves out an empty Repo, and writes the unknown top-level keys
// LoadMemory found back unchanged.
func SaveMemory(path string, m Memory) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	prs, issues := m.PRs, m.Issues
	if prs == nil {
		prs = map[int]PRMemory{}
	}
	if issues == nil {
		issues = map[int]IssueMemory{}
	}
	top := make(map[string]json.RawMessage, len(m.extra)+4)
	for k, v := range m.extra {
		top[k] = v
	}
	known := map[string]any{"version": memoryVersion, "prs": prs, "issues": issues}
	if m.Repo != "" {
		known["repo"] = m.Repo
	}
	for k, v := range known {
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("encode %s: %w", MemoryFile, err)
		}
		top[k] = raw
	}
	data, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", MemoryFile, err)
	}
	return config.AtomicWriteFile(path, append(data, '\n'), 0o600)
}

// SetAsideMemory renames the memory at path to a file of its own beside it,
// watch-<owner>-<name>-<UTC time>.json for repo (HOST/OWNER/NAME), and returns
// the new path: the watcher moved to another repository, and what it knew of
// repo is kept rather than deleted. A name already taken gets -2, -3, …, so
// nothing is overwritten. With no file at path it does nothing and returns "".
func SetAsideMemory(path, repo string, now time.Time) (string, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	_, slug, _ := strings.Cut(repo, "/")
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_':
			return r
		}
		return '-'
	}, slug)
	base := strings.TrimSuffix(path, ".json") + "-" + safe + "-" + now.UTC().Format("20060102T150405Z")
	aside := base + ".json"
	for n := 2; ; n++ {
		if _, err := os.Lstat(aside); errors.Is(err, fs.ErrNotExist) {
			break
		} else if err != nil {
			return "", fmt.Errorf("set aside %s: %w", path, err)
		}
		aside = fmt.Sprintf("%s-%d.json", base, n)
	}
	if err := os.Rename(path, aside); err != nil {
		return "", fmt.Errorf("set aside %s: %w", path, err)
	}
	return aside, nil
}

// RecordNudge counts one more nudge of kind on pr and keeps its key and time
// (the repeat guard's inputs), returning the new count. Counts are per PR and
// kind for the PR's life.
func (m *Memory) RecordNudge(pr int, kind string, key string, at time.Time) int {
	if m.PRs == nil {
		m.PRs = map[int]PRMemory{}
	}
	p := m.PRs[pr]
	if p.Nudges == nil {
		p.Nudges = map[string]NudgeRecord{}
	}
	rec := p.Nudges[kind]
	rec.N++
	rec.Key = key
	rec.At = at
	p.Nudges[kind] = rec
	m.PRs[pr] = p
	return rec.N
}

// RecordEscalation records that the watcher escalated issue, replacing an
// earlier record. What the issue's `Seen` and `Commented` hold is kept.
func (m *Memory) RecordEscalation(issue int, reason string, at time.Time) {
	if m.Issues == nil {
		m.Issues = map[int]IssueMemory{}
	}
	is := m.Issues[issue]
	is.Escalated = &Escalation{At: at, Reason: reason}
	m.Issues[issue] = is
}

// RecordCommented records that the comment of the escalation with reason was
// posted on issue, so a retry of the same escalation (its label failed) skips
// the comment (spec §4.4). The escalation and what the issue's `Seen` holds
// are kept.
func (m *Memory) RecordCommented(issue int, reason string) {
	if m.Issues == nil {
		m.Issues = map[int]IssueMemory{}
	}
	is := m.Issues[issue]
	is.Commented = reason
	m.Issues[issue] = is
}

// ClearCommented forgets the reason of the last posted escalation comment on
// issue, once the escalation is recorded: a later escalation, after the label
// is removed, comments again even with the same reason. Nothing else of the
// issue's record changes.
func (m *Memory) ClearCommented(issue int) {
	if is, ok := m.Issues[issue]; ok {
		is.Commented = ""
		m.Issues[issue] = is
	}
}

// Settle marks each of prs settled, making a record for one the memory has
// not seen. The nudge counts are kept.
func (m *Memory) Settle(prs []int) {
	for _, pr := range prs {
		if m.PRs == nil {
			m.PRs = map[int]PRMemory{}
		}
		p := m.PRs[pr]
		p.Settled = true
		m.PRs[pr] = p
	}
}

// RecordResumeFailure records that a resume of pr failed for reason at at:
// the first failure sets the time the failures began, a later one only
// replaces the reason (spec §4.5).
func (m *Memory) RecordResumeFailure(pr int, reason string, at time.Time) {
	if m.PRs == nil {
		m.PRs = map[int]PRMemory{}
	}
	p := m.PRs[pr]
	if p.ResumeFailed == nil {
		p.ResumeFailed = &ResumeFailure{Since: at}
	}
	p.ResumeFailed.Reason = reason
	m.PRs[pr] = p
}

// ClearResumeFailure forgets pr's resume failures: a resume created its
// session, or the issue escalated. It reports whether there was one to forget.
func (m *Memory) ClearResumeFailure(pr int) bool {
	p, ok := m.PRs[pr]
	if !ok || p.ResumeFailed == nil {
		return false
	}
	p.ResumeFailed = nil
	m.PRs[pr] = p
	return true
}

// SetSeen stores the issue-changed fingerprint (spec §4.2) the watcher has
// acted on. An existing escalation and commented reason are kept.
func (m *Memory) SetSeen(issue int, seen string) {
	if m.Issues == nil {
		m.Issues = map[int]IssueMemory{}
	}
	is := m.Issues[issue]
	is.Seen = seen
	m.Issues[issue] = is
}

// Clone returns a deep copy, so a poll job's snapshot and the model's own
// memory never share a map. Its maps are never nil.
func (m Memory) Clone() Memory {
	c := Memory{
		Version: m.Version,
		Repo:    m.Repo,
		PRs:     make(map[int]PRMemory, len(m.PRs)),
		Issues:  make(map[int]IssueMemory, len(m.Issues)),
	}
	for n, p := range m.PRs {
		cp := PRMemory{Settled: p.Settled}
		if p.Nudges != nil {
			cp.Nudges = maps.Clone(p.Nudges)
		}
		if p.ResumeFailed != nil {
			f := *p.ResumeFailed
			cp.ResumeFailed = &f
		}
		c.PRs[n] = cp
	}
	for n, is := range m.Issues {
		ci := IssueMemory{Seen: is.Seen, Commented: is.Commented}
		if is.Escalated != nil {
			e := *is.Escalated
			ci.Escalated = &e
		}
		c.Issues[n] = ci
	}
	if m.extra != nil {
		c.extra = maps.Clone(m.extra)
	}
	return c
}
