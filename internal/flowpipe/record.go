// Package flowpipe owns the flow pipeline's record: the file a plan's pipeline
// is kept in (<state>/pipelines/<id>.json), its states, bounds, ids, launch id,
// flow copy and card keys, and Move, the rule that moves it from the engine
// states that name it. Only the daemon writes a record; the CLI and the board
// read it. The package imports config and flowcore and none of the engines, so
// flowview, flowdraft, flowrun and core can import it.
package flowpipe

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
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
