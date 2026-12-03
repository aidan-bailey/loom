// Package flowview reads a worktree's flows for the flow visualisation
// (docs/superpowers/specs/2026-11-09-flow-visualisation-design.md): its
// plans, specs in design, drafts, run states, agent and gate records, and
// the repo's run records, as plain values. It holds no model and no UI,
// writes nothing, and runs no process but git.
package flowview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
)

// The engines a flow shows (Summary.Kind): a plan with a run state and a draft
// state shows the one that started later.
const (
	KindRun   = "run"
	KindDraft = "draft"
)

// Summary is one flow of a worktree, as the fleet chip and the Flows
// screen show it (spec §2).
type Summary struct {
	Plan       string    // the plan's path from the top level; the spec's for a flow in design
	Spec       string    // the plan's **Spec:** path, "" when it names none
	Title      string    // the spec's title, else the plan's
	Part       string    // "part N of M" for a plan of an epic, "epic, M parts" for a spec in design that splits, "" otherwise
	Stage      string    // the furthest stage begun (StageDesign … StageRecord)
	Status     string    // the shown engine's status, else StatusDesigning … StatusSupervised or flowrun.Done
	Kind       string    // whose Run, Engine, Status, Phase, Asks, OpenQuestion and RunWritten these are: KindRun or KindDraft, "" for a flow with neither
	Run        string    // the shown engine's id (a run's or a draft's), "" for none
	Engine     int64     // the shown engine's job, 0 for none
	Done       int       // stories done
	Total      int       // stories in the plan (the run's, once one exists)
	Drafted    int       // stories drafted, while drafting
	Asks       string    // the open question's kind, "" for none
	Phase      string    // the run's Phase with its story's step (runPhase), or a supervised run's or a draft's **Phase** line
	Updated    time.Time // the newest of the flow's files
	Unreadable string    // why a file of the flow can't be read, "" when every one can
	// OpenQuestion is the shown run's question while it is parked, nil
	// otherwise: the daemon's owner card. (FlowDetail's own Question is the
	// same question, read for the board.)
	OpenQuestion *flowrun.Question
	// Thread is OpenQuestion's discussion with the manager, its replies read
	// from the turns' agent records, and Discuss whether its card offers one
	// (the run has a spec, and the thread is under flowcore.DiscussTurns).
	Thread  []ThreadEntry
	Discuss bool
	// RunWritten is when the shown run's state file was last written (its
	// mtime), zero for no run: the daemon resumes a lost engine on its own
	// only for a run written recently (core/flow_cards.go).
	RunWritten time.Time
	// Pipeline is the plan's live pipeline record, else its newest by Submitted
	// (a tie: the later file name), nil for none: as stored, never moved (the
	// daemon runs flowpipe.Move); a newer record is here as decoded. A record
	// that fails to load is never here: it is a summary of its own.
	Pipeline *flowpipe.Record
	// PipelinePath is that record's file, absolute; set whenever Pipeline is,
	// and on an unreadable record's own summary.
	PipelinePath string
	// PipelineDraft and PipelineRun are the newest readable draft and run state
	// of the plan whose Pipeline is the record's id, nil for none and whenever
	// Pipeline is nil.
	PipelineDraft, PipelineRun *flowpipe.Seen
	// EnginePipeline is the Pipeline of the engine state this summary shows
	// (Run), "" when it shows none or that state names none.
	EnginePipeline string
	// PipelineErr is one line: Load's error on an unreadable record's own
	// summary, or flowpipe.Move's ErrEngineGone text for a record whose engine
	// state is gone; "" otherwise, and for a newer record.
	PipelineErr string
	// GateText is the body of the record's gate card as plain lines, "" when it
	// shows none.
	GateText string
}

// runFile is one run state of the state dir.
type runFile struct {
	path string
	st   *flowrun.State
	plan string // the plan it names, from the top level
	err  error
	mod  time.Time
}

// draftFile is one draft state of the state dir's drafts dir.
type draftFile struct {
	path string
	st   *flowdraft.State
	plan string // the plan it names, from the top level
	err  error
	mod  time.Time
}

// flow is everything a look gathered for one flow.
type flow struct {
	plan, planAbs string
	design        bool // a spec in design: plan is the spec
	header        planHeader
	text          string
	err           error // the plan's read error
	committed     bool  // HEAD's tree holds the plan

	spec, specAbs string
	specTitle     string
	specParts     int // the parts the spec's ## Delivery list names (an epic), 0 for none
	specExists    bool
	specCommitted bool

	runs   []runFile   // the run states naming the plan, newest first
	drafts []draftFile // the draft states naming the plan, newest first

	supervised string // the supervisor's state file, "" for none
	supPhase   string
	supErr     error

	draftsDir   string
	draftsExist bool
	draftState  bool // D/STATE.md exists
	drafted     int
	draftPhase  string
	draftErr    error

	record string // the run's record, "" for none

	stateDir string
	profErr  error
	updated  time.Time

	rec     *flowpipe.Record // the plan's chosen pipeline record, nil for none
	recPath string           // its file, absolute
	recMod  time.Time        // its file's mtime, zero when the file was gone

	badPipe *pipeBad // a pipeline record that failed to load: this flow is its summary alone
}

// run is f's shown run: its newest run state, nil for none.
func (f *flow) run() *runFile {
	if len(f.runs) == 0 {
		return nil
	}
	return &f.runs[0]
}

// draft is f's newest draft state, nil for none.
func (f *flow) draft() *draftFile {
	if len(f.drafts) == 0 {
		return nil
	}
	return &f.drafts[0]
}

// kind is the engine f shows: its newest run state's or its newest draft
// state's, whichever started later (a run on a tie: one engine runs per
// worktree, so the other has ended), "" for a flow with neither. A state that
// can't be read has no start and loses to one that can.
func (f *flow) kind() string {
	r, d := f.run(), f.draft()
	switch {
	case r == nil && d == nil:
		return ""
	case d == nil:
		return KindRun
	case r == nil, draftStart(*d) > startOf(*r):
		return KindDraft
	}
	return KindRun
}

// draftStart is d's start time as the state wrote it, "" for a state that
// can't be read.
func draftStart(d draftFile) string {
	if d.st == nil {
		return ""
	}
	return d.st.Start
}

// draftedRows is the stories of st whose row says their drafter ended.
func draftedRows(st *flowdraft.State) int {
	n := 0
	for _, s := range st.Stories {
		if s.Row.Drafted {
			n++
		}
	}
	return n
}

// specDesign matches a spec the brainstorming skill writes:
// specs/YYYY-MM-DD-<topic>-design.md under any directory.
var specDesign = regexp.MustCompile(`(^|/)specs/[^/]+-design\.md$`)

// leadingDate is a plan stem's date, which a record's name drops.
var leadingDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-`)

// Find returns top's flows, newest first: the plans in branchFiles(top,
// base) holding the plan_join marker or a **Spec:** line, the plans the
// state dir's run states name, and the specs in design (spec §1).
// recordsDir holds the run records (<global dir>/flow/records).
func Find(top, base, recordsDir string) ([]Summary, error) {
	flows, err := gather(top, base, recordsDir)
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(flows))
	for _, f := range flows {
		if f.badPipe != nil {
			out = append(out, unreadablePipeline(top, f.badPipe.file, f.badPipe.mod))
			continue
		}
		out = append(out, summaryOf(f, stagesOf(f)))
	}
	return out, nil
}

// summaryOf is f's summary over its stages.
func summaryOf(f *flow, stages []Stage) Summary {
	s := Summary{Plan: f.plan, Spec: f.spec, Title: f.specTitle, Stage: furthest(stages), Status: statusOf(f, stages), Updated: f.updated}
	if s.Title == "" {
		s.Title = f.header.Title
	}
	s.Part = partLabel(f)
	s.Total = len(f.header.storyIDs())
	kind := f.kind()
	if r := f.run(); kind == KindRun && r != nil && r.st != nil {
		s.Kind = KindRun
		s.Run, s.Engine, s.Phase, s.Total = r.st.ID, r.st.Engine, runPhase(r.st), len(r.st.Stories)
		s.EnginePipeline = r.st.Pipeline
		s.RunWritten = r.mod
		for _, st := range r.st.Stories {
			if st.Row.Status == "done" {
				s.Done++
			}
		}
		if r.st.Status == flowrun.Parked && r.st.Question != nil {
			s.Asks = r.st.Question.Kind
			q := *r.st.Question
			s.OpenQuestion = &q
			var mod time.Time
			s.Thread, s.Discuss, mod = discussOf(f.stateDir, &r.st.Common, q, false)
			if mod.After(s.Updated) {
				s.Updated = mod
			}
		}
	} else if d := f.draft(); kind == KindDraft && d != nil && d.st != nil {
		s.Kind = KindDraft
		s.Run, s.Engine, s.Phase, s.Total = d.st.ID, d.st.Engine, d.st.Phase, len(d.st.Stories)
		s.EnginePipeline = d.st.Pipeline
		s.RunWritten = d.mod
		s.Drafted = draftedRows(d.st)
		if d.st.Status == flowrun.Parked && d.st.Question != nil {
			s.Asks = d.st.Question.Kind
			q := *d.st.Question
			s.OpenQuestion = &q
			var mod time.Time
			s.Thread, s.Discuss, mod = discussOf(f.stateDir, &d.st.Common, q, true)
			if mod.After(s.Updated) {
				s.Updated = mod
			}
		}
	} else if f.supervised != "" {
		s.Phase = f.supPhase
	} else if f.draftsExist {
		s.Drafted, s.Phase = f.drafted, f.draftPhase
	}
	s.Unreadable = f.unreadable()
	f.pipelineFields(&s)
	return s
}

// partLabel is a flow's place in an epic (the spec-splitting spec, §7):
// a plan's **Part:** line, or the parts a spec in design delivers.
func partLabel(f *flow) string {
	if f.design {
		if f.specParts > 0 {
			return fmt.Sprintf("epic, %d parts", f.specParts)
		}
		return ""
	}
	if f.header.Part != "" {
		return "part " + f.header.Part
	}
	return ""
}

// runPhase is st's Phase with its story's step while the run is on one
// ("story 2 documenting"), as a supervisor's **Phase** line says it: the
// engine's own phase names only the story.
func runPhase(st *flowrun.State) string {
	for _, story := range st.Stories {
		if st.Phase == "story "+story.ID && story.Row.Status != "" && story.Row.Status != "done" {
			return st.Phase + " " + story.Row.Status
		}
	}
	return st.Phase
}

// unreadable is the first reason one of f's files can't be read.
func (f *flow) unreadable() string {
	var errs []error
	errs = append(errs, f.profErr, f.err)
	if r := f.run(); r != nil {
		errs = append(errs, r.err)
	}
	if d := f.draft(); d != nil {
		errs = append(errs, d.err)
	}
	errs = append(errs, f.supErr, f.draftErr)
	for _, err := range errs {
		if err != nil {
			return err.Error()
		}
	}
	return ""
}

// gather reads top's flows, newest first.
func gather(top, base, recordsDir string) ([]*flow, error) {
	files, err := branchFiles(top, base)
	if err != nil {
		return nil, err
	}
	stateRel, draftsRel, profErr := profilePaths(top)
	state := ""
	if profErr == nil {
		if state, err = stateDir(top, stateRel); err != nil {
			return nil, err
		}
	}
	key, err := RepoKey(top)
	if err != nil {
		return nil, err
	}

	runs, torn := readRuns(top, state)
	drafts, tornDrafts := readDraftStates(top, state)
	var records map[string][]pipeRec
	var badRecords []pipeBad
	if profErr == nil {
		if records, badRecords, err = readPipelines(top, state); err != nil {
			return nil, err
		}
	}

	byPlan := map[string]*flow{}
	var order []string
	add := func(plan string) *flow {
		if f, ok := byPlan[plan]; ok {
			return f
		}
		f := &flow{plan: plan, planAbs: filepath.Join(top, plan), stateDir: state, profErr: profErr}
		byPlan[plan] = f
		order = append(order, plan)
		return f
	}

	planTexts := map[string]string{} // every branch .md under a plans dir, for the specs-in-design check
	for _, p := range files {
		if !strings.HasSuffix(p, ".md") || specDesign.MatchString(p) {
			continue
		}
		text, err := readCapped(filepath.Join(top, p), maxPlanBytes)
		if err != nil {
			continue // deleted on the branch, or not a file: no plan
		}
		if inDir(p, "plans") {
			planTexts[p] = text
		}
		h := parsePlan(text)
		if h.isFlowPlan() {
			f := add(p)
			f.header, f.text = h, text
		}
	}
	planned := map[string]bool{}
	for plan := range runs {
		planned[plan] = true
	}
	for plan := range drafts {
		planned[plan] = true
	}
	for plan := range records {
		planned[plan] = true
	}
	for _, plan := range slices.Sorted(maps.Keys(planned)) {
		if _, ok := byPlan[plan]; ok {
			continue
		}
		f := add(plan)
		text, err := readCapped(f.planAbs, maxPlanBytes)
		if err != nil {
			f.err = err
			continue
		}
		f.header, f.text = parsePlan(text), text
	}

	named := map[string]bool{}
	for _, f := range byPlan {
		if f.header.Spec != "" {
			named[filepath.Clean(f.header.Spec)] = true
		}
	}
	for _, p := range files {
		if !specDesign.MatchString(p) || named[p] || mentioned(planTexts, p) || grepPlans(top, filepath.Base(p)) {
			continue
		}
		if _, err := os.Stat(filepath.Join(top, p)); err != nil {
			continue
		}
		f := add(p)
		f.design, f.spec = true, p
	}

	var paths []string
	for _, f := range byPlan {
		if !f.design {
			f.spec = cleanRel(top, f.header.Spec)
		}
		paths = append(paths, f.plan)
		if f.spec != "" {
			paths = append(paths, f.spec)
		}
	}
	committed, err := headTree(top, paths)
	if err != nil {
		return nil, err
	}

	flows := make([]*flow, 0, len(order))
	for _, plan := range order {
		f := byPlan[plan]
		f.committed = committed[f.plan]
		f.runs = runs[f.plan]
		f.drafts = drafts[f.plan]
		if recs := records[f.plan]; len(recs) > 0 {
			best := pickRecord(recs)
			f.rec, f.recPath, f.recMod = best.rec, best.path, best.mod
		}
		f.readSpec(top, committed)
		f.readSupervised()
		f.readDrafts(top, draftsRel)
		f.findRecord(recordsDir, key)
		f.updated = f.newest()
		flows = append(flows, f)
	}
	for _, r := range torn {
		flows = append(flows, &flow{plan: rel(top, r.path), runs: []runFile{r}, stateDir: state, updated: r.mod})
	}
	for _, d := range tornDrafts {
		flows = append(flows, &flow{plan: rel(top, d.path), drafts: []draftFile{d}, stateDir: state, updated: d.mod})
	}
	for i := range badRecords {
		b := &badRecords[i]
		flows = append(flows, &flow{plan: rel(top, b.file.Path), stateDir: state, updated: b.mod, badPipe: b})
	}
	sort.SliceStable(flows, func(i, j int) bool { return flows[i].updated.After(flows[j].updated) })
	return flows, nil
}

// readRuns reads the state dir's run states, by the plan each names, newest
// first; a run state whose plan can't even be read is torn, listed alone.
func readRuns(top, state string) (map[string][]runFile, []runFile) {
	byPlan := map[string][]runFile{}
	var torn []runFile
	if state == "" {
		return byPlan, nil
	}
	paths, _ := filepath.Glob(filepath.Join(state, "runs", "*.json"))
	for _, p := range paths {
		plan, mod, err := peekPlan(top, p)
		r := runFile{path: p, plan: plan, err: err, mod: mod}
		if err != nil {
			torn = append(torn, r)
			continue
		}
		r.st, r.err = flowrun.Load(p)
		byPlan[plan] = append(byPlan[plan], r)
	}
	for _, rs := range byPlan {
		sortNewest(rs, startOf, func(r runFile) time.Time { return r.mod })
	}
	return byPlan, torn
}

// readDraftStates reads the state dir's draft states (<state>/drafts/*.json,
// beside runs/), by the plan each names, newest first; a draft state whose
// plan can't even be read is torn, listed alone, as readRuns does a run's.
func readDraftStates(top, state string) (map[string][]draftFile, []draftFile) {
	byPlan := map[string][]draftFile{}
	var torn []draftFile
	if state == "" {
		return byPlan, nil
	}
	paths, _ := filepath.Glob(filepath.Join(state, "drafts", "*.json"))
	for _, p := range paths {
		plan, mod, err := peekPlan(top, p)
		d := draftFile{path: p, plan: plan, err: err, mod: mod}
		if err != nil {
			torn = append(torn, d)
			continue
		}
		d.st, d.err = flowdraft.Load(p)
		byPlan[plan] = append(byPlan[plan], d)
	}
	for _, ds := range byPlan {
		sortNewest(ds, draftStart, func(d draftFile) time.Time { return d.mod })
	}
	return byPlan, torn
}

// peekPlan is the plan the state file p names, from the top level, and its
// mtime; an error when it can't be read or names no plan, whatever else it
// holds.
func peekPlan(top, p string) (plan string, mod time.Time, err error) {
	if info, serr := os.Stat(p); serr == nil {
		mod = info.ModTime()
	}
	var light struct {
		Plan string `json:"plan"`
	}
	b, err := os.ReadFile(p)
	if err == nil {
		err = json.Unmarshal(b, &light)
	}
	if err == nil && light.Plan == "" {
		err = errors.New(p + ": names no plan")
	}
	if err != nil {
		return "", mod, err
	}
	return cleanRel(top, light.Plan), mod, nil
}

// sortNewest sorts xs by start, latest first, and by mtime among equal starts.
func sortNewest[T any](xs []T, start func(T) string, mod func(T) time.Time) {
	sort.SliceStable(xs, func(i, j int) bool {
		a, b := start(xs[i]), start(xs[j])
		if a != b {
			return a > b
		}
		return mod(xs[i]).After(mod(xs[j]))
	})
}

func startOf(r runFile) string {
	if r.st == nil {
		return ""
	}
	return r.st.Start
}

func (f *flow) readSpec(top string, committed map[string]bool) {
	if f.spec == "" {
		return
	}
	f.specAbs = filepath.Join(top, f.spec)
	f.specCommitted = committed[f.spec]
	text, err := readCapped(f.specAbs, 64<<10)
	if err != nil {
		return
	}
	f.specExists = true
	spec := parsePlan(text)
	f.specTitle, f.specParts = spec.Title, spec.Parts
}

func (f *flow) readSupervised() {
	if f.stateDir == "" || f.design {
		return
	}
	p := filepath.Join(f.stateDir, "agent-reports", "supervisor-"+stemOf(f.plan)+".md")
	text, err := readCapped(p, 1<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	f.supervised = p
	if err != nil {
		f.supErr = err
		return
	}
	f.supPhase = phaseOf(text)
}

func (f *flow) readDrafts(top, draftsRel string) {
	if f.design || f.err != nil {
		return
	}
	f.draftsDir = draftsDir(top, draftsRel, stemOf(f.plan))
	info, err := os.Stat(f.draftsDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			f.draftErr = err
		}
		return
	}
	if !info.IsDir() {
		f.draftErr = errors.New(f.draftsDir + ": not a directory")
		return
	}
	f.draftsExist = true
	for _, id := range f.header.Entries {
		if _, err := os.Stat(filepath.Join(f.draftsDir, "S"+id+".md")); err == nil {
			f.drafted++
		}
	}
	text, err := readCapped(filepath.Join(f.draftsDir, "STATE.md"), 1<<20)
	switch {
	case err == nil:
		f.draftState, f.draftPhase = true, phaseOf(text)
	case !errors.Is(err, fs.ErrNotExist):
		f.draftErr = err
	}
}

// findRecord finds the plan's record: <records>/<key>/<YYYY-MM-DD>-<stem
// without its date>.md, the newest when several match.
func (f *flow) findRecord(recordsDir, key string) {
	if f.design || recordsDir == "" {
		return
	}
	s := leadingDate.ReplaceAllString(stemOf(f.plan), "")
	matches, _ := filepath.Glob(filepath.Join(recordsDir, key, "[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]-"+globEscape(s)+".md"))
	if len(matches) == 0 {
		return
	}
	slices.Sort(matches)
	f.record = matches[len(matches)-1]
}

// newest is the newest mtime of f's files.
func (f *flow) newest() time.Time {
	var t time.Time
	for _, p := range []string{f.planAbs, f.supervised, f.record, filepath.Join(f.draftsDir, "STATE.md")} {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil && info.ModTime().After(t) {
			t = info.ModTime()
		}
	}
	if f.recMod.After(t) {
		t = f.recMod
	}
	for _, r := range f.runs {
		if r.mod.After(t) {
			t = r.mod
		}
	}
	for _, d := range f.drafts {
		if d.mod.After(t) {
			t = d.mod
		}
	}
	return t
}

// mentioned reports whether a plan's text names spec, by its path or its
// file name: the spec has gone on to a plan that is no flow's.
func mentioned(texts map[string]string, spec string) bool {
	base := filepath.Base(spec)
	for _, text := range texts {
		if strings.Contains(text, spec) || strings.Contains(text, base) {
			return true
		}
	}
	return false
}

// grepPlans reports whether a tracked file under a plans dir of top names
// word (git grep): a spec whose plan was committed before the base. A grep
// git can't run counts as a mention, so a doubt adds no flow.
func grepPlans(top, word string) bool {
	cmd := internalexec.GitCommand(context.Background(), top, "--no-optional-locks", "grep", "-q", "-F", "-e", word, "--", ":(glob)**/plans/**")
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false
	}
	return true
}

// inDir reports whether p has a directory named dir among its parents.
func inDir(p, dir string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(filepath.Dir(p)), "/"), dir)
}

// stemOf is a path's file name without its extension.
func stemOf(p string) string { return strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)) }

// cleanRel is p from the top level: a relative p cleaned, an absolute one
// made relative when it lies below top; "" stays "".
func cleanRel(top, p string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return rel(top, p)
	}
	return filepath.Clean(p)
}

// rel is an absolute p from top, or p itself when it lies outside.
func rel(top, p string) string {
	if r, err := filepath.Rel(top, p); err == nil && r != ".." && !strings.HasPrefix(r, "../") {
		return r
	}
	return p
}

// globEscape escapes filepath.Match's metacharacters in s.
func globEscape(s string) string {
	var b strings.Builder
	for _, c := range s {
		if strings.ContainsRune(`*?[\`, c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}
