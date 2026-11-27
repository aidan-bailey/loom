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
