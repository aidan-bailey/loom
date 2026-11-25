package core

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A parked run's question is the owner's card in its session's flows: its
// words and its paths, and the answer's form from flowrun.AnswerForm.
func TestFlowCards_AParkedRunsQuestionIsTheOwnersCard(t *testing.T) {
	for _, tc := range []struct {
		name string
		q    flowrun.Question
		want FlowCard
	}{
		{"a decision the manager handed over",
			flowrun.Question{Key: "needs-context:r-s2-dev1", Kind: flowrun.KindNeedsContext, Story: "2", Text: "NEEDS_CONTEXT", Ask: "Which port?", Reading: "the spec names none", Recommend: "4300", Paths: []string{"a.go"}},
			FlowCard{Run: "r", Key: "needs-context:r-s2-dev1", Kind: "needs-context", Story: "2", Text: "NEEDS_CONTEXT", Ask: "Which port?", Reading: "the spec names none", Recommend: "4300", Paths: []string{"a.go"}, FreeText: true}},
		{"a gate failure",
			flowrun.Question{Key: "gate-failure:r-s1-gates1", Kind: flowrun.KindGateFailure, Text: "go test failed"},
			FlowCard{Run: "r", Key: "gate-failure:r-s1-gates1", Kind: "gate-failure", Text: "go test failed", Words: []string{"retry", "accept", "stop"}, FreeText: true}},
		{"a tree the owner must look at",
			flowrun.Question{Key: "tree-moved:r-s1", Kind: flowrun.KindTreeMoved, Text: "files changed", Paths: []string{"x.go", "y.go"}},
			FlowCard{Run: "r", Key: "tree-moved:r-s1", Kind: "tree-moved", Text: "files changed", Paths: []string{"x.go", "y.go"}, Words: []string{"continue", "stop"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFlowFixture(t)
			q := tc.q
			f.sums = []flowview.Summary{{Plan: "docs/p.md", Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q}}
			f.m.wantFlowLook(f.inst)
			f.pump(t)

			v := f.m.viewOf(f.inst)
			require.Len(t, v.Flows, 1)
			require.NotNil(t, v.Flows[0].Card)
			assert.Equal(t, tc.want, *v.Flows[0].Card)
			assert.True(t, v.NeedsYou(), "the card counts as needing the owner")

			if len(q.Paths) > 0 {
				q.Paths[0] = "changed"
				assert.Equal(t, tc.want.Paths, v.Flows[0].Card.Paths, "the card holds a copy of the question's paths")
			}
		})
	}
}

// A run that is not parked has no card, and its session no claim on the owner.
func TestFlowCards_ARunWithNoOpenQuestionHasNoCard(t *testing.T) {
	f := newFlowFixture(t)
	f.job(7, sched.KindRun, 0, sched.Running) // the engine runs
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	v := f.m.viewOf(f.inst)
	require.Len(t, v.Flows, 1)
	assert.Nil(t, v.Flows[0].Card)
	assert.False(t, v.NeedsYou())
}
