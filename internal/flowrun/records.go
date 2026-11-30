package flowrun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/sched"
)

// The records of flow in loom part 3a's agent runs and part 2's gate runs:
// <state>/agents/<name>.json and <state>/gates/<name>.json. internal/cli
// writes them; internal/flowview reads them. One type, two users.

// GateSchema is the gate record's version.
const GateSchema = 1

// GateRecord is one `loom flow gates start` and what became of it: the run
// record, <state>/gates/<name>.json.
type GateRecord struct {
	Schema    int              `json:"schema"`
	Name      string           `json:"name"`
	Kind      string           `json:"kind"` // "story" or "final"
	Commits   []string         `json:"commits,omitempty"`
	Cwd       string           `json:"cwd"` // where its jobs run, queued-again ones too
	Steps     []GateRecordStep `json:"steps"`
	Cancelled bool             `json:"cancelled,omitempty"`
	// Nonce is this run's own, which keys each of its submits (gateKey);
	// "" in a record from before keys, whose submits carry none.
	Nonce string `json:"nonce,omitempty"`
}

// GateRecordStep is one line of the expansion and what became of it.
type GateRecordStep struct {
	Line    string        `json:"line"`              // as the expansion printed it, a LOCKED line as RUN <command>
	Run     bool          `json:"run,omitempty"`     // a RUN or LOCKED line, which a job runs
	Locks   []string      `json:"locks,omitempty"`   // a LOCKED line's locks, which each of its jobs takes
	Jobs    []sched.JobID `json:"jobs,omitempty"`    // its job in each generation, the latest last
	Verdict string        `json:"verdict,omitempty"` // "" until judged
	Why     string        `json:"why,omitempty"`
	Log     string        `json:"log,omitempty"` // its output, copied when its job ended
}

// gateFailing is the verdicts that fail a run, in the order a tally lists
// them after PASS: internal/cli's verdictFail, verdictKilled, verdictInfra
// and verdictVacuous (TestGateFailing_IsTheCLIsVerdicts).
var gateFailing = []string{"FAIL", "FAIL (killed)", "FAIL (infra)", "VACUOUS"}

// GateFailing is a copy of the verdicts that fail a gate run.
func GateFailing() []string { return slices.Clone(gateFailing) }

// Text is the line past its first word: a RUN line's command, or a SKIPPED
// or FAIL line's gate and why.
func (s GateRecordStep) Text() string {
	_, rest, _ := strings.Cut(s.Line, " ")
	return rest
}

// Job is the step's latest job, 0 for none.
func (s GateRecordStep) Job() sched.JobID {
	if len(s.Jobs) == 0 {
		return 0
	}
	return s.Jobs[len(s.Jobs)-1]
}

// Ended reports whether every step has a verdict, or the run was cancelled.
func (r *GateRecord) Ended() bool {
	return r.Cancelled || !slices.ContainsFunc(r.Steps, func(s GateRecordStep) bool { return s.Verdict == "" })
}

// Failed reports whether a step's verdict fails the run.
func (r *GateRecord) Failed() bool {
	return slices.ContainsFunc(r.Steps, func(s GateRecordStep) bool { return slices.Contains(gateFailing, s.Verdict) })
}

// GateOf is the table number of the step one of whose jobs is id, 0 for none.
func (r *GateRecord) GateOf(id sched.JobID) int {
	for i, s := range r.Steps {
		if id != 0 && slices.Contains(s.Jobs, id) {
			return i + 1
		}
	}
	return 0
}

// GatePath is gate run name's record in dir.
func GatePath(dir, name string) string { return filepath.Join(dir, name+".json") }

// LoadGate reads gate run name's record in dir, refusing one it can't
// decode or of another schema.
func LoadGate(dir, name string) (*GateRecord, error) {
	return ReadGate(GatePath(dir, name))
}

// ReadGate is LoadGate by the record's path.
func ReadGate(path string) (*GateRecord, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r GateRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if r.Schema != GateSchema {
		return nil, fmt.Errorf("%s: schema %d, and this loom reads %d", path, r.Schema, GateSchema)
	}
	return &r, nil
}

// SaveGate writes r whole (a temp file renamed).
func SaveGate(dir string, r *GateRecord) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return config.AtomicWriteFile(GatePath(dir, r.Name), append(b, '\n'), 0o600)
}

// The agent run's record, its statuses and its files are flowcore's.
const (
	AgentSchema     = flowcore.AgentSchema
	AgentRunning    = flowcore.AgentRunning
	AgentFailed     = flowcore.AgentFailed
	AgentCancelled  = flowcore.AgentCancelled
	AgentUsageLimit = flowcore.AgentUsageLimit
	AgentAPIError   = flowcore.AgentAPIError
)

type (
	// AgentRecord is flowcore.AgentRecord.
	AgentRecord = flowcore.AgentRecord
	// Limit is flowcore.Limit.
	Limit = flowcore.Limit
	// AgentRecordJob is flowcore.AgentRecordJob.
	AgentRecordJob = flowcore.AgentRecordJob
)

// AgentPath is flowcore.AgentPath.
func AgentPath(dir, name string) string { return flowcore.AgentPath(dir, name) }

// LoadAgent is flowcore.LoadAgent.
func LoadAgent(dir, name string) (*AgentRecord, error) { return flowcore.LoadAgent(dir, name) }

// ReadAgent is flowcore.ReadAgent.
func ReadAgent(path string) (*AgentRecord, error) { return flowcore.ReadAgent(path) }

// SaveAgent is flowcore.SaveAgent.
func SaveAgent(dir string, r *AgentRecord) error { return flowcore.SaveAgent(dir, r) }
