package flowdraft

import (
	"slices"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// Effects is everything the draft engine does outside its state; internal/cli
// implements it. Every wait is the effect's: Agent, Resume and Manager
// return once the run they start, or follow, has ended. Every path is
// relative to the drafts directory unless it says otherwise.
type Effects interface {
	flowcore.Effects

	// Save writes st whole.
	Save(st *State) error
	// Skeleton is `loom flow check-plan --skeleton --json` for the draft's
	// plan. When the skeleton check fails, fails is the FAIL lines and sk is
	// empty.
	Skeleton() (sk Skeleton, fails string, err error)
	// Profile writes the drafter's profile block to profile.md once and is
	// its absolute path.
	Profile() (path string, err error)
	// Read is the file's text, "" and no error for a file that is not there.
	Read(path string) (text string, err error)
	// Write writes the file whole, making its directory.
	Write(path string, text string) error
	// Copy copies each S<id>.md into dir.
	Copy(dir string, ids []string) error
	// Differs says whether S<id>.md differs from its copy in dir; a copy
	// that is not there is an error.
	Differs(dir string, id string) (bool, error)
	// KeepPlan saves the plan file as it stands beside the agent step name,
	// keeping a copy already saved. name is an agent step's name or
	// QuestionsName(id), the copy saved before the question round.
	KeepPlan(name string) error
	// PlanDiff is the unified diff of the plan file above its marker line
	// from the copy KeepPlan saved for name to now, "" when they are equal.
	PlanDiff(name string) (diff string, err error)
	// DropPlanEdit writes the plan's diff from the copy KeepPlan saved for
	// first to <agents dir>/<last>/rejected-plan.diff, restores that copy,
	// and is the diff's path; a replay that finds the file keeps it.
	DropPlanEdit(first string, last string) (saved string, err error)
	// Join is `loom flow join`; fails is its failure text.
	Join() (jm JoinMap, fails string, err error)
	// CheckPlan is `loom flow check-plan --json` (each story's plan line
	// range), its FAIL lines in fails, and the `WARN [lint]` lines of a plain
	// run in warns.
	CheckPlan() (stories []Checked, fails string, warns []string, err error)
	// Premises is `loom flow premises --rev <Base>`: its flags, "" when
	// nothing is flagged.
	Premises() (flags string, err error)
	// Packet is `loom flow packet --seams`, with `--changed` and its count of
	// names when changed: the packet's path and the count of names in it.
	Packet(changed bool) (path string, names int, err error)
	// Select is `loom flow plan-review --select`: each story's verdict. fails
	// is the script's stderr text, which names each offender as `Story <id>
	// is <form> but ...`; Selected.Why is the text after `Story <id>: ` in
	// the story's line.
	Select() (sel []Selected, fails string, err error)
	// Price is `loom flow costs draft <id> --json`.
	Price() (Priced, error)
	// Stamp replaces the plan file's `**Design stage:**` line with line,
	// else writes it directly above `## Stories`, and is the file's line
	// count after the write.
	Stamp(line string) (planLines int, err error)
	// RosterID is `loom flow conf roster`'s output.
	RosterID() (string, error)
}

// Skeleton is `loom flow check-plan --skeleton --json`'s object; the engine
// reads the story list from it and from nothing else. Part is "2 of 3" or
// "", BudgetDraft 0 without a Budget line, and Parallel each pair of the
// **Parallel:** line as "3+4".
type Skeleton struct {
	Spec          string   `json:"spec"`
	Part          string   `json:"part"`
	BudgetDraft   float64  `json:"budget_draft"`
	ContractLines int      `json:"contract_lines"`
	Parallel      []string `json:"parallel"`
	Stories       []Entry  `json:"stories"`
}

// Entry is one story's entry in the skeleton. Tier is deep or light; Files
// are the **Files:** line's paths, After the ids of its **Drafts after:**
// line, and Markers the profile's landmine markers its text names.
type Entry struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Tier    string   `json:"tier"`
	Form    string   `json:"form"`
	Files   []string `json:"files"`
	After   []string `json:"after"`
	Markers []string `json:"markers"`
}

// Story is the entry as a story: Effort xhigh when Markers is not empty, an
// empty Row, and slices of its own.
func (e Entry) Story() Story {
	s := Story{ID: e.ID, Title: e.Title, Tier: e.Tier, Form: e.Form,
		After: slices.Clone(e.After), Markers: slices.Clone(e.Markers), Files: slices.Clone(e.Files)}
	if len(e.Markers) > 0 {
		s.Effort = "xhigh"
	}
	return s
}

// JoinMap is join.json's schema: each story's place in the joined plan.
type JoinMap struct {
	Stories []Joined `json:"stories"`
}

// Joined is a story's range in the joined plan: Start its first line,
// Lines its count, Entry the plan lines of its opening lines.
type Joined struct {
	ID    string `json:"id"`
	Start int    `json:"start"`
	Lines int    `json:"lines"`
	Entry [2]int `json:"entry"`
}

// Checked is a story's range in the plan as `loom flow check-plan --json`
// reads it.
type Checked struct {
	ID   string `json:"id"`
	Line int    `json:"line"`
	End  int    `json:"end"`
}

// Selected is `plan-review --select`'s verdict for a story: whether a risk
// reviewer reads it, and why.
type Selected struct {
	ID     string
	Review bool
	Why    string
}

// Priced is the draft's cost as `loom flow costs draft --json` prints it:
// USD the logged total, WithThinking with the estimated thinking, and the
// skeleton review's, the risk review's, the manager's, the seams recon's and
// the premise checks' shares. None of the five is in a form.
type Priced struct {
	USD          float64
	WithThinking float64
	Skeleton     float64
	Risk         float64
	Manager      float64
	Recon        float64
	Premise      float64
	Forms        []FormCost
}

// FormCost is what the drafters and fixers of one form's stories cost.
type FormCost struct {
	Form    string
	Stories int
	USD     float64
}
