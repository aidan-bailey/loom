package flowdraft

import (
	"encoding/json"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// begin is the draft's first step on the main track of a new engine over the
// harness's state.
func (h *harness) begin(t *testing.T) *engine {
	t.Helper()
	e := newEngine(h.st, h.f)
	require.NoError(t, e.core.Run(e.begin))
	e.core.Drain()
	return e
}

func TestRun_EndsTheStateAsARunDoes(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Done, h.st.Status)
	assert.Nil(t, h.st.Question)
	assert.NotEmpty(t, h.st.End)
	assert.Equal(t, PhaseChecking, h.st.Phase, "finish leaves the phase checking")
	saved, err := Load(h.f.path)
	require.NoError(t, err)
	assert.Equal(t, flowcore.Done, saved.Status, "the end is saved")
	assert.Equal(t, h.st.End, saved.End)
}

func TestRun_KeepsAnEndItAlreadyHas(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	h.st.End = "2026-11-26T12:00:00Z"
	require.NoError(t, h.run())
	assert.Equal(t, "2026-11-26T12:00:00Z", h.st.End, "the commit step sets the end, and Run only fills one in")
}

func TestBegin_SavesTheProfileAndTheStartListOnce(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	e := h.begin(t)
	assert.Equal(t, "/w/drafts/profile.md", e.profile)
	var sk Skeleton
	require.NoError(t, json.Unmarshal(h.st.Memo["skeleton:start"], &sk))
	assert.Equal(t, []string{"1", "2", "3"}, ids(h.st.Stories))
	assert.Len(t, sk.Stories, 3)
	assert.Equal(t, "xhigh", h.st.Stories[2].Effort, "Story 3's entry names a marker")
	assert.Equal(t, "pending", h.st.Stories[0].Row.Review)
	assert.Equal(t, PhaseQuestions, h.st.Phase)
	h.f.edit(func(sk *Skeleton) { sk.Stories = sk.Stories[:1] })
	h.begin(t)
	assert.Equal(t, []string{"1", "2", "3"}, ids(h.st.Stories), "a later pass takes the memoized start list, not the skeleton as it stands")
	assert.Equal(t, 1, h.f.skeletonReads, "the skeleton is read once")
	assert.Equal(t, 1, h.f.profiles, "the profile block is saved once")
}

func TestBegin_RefusesASkeletonThatFails(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.fails = "FAIL story count over the budget"
	e := newEngine(h.st, h.f)
	err := e.core.Run(e.begin)
	e.core.Drain()
	assert.ErrorContains(t, err, "FAIL story count over the budget")
	assert.NotContains(t, h.st.Memo, "skeleton:start")
	h.f.fails = ""
	assert.NoError(t, h.run(), "the same state starts once the skeleton passes")
}

func TestAsked_SetsTheStoryOnlyWhenTheQuestionHasNone(t *testing.T) {
	e := newEngine(newDraftState(baseSkeleton()), newFake("", baseSkeleton()))
	q := flowcore.Question{Key: "k"}
	e.asked(&flowcore.Track{Cur: "3"}, &q, true)
	assert.Equal(t, "3", q.Story)
	q = flowcore.Question{Key: "k", Story: "2"}
	e.asked(&flowcore.Track{Cur: "3"}, &q, true)
	assert.Equal(t, "2", q.Story, "a question that names its story keeps it")
}

func TestManaged_TheDraftsKindsOnTopOfTheRuns(t *testing.T) {
	for _, kind := range []string{flowcore.KindSettle, flowcore.KindTriage, flowcore.KindPlanCheck, flowcore.KindForm, flowcore.KindNeedsContext, flowcore.KindAgentFailed, flowcore.KindPremiseDesign} {
		assert.True(t, managed(kind), kind)
	}
	for _, kind := range []string{flowcore.KindOpenFinding, flowcore.KindTreeMoved, flowcore.KindCommitFailed, flowcore.KindUsageLimit, "nope"} {
		assert.False(t, managed(kind), kind)
	}
}
