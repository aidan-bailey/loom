package core

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/stretchr/testify/assert"
)

func TestCloneFlows_CopiesThePipelineRecordAndItsEngines(t *testing.T) {
	in := []FlowSummary{
		{Summary: flowview.Summary{
			Pipeline:      &flowpipe.Record{ID: "p", State: flowpipe.StateDrafting, Stories: []flowpipe.Entry{{ID: "1", Title: "Parser"}}},
			PipelineDraft: &flowpipe.Seen{ID: "p-draft", Status: "running"},
			PipelineRun:   &flowpipe.Seen{ID: "p-run", Status: "running"},
		}},
		{},
	}
	c := cloneFlows(in)

	c[0].Pipeline.State = flowpipe.StateEnded
	c[0].Pipeline.Stories[0].Title = "Other"
	c[0].PipelineDraft.Status = "done"
	c[0].PipelineRun.ID = "other"

	assert.Equal(t, flowpipe.StateDrafting, in[0].Pipeline.State)
	assert.Equal(t, "Parser", in[0].Pipeline.Stories[0].Title)
	assert.Equal(t, "running", in[0].PipelineDraft.Status)
	assert.Equal(t, "p-run", in[0].PipelineRun.ID)
	assert.Equal(t, "p", c[0].Pipeline.ID)
	assert.Nil(t, c[1].Pipeline)
	assert.Nil(t, c[1].PipelineDraft)
	assert.Nil(t, c[1].PipelineRun)
}
