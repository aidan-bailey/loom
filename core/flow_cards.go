package core

import (
	"slices"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
)

// The owner's cards (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md §7): a flow run
// parked on a question, or whose engine is lost past repair, is a FlowCard
// in its summary (FlowSummary.Card), which counts its session as needing the
// owner (InstanceView.NeedsYou). The model builds each card from the
// summaries of its last look, so every client sees it without a read.

// flowCardOf is the card for the open question q of run: the question's own
// words and paths, and the answer's form as flowrun.AnswerForm gives it.
func flowCardOf(run string, q flowrun.Question) *FlowCard {
	words, text := flowrun.AnswerForm(q.Kind)
	return &FlowCard{
		Run: run, Key: q.Key, Kind: q.Kind, Story: q.Story, Text: q.Text,
		Ask: q.Ask, Reading: q.Reading, Recommend: q.Recommend,
		Paths: slices.Clone(q.Paths), Words: words, FreeText: text,
	}
}

// cardOf is the card of s, nil for none.
func (fs *flowState) cardOf(s flowview.Summary) *FlowCard {
	if s.OpenQuestion != nil {
		return flowCardOf(s.Run, *s.OpenQuestion)
	}
	return nil
}
