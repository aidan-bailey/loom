package core

import (
	"os"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gateFix is a pipeFix whose record p is saved at a state, with the engine
// states that state implies in the summary its look reads.
type gateFix struct {
	*pipeFix
}

// gateSeen is the engine states record rec's state implies: the draft's, the
// run's.
func gateSeen(rec *flowpipe.Record) (draft, run *flowpipe.Seen) {
	switch rec.State {
	case flowpipe.StateDrafting:
		draft = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Running}
	case flowpipe.StateDrafted:
		draft = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Done}
	case flowpipe.StateRunning:
		draft = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Done}
		run = &flowpipe.Seen{ID: "r", Status: flowrun.Running}
	case flowpipe.StateEnded:
		draft = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Done}
		run = &flowpipe.Seen{ID: "r", Status: flowrun.Done}
	}
	return draft, run
}

// gateFixture saves record p at state (the session's id as its Session, plan
// docs/p.md, the launch LaunchOf(session, "p") except at submitted), makes
// the look answer the summary of that record with the engine states its state
// implies, and pumps one look, so the summary and the git dir are known.
func gateFixture(t *testing.T, state string) *gateFix {
	t.Helper()
	f := &gateFix{pipeFixture(t)}
	rec := f.load(t)
	rec.State = state
	if state == flowpipe.StateSubmitted {
		rec.Launch = ""
	}
	if state != flowpipe.StateSubmitted {
		rec.Draft = "p-draft"
	}
	switch state {
	case flowpipe.StateRunning, flowpipe.StateEnded:
		rec.Run = "r"
	}
	switch state {
	case flowpipe.StateEnded:
		rec.Outcome, rec.EndedAt = "run done", "2026-11-25T12:00:00Z"
	case flowpipe.StateCancelled:
		rec.Outcome, rec.EndedAt = "cancelled", "2026-11-25T12:00:00Z"
	}
	f.save(t, rec)
	f.sums = []flowview.Summary{f.summaryOf(t)}
	f.look(t)
	return f
}

// summaryOf is the summary the file's record shows with the engine states
// its state implies.
func (f *gateFix) summaryOf(t *testing.T) flowview.Summary {
	t.Helper()
	rec := f.load(t)
	draft, run := gateSeen(rec)
	return f.pipeSummary(rec, draft, run)
}

// file is the record's bytes on disk.
func (f *gateFix) file(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(f.path())
	require.NoError(t, err)
	return b
}

// answer sends a gate word for p at the key the record shows now.
func (f *gateFix) answer(req ReqID, key, word string) {
	f.m.AnswerFlow(f.id, "p", key, word, req)
}

// replyErr is the error of the Reply naming req among events.
func replyErr(t *testing.T, events []Event, req ReqID) error {
	t.Helper()
	return replyFor(t, events, req).Err
}

func TestAnswerFlow_AStaleGateKeyIsRefusedAndNothingIsDone(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	before := f.file(t)

	f.answer(5, "gate:p:drafted", "cancel")
	assert.False(t, f.m.pipelineActing(f.id, "p"), "a refusal marks nothing")
	events := f.pump(t)
	err := replyErr(t, events, 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:submitted, not gate:p:drafted; nothing was done")
	assert.Empty(t, f.calls, "no engine command")
	assert.Equal(t, before, f.file(t))

	// The sparing side: the right key is admitted, and the pipeline marked
	// before the pump.
	f.answer(6, "gate:p:submitted", "cancel")
	assert.True(t, f.m.pipelineActing(f.id, "p"))
	f.pump(t)
}

func TestAnswerFlow_AGateKeyGoesToThePipelineAndAnyOtherToTheEngine(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	q := &flowrun.Question{Key: "needs-context:r-s1-dev1", Kind: flowrun.KindNeedsContext, Story: "1", Text: "NEEDS_CONTEXT"}
	parked := flowview.Summary{Plan: "docs/q.md", Kind: flowview.KindRun, Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: q}
	f.sums = []flowview.Summary{parked, f.summaryOf(t)}
	f.look(t)

	f.answer(5, "gate:p:submitted", "cancel")
	events := f.pump(t)
	for _, c := range f.calls {
		assert.NotContains(t, c.args, "answer", "a gate key never reaches the engine's answer")
	}
	if err := replyErr(t, events, 5); err != nil {
		assert.NotContains(t, err.Error(), "is not a run")
	}

	f.calls = nil
	f.m.AnswerFlow(f.id, "r", q.Key, "Port 4300.", 6)
	events = f.pump(t)
	require.NoError(t, replyErr(t, events, 6))
	require.Len(t, f.calls, 1)
	assert.Equal(t, []string{"run", "answer", "r", "--from", "owner", "--key=" + q.Key}, f.calls[0].args)

	f.calls = nil
	f.m.AnswerFlow(f.id, "p", "pipeline:/tmp/x.json", "approve", 7)
	err := replyErr(t, f.pump(t), 7)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), `"p" is not a run of the session's flows`)
	assert.Empty(t, f.calls)
}

func TestGateWord_EachStateTakesItsWordsOnly(t *testing.T) {
	takes := map[string]map[string]bool{
		flowpipe.StateSubmitted: {"approve": true, "cancel": true, "note": true},
		flowpipe.StateDrafting:  {"cancel": true},
		flowpipe.StateDrafted:   {"start": true, "cancel": true},
		flowpipe.StateRunning:   {"cancel": true},
		flowpipe.StateEnded:     {"done": true},
		flowpipe.StateCancelled: {},
	}
	kinds := map[string]string{
		flowpipe.StateSubmitted: FlowCardGateDraft, flowpipe.StateDrafting: "drafting",
		flowpipe.StateDrafted: FlowCardGateRun, flowpipe.StateRunning: "running",
		flowpipe.StateEnded: FlowCardPipelineEnded, flowpipe.StateCancelled: "cancelled",
	}
	for _, state := range []string{flowpipe.StateSubmitted, flowpipe.StateDrafting, flowpipe.StateDrafted, flowpipe.StateRunning, flowpipe.StateEnded, flowpipe.StateCancelled} {
		for _, word := range []string{"approve", "cancel", "start", "done", "note"} {
			t.Run(state+"/"+word, func(t *testing.T) {
				f := gateFixture(t, state)
				key := gateKeyNow(f.load(t))
				answer := word
				if word == "note" {
					answer = "Split story 2."
				}
				f.answer(5, key, answer)
				if takes[state][word] {
					if word != "done" {
						assert.True(t, f.m.pipelineActing(f.id, "p"), "the word is admitted and the pipeline marked")
					}
					f.pump(t)
					assert.False(t, f.m.pipelineActing(f.id, "p"), "unmarked after the look that sees its effect")
					return
				}
				assert.False(t, f.m.pipelineActing(f.id, "p"))
				err := replyErr(t, f.pump(t), 5)
				require.ErrorIs(t, err, ErrRefused)
				assert.Contains(t, err.Error(), answer+" is not a word of "+kinds[state])
			})
		}
	}

	t.Run("the trim and the fold", func(t *testing.T) {
		// A word with its padding and capital is the word (named lower-case in
		// the refusal), never a note (named as typed).
		f := gateFixture(t, flowpipe.StateDrafted)
		f.answer(5, "gate:p:drafted", "  Approve\n")
		err := replyErr(t, f.pump(t), 5)
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "approve is not a word of gate-run")
		assert.NotContains(t, err.Error(), "Approve")

		f = gateFixture(t, flowpipe.StateDrafted)
		f.answer(6, "gate:p:drafted", "  Approve this later\n")
		err = replyErr(t, f.pump(t), 6)
		assert.Contains(t, err.Error(), "  Approve this later\n is not a word of gate-run", "a note is quoted as typed")

		f = gateFixture(t, flowpipe.StateDrafted)
		f.answer(7, "gate:p:drafted", strings.Repeat("n", 100))
		err = replyErr(t, f.pump(t), 7)
		assert.Contains(t, err.Error(), strings.Repeat("n", 40)+" is not a word of gate-run", "cut to 40 characters")
		assert.NotContains(t, err.Error(), strings.Repeat("n", 41))
	})
}

func TestGateWord_ARecordItCannotActOnIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, run, key, want string
		mutate               func(s *flowview.Summary, id InstanceID)
	}{
		{"an unreadable engine state", "p", "gate:p:submitted", "the pipeline's record can't be used: boom",
			func(s *flowview.Summary, _ InstanceID) { s.PipelineErr = "boom" }},
		{"a newer record", "p", "gate:p:submitted", "the pipeline's record is from a newer loom",
			func(s *flowview.Summary, _ InstanceID) { s.Pipeline.Schema = flowpipe.Schema + 1 }},
		{"another session's record", "p", "gate:p:submitted", "the pipeline belongs to another session",
			func(s *flowview.Summary, id InstanceID) { s.Pipeline.Session = uint64(id) + 1 }},
		{"a pipeline the flows lack", "q", "gate:q:submitted", `"q" is not a pipeline of the session's flows`,
			func(*flowview.Summary, InstanceID) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := gateFixture(t, flowpipe.StateSubmitted)
			s := f.summaryOf(t)
			tc.mutate(&s, f.id)
			f.sums = []flowview.Summary{s}
			f.look(t)
			f.m.AnswerFlow(f.id, tc.run, tc.key, "cancel", 5)
			assert.False(t, f.m.pipelineActing(f.id, tc.run), "nothing marked")
			err := replyErr(t, f.pump(t), 5)
			require.ErrorIs(t, err, ErrRefused)
			assert.Contains(t, err.Error(), tc.want)
			assert.Empty(t, f.calls)
		})
	}
}

func TestGateWord_ANoteIsBoundedAndNotEmpty(t *testing.T) {
	withMod(t)
	for _, note := range []string{"", " \n\t "} {
		f := gateFixture(t, flowpipe.StateSubmitted)
		f.answer(5, "gate:p:submitted", note)
		assert.False(t, f.m.pipelineActing(f.id, "p"))
		err := replyErr(t, f.pump(t), 5)
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "the note is empty")
	}

	f := gateFixture(t, flowpipe.StateSubmitted)
	f.answer(5, "gate:p:submitted", strings.Repeat("n", flowpipe.MaxNote+1))
	assert.False(t, f.m.pipelineActing(f.id, "p"))
	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "the note is longer than 48 KiB")

	f = gateFixture(t, flowpipe.StateSubmitted)
	f.answer(6, "gate:p:submitted", strings.Repeat("n", flowpipe.MaxNote))
	events := f.pump(t)
	if err := replyErr(t, events, 6); err != nil {
		assert.NotContains(t, err.Error(), "the note is", "a note of the bound passes the note's own checks")
	}
}

func TestGateWord_OneActionAtATimePerPipeline(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.answer(5, "gate:p:submitted", "cancel")
	f.answer(6, "gate:p:submitted", "cancel")
	out := f.m.Drain()
	var jobs int
	for range out.Jobs {
		jobs++
	}
	assert.Equal(t, 1, jobs, "one job is out")
	err := replyErr(t, out.Events, 6)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p has a gate action in flight; nothing was done")
	assert.True(t, f.m.pipelineActing(f.id, "p"))
	assert.False(t, f.m.pipelineActing(f.id, "q"), "another pipeline is not blocked")
	for _, j := range out.Jobs {
		f.m.Deliver(j())
	}
	f.pump(t)
	assert.True(t, f.m.markPipeline(f.id, "p"), "the mark is dropped once the action's result and its look are in")
}

func TestGateAction_ReReadsTheRecordBeforeItActs(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.answer(5, "gate:p:submitted", "cancel")
	rec := f.load(t)
	rec.State, rec.Outcome, rec.EndedAt = flowpipe.StateCancelled, "cancelled", "2026-11-25T12:00:00Z"
	f.save(t, rec)
	saved := f.file(t)

	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:cancelled, not gate:p:submitted; nothing was done")
	assert.Empty(t, f.calls)
	assert.Equal(t, saved, f.file(t), "a refusal saves no Failure")
	assert.True(t, f.m.markPipeline(f.id, "p"), "unmarked after the pump")
}

func TestGateAction_AMoveThatTheLookLostIsAppliedFirst(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	// The look saw the draft running, but the record's move was lost: the file
	// still says submitted. The summary is set without a look, which would move
	// the record itself.
	s := f.summaryOf(t)
	s.PipelineDraft = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Running}
	f.m.flows[f.id].sums = []flowview.Summary{s}

	f.answer(5, "gate:p:submitted", "cancel")
	require.True(t, f.m.pipelineActing(f.id, "p"))
	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:drafting, not gate:p:submitted; nothing was done")
	assert.Empty(t, f.calls)
}

func TestGateAction_ARecordThatCannotBeReadIsRefusedAndSavesNoFailure(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.answer(5, "gate:p:submitted", "cancel")
	require.NoError(t, os.WriteFile(f.path(), []byte("not json"), 0o600))

	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "the pipeline's record can't be read")
	assert.Empty(t, f.calls)
	assert.Equal(t, "not json", string(f.file(t)))
	assert.True(t, f.m.markPipeline(f.id, "p"), "unmarked after the pump")
}
