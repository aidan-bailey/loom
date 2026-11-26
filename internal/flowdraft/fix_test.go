package flowdraft

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixing is a harness whose check fails on Story 3's draft until a fix agent
// of it has been submitted, and the run that gives that draft its fix job.
func (h *harness) fixing(t *testing.T) (*engine, error) {
	t.Helper()
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.fixed("3") {
			return "", nil
		}
		return draftFail(jm, "3", 4, "a lint"), nil
	}
	return h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
}

func TestFixJob_AFixerThatFailsParksForTheOwnerAndItsFindingIsNotFixed(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = flowcore.Report{Status: "failed", Why: "the job was killed"}
	_, err := h.fixing(t)
	require.ErrorIs(t, err, flowcore.ErrParked, "a fix job runs on a fork: its failure parks for the owner")
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindAgentFailed, h.st.Question.Kind)
	assert.Equal(t, "failed:p-draft-s3-fix1", h.st.Question.Key)
	assert.Equal(t, FindingOpen, h.st.findingByID("P1").State, "a fixer whose report fails fixed nothing")
	assert.Empty(t, h.st.Stories[2].Row.Fixer)

	require.NoError(t, h.st.Answer("retry", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1", "p-draft-s3-fix2"}, h.f.submitted(), "a retry starts the next fix step")
	assert.Equal(t, h.f.briefs["p-draft-s3-fix1"], h.f.briefs["p-draft-s3-fix2"], "with the same findings")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
	assert.Equal(t, "p-draft-s3-fix2", h.st.Stories[2].Row.Fixer, "the row names the step that fixed it")
}

func TestFixJob_AFixerThatAsksForContextIsAgentFailedAndTheOwnersDecisionGoesToTheNext(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = asksContext("Which file holds the key?")
	_, err := h.fixing(t)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindAgentFailed, h.st.Question.Kind)
	assert.Contains(t, h.st.Question.Text, "it asked for context in a fix job")
	assert.Contains(t, h.st.Question.Text, "Which file holds the key?")
	assert.Equal(t, FindingOpen, h.st.findingByID("P1").State)

	require.NoError(t, h.st.Answer("the key is in key.go", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1", "p-draft-s3-fix2"}, h.f.submitted())
	assert.Contains(t, h.f.briefs["p-draft-s3-fix2"], "the key is in key.go", "the decision is in the next fixer's brief")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
}
