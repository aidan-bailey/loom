package flowdraft

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errCrash = errors.New("a crash at this save")

const draftID = "p-draft"
const planPath = "docs/plans/p.md"
const specPath = "docs/specs/s.md"

// reviewText is a skeleton review with one finding, about Story 2's entry.
const reviewText = "FINDING Important ENTRY Story 2 Files: it omits a file the story needs; the draft cannot compile; add it\nCOVERAGE spec read; contract lines 3; files: none; CLAUDE.md: none\n"

// storyRE finds the story a drafter's brief is for.
var storyRE = regexp.MustCompile(`Your story: Story (\S+) `)

// planCopy is the plan, and the skeleton its text stands for, as KeepPlan
// saved them.
type planCopy struct {
	text string
	sk   Skeleton
}

type resumeCall struct{ name, text string }

// fakeFX is Effects scripted per step. An agent step reports DONE unless
// reports names it; a drafter's question round writes its questions file
// (badRound[<story>] of them, from the first, are not the five lists); a
// manager step reports mgr[name], OWNER when it has none, after onMgr[name]
// has edited the skeleton; a resume reports the next of resumes[name], DONE
// when they run out. The plan is the string planText, edited by edit, which
// the skeleton stands for; Dirty lists the plan once it differs from basePlan.
// A step it has seen before is followed, not submitted again. Save writes the
// state through Save, and fails as a crash at the save numbered failAt, or the
// first save crashWhen holds for, and at every save after it, until revive.
type fakeFX struct {
	mu   sync.Mutex
	path string

	reports    map[string]flowcore.Report
	resumes    map[string][]flowcore.Report
	mgr        map[string]flowcore.Report
	onMgr      map[string]func()
	files      map[string]string
	extra      []string
	badRound   map[string]int
	badReviews int

	skeleton Skeleton
	fails    string
	basePlan string
	planText string
	kept     map[string]planCopy

	head   int
	amends []string

	started    map[string]bool
	final      map[string]flowcore.Report
	seenResume map[string]flowcore.Report
	resumeN    map[string]int
	roundCalls map[string]int
	reviews    int
	mgrSeen    map[string]flowcore.Report
	mgrCalls   map[string]int

	briefs        map[string]string
	scopes        map[string]flowcore.Scope
	calls         []string
	submits       []string
	resumed       []resumeCall
	managers      []string
	advisors      []string // the advice steps Advisor started, in order
	drops         [][2]string
	skeletonReads int
	profiles      int

	// tools scripts the plan tools Story 5 drives (see fakeTools).
	tools fakeTools

	saves     int
	failAt    int
	crashed   bool
	crashWhen func(st *State) bool
}

var _ Effects = (*fakeFX)(nil)

func newFake(path string, sk Skeleton) *fakeFX {
	return &fakeFX{path: path, reports: map[string]flowcore.Report{}, resumes: map[string][]flowcore.Report{}, mgr: map[string]flowcore.Report{},
		onMgr: map[string]func(){}, files: map[string]string{}, badRound: map[string]int{}, skeleton: cloneSk(sk), basePlan: "plan v0", planText: "plan v0",
		kept: map[string]planCopy{}, started: map[string]bool{}, final: map[string]flowcore.Report{}, seenResume: map[string]flowcore.Report{},
		resumeN: map[string]int{}, roundCalls: map[string]int{}, mgrSeen: map[string]flowcore.Report{}, mgrCalls: map[string]int{},
		briefs: map[string]string{}, scopes: map[string]flowcore.Scope{}}
}

func cloneSk(sk Skeleton) Skeleton {
	out := sk
	out.Parallel = slices.Clone(sk.Parallel)
	out.Stories = make([]Entry, len(sk.Stories))
	for i, e := range sk.Stories {
		e.Files, e.After, e.Markers = slices.Clone(e.Files), slices.Clone(e.After), slices.Clone(e.Markers)
		out.Stories[i] = e
	}
	return out
}

// edit is a manager step's (or the owner's) edit of the skeleton: fn changes
// it and the plan's text changes with it. A manager script calls it under the
// fake's lock, so it takes none.
func (f *fakeFX) edit(fn func(sk *Skeleton)) {
	fn(&f.skeleton)
	f.planText += "+"
}

// revive is the process coming back after a crash.
func (f *fakeFX) revive() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.crashed, f.failAt, f.crashWhen = false, 0, nil
}

func (f *fakeFX) Save(st *State) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves++
	if f.crashed || (f.failAt > 0 && f.saves == f.failAt) || (f.crashWhen != nil && f.crashWhen(st)) {
		f.crashed = true
		return errCrash
	}
	// Save's bytes without Save's two syncs. The restart tests save tens of
	// thousands of times, and a sync is free only where the temp dir is in
	// RAM: on a disk the package ran for half an hour instead of seconds.
	// TestSaveLoad_RoundTrips holds Save itself.
	b, err := encode(st)
	if err != nil {
		return err
	}
	return os.WriteFile(f.path, b, 0o600)
}

func (f *fakeFX) AgentStarted(name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started[name], nil
}

func (f *fakeFX) Agent(dir, name, role, effort, brief string, sc flowcore.Scope) (flowcore.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.started[name] {
		f.started[name] = true
		f.submits = append(f.submits, name)
		f.calls = append(f.calls, "agent "+name+" "+role+" "+effort)
		f.briefs[name] = brief
		f.scopes[name] = sc
		f.final[name] = f.reportOf(name, role, brief)
	}
	return f.final[name], nil
}

// reportOf is the report of a new agent step, and the file it writes.
func (f *fakeFX) reportOf(name, role, brief string) flowcore.Report {
	r := flowcore.Report{Status: "DONE", Text: "STATUS: DONE"}
	switch {
	case role == "drafter" && strings.Contains(brief, "Question round: write only"):
		if m := storyRE.FindStringSubmatch(brief); m != nil {
			f.roundCalls[m[1]]++
			text := goodQuestions
			if f.roundCalls[m[1]] <= f.badRound[m[1]] {
				text = "I have no questions."
			}
			f.files["questions/S"+m[1]+".md"] = text
		}
	case role == "premise-check":
		r.Text = "0 flags: 0 hold, 0 cosmetic, 0 design, 0 unsure\n"
	case role == "risk-reviewer" && strings.Contains(brief, "re-check: "):
		r.Text = ""
		for _, m := range recheckAskRE.FindAllStringSubmatch(brief, -1) {
			r.Text += "FIXED " + m[1] + "\n"
		}
		r.Text += "FINDING none\nCOVERAGE Tasks 1.1 read\n"
	case role == "risk-reviewer":
		r.Text = "FINDING none\nCOVERAGE Tasks 1.1 read\n"
	case role == "skeleton-reviewer":
		f.reviews++
		r.Text = reviewText
		if f.reviews <= f.badReviews {
			r.Text = "FINDING none\n"
		}
	}
	if scripted, ok := f.reports[name]; ok {
		r = scripted
	}
	r.Path = "/reports/" + name
	return r
}

func (f *fakeFX) Resume(name, text string) (flowcore.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := name + "\x00" + text
	if r, ok := f.seenResume[key]; ok {
		return r, nil
	}
	r := flowcore.Report{Status: "DONE", Text: "STATUS: DONE"}
	if n := f.resumeN[name]; n < len(f.resumes[name]) {
		r = f.resumes[name][n]
	}
	f.resumeN[name]++
	r.Path = "/reports/" + name + "-resume"
	f.seenResume[key] = r
	f.resumed = append(f.resumed, resumeCall{name, text})
	f.calls = append(f.calls, "resume "+name)
	return r, nil
}

func (f *fakeFX) Head(dir string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("h%d", f.head), nil
}

func (f *fakeFX) Manager(name, brief string) (flowcore.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mgrCalls[name]++
	if r, ok := f.mgrSeen[name]; ok {
		return r, nil
	}
	f.managers = append(f.managers, name)
	f.briefs[name] = brief
	if fn := f.onMgr[name]; fn != nil {
		fn()
	}
	r, ok := f.mgr[name]
	if !ok {
		r = flowcore.Report{Status: "DONE", Text: "OWNER: unscripted\nREADING: none\nRECOMMEND: none\nSTATUS: DONE"}
		if strings.Contains(brief, "Kind: triage") {
			r = say("ANSWER: triaged")
		}
	}
	r.Path = "/reports/" + name
	f.mgrSeen[name] = r
	return r, nil
}

// Advisor is the scripted advice step, read-only: it reports mgr[name], or
// an OWNER: with no options when it has none, and lists the run in advisors
// once, keeping its brief in briefs; a later call follows the same run.
func (f *fakeFX) Advisor(name, brief string) (flowcore.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mgrCalls[name]++
	if r, ok := f.mgrSeen[name]; ok {
		return r, nil
	}
	f.advisors = append(f.advisors, name)
	f.briefs[name] = brief
	r, ok := f.mgr[name]
	if !ok {
		r = say("OWNER: unscripted advice")
	}
	r.Path = "/reports/" + name
	f.mgrSeen[name] = r
	return r, nil
}

func (f *fakeFX) Answers() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.amends, "\n"), nil
}

func (f *fakeFX) AmendSpec(entry string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.amends, entry) {
		f.amends = append(f.amends, entry)
	}
	return nil
}

func (f *fakeFX) Dirty() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	if f.planText != f.basePlan {
		out = append(out, planPath)
	}
	return append(out, f.extra...), nil
}

func (f *fakeFX) Commit(path, subject string) (flowcore.Committed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if path == planPath && f.tools.refusals > 0 {
		f.tools.refusals--
		return flowcore.Committed{Refused: "pre-commit: the plan fails lint"}, nil
	}
	f.head++
	f.tools.commits = append(f.tools.commits, path+"|"+subject)
	return flowcore.Committed{Head: fmt.Sprintf("h%d", f.head)}, nil
}

func (f *fakeFX) Skeleton() (Skeleton, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.skeletonReads++
	if f.fails != "" {
		return Skeleton{}, f.fails, nil
	}
	return cloneSk(f.skeleton), "", nil
}

func (f *fakeFX) Profile() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profiles++
	return "/w/drafts/profile.md", nil
}

func (f *fakeFX) Read(path string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[path], nil
}

func (f *fakeFX) Write(path, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = text
	return nil
}

func (f *fakeFX) KeepPlan(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.kept[name]; !ok {
		f.kept[name] = planCopy{text: f.planText, sk: cloneSk(f.skeleton)}
	}
	return nil
}

func (f *fakeFX) PlanDiff(name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.kept[name]
	if !ok {
		return "", fmt.Errorf("no copy of the plan was kept for %s", name)
	}
	if c.text == f.planText {
		return "", nil
	}
	return fmt.Sprintf("--- %s\n+++ plan\n-%s\n+%s\n", name, c.text, f.planText), nil
}

func (f *fakeFX) DropPlanEdit(first, last string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.kept[first]
	if !ok {
		return "", fmt.Errorf("no copy of the plan was kept for %s", first)
	}
	f.planText, f.skeleton = c.text, cloneSk(c.sk)
	f.drops = append(f.drops, [2]string{first, last})
	return "/agents/" + last + "/rejected-plan.diff", nil
}

// RosterID is the roster of the draft's flow copy: the same for every draft.
func (f *fakeFX) RosterID() (string, error) { return "a71e5c0a4f9b", nil }

// submitted is the agent steps submitted, sorted.
func (f *fakeFX) submitted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.submits)
	slices.Sort(out)
	return out
}

// fakeSummary is what a run did, as sets: a restarted run must come to the
// same one as a run that never crashed.
type fakeSummary struct {
	Agents, Resumes, Managers []string
}

func (f *fakeFX) summary() fakeSummary {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := fakeSummary{Agents: slices.Clone(f.submits), Managers: slices.Clone(f.managers)}
	for _, r := range f.resumed {
		s.Resumes = append(s.Resumes, r.name+"|"+r.text)
	}
	slices.Sort(s.Agents)
	slices.Sort(s.Resumes)
	slices.Sort(s.Managers)
	return s
}

// resumeTexts is the texts name was resumed with, in order.
func (f *fakeFX) resumeTexts(name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.resumed {
		if r.name == name {
			out = append(out, r.text)
		}
	}
	return out
}

// goodQuestions is parse_test.go's.

// baseSkeleton is a three-story skeleton: Story 2 drafts after Story 1, and
// Story 3's entry names a landmine marker.
func baseSkeleton() Skeleton {
	return Skeleton{Spec: specPath, Part: "2 of 3", BudgetDraft: 43, ContractLines: 4, Stories: []Entry{
		{ID: "1", Title: "The core", Tier: "deep", Form: "full", Files: []string{"a.go"}},
		{ID: "2", Title: "The judge", Tier: "deep", Form: "full", Files: []string{"b.go"}, After: []string{"1"}},
		{ID: "3", Title: "The engine", Tier: "deep", Form: "full", Files: []string{"c.go"}, Markers: []string{"risky.Call()"}},
	}}
}

// baselineScript scripts a whole draft of baseSkeleton: the settlement splits
// Story 3 and adds a file to Story 2's entry; Story 3's drafter asks for
// context once, and the manager's answer touches Story 2's draft; Story 2's
// drafter reports an entry line that cannot hold, which the manager amends.
func baselineScript(f *fakeFX) {
	settle := mgrName("settle:1", 1)
	f.mgr[settle] = say("ANSWER: settled", "SETTLED: K1: added the file to Story 2's entry", "SPLIT: 3: 3, 3b")
	f.onMgr[settle] = func() {
		f.edit(func(sk *Skeleton) {
			sk.Stories[1].Files = append(sk.Stories[1].Files, "d.go")
			first := sk.Stories[2]
			first.Title = "The engine, first half"
			second := Entry{ID: "3b", Title: "The engine, second half", Tier: "deep", Form: "full", Files: []string{"c2.go"}}
			sk.Stories = []Entry{sk.Stories[0], sk.Stories[1], first, second}
		})
	}
	f.resumes["p-draft-s3-draft1"] = []flowcore.Report{
		{Status: "NEEDS_CONTEXT", Question: "Which file holds the key?", Text: "QUESTION: Which file holds the key?\nSTATUS: NEEDS_CONTEXT"},
		{Status: "DONE", Text: "STATUS: DONE"},
	}
	f.mgr[mgrName("ctx:p-draft-s3-draft1:1:1", 1)] = say("ANSWER: key.go", "FIX: 2: the key moved to key.go")
	f.resumes["p-draft-s2-draft1"] = []flowcore.Report{{Status: "DONE", Text: "ENTRY: Story 2 **Files:**: add e.go; the draft calls it\nSTATUS: DONE"}}
	entry := mgrName("entry:2:1", 1)
	f.mgr[entry] = say("ANSWER: added e.go to Story 2's entry")
	f.onMgr[entry] = func() {
		f.edit(func(sk *Skeleton) { sk.Stories[1].Files = append(sk.Stories[1].Files, "e.go") })
	}
}

// newDraftState is the state `loom flow draft start` builds from a skeleton.
func newDraftState(sk Skeleton) *State {
	st := &State{Common: flowcore.Common{Schema: Schema, ID: draftID, Status: flowcore.Running, Plan: planPath, Spec: specPath, Base: "base0", Start: "2026-11-26T11:00:00Z"}}
	st.Drafts = "/w/drafts"
	st.Part = sk.Part
	st.Budget = sk.BudgetDraft
	for _, e := range sk.Stories {
		st.Stories = append(st.Stories, e.Story())
	}
	return st
}

// say is a done report of the given lines.
func say(lines ...string) flowcore.Report {
	return flowcore.Report{Status: "DONE", Text: strings.Join(append(lines, "STATUS: DONE"), "\n") + "\n"}
}

// mgrName is the name of the manager's attempt n at a question key.
func mgrName(key string, n int) string { return flowcore.MgrStep(draftID, "", key, n) }

// ids is the stories' ids, in order.
func ids(stories []Story) []string {
	out := make([]string, len(stories))
	for i, s := range stories {
		out[i] = s.ID
	}
	return out
}

// harness is a draft over the fake: its state, and the skeleton it started from.
type harness struct {
	f  *fakeFX
	st *State
	sk Skeleton
}

func newHarness(t *testing.T, sk Skeleton) *harness {
	t.Helper()
	return &harness{f: newFake(t.TempDir()+"/p-draft.json", sk), st: newDraftState(sk), sk: sk}
}

// run is Run over the harness's state, and waits for the engine's tracks.
func (h *harness) run() error {
	e := newEngine(h.st, h.f)
	err := e.start()
	e.core.Drain()
	return err
}

// restart is a new process: the state the fake last saved, or a new draft
// when it saved none.
func (h *harness) restart(t *testing.T) {
	t.Helper()
	h.f.revive()
	if _, err := os.Stat(h.f.path); errors.Is(err, os.ErrNotExist) {
		h.st = newDraftState(h.sk)
		return
	}
	st, err := Load(h.f.path)
	require.NoError(t, err)
	h.st = st
}

func TestFake_SaveCrashesWithoutWritingAndStaysDown(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	require.NoError(t, h.f.Save(h.st))
	before, err := os.ReadFile(h.f.path)
	require.NoError(t, err)
	h.f.failAt = 2
	h.st.Phase = "changed"
	assert.ErrorIs(t, h.f.Save(h.st), errCrash)
	assert.ErrorIs(t, h.f.Save(h.st), errCrash, "a crashed process saves nothing more")
	after, err := os.ReadFile(h.f.path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "the crashed save wrote nothing")
	h.f.revive()
	assert.NoError(t, h.f.Save(h.st))
	h.restart(t)
	assert.Equal(t, "changed", h.st.Phase)
}

func TestFake_AManagerStepAndAResumeAreFollowedNotRepeated(t *testing.T) {
	f := newFake("", baseSkeleton())
	f.mgr["m1"] = say("ANSWER: a")
	edits := 0
	f.onMgr["m1"] = func() { edits++ }
	for range 2 {
		r, err := f.Manager("m1", "brief")
		require.NoError(t, err)
		assert.Equal(t, "ANSWER: a\nSTATUS: DONE\n", r.Text)
	}
	assert.Equal(t, 1, edits, "a followed step does its work once")
	assert.Equal(t, []string{"m1"}, f.managers)
	assert.Equal(t, 2, f.mgrCalls["m1"])
	f.resumes["s"] = []flowcore.Report{{Status: "NEEDS_CONTEXT"}, {Status: "DONE"}}
	r1, _ := f.Resume("s", "text one")
	again, _ := f.Resume("s", "text one")
	r2, _ := f.Resume("s", "text two")
	assert.Equal(t, "NEEDS_CONTEXT", r1.Status)
	assert.Equal(t, r1, again, "the same text follows the same resume")
	assert.Equal(t, "DONE", r2.Status, "another text is the next resume")
	assert.Equal(t, []string{"text one", "text two"}, f.resumeTexts("s"))
}

// fakeTools scripts what the join, the checks, the premises and the
// selection report, as functions of the fake's state (a step it has run
// before reports the same, so a step run again after a crash that lost its
// memo comes to the same result). A nil function reports a clean plan.
type fakeTools struct {
	join   func(f *fakeFX) string
	check  func(f *fakeFX, jm JoinMap) (fails string, warns []string)
	flags  func(f *fakeFX, jm JoinMap) string
	sel    func(f *fakeFX) (sel []Selected, fails string)
	joins  int
	checks int

	copies map[string][]string
	// The commit step's: what Price and Stamp report, the lines the plan was
	// stamped with, the commits made (as path|subject), how many commits of
	// the plan a hook refuses, how many manager steps had run when the draft
	// was priced, and a hook Price calls.
	priced    Priced
	planLines int
	stamps    []string
	commits   []string
	refusals  int
	pricedAt  int
	onPrice   func()
}

// fixed says a fix agent of story id has been submitted. A script's check
// calls it with the fake's lock held.
func (f *fakeFX) fixed(id string) bool {
	for name := range f.started {
		if strings.Contains(name, "-s"+id+"-fix") {
			return true
		}
	}
	return false
}

// joinMap places each story of the skeleton as it stands: story i's heading
// is plan line 10+40i, its entry the lines 12+40i to 16+40i and its draft the
// 30 lines from 18+40i.
func (f *fakeFX) joinMap() JoinMap {
	var jm JoinMap
	for i, e := range f.skeleton.Stories {
		h := 10 + 40*i
		jm.Stories = append(jm.Stories, Joined{ID: e.ID, Start: h + 8, Lines: 30, Entry: [2]int{h + 2, h + 6}})
	}
	return jm
}

func (f *fakeFX) Join() (JoinMap, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tools.joins++
	if f.tools.join != nil {
		if fails := f.tools.join(f); fails != "" {
			return JoinMap{}, fails, nil
		}
	}
	return f.joinMap(), "", nil
}

func (f *fakeFX) CheckPlan() ([]Checked, string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tools.checks++
	jm := f.joinMap()
	var fails string
	var warns []string
	if f.tools.check != nil {
		fails, warns = f.tools.check(f, jm)
	}
	if fails != "" {
		return nil, fails, warns, nil
	}
	var out []Checked
	for _, j := range jm.Stories {
		out = append(out, Checked{ID: j.ID, Line: j.Entry[0] - 2, End: j.Start + j.Lines - 1})
	}
	return out, "", warns, nil
}

func (f *fakeFX) Premises() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tools.flags == nil {
		return "", nil
	}
	return f.tools.flags(f, f.joinMap()), nil
}

// draftFail is a check's FAIL line for draft line k of story id.
func draftFail(jm JoinMap, id string, k int, text string) string {
	j, _ := spanOf(jm, id)
	return fmt.Sprintf("FAIL [plan] %s: line %d: %s", planPath, j.Start+k-1, text)
}

// entryFail is a check's FAIL line for story id's heading, a line of its entry.
func entryFail(jm JoinMap, id string, text string) string {
	j, _ := spanOf(jm, id)
	return fmt.Sprintf("FAIL [plan] %s: Story %s (line %d): %s", planPath, id, j.Entry[0]-2, text)
}

// markerFail is a check's FAIL line for a landmine marker in story id of the
// given tier, whose form or review line is named by line.
func markerFail(jm JoinMap, id, tier, line string) string {
	j, _ := spanOf(jm, id)
	return fmt.Sprintf("FAIL [plan] %s: Story %s (line %d): %s, but its code has os.RemoveAll( (line %d): make it full, or name the marker in the %s line's reason", planPath, id, j.Entry[0]-2, tier, j.Start+3, line)
}

func (f *fakeFX) Copy(dir string, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tools.copies == nil {
		f.tools.copies = map[string][]string{}
	}
	f.tools.copies[dir] = slices.Clone(ids)
	f.calls = append(f.calls, "copy "+dir)
	return nil
}

// Select is the script's selection, else every story skipped.
func (f *fakeFX) Select() ([]Selected, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tools.sel != nil {
		sel, fails := f.tools.sel(f)
		return sel, fails, nil
	}
	var sel []Selected
	for _, e := range f.skeleton.Stories {
		sel = append(sel, Selected{ID: e.ID, Why: "skip"})
	}
	return sel, "", nil
}

var recheckAskRE = regexp.MustCompile(`(?m)^- (R\S+) \[`)

// Differs says a story's draft differs from its review copy once a fixer of
// the story has run.
func (f *fakeFX) Differs(dir, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return dir == reviewingDir && f.fixed(id), nil
}

// Price is the script's price, zero by default; it notes how many manager
// steps had run, which is what the real price would count, and calls the
// script's onPrice (outside the fake's lock) so a test can read the state as
// the real price sees it.
func (f *fakeFX) Price() (Priced, error) {
	f.mu.Lock()
	f.tools.pricedAt = len(f.managers)
	hook, p := f.tools.onPrice, f.tools.priced
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return p, nil
}

// Stamp records the line it is given and is the script's line count, 100 by
// default.
func (f *fakeFX) Stamp(line string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tools.stamps = append(f.tools.stamps, line)
	if f.tools.planLines > 0 {
		return f.tools.planLines, nil
	}
	return 100, nil
}
