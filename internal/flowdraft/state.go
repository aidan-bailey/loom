// Package flowdraft is flow in loom's draft engine (the flow pipeline's
// part 2): it drafts a supervised plan from its committed spec and skeleton
// as `/flow:draft`'s session did by hand. It drives one drafter a story, the
// skeleton reviewer, the plan reviewers and flow's plan tools through
// Effects, and asks the headless manager each judgement (flowcore's judge)
// before it parks the draft for the owner alone. It replays like the run
// engine: every step has a deterministic name and a memoized result. This
// file is the state and its findings.
package flowdraft

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowcore"
)

// Schema is the draft state's version.
const Schema = 1

// The sources of a finding (Finding.Source). An amendment is a `FIX:` line
// of the manager's answer; the summary counts it under the skeleton.
const (
	SourceSkeleton  = "skeleton"
	SourcePremises  = "premises"
	SourceSeams     = "seams"
	SourceReview    = "review"
	SourceAmendment = "amendment"
)

// A finding's states (Finding.State).
const (
	FindingOpen      = "open"
	FindingClosed    = "closed"
	FindingFixed     = "fixed"
	FindingUnapplied = "unapplied"
	FindingWave      = "wave"
	FindingAccepted  = "accepted"
)

// State is a draft's state, <state>/drafts/<id>.json. flowcore.Common is
// embedded without a tag, so its keys are the run state's.
type State struct {
	flowcore.Common

	// Drafts is the drafts directory, absolute.
	Drafts string `json:"drafts"`
	// Part and Budget are the skeleton's **Part:** and the draft figure of
	// its **Budget:** line.
	Part   string  `json:"part,omitempty"`
	Budget float64 `json:"budget,omitempty"`
	// Stories is the story list: the skeleton's, then the settled one.
	Stories []Story `json:"stories"`
	// Findings is every finding of the draft. The engine resets it with the
	// rows at the start of each pass and rebuilds it as the procedure
	// replays.
	Findings []Finding `json:"findings,omitempty"`
	Summary  Summary   `json:"summary"`
	// DesignStage is the line the commit step wrote above `## Stories`.
	DesignStage string `json:"design_stage,omitempty"`
}

// Story is one story of the plan and its row. Effort is xhigh when Markers
// is not empty, else "".
type Story struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Tier    string   `json:"tier"`
	Form    string   `json:"form,omitempty"`
	Effort  string   `json:"effort,omitempty"`
	After   []string `json:"after,omitempty"`
	Markers []string `json:"markers,omitempty"`
	Files   []string `json:"files,omitempty"`
	Row     Row      `json:"row"`
}

// Row is what the draft made of a story, derived on each pass. Drafter is
// the story's latest drafter step name, Settled the count of SETTLED: lines
// that name the story plus one for an accepted split, Findings the count of
// its open findings, and Review pending, skipped, clean, findings or
// re-check.
type Row struct {
	Drafter  string `json:"drafter,omitempty"`
	Drafted  bool   `json:"drafted,omitempty"`
	Settled  int    `json:"settled,omitempty"`
	Findings int    `json:"findings,omitempty"`
	Review   string `json:"review,omitempty"`
	Fixer    string `json:"fixer,omitempty"`
}

// Summary is what the draft's hand-over says; the engine fills it as the
// draft ends. Dropped is the **Parallel:** pairs dropped, Open the ids of
// the findings the owner accepted open, Minors the ids of the re-check's
// Minor findings a fixer got with no card (one it left unapplied is accepted
// but not in Open).
type Summary struct {
	Drafted  int           `json:"drafted,omitempty"`
	Sources  []SourceCount `json:"sources,omitempty"`
	Reviewed []string      `json:"reviewed,omitempty"`
	Skipped  []string      `json:"skipped,omitempty"`
	WaveJobs int           `json:"wave_jobs,omitempty"`
	Dropped  []string      `json:"dropped,omitempty"`
	Open     []string      `json:"open,omitempty"`
	Minors   []string      `json:"minors,omitempty"`
	USD      float64       `json:"usd,omitempty"`
	// UnpricedModels is the models with no price, whose cost USD leaves out.
	UnpricedModels []string `json:"unpriced_models,omitempty"`
}

// SourceCount is how many findings a source gave and what became of them.
// Source is skeleton, premises, seams or review.
type SourceCount struct {
	Source string `json:"source"`
	Found  int    `json:"found"`
	Closed int    `json:"closed"`
	Fixed  int    `json:"fixed"`
	Open   int    `json:"open"`
}

// Finding is one defect found in the skeleton or a draft, by id (K, P, M, R
// or F). Stories are the stories it names; Entry says it is about a story's
// entry rather than its draft; Line is a draft line of Stories[0], or 0.
// State is open, closed, fixed, unapplied, wave or accepted.
type Finding struct {
	ID       string   `json:"id"`
	Source   string   `json:"source"`
	Severity string   `json:"severity,omitempty"`
	Stories  []string `json:"stories,omitempty"`
	Entry    bool     `json:"entry,omitempty"`
	Line     int      `json:"line,omitempty"`
	Text     string   `json:"text"`
	State    string   `json:"state"`
}

// Load reads a draft state, refusing one it can't decode or of another
// schema.
func Load(path string) (*State, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if st.Schema != Schema {
		return nil, fmt.Errorf("%s: schema %d, and this loom reads %d", path, st.Schema, Schema)
	}
	return &st, nil
}

// Save writes st whole at path (a temp file renamed).
func Save(path string, st *State) error {
	b, err := encode(st)
	if err != nil {
		return err
	}
	return config.AtomicWriteFile(path, b, 0o600)
}

// encode is st as Save writes it.
func encode(st *State) ([]byte, error) {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// addFinding appends f and is its id, the one allocator: the next number
// after the highest of f's prefix (K a skeleton finding, P a premise row, M
// a seams finding, F an amendment, R<story>. a review finding, by f's first
// story; any other source is numbered as a review finding). A finding with
// no state is open. A pointer findingByID gave is stale after it.
func (st *State) addFinding(f Finding) string {
	prefix := findingPrefix(f)
	n := 0
	for _, g := range st.Findings {
		if rest, ok := strings.CutPrefix(g.ID, prefix); ok {
			if k, err := strconv.Atoi(rest); err == nil && k > n {
				n = k
			}
		}
	}
	f.ID = fmt.Sprintf("%s%d", prefix, n+1)
	if f.State == "" {
		f.State = FindingOpen
	}
	st.Findings = append(st.Findings, f)
	return f.ID
}

// findingPrefix is the id prefix of f's source.
func findingPrefix(f Finding) string {
	switch f.Source {
	case SourceSkeleton:
		return "K"
	case SourcePremises:
		return "P"
	case SourceSeams:
		return "M"
	case SourceAmendment:
		return "F"
	}
	story := ""
	if len(f.Stories) > 0 {
		story = f.Stories[0]
	}
	return "R" + story + "."
}

// findingByID is the finding with id in the state's own list, or nil.
func (st *State) findingByID(id string) *Finding {
	for i := range st.Findings {
		if st.Findings[i].ID == id {
			return &st.Findings[i]
		}
	}
	return nil
}
