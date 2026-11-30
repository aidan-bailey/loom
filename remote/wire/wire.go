// Package wire is the frames a loom worker and the daemon exchange over the
// worker's WebSocket, and the bodies of the join request. It imports nothing
// but the standard library: the daemon and the worker both build it, and the
// worker must not link the daemon's code.
package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// The bounds of a frame (remote job workers spec, "The connection"): a frame
// is at most MaxFrame bytes of JSON, and a chunk carries at most MaxChunk
// bytes of output.
const (
	MaxFrame = 1 << 20
	MaxChunk = 256 << 10
)

// The frame types. The first group is sent by the worker, the second by the
// daemon.
const (
	TypeHello    = "hello"
	TypeState    = "state"
	TypeAccepted = "accepted"
	TypeStarted  = "started"
	TypeRefused  = "refused"
	TypeChunk    = "chunk"
	TypeExit     = "exit"
	TypeLeaving  = "leaving"

	TypeWelcome = "welcome"
	TypeOffer   = "offer"
	TypeAck     = "ack"
	TypeCancel  = "cancel"
	TypeDrain   = "drain"
)

// The states a worker reports in a state frame.
const (
	StateBootstrapping = "bootstrapping"
	StateIdle          = "idle"
	StateDraining      = "draining"
)

// Frame is one WebSocket text message: its Type and the one payload that
// type names, the field tagged with the type's own name.
type Frame struct {
	Type string `json:"type"`

	Hello    *Hello   `json:"hello,omitempty"`
	State    *State   `json:"state,omitempty"`
	Accepted *JobRef  `json:"accepted,omitempty"`
	Started  *JobRef  `json:"started,omitempty"`
	Refused  *Refused `json:"refused,omitempty"`
	Chunk    *Chunk   `json:"chunk,omitempty"`
	Exit     *Exit    `json:"exit,omitempty"`
	Leaving  *Reason  `json:"leaving,omitempty"`
	Welcome  *Welcome `json:"welcome,omitempty"`
	Offer    *Offer   `json:"offer,omitempty"`
	Ack      *Ack     `json:"ack,omitempty"`
	Cancel   *JobRef  `json:"cancel,omitempty"`
	Drain    *Reason  `json:"drain,omitempty"`
}

// Hello is the worker's first frame: what it is, what it holds, and the job
// it still runs or has output for, if any.
type Hello struct {
	Build         string     `json:"build"`
	Arch          string     `json:"arch"`
	CPUs          int        `json:"cpus"`
	MemBytes      int64      `json:"mem_bytes"`
	DiskFreeBytes int64      `json:"disk_free_bytes"`
	Heads         []RepoHead `json:"heads,omitempty"`
	Held          *Held      `json:"held,omitempty"`
}

// RepoHead is a repo key and the commit the worker holds for it.
type RepoHead struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
}

// Held is the job the worker runs or still has output, or an unacknowledged
// exit, for. Offset is the bytes of output it has spooled, and Done is the
// job's exit once it has ended.
type Held struct {
	Job     int64 `json:"job"`
	Attempt int   `json:"attempt"`
	Offset  int64 `json:"offset"`
	Done    *Exit `json:"done,omitempty"`
}

// State is a worker's state and, for a worker that is leaving the pool, why.
type State struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// JobRef names one attempt of one job.
type JobRef struct {
	Job     int64 `json:"job"`
	Attempt int   `json:"attempt"`
}

// Refused is a worker declining an offer.
type Refused struct {
	Job     int64  `json:"job"`
	Attempt int    `json:"attempt"`
	Reason  string `json:"reason"`
}

// Chunk is output at a byte offset of the job's log. Data is base64 in JSON.
type Chunk struct {
	Job     int64  `json:"job"`
	Attempt int    `json:"attempt"`
	Offset  int64  `json:"offset"`
	Data    []byte `json:"data"`
}

// Exit is how a job ended on the worker.
type Exit struct {
	Job         int64   `json:"job"`
	Attempt     int     `json:"attempt"`
	Code        int     `json:"code"`
	Signal      string  `json:"signal,omitempty"`
	MaxRSSKB    int64   `json:"max_rss_kb"`
	CPUSeconds  float64 `json:"cpu_seconds"`
	WallSeconds float64 `json:"wall_seconds"`
	Error       string  `json:"error,omitempty"`
}

// Reason is a leaving or a drain's why.
type Reason struct {
	Reason string `json:"reason"`
}

// Welcome answers a hello: the worker's ID, and its limits. MaxAgeSecs is
// the seconds left until the worker's credential expires.
type Welcome struct {
	Worker          string `json:"worker"`
	IdleTimeoutSecs int    `json:"idle_timeout_secs"`
	MaxAgeSecs      int    `json:"max_age_secs"`
	JobCapSecs      int    `json:"job_cap_secs"`
}

// Offer is a job for the worker to run. Repo is the repo key (remote.RepoKey
// of the main worktree's top), Folder is the job's folder relative to the
// job's own worktree top ("" for the top), and Bundle is false when the
// worker already holds what Commit needs.
type Offer struct {
	Job     int64    `json:"job"`
	Attempt int      `json:"attempt"`
	Repo    string   `json:"repo"`
	Commit  string   `json:"commit"`
	Folder  string   `json:"folder"`
	Argv    []string `json:"argv"`
	Env     []string `json:"env"`
	Bundle  bool     `json:"bundle"`
}

// Ack says the daemon holds the job's output up to Offset. Exit says it has
// also settled the job's exit, so the worker drops the job and its spool.
type Ack struct {
	Job     int64 `json:"job"`
	Attempt int   `json:"attempt"`
	Offset  int64 `json:"offset"`
	Exit    bool  `json:"exit,omitempty"`
}

// JoinRequest is the body of POST /api/v1/worker/join: the enrollment token
// and what the worker is.
type JoinRequest struct {
	Token string `json:"token"`
	Build string `json:"build"`
	Arch  string `json:"arch"`
}

// JoinResponse is the worker's ID and the credential it presents from then
// on.
type JoinResponse struct {
	Worker     string `json:"worker"`
	Credential string `json:"credential"`
}

// Validate checks f: its Type is known, the payload that type names is set
// and no other is, a chunk carries at most MaxChunk bytes, and no attempt or
// offset is negative. Each error starts "frame: ".
func (f Frame) Validate() error {
	payloads := []struct {
		typ string
		set bool
	}{
		{TypeHello, f.Hello != nil},
		{TypeState, f.State != nil},
		{TypeAccepted, f.Accepted != nil},
		{TypeStarted, f.Started != nil},
		{TypeRefused, f.Refused != nil},
		{TypeChunk, f.Chunk != nil},
		{TypeExit, f.Exit != nil},
		{TypeLeaving, f.Leaving != nil},
		{TypeWelcome, f.Welcome != nil},
		{TypeOffer, f.Offer != nil},
		{TypeAck, f.Ack != nil},
		{TypeCancel, f.Cancel != nil},
		{TypeDrain, f.Drain != nil},
	}
	known := false
	for _, p := range payloads {
		if p.typ != f.Type {
			continue
		}
		known = true
		if !p.set {
			return fmt.Errorf("frame: type %q needs its %s payload", f.Type, f.Type)
		}
	}
	if !known {
		return fmt.Errorf("frame: unknown type %q", f.Type)
	}
	for _, p := range payloads {
		if p.set && p.typ != f.Type {
			return fmt.Errorf("frame: type %q also carries a %s payload", f.Type, p.typ)
		}
	}
	return f.checkBounds()
}

// count is a named number a frame must not carry negative.
type count struct {
	name string
	n    int64
}

// nonNegative returns the error for the first negative count of a frame of
// type typ.
func nonNegative(typ string, counts ...count) error {
	for _, c := range counts {
		if c.n < 0 {
			return fmt.Errorf("frame: type %q: %s is %d: it can't be negative", typ, c.name, c.n)
		}
	}
	return nil
}

// checkBounds is Validate's check of the numbers and sizes in f's payload,
// which Validate has found set.
func (f Frame) checkBounds() error {
	switch f.Type {
	case TypeHello:
		h := f.Hello.Held
		if h == nil {
			return nil
		}
		if err := nonNegative(f.Type, count{"held attempt", int64(h.Attempt)}, count{"held offset", h.Offset}); err != nil {
			return err
		}
		if h.Done != nil {
			return nonNegative(f.Type, count{"held exit attempt", int64(h.Done.Attempt)})
		}
	case TypeAccepted:
		return nonNegative(f.Type, count{"attempt", int64(f.Accepted.Attempt)})
	case TypeStarted:
		return nonNegative(f.Type, count{"attempt", int64(f.Started.Attempt)})
	case TypeCancel:
		return nonNegative(f.Type, count{"attempt", int64(f.Cancel.Attempt)})
	case TypeRefused:
		return nonNegative(f.Type, count{"attempt", int64(f.Refused.Attempt)})
	case TypeExit:
		return nonNegative(f.Type, count{"attempt", int64(f.Exit.Attempt)})
	case TypeOffer:
		return nonNegative(f.Type, count{"attempt", int64(f.Offer.Attempt)})
	case TypeAck:
		return nonNegative(f.Type, count{"attempt", int64(f.Ack.Attempt)}, count{"offset", f.Ack.Offset})
	case TypeChunk:
		c := f.Chunk
		if err := nonNegative(f.Type, count{"attempt", int64(c.Attempt)}, count{"offset", c.Offset}); err != nil {
			return err
		}
		if len(c.Data) > MaxChunk {
			return fmt.Errorf("frame: type %q carries %d bytes: at most %d", f.Type, len(c.Data), MaxChunk)
		}
	}
	return nil
}

// Encode returns f as the JSON text of one WebSocket message. It refuses an
// invalid frame, and one whose JSON is over MaxFrame bytes, so a peer built
// from this package never sends what its own Decode would refuse.
func Encode(f Frame) ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("frame: encode: %w", err)
	}
	if len(b) > MaxFrame {
		return nil, fmt.Errorf("frame: the encoded frame is %d bytes: at most %d", len(b), MaxFrame)
	}
	return b, nil
}

// Decode parses one WebSocket message. It refuses a payload over MaxFrame
// bytes before parsing it, anything after the frame's JSON but white space,
// and a frame that is not valid. It ignores a field it does not know, so a
// build older than the sender still reads the frames it understands.
func Decode(b []byte) (Frame, error) {
	if len(b) > MaxFrame {
		return Frame{}, fmt.Errorf("frame: the payload is %d bytes: at most %d", len(b), MaxFrame)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var f Frame
	if err := dec.Decode(&f); err != nil {
		return Frame{}, fmt.Errorf("frame: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Frame{}, errors.New("frame: unexpected data after the frame")
	}
	if err := f.Validate(); err != nil {
		return Frame{}, err
	}
	return f, nil
}
