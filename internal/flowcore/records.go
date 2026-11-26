package flowcore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/sched"
)

// The agent run's record of flow in loom part 3a, <state>/agents/<name>.json.
// internal/cli writes it; internal/flowview reads it. The gate run's record,
// which only the run engine has, stays in internal/flowrun.

// AgentSchema is the record's version.
const AgentSchema = 1

// An agent run's statuses beside a report's own (part 3a spec §5.5).
const (
	AgentRunning   = "running"
	AgentFailed    = "failed"
	AgentCancelled = "cancelled"
	// AgentUsageLimit is a run whose job stopped on the account's usage
	// limit (usage-limit hold spec §3): resumable, like TURN_CAP, once it
	// resets; AgentRecord.Limit says which and when.
	AgentUsageLimit = "USAGE_LIMIT"
	// AgentAPIError is a run whose job ended on an error from the API that
	// is not a usage limit (an overload, a Cloudflare 403, a dropped
	// connection): no broken agent, so it is resumable, and the engine
	// resumes it on its own up to APIRetries times before it asks.
	AgentAPIError = "API_ERROR"
)

// AgentRecord is one `loom flow agent run` and every job after it on its
// Claude session: <state>/agents/<id>.json.
type AgentRecord struct {
	Schema   int              `json:"schema"`
	ID       string           `json:"id"`
	Role     string           `json:"role"`
	Effort   string           `json:"effort,omitempty"`
	Cwd      string           `json:"cwd"`
	Brief    string           `json:"brief"`
	Session  string           `json:"session,omitempty"`
	Jobs     []AgentRecordJob `json:"jobs"`
	Status   string           `json:"status"`
	Question string           `json:"question,omitempty"`
	Report   string           `json:"report,omitempty"`
	CostUSD  float64          `json:"cost_usd,omitempty"`
	Turns    int              `json:"turns,omitempty"`
	Why      string           `json:"why,omitempty"`
	Limit    *Limit           `json:"limit,omitempty"` // set at AgentUsageLimit

	// Rules are the package rules directories the run pre-loads, and
	// RulesBytes their CLAUDE.md files' size (package rules spec §2.2): a
	// resume passes the same.
	Rules      []string `json:"rules,omitempty"`
	RulesBytes int      `json:"rules_bytes,omitempty"`

	// Prefix is the file the run's job passes as --append-system-prompt-file
	// and Plan its LOOM_FLOW_PLAN (the manager's run, flow pipeline part 1):
	// a retry and a resume read them back, so each job carries them.
	Prefix string `json:"prefix,omitempty"`
	Plan   string `json:"plan,omitempty"`
}

// Limit is the usage limit an agent run stopped on (usage-limit hold spec
// §3): its window ("five_hour", "seven_day", …; "" unknown), when it resets
// (zero unknown), and when the run ended on it, which the engine measures
// the wait from, so a replay decides as the first pass did.
type Limit struct {
	Window string    `json:"window,omitempty"`
	Resets time.Time `json:"resets,omitzero"`
	At     time.Time `json:"at"`
}

// AgentRecordJob is one job of a run: its start, or an answer resuming it.
type AgentRecordJob struct {
	ID     sched.JobID `json:"id"`
	Answer string      `json:"answer,omitempty"`
	Read   bool        `json:"read,omitempty"` // its result is in the record
}

// Current is the run's latest job.
func (r *AgentRecord) Current() *AgentRecordJob { return &r.Jobs[len(r.Jobs)-1] }

// Ended reports whether the run has a report or ended without one.
func (r *AgentRecord) Ended() bool { return r.Status != AgentRunning }

// AgentPath is agent run name's record in dir.
func AgentPath(dir, name string) string { return filepath.Join(dir, name+".json") }

// LoadAgent reads agent run name's record in dir, refusing one it can't
// decode, of another schema, or with no job.
func LoadAgent(dir, name string) (*AgentRecord, error) {
	return ReadAgent(AgentPath(dir, name))
}

// ReadAgent is LoadAgent by the record's path.
func ReadAgent(path string) (*AgentRecord, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r AgentRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if r.Schema != AgentSchema {
		return nil, fmt.Errorf("%s: schema %d, and this loom reads %d", path, r.Schema, AgentSchema)
	}
	if len(r.Jobs) == 0 {
		return nil, fmt.Errorf("%s: a run with no job", path)
	}
	return &r, nil
}

// SaveAgent writes r whole (a temp file renamed).
func SaveAgent(dir string, r *AgentRecord) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return config.AtomicWriteFile(AgentPath(dir, r.ID), append(b, '\n'), 0o600)
}
