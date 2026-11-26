package flowdraft

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
)

func TestPrefixes_MakeTheContractsStepNames(t *testing.T) {
	e := flowcore.New(&flowcore.Common{ID: "p-draft"}, nil, flowcore.Hooks{Save: func() error { return nil }})
	assert.Equal(t, "p-draft-s3-draft1", e.Next(DraftPrefix("3")))
	assert.Equal(t, "p-draft-s3-draft2", e.Next(DraftPrefix("3")), "a story's drafters count by attempt")
	assert.Equal(t, "p-draft-s4b-draft1", e.Next(DraftPrefix("4b")), "another story counts on its own")
	assert.Equal(t, "p-draft-s1-2-fix1", e.Next(FixPrefix("1/2")), "a story id goes through StoryPrefix")
	assert.Equal(t, "p-draft-s3-risk1", e.Next(RiskPrefix("3")))
	assert.Equal(t, "p-draft-s3-recheck1", e.Next(RecheckPrefix("3")))
	assert.Equal(t, "p-draft-skeleton1", e.Next(SkeletonPrefix))
	assert.Equal(t, "p-draft-premise1", e.Next(PremisePrefix))
	assert.Equal(t, "p-draft-seams1", e.Next(SeamsPrefix))
}

func TestQuestionsName(t *testing.T) {
	assert.Equal(t, "p-draft-questions", QuestionsName("p-draft"))
}

func TestPhaseDrafting(t *testing.T) {
	assert.Equal(t, "drafting 4 of 9", PhaseDrafting(4, 9))
	assert.Equal(t, "drafting 0 of 9", PhaseDrafting(0, 9))
}

func TestFileNames(t *testing.T) {
	assert.Equal(t, "S4b.md", draftFile("4b"))
	assert.Equal(t, "questions/S4b.md", questionsFile("4b"))
	assert.Equal(t, "findings/skeleton.md", skeletonFindingsFile)
	assert.Equal(t, "settled.diff", settledDiffFile)
}
