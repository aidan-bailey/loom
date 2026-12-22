// Package flowpipe owns the flow pipeline's record: the file a plan's pipeline
// is kept in (<state>/pipelines/<id>.json), its states, bounds, ids, launch id,
// flow copy and card keys, and Move, the rule that moves it from the engine
// states that name it. Only the daemon writes a record; the CLI and the board
// read it. The package imports config and flowcore and none of the engines, so
// flowview, flowdraft, flowrun and core can import it.
package flowpipe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/config"
)

// Schema is the record's current schema version.
const Schema = 1

// A pipeline's states.
const (
	StateSubmitted = "submitted"
	StateDrafting  = "drafting"
	StateDrafted   = "drafted"
	StateRunning   = "running"
	StateEnded     = "ended"
	StateCancelled = "cancelled"
)

// The gates' words.
const (
	WordApprove = "approve"
	WordStart   = "start"
	WordCancel  = "cancel"
	WordDone    = "done"
)

// The record's bounds, in bytes.
const (
	MaxRecord   = 256 << 10 // a record's file
	MaxEstimate = 16 << 10  // the stored estimate
	MaxNote     = 48 << 10  // a send-back note
)

// Entry is a story of the skeleton as the first gate shows it.
type Entry struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Tier  string `json:"tier"`
	Form  string `json:"form"`
}

// Record is a pipeline's file. Every time is an RFC 3339 UTC string.
type Record struct {
	Schema int    `json:"schema"`
	ID     string `json:"id"`
	State  string `json:"state"`

	Plan   string `json:"plan"` // repo-relative and clean
	Spec   string `json:"spec"` // repo-relative and clean
	Part   string `json:"part,omitempty"`
	Budget string `json:"budget"`

	Session uint64 `json:"session"` // the design session's InstanceID
	Title   string `json:"title"`
	Account string `json:"account,omitempty"`

	Launch string `json:"launch,omitempty"` // LaunchOf(Session, ID), set at the first approve
	Draft  string `json:"draft,omitempty"`  // the draft engine's id
	Run    string `json:"run,omitempty"`    // the run engine's id

	Submitted string `json:"submitted"`
	Approved  string `json:"approved,omitempty"`
	DraftedAt string `json:"drafted_at,omitempty"`
	Started   string `json:"started,omitempty"`
	EndedAt   string `json:"ended_at,omitempty"`

	Outcome   string `json:"outcome,omitempty"` // "draft <status>", "run <status>" or "cancelled"
	Dismissed bool   `json:"dismissed,omitempty"`
	Failure   string `json:"failure,omitempty"` // the last gate action's failure, cleared by the next move

	Stories  []Entry `json:"stories"`
	Estimate string  `json:"estimate"`
}

// Live reports whether the pipeline is neither ended nor cancelled.
func (r *Record) Live() bool {
	return r.State != StateEnded && r.State != StateCancelled
}

// Newer reports whether a newer loom wrote the record.
func (r *Record) Newer() bool { return r.Schema > Schema }

// Dir is the directory a state dir keeps its records in.
func Dir(stateDir string) string { return filepath.Join(stateDir, "pipelines") }

// Path is the file of the record id.
func Path(stateDir string, id string) string { return filepath.Join(Dir(stateDir), id+".json") }

// CopyDir is the pipeline's flow copy inside a worktree's git dir.
func CopyDir(gitDir string, id string) string { return filepath.Join(gitDir, "loom-flow", id) }

// IsCopyDir reports whether root is shaped as CopyDir makes one.
func IsCopyDir(root string) bool { return filepath.Base(filepath.Dir(root)) == "loom-flow" }

// PlainID reports whether id is a non-empty run of ASCII letters, digits, '.',
// '_' and '-' that does not start with a dot: so it holds no path separator or
// ':' and is never "." or "..".
func PlainID(id string) bool {
	if id == "" || id[0] == '.' {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// LaunchPrefix starts a pipeline's launch id.
const LaunchPrefix = "pipeline:"

// LaunchOf is the launch id of pipeline id of design session session:
// pipeline:<session>:<id>. The session makes it unique across the daemon,
// where an id is unique only in its worktree.
func LaunchOf(session uint64, id string) string {
	return LaunchPrefix + strconv.FormatUint(session, 10) + ":" + id
}

// ParseLaunch is LaunchOf's inverse. ok is false for a launch without the
// prefix, a session that is not a decimal number above 0 and an id that is
// not PlainID.
func ParseLaunch(launch string) (session uint64, id string, ok bool) {
	rest, found := strings.CutPrefix(launch, LaunchPrefix)
	if !found {
		return 0, "", false
	}
	sess, id, found := strings.Cut(rest, ":")
	if !found {
		return 0, "", false
	}
	n, err := strconv.ParseUint(sess, 10, 64)
	if err != nil || n == 0 || !PlainID(id) {
		return 0, "", false
	}
	return n, id, true
}

// GateKey is the key of the gate card of pipeline id at state.
func GateKey(id string, state string) string { return "gate:" + id + ":" + state }

// EndedKey is the key of the ended card of pipeline id.
func EndedKey(id string) string { return "ended:" + id }

// UnreadableKey is the key of the card of an unreadable record at path. It is
// a card's key and never a word's.
func UnreadableKey(path string) string { return "pipeline:" + path }

// ParseKey reads a gate key or an ended key. kind is "gate" or "ended"; state
// is "" for an ended key. ok is false for any other string, an empty id or
// state in a gate key, and a pipeline: key. The id is not checked for PlainID.
func ParseKey(key string) (kind string, id string, state string, ok bool) {
	if rest, found := strings.CutPrefix(key, "gate:"); found {
		id, state, found := strings.Cut(rest, ":")
		if !found || id == "" || state == "" {
			return "", "", "", false
		}
		return "gate", id, state, true
	}
	if id, found := strings.CutPrefix(key, "ended:"); found && id != "" {
		return "ended", id, "", true
	}
	return "", "", "", false
}

// Seen is an engine state that names the pipeline; Status is flowcore's.
type Seen struct {
	ID     string
	Status string
}

// ErrEngineGone is Move's error for a pipeline whose engine state is gone.
var ErrEngineGone = errors.New("the pipeline's engine state is gone")

// Load reads the record at path. It refuses a file over MaxRecord, bad JSON, an
// empty id, an id that is not PlainID or not the file's stem and, unless the
// record is Newer, a state outside the six. A missing file is an error wrapping
// os.ErrNotExist. A Newer record loads as decoded, its state unchecked.
func Load(path string) (*Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open pipeline record: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxRecord+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read: %w", path, err)
	}
	if len(b) > MaxRecord {
		return nil, fmt.Errorf("%s: over %d KiB", path, MaxRecord>>10)
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: bad JSON: %v", path, err)
	}
	if r.ID == "" {
		return nil, fmt.Errorf("%s: no id", path)
	}
	if !PlainID(r.ID) || r.ID != stem(path) {
		return nil, fmt.Errorf("%s: id %q is not the file's name", path, r.ID)
	}
	if !r.Newer() && !knownState(r.State) {
		return nil, fmt.Errorf("%s: unknown state %q", path, r.State)
	}
	return &r, nil
}

func stem(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".json")
}

func knownState(s string) bool {
	switch s {
	case StateSubmitted, StateDrafting, StateDrafted, StateRunning, StateEnded, StateCancelled:
		return true
	}
	return false
}

// check is the refusals Save and Create share, in order, and the encoding.
func check(path string, r *Record) ([]byte, error) {
	if r.Newer() {
		return nil, fmt.Errorf("%s: the record is from a newer loom (schema %d); not rewriting it", path, r.Schema)
	}
	if !PlainID(r.ID) || r.ID != stem(path) {
		return nil, fmt.Errorf("%s: id %q is not the file's name", path, r.ID)
	}
	if !knownState(r.State) {
		return nil, fmt.Errorf("%s: unknown state %q", path, r.State)
	}
	if len(r.Estimate) > MaxEstimate {
		return nil, fmt.Errorf("%s: estimate over %d KiB", path, MaxEstimate>>10)
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("%s: encode: %w", path, err)
	}
	b = append(b, '\n')
	if len(b) > MaxRecord {
		return nil, fmt.Errorf("%s: record over %d KiB", path, MaxRecord>>10)
	}
	return b, nil
}

// Save writes r to path, whole and atomically, creating the directory (0o700)
// when missing; the file is 0o600. It refuses what Load would refuse, writes
// nothing on a refusal, and changes no field of r. The caller serialises
// writes per pipeline.
func Save(path string, r *Record) error {
	b, err := check(path, r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := config.AtomicWriteFile(path, b, 0o600); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Create writes a new record to a path no file holds yet: Save's refusals and
// its write, with the check and the creation one atomic step (the temporary
// file linked to path with os.Link, which refuses an existing name). When path
// exists the error wraps os.ErrExist and that file is as it was.
func Create(path string, r *Record) error {
	b, err := check(path, r)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return fmt.Errorf("%s: create temp: %w", path, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := io.Copy(tmp, bytes.NewReader(b)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%s: write temp: %w", path, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%s: chmod temp: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%s: fsync temp: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%s: close temp: %w", path, err)
	}
	if err := os.Link(tmpPath, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s: record exists: %w", path, os.ErrExist)
		}
		return fmt.Errorf("%s: link: %w", path, err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// File is one entry of List: the record at Path, or why it did not load.
type File struct {
	Path string
	Rec  *Record
	Err  error
}

// List reads every *.json in Dir(stateDir), by name. A record that fails Load
// is a File with Err set and Rec nil, never dropped. A missing directory is no
// files and no error.
func List(stateDir string) ([]File, error) {
	es, err := os.ReadDir(Dir(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list pipelines: %w", err)
	}
	var files []File
	for _, e := range es {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := Path(stateDir, strings.TrimSuffix(e.Name(), ".json"))
		rec, err := Load(p)
		files = append(files, File{Path: p, Rec: rec, Err: err})
	}
	return files, nil
}

// NextID is stem, else stem-2, stem-3 and on: the first that no file of Dir
// holds (an unreadable record still holds its id) and that no engine state
// under runs and drafts names in its pipeline key, so an id a removed record
// once gave an engine is never given again. It reads and reserves nothing: the
// caller writes the record with Create, which refuses an id another writer took
// meanwhile. An id that cannot be proved free is an error.
func NextID(stateDir string, stem string) (string, error) {
	if !PlainID(stem) {
		return "", fmt.Errorf("pipeline id %q is not a plain id", stem)
	}
	taken := map[string]bool{}
	es, err := os.ReadDir(Dir(stateDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read pipelines: %w", err)
	}
	for _, e := range es {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			taken[name] = true
		}
	}
	for _, sub := range []string{"runs", "drafts"} {
		dir := filepath.Join(stateDir, sub)
		es, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read %s: %w", sub, err)
		}
		for _, e := range es {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				return "", fmt.Errorf("read %s/%s: %w", sub, e.Name(), err)
			}
			var named struct {
				Pipeline string `json:"pipeline"`
			}
			if json.Unmarshal(b, &named) == nil && named.Pipeline != "" {
				taken[named.Pipeline] = true
			}
		}
	}
	id := stem
	for n := 2; taken[id]; n++ {
		id = fmt.Sprintf("%s-%d", stem, n)
	}
	return id, nil
}

// Test seams, nil in production: beforeCopyRemoval runs between RemoveCopy's
// check and the opening of its roots; afterCopyOpened after the copy's root is
// open, just before the removal; afterCopyChecked between the Lstat of the
// copy's directory and the opening of its root.
var (
	beforeCopyRemoval func()
	afterCopyChecked  func()
	afterCopyOpened   func()
)

// RemoveCopy removes the pipeline's flow copy, the directory CopyDir names, and
// nothing else; it is the only way a flow copy is removed. It refuses, removing
// nothing, an id that is not PlainID, a gitDir that is not absolute and a copy
// whose parent, with its symlinks resolved, is not loom-flow directly under the
// resolved gitDir. A gitDir, a loom-flow or a copy that is not there is no
// error. The removal goes through an os.Root opened on the resolved git dir,
// never through a joined path, so a loom-flow swapped for a link after the
// check is refused or not followed, and a copy that is itself a symlink goes as
// the link.
func RemoveCopy(gitDir string, id string) error {
	if !PlainID(id) {
		return fmt.Errorf("remove flow copy: id %q is not a plain id", id)
	}
	if !filepath.IsAbs(gitDir) {
		return fmt.Errorf("remove flow copy: git dir %q is not absolute", gitDir)
	}
	resolved, err := filepath.EvalSymlinks(gitDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove flow copy: %w", err)
	}
	want := filepath.Join(resolved, "loom-flow")
	got, err := filepath.EvalSymlinks(want)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove flow copy: %w", err)
	}
	if got != want {
		return fmt.Errorf("remove flow copy: %s resolves to %s, not directly under the git dir; nothing was removed", want, got)
	}
	if beforeCopyRemoval != nil {
		beforeCopyRemoval()
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("remove flow copy: %w", err)
	}
	defer root.Close()
	fi, err := root.Lstat("loom-flow")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove flow copy: %w", err)
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("remove flow copy: %s is not a directory; nothing was removed", want)
	}
	if afterCopyChecked != nil {
		afterCopyChecked()
	}
	flow, err := root.OpenRoot("loom-flow")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove flow copy: %w", err)
	}
	defer flow.Close()
	opened, err := flow.Stat(".")
	if err != nil {
		return fmt.Errorf("remove flow copy: %w", err)
	}
	if !os.SameFile(fi, opened) {
		return fmt.Errorf("remove flow copy: %s changed while it was opened; nothing was removed", want)
	}
	if _, err := flow.Lstat(id); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("remove flow copy: %w", err)
	}
	if afterCopyOpened != nil {
		afterCopyOpened()
	}
	if err := flow.RemoveAll(id); err != nil {
		return fmt.Errorf("remove flow copy %s: %w", CopyDir(resolved, id), err)
	}
	return nil
}
