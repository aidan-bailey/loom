package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testJoinMarker is the line plan_join.py writes below a skeleton's head.
const testJoinMarker = "<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->"

// fakeDraftTools is draftTools over canned answers: the run's fake tools, and
// for the draft's own each answer a test sets. Every call it gets is logged
// in calls as the tool and its arguments.
type fakeDraftTools struct {
	fakeRunTools
	skeleton, skeletonFails string // check-plan --skeleton --json's JSON, or its FAIL lines
	doctorFails             string // conf doctor's FAIL lines
	drafter, roster         string
	joinFails, joinMap      string // plan_join.py's FAIL lines, or what it wrote to join.json
	checkJSON, checkFails   string // check-plan --json's JSON, or its FAIL lines
	lint                    []string
	premises                string
	packet                  string // plan_packet.py's output
	sel, selFails           string // plan_review.py --select's lines, or its stderr
	costs                   string
	calls                   []string
}

func (f *fakeDraftTools) call(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fakeDraftTools) Doctor() (string, bool, error) {
	if f.doctorFails != "" {
		return "OK: roster\n" + f.doctorFails, false, nil
	}
	return f.fakeRunTools.Doctor()
}

func (f *fakeDraftTools) Skeleton(plan string) ([]byte, string, error) {
	f.call("skeleton %s", plan)
	if f.skeletonFails != "" {
		return nil, f.skeletonFails, nil
	}
	return []byte(f.skeleton), "", nil
}

func (f *fakeDraftTools) Drafts(stem string) (string, error) { return "/drafts/" + stem, nil }

func (f *fakeDraftTools) Drafter() (string, error) {
	f.call("drafter")
	return f.drafter, nil
}

func (f *fakeDraftTools) Roster() (string, error) {
	f.call("roster")
	return f.roster, nil
}

func (f *fakeDraftTools) Join(plan, drafts string) (string, error) {
	f.call("join %s %s", plan, drafts)
	if f.joinFails != "" {
		return f.joinFails, nil
	}
	return "", os.WriteFile(filepath.Join(drafts, "join.json"), []byte(f.joinMap), 0o600)
}

func (f *fakeDraftTools) CheckPlan(plan string) ([]byte, string, error) {
	f.call("check-plan %s", plan)
	if f.checkFails != "" {
		return nil, f.checkFails, nil
	}
	return []byte(f.checkJSON), "", nil
}

func (f *fakeDraftTools) Lint(plan string) ([]string, error) {
	f.call("lint %s", plan)
	return f.lint, nil
}

func (f *fakeDraftTools) Premises(plan, rev string) (string, error) {
	f.call("premises %s %s", plan, rev)
	return f.premises, nil
}

func (f *fakeDraftTools) Packet(plan, drafts, rev string, changed bool) (string, error) {
	f.call("packet %s %s %s %v", plan, drafts, rev, changed)
	return f.packet, nil
}

func (f *fakeDraftTools) Select(plan string) (string, string, error) {
	f.call("select %s", plan)
	return f.sel, f.selFails, nil
}

func (f *fakeDraftTools) CostsDraft(id string) ([]byte, error) {
	f.call("costs %s", id)
	return []byte(f.costs), nil
}

// draftFixture is a draftFX over a repository with docs/plan.md, docs/spec.md
// and other.txt committed (judgeRepo), a drafts directory and an agents dir of
// its own, and the fake tools. It returns the repository too.
func draftFixture(t *testing.T) (*draftFX, *fakeDraftTools, string) {
	t.Helper()
	repo, rfx := judgeRepo(t)
	rfx.statePath = filepath.Join(t.TempDir(), "p-draft.json")
	tools := &fakeDraftTools{}
	st := &flowdraft.State{Drafts: t.TempDir()}
	st.ID, st.Plan, st.Spec, st.Base = "p-draft", "docs/plan.md", "docs/spec.md", gitIn(t, repo, "rev-parse", "HEAD")
	return newDraftFX(rfx, tools, st), tools, repo
}

func TestDraftFX_StateSaveAndLoadRoundTrip(t *testing.T) {
	fx, _, _ := draftFixture(t)
	st := &flowdraft.State{Drafts: fx.drafts}
	st.Schema, st.ID, st.Plan, st.Phase = flowdraft.Schema, "p-draft", "docs/plan.md", flowdraft.PhaseQuestions
	require.NoError(t, fx.Save(st))
	got, err := flowdraft.Load(fx.statePath)
	require.NoError(t, err)
	assert.Equal(t, st, got)
}

func TestNewDraftFX_TakesThePlanTheSpecAndTheBaseFromTheState(t *testing.T) {
	_, rfx := judgeRepo(t)
	rfx.plan, rfx.spec, rfx.base, rfx.tools = "", "", "", nil
	tools := &fakeDraftTools{}
	st := &flowdraft.State{Drafts: "/d"}
	st.ID, st.Plan, st.Spec, st.Base = "p-draft", "docs/p.md", "docs/s.md", "abc"
	fx := newDraftFX(rfx, tools, st)
	assert.Equal(t, "docs/p.md", fx.plan)
	assert.Equal(t, "docs/s.md", fx.spec)
	assert.Equal(t, "abc", fx.base)
	assert.Equal(t, "/d", fx.drafts)
	assert.Equal(t, "p-draft", fx.id)
	assert.Same(t, tools, fx.dtools)
	assert.Same(t, tools, fx.runFX.tools, "the run's own effects read the same tools")
}

// The drafts directory's files are read and written by paths relative to it:
// a file that is not there reads as "", a path that leaves the directory is
// refused, and a write makes its directory.
func TestDraftFX_ReadAndWrite(t *testing.T) {
	fx, _, _ := draftFixture(t)
	text, err := fx.Read("findings/skeleton.md")
	require.NoError(t, err)
	assert.Empty(t, text, "a file that is not there")

	require.NoError(t, fx.Write("findings/skeleton.md", "K1: x\n"))
	text, err = fx.Read("findings/skeleton.md")
	require.NoError(t, err)
	assert.Equal(t, "K1: x\n", text)
	b, err := os.ReadFile(filepath.Join(fx.drafts, "findings", "skeleton.md"))
	require.NoError(t, err)
	assert.Equal(t, "K1: x\n", string(b), "in the drafts directory")
	require.NoError(t, fx.Write("findings/skeleton.md", "K2\n"))
	text, _ = fx.Read("findings/skeleton.md")
	assert.Equal(t, "K2\n", text, "a write replaces the file whole")

	for _, bad := range []string{"", "../x.md", "findings/../../x.md", "/etc/passwd"} {
		_, err = fx.Read(bad)
		assert.Error(t, err, "read %q", bad)
		assert.Error(t, fx.Write(bad, "x"), "write %q", bad)
	}
	assert.NoFileExists(t, filepath.Join(filepath.Dir(fx.drafts), "x.md"))
}

// Copy copies each draft into a directory of the drafts directory, and
// Differs compares a draft with its copy: a draft that changed differs, a
// copy that is not there is an error.
func TestDraftFX_CopyAndDiffers(t *testing.T) {
	fx, _, _ := draftFixture(t)
	require.NoError(t, fx.Write("S1.md", "## Story 1\n"))
	require.NoError(t, fx.Write("S6b.md", "## Story 6b\n"))

	_, err := fx.Differs("reviewing", "1")
	assert.Error(t, err, "no copy yet")
	require.NoError(t, fx.Copy("reviewing", []string{"1", "6b"}))
	for id, want := range map[string]string{"1": "## Story 1\n", "6b": "## Story 6b\n"} {
		b, err := os.ReadFile(filepath.Join(fx.drafts, "reviewing", "S"+id+".md"))
		require.NoError(t, err)
		assert.Equal(t, want, string(b), id)
	}
	differs, err := fx.Differs("reviewing", "1")
	require.NoError(t, err)
	assert.False(t, differs, "a copy of what is there")

	require.NoError(t, fx.Write("S1.md", "## Story 1\n\nchanged\n"))
	differs, err = fx.Differs("reviewing", "1")
	require.NoError(t, err)
	assert.True(t, differs)
	differs, err = fx.Differs("reviewing", "6b")
	require.NoError(t, err)
	assert.False(t, differs, "another story's draft is compared with its own copy")

	assert.Error(t, fx.Copy("reviewing", []string{"9"}), "a draft that is not there")
	assert.Error(t, fx.Copy("reviewing", []string{"../S1"}), "an id that is no story id")
	assert.Error(t, fx.Copy("../out", []string{"1"}), "a directory outside the drafts directory")
	_, err = fx.Differs("reviewing", "../S1")
	assert.Error(t, err)
}

// KeepPlan saves the plan beside a step and keeps the first copy it saved;
// PlanDiff is the plan above its marker line against that copy.
func TestDraftFX_PlanDiffReadsOnlyAboveTheMarker(t *testing.T) {
	fx, _, repo := draftFixture(t)
	plan := filepath.Join(repo, "docs", "plan.md")
	text := "# Plan\n\n- `Foo` (Story 1)\n\n## Stories\n\n" + testJoinMarker + "\n\n## Story 1: x\n\nbody\n"
	require.NoError(t, os.WriteFile(plan, []byte(text), 0o600))
	require.NoError(t, fx.KeepPlan("p-draft-mgr-aa-1"))

	diff, err := fx.PlanDiff("p-draft-mgr-aa-1")
	require.NoError(t, err)
	assert.Empty(t, diff, "an unchanged plan")

	require.NoError(t, os.WriteFile(plan, []byte(strings.Replace(text, "body", "other body", 1)), 0o600))
	diff, err = fx.PlanDiff("p-draft-mgr-aa-1")
	require.NoError(t, err)
	assert.Empty(t, diff, "a change below the marker is the join's, not the manager's")

	require.NoError(t, os.WriteFile(plan, []byte(strings.Replace(text, "(Story 1)", "(Story 2)", 1)), 0o600))
	diff, err = fx.PlanDiff("p-draft-mgr-aa-1")
	require.NoError(t, err)
	assert.Contains(t, diff, "-- `Foo` (Story 1)")
	assert.Contains(t, diff, "+- `Foo` (Story 2)")

	require.NoError(t, fx.KeepPlan("p-draft-mgr-aa-1"))
	diff, err = fx.PlanDiff("p-draft-mgr-aa-1")
	require.NoError(t, err)
	assert.Contains(t, diff, "+- `Foo` (Story 2)", "a copy already saved is kept, not saved again")

	require.NoError(t, fx.KeepPlan("p-draft-questions"))
	diff, err = fx.PlanDiff("p-draft-questions")
	require.NoError(t, err)
	assert.Empty(t, diff, "another name keeps the plan as it stands now")

	_, err = fx.PlanDiff("p-draft-mgr-zz-1")
	assert.ErrorContains(t, err, "no copy of the plan was kept for p-draft-mgr-zz-1")
	assert.Error(t, fx.KeepPlan("../x"))
	outside := filepath.Join(filepath.Dir(fx.agents), "plan-kept.md")
	for _, bad := range []string{".", ".."} {
		assert.Error(t, fx.KeepPlan(bad), bad)
	}
	assert.NoFileExists(t, outside, "a name that climbs saves nothing outside the agents dir")
}

// A marker line quoted inside a fence is no marker: a change after it, still
// above the real one, is the manager's.
func TestDraftFX_PlanDiffSkipsAMarkerQuotedInAFence(t *testing.T) {
	fx, _, repo := draftFixture(t)
	plan := filepath.Join(repo, "docs", "plan.md")
	fence := strings.Repeat("`", 3)
	text := "# Plan\n\n" + fence + "\n" + testJoinMarker + "\n" + fence + "\n\nafter the quote\n\n## Stories\n\n" + testJoinMarker + "\n"
	require.NoError(t, os.WriteFile(plan, []byte(text), 0o600))
	require.NoError(t, fx.KeepPlan("p-draft-mgr-bb-1"))
	require.NoError(t, os.WriteFile(plan, []byte(strings.Replace(text, "after the quote", "changed", 1)), 0o600))
	diff, err := fx.PlanDiff("p-draft-mgr-bb-1")
	require.NoError(t, err)
	assert.Contains(t, diff, "+changed")
}

// DropPlanEdit saves the whole diff from the copy to now, restores the copy,
// and on a replay that finds the plan restored keeps the diff it saved.
func TestDraftFX_DropPlanEditSavesTheDiffAndRestoresTheCopy(t *testing.T) {
	fx, _, repo := draftFixture(t)
	plan := filepath.Join(repo, "docs", "plan.md")
	before := "# Plan\n\n- `Foo` (Story 1)\n\n## Stories\n\n" + testJoinMarker + "\n\n## Story 1: x\n\nbody\n"
	require.NoError(t, os.WriteFile(plan, []byte(before), 0o640))
	require.NoError(t, os.Chmod(plan, 0o640))
	require.NoError(t, fx.KeepPlan("p-draft-mgr-cc-1"))
	edited := strings.NewReplacer("(Story 1)", "(Story 2)", "body", "other body").Replace(before)
	require.NoError(t, os.WriteFile(plan, []byte(edited), 0o640))

	saved, err := fx.DropPlanEdit("p-draft-mgr-cc-1", "p-draft-mgr-cc-2")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(fx.agents, "p-draft-mgr-cc-2", "rejected-plan.diff"), saved)
	diff, err := os.ReadFile(saved)
	require.NoError(t, err)
	assert.Contains(t, string(diff), "+- `Foo` (Story 2)")
	assert.Contains(t, string(diff), "+other body", "the whole plan's diff, below the marker too")
	got, err := os.ReadFile(plan)
	require.NoError(t, err)
	assert.Equal(t, before, string(got), "the copy is back")
	info, err := os.Stat(plan)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "and keeps its mode")

	again, err := fx.DropPlanEdit("p-draft-mgr-cc-1", "p-draft-mgr-cc-2")
	require.NoError(t, err)
	assert.Equal(t, saved, again)
	kept, err := os.ReadFile(saved)
	require.NoError(t, err)
	assert.Equal(t, string(diff), string(kept), "a replay finds the plan restored and keeps the diff")

	clean, err := fx.DropPlanEdit("p-draft-mgr-cc-1", "p-draft-mgr-cc-3")
	require.NoError(t, err)
	empty, err := os.ReadFile(clean)
	require.NoError(t, err)
	assert.Empty(t, empty, "a plan that is as it was has an empty diff, written once")

	_, err = fx.DropPlanEdit("p-draft-mgr-zz-1", "p-draft-mgr-zz-2")
	assert.Error(t, err, "no copy kept for the first step")

	require.NoError(t, os.WriteFile(plan, []byte(edited), 0o640))
	for _, bad := range []string{".", "..", "../x"} {
		_, err = fx.DropPlanEdit("p-draft-mgr-cc-1", bad)
		assert.Error(t, err, bad)
	}
	assert.NoFileExists(t, filepath.Join(filepath.Dir(fx.agents), "rejected-plan.diff"), "a name that climbs saves nothing outside the agents dir")
	got, err = os.ReadFile(plan)
	require.NoError(t, err)
	assert.Equal(t, edited, string(got), "and the plan is not restored")
}

// Stamp puts the Design stage line directly above ## Stories, or replaces the
// one that is there, and says how many lines the plan has after the write: a
// second stamp with the real line replaces the provisional one without
// changing the count.
func TestDraftFX_Stamp(t *testing.T) {
	fx, _, repo := draftFixture(t)
	plan := filepath.Join(repo, "docs", "plan.md")
	text := "# Plan\n\n**Spec:** `s.md`\n\n## Names contract\n\n- x\n\n## Stories\n\n- **Story 1** — x\n\n" + testJoinMarker + "\n"
	require.NoError(t, os.WriteFile(plan, []byte(text), 0o640))
	require.NoError(t, os.Chmod(plan, 0o640))

	n, err := fx.Stamp("**Design stage:** draft run p-draft: provisional")
	require.NoError(t, err)
	want := "# Plan\n\n**Spec:** `s.md`\n\n## Names contract\n\n- x\n\n**Design stage:** draft run p-draft: provisional\n\n## Stories\n\n- **Story 1** — x\n\n" + testJoinMarker + "\n"
	got, err := os.ReadFile(plan)
	require.NoError(t, err)
	assert.Equal(t, want, string(got))
	assert.Equal(t, strings.Count(want, "\n"), n, "the plan's lines after the write, the stamp's own among them")

	again, err := fx.Stamp("**Design stage:** draft run p-draft: $1.00 logged; 12 plan lines")
	require.NoError(t, err)
	assert.Equal(t, n, again, "the second stamp replaces the first")
	got, err = os.ReadFile(plan)
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(want, "provisional", "$1.00 logged; 12 plan lines", 1), string(got))
	assert.Equal(t, 1, strings.Count(string(got), "**Design stage:**"))
	info, err := os.Stat(plan)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
}

// A Design stage line quoted inside a fence above the heading is no Design
// stage line; a plan with no heading, and a line that is not one, are refused
// with the file untouched.
func TestDraftFX_StampRefusals(t *testing.T) {
	fx, _, repo := draftFixture(t)
	plan := filepath.Join(repo, "docs", "plan.md")
	fence := strings.Repeat("`", 3)
	quoted := "# Plan\n\n" + fence + "\n**Design stage:** quoted\n" + fence + "\n\n## Stories\n"
	require.NoError(t, os.WriteFile(plan, []byte(quoted), 0o600))
	_, err := fx.Stamp("**Design stage:** real")
	require.NoError(t, err)
	got, err := os.ReadFile(plan)
	require.NoError(t, err)
	assert.Contains(t, string(got), "**Design stage:** quoted\n"+fence, "the quoted line is left")
	assert.Contains(t, string(got), "**Design stage:** real\n\n## Stories\n")

	headless := "# Plan\n\nno stories heading\n"
	require.NoError(t, os.WriteFile(plan, []byte(headless), 0o600))
	_, err = fx.Stamp("**Design stage:** x")
	assert.ErrorContains(t, err, "no ## Stories heading")
	_, err = fx.Stamp("a line that is not one")
	assert.ErrorContains(t, err, "starting **Design stage:**")
	_, err = fx.Stamp("**Design stage:** two\nlines")
	assert.Error(t, err)
	got, err = os.ReadFile(plan)
	require.NoError(t, err)
	assert.Equal(t, headless, string(got), "untouched")
}

// The compile-time check that draftFX is everything the engine asks of its
// host.
var _ flowdraft.Effects = (*draftFX)(nil)

const skeletonJSON = `{"spec": "docs/spec.md", "part": "2 of 3", "budget_draft": 43, "contract_lines": 130, "parallel": ["3+4"],
 "stories": [{"id": "1", "title": "The core", "tier": "deep", "form": "mechanical", "files": ["a.go"], "after": [], "markers": ["os.Environ()"]}]}`

// The skeleton is check-plan's JSON decoded, its FAIL lines (an empty
// skeleton with them) when the check fails, and an error for what is neither.
func TestDraftFX_Skeleton(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.skeleton = skeletonJSON
	sk, fails, err := fx.Skeleton()
	require.NoError(t, err)
	assert.Empty(t, fails)
	assert.Equal(t, "docs/spec.md", sk.Spec)
	assert.Equal(t, 43.0, sk.BudgetDraft)
	assert.Equal(t, 130, sk.ContractLines)
	assert.Equal(t, []string{"3+4"}, sk.Parallel)
	if assert.Len(t, sk.Stories, 1) {
		assert.Equal(t, flowdraft.Entry{ID: "1", Title: "The core", Tier: "deep", Form: "mechanical", Files: []string{"a.go"}, After: []string{}, Markers: []string{"os.Environ()"}}, sk.Stories[0])
	}
	assert.Equal(t, []string{"skeleton docs/plan.md"}, tools.calls)

	tools.skeletonFails = "FAIL [skeleton] docs/plan.md: story budget\n"
	sk, fails, err = fx.Skeleton()
	require.NoError(t, err)
	assert.Equal(t, "FAIL [skeleton] docs/plan.md: story budget", fails)
	assert.Equal(t, flowdraft.Skeleton{}, sk)

	tools.skeletonFails, tools.skeleton = "", "not json"
	_, _, err = fx.Skeleton()
	assert.ErrorContains(t, err, "check_plan.py --skeleton --json")
}

// The profile block is written to profile.md once: a second call, whatever
// the tool would answer now, is the file as it is.
func TestDraftFX_ProfileIsWrittenOnce(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.drafter = "[drafter]\nPrefix: none\n"
	path, err := fx.Profile()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(fx.drafts, "profile.md"), path)
	assert.True(t, filepath.IsAbs(path))
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "[drafter]\nPrefix: none\n", string(b))

	tools.drafter = "[drafter]\nPrefix: changed\n"
	again, err := fx.Profile()
	require.NoError(t, err)
	assert.Equal(t, path, again)
	b, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "[drafter]\nPrefix: none\n", string(b), "kept, not written again")
	assert.Equal(t, []string{"drafter"}, tools.calls, "the tool asked once")

	fresh, tools2, _ := draftFixture(t)
	tools2.drafter = "  \n"
	_, err = fresh.Profile()
	assert.ErrorContains(t, err, "printed no block", "an empty block is no profile")
	assert.NoFileExists(t, filepath.Join(fresh.drafts, "profile.md"))
}

// The join gives the map it wrote to join.json, or its FAIL lines and no map.
func TestDraftFX_Join(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.joinMap = `{"stories": [{"id": "1", "start": 300, "lines": 40, "entry": [170, 178]}]}`
	jm, fails, err := fx.Join()
	require.NoError(t, err)
	assert.Empty(t, fails)
	assert.Equal(t, []flowdraft.Joined{{ID: "1", Start: 300, Lines: 40, Entry: [2]int{170, 178}}}, jm.Stories)
	assert.Equal(t, []string{"join docs/plan.md " + fx.drafts}, tools.calls, "the join is told the draft's directory")

	tools.joinFails = "FAIL [join] docs/plan.md: S2.md is missing\n"
	jm, fails, err = fx.Join()
	require.NoError(t, err)
	assert.Equal(t, "FAIL [join] docs/plan.md: S2.md is missing", fails)
	assert.Empty(t, jm.Stories)

	tools.joinFails, tools.joinMap = "", "not json"
	_, _, err = fx.Join()
	assert.ErrorContains(t, err, "join.json")
}

// CheckPlan is each story's plan range, check-plan's FAIL lines when it
// fails, and the lint warnings of a plain run either way.
func TestDraftFX_CheckPlan(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.checkJSON = `{"spec": "docs/spec.md", "stories": [{"id": "1", "line": 300, "end": 340, "developer": "intermediate-dev"}, {"id": "2", "line": 341, "end": 380}]}`
	tools.lint = []string{"WARN [lint] docs/plan.md: Story 1 is long"}
	stories, fails, warns, err := fx.CheckPlan()
	require.NoError(t, err)
	assert.Empty(t, fails)
	assert.Equal(t, []flowdraft.Checked{{ID: "1", Line: 300, End: 340}, {ID: "2", Line: 341, End: 380}}, stories)
	assert.Equal(t, []string{"WARN [lint] docs/plan.md: Story 1 is long"}, warns)

	tools.checkFails = "FAIL [plan] docs/plan.md: story 2 has no Files line\n"
	stories, fails, warns, err = fx.CheckPlan()
	require.NoError(t, err)
	assert.Equal(t, "FAIL [plan] docs/plan.md: story 2 has no Files line", fails)
	assert.Empty(t, stories)
	assert.Equal(t, []string{"WARN [lint] docs/plan.md: Story 1 is long"}, warns, "a failing plan's warnings are read too")

	tools.checkFails, tools.checkJSON = "", "not json"
	_, _, _, err = fx.CheckPlan()
	assert.ErrorContains(t, err, "check_plan.py --json")
}

// Premises are checked at the draft's base commit, and the roster is the
// tool's.
func TestDraftFX_PremisesAndRoster(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.premises = "premise flags"
	flags, err := fx.Premises()
	require.NoError(t, err)
	assert.Equal(t, "premise flags", flags)
	assert.Equal(t, []string{"premises docs/plan.md " + fx.base}, tools.calls)
	assert.NotEmpty(t, fx.base)

	tools.roster = "loom flow roster 0123456789ab"
	roster, err := fx.RosterID()
	require.NoError(t, err)
	assert.Equal(t, "loom flow roster 0123456789ab", roster)
}

// The packet is the file plan_packet.py says it wrote, with the count of
// names a --changed packet lists, read at the draft's base commit.
func TestDraftFX_Packet(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.packet = "wrote /d/packets/seams.md: 40 lines\n"
	path, names, err := fx.Packet(false)
	require.NoError(t, err)
	assert.Equal(t, "/d/packets/seams.md", path)
	assert.Zero(t, names)

	tools.packet = "wrote /d/packets/seams-changed.md: 12 lines, 3 shared names changed\n"
	path, names, err = fx.Packet(true)
	require.NoError(t, err)
	assert.Equal(t, "/d/packets/seams-changed.md", path)
	assert.Equal(t, 3, names)
	assert.Equal(t, []string{
		"packet docs/plan.md " + fx.drafts + " " + fx.base + " false",
		"packet docs/plan.md " + fx.drafts + " " + fx.base + " true",
	}, tools.calls)

	tools.packet = "wrote /d/packets/seams-changed.md: 12 lines\n"
	_, _, err = fx.Packet(true)
	assert.ErrorContains(t, err, "no count of shared names changed")
	tools.packet = "something else\n"
	_, _, err = fx.Packet(false)
	assert.ErrorContains(t, err, "no `wrote` line")
}

// The selection is a line a story, whose Why is the text after the story's
// colon; the count line is no story; a failure is the script's stderr.
func TestDraftFX_Select(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.sel = "Story 1: review (landmines: user_id = $; risk: Task 1.2)\nStory 2: skip\nStory 6b: skip (mechanical)\n1 of 3 stories to review: 1\n"
	sel, fails, err := fx.Select()
	require.NoError(t, err)
	assert.Empty(t, fails)
	assert.Equal(t, []flowdraft.Selected{
		{ID: "1", Review: true, Why: "review (landmines: user_id = $; risk: Task 1.2)"},
		{ID: "2", Review: false, Why: "skip"},
		{ID: "6b", Review: false, Why: "skip (mechanical)"},
	}, sel)
	assert.Equal(t, []string{"select docs/plan.md"}, tools.calls)

	tools.sel, tools.selFails = "", "plan_review.py: docs/plan.md: Story 2 is mechanical but its drafter lists Task 2.1"
	sel, fails, err = fx.Select()
	require.NoError(t, err)
	assert.Equal(t, tools.selFails, fails)
	assert.Empty(t, sel)

	tools.selFails, tools.sel = "", "1 of 0 stories to review: none\n"
	_, _, err = fx.Select()
	assert.ErrorContains(t, err, "printed no story")
}

// The price maps costs draft's JSON onto Priced: the totals from total, the
// reviews' and the manager's shares from their keys, and the per-form split.
func TestDraftFX_Price(t *testing.T) {
	fx, tools, _ := draftFixture(t)
	tools.costs = `{"run": "p-draft", "total": {"usd": 12.5, "usd_incl_est": 14.25}, "skeleton_review": 1.5, "risk_review": 2.25, "manager": 0.75, "recon": 0.5, "premise": 0.25, "usd_est": 14.25,
 "forms": [{"form": "full", "stories": 2, "usd": 8}, {"form": "mechanical", "stories": 1, "usd": 1.5}]}`
	p, err := fx.Price()
	require.NoError(t, err)
	assert.Equal(t, flowdraft.Priced{USD: 12.5, WithThinking: 14.25, Skeleton: 1.5, Risk: 2.25, Manager: 0.75, Recon: 0.5, Premise: 0.25,
		Forms: []flowdraft.FormCost{{Form: "full", Stories: 2, USD: 8}, {Form: "mechanical", Stories: 1, USD: 1.5}}}, p)
	assert.Equal(t, []string{"costs p-draft"}, tools.calls, "the draft's own id")

	tools.costs = "not json"
	_, err = fx.Price()
	assert.ErrorContains(t, err, "agent_costs.py draft --json")
}

// The manager's run in a draft has the spec as it stood at the draft's base
// for its system prompt, and the plan's absolute path in its environment, as
// a run's manager has them: the draft's state gives draftFX the plan, the
// spec and the base.
func TestDraftFX_TheManagerRunsWithTheSpecAtTheBaseAndThePlan(t *testing.T) {
	_, _, logDir := agentFixture(t, "manager")
	repo, base := managerRepo(t)
	rfx := managerFX(t, repo, base)
	rfx.plan, rfx.spec, rfx.base = "", "", ""
	st := &flowdraft.State{Drafts: t.TempDir()}
	st.ID, st.Plan, st.Spec, st.Base = "d", "docs/plan.md", "docs/spec.md", base
	fx := newDraftFX(rfx, &fakeDraftTools{}, st)

	name := "d-mgr-0f0f0f0f-1"
	r, err := fx.Manager(name, "ASK which colour")
	require.NoError(t, err)
	assert.Equal(t, "NEEDS_CONTEXT", r.Status)
	prefix := filepath.Join(rfx.agents, name, "prefix.md")
	got, err := os.ReadFile(prefix)
	require.NoError(t, err)
	assert.Equal(t, "# Spec\n\nv1\n", string(got), "the spec at the draft's base, not the worktree's")
	plan := filepath.Join(repo, "docs", "plan.md")
	assert.Equal(t, plan, jobEnv(t, logDir, "0.env")[envFlowPlan])
	rec, err := readAgentRun(agentPath(rfx.agents, name))
	require.NoError(t, err)
	assert.Equal(t, prefix, rec.Prefix)
	assert.Equal(t, plan, rec.Plan)
}

// Head, Dirty, Commit and the spec's answers are the run's own, through the
// embedded runFX, in the draft's worktree.
func TestDraftFX_TheRunsGitAndSpecEffectsAreItsOwn(t *testing.T) {
	fx, _, repo := draftFixture(t)
	head, err := fx.Head("")
	require.NoError(t, err)
	assert.Equal(t, fx.base, head)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n\nedited\n"), 0o600))
	dirty, err := fx.Dirty()
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/plan.md"}, dirty, "the plan is dirty through the whole draft")

	require.NoError(t, fx.AmendSpec("- 2026-11-26: the owner chose blue."))
	answers, err := fx.Answers()
	require.NoError(t, err)
	assert.Equal(t, "- 2026-11-26: the owner chose blue.", answers)
	c, err := fx.Commit("docs/spec.md", "docs(spec): record the answer")
	require.NoError(t, err)
	assert.NotEqual(t, fx.base, c.Head)
	assert.Empty(t, c.Refused)
	dirty, err = fx.Dirty()
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/plan.md"}, dirty, "the commit took the spec by pathspec and left the plan")
}
