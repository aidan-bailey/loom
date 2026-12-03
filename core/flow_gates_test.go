package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startCall is one call of the swapped runPipelineStart, with what the world
// looked like at the call.
type startCall struct {
	dir    string
	env    []string
	args   []string
	isRoot bool              // the env's flow root is a flow root
	status session.Status    // the design session's
	launch string            // the saved record's
	held   *session.Instance // instByLaunch of the launch the env names
}

// gateFix is a pipeFix whose record p is saved at a state. Its look reads the
// summary of the file as it is on disk, with the engine states draft and run
// (what the engines' state files would show), unless frozen: then it answers
// f.sums as a test set them. It swaps runPipelineStart to record each call and
// answer startErr; on a nil answer the engine's state shows running from the
// next look on.
type gateFix struct {
	*pipeFix
	draft, run *flowpipe.Seen
	frozen     bool
	engine     int64 // the engine job the summary shows, 0 for none
	starts     []startCall
	startErr   error
	pauses     int // pause jobs that ran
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
	f := &gateFix{pipeFix: pipeFixture(t)}
	// A served workspace has storage, which a pause saves the record into.
	f.m.holding(f.inst).storage = storedWorkspace(t, "gates").storage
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
	f.draft, f.run = gateSeen(rec)
	swap(t, &findFlows, func(string, string, string) ([]flowview.Summary, error) {
		f.looks++
		if !f.frozen {
			rec, err := flowpipe.Load(f.path())
			switch {
			case err == nil:
				f.sums = []flowview.Summary{f.pipeSummary(rec, f.draft, f.run)}
				f.sums[0].Engine = f.engine
			case errors.Is(err, os.ErrNotExist):
				f.sums = []flowview.Summary{{Plan: "docs/p.md"}} // the record is gone: no pipeline
			}
		}
		return f.sums, nil
	})
	swap(t, &runPipelineStart, func(dir string, env []string, args ...string) error {
		call := startCall{dir: dir, env: env, args: args, isRoot: flow.IsRoot(envValue(env, flow.EnvRoot)), status: f.inst.GetStatus(),
			held: f.m.instByLaunch(envValue(env, "LOOM_LAUNCH"))}
		if rec, err := flowpipe.Load(f.path()); err == nil {
			call.launch = rec.Launch
		}
		f.starts = append(f.starts, call)
		if f.startErr != nil {
			return f.startErr
		}
		if len(args) > 0 && args[0] == "run" {
			f.draft, f.run = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Done}, &flowpipe.Seen{ID: "r", Status: flowrun.Running}
		} else {
			f.draft = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Running}
		}
		return nil
	})
	swap(t, &gatePause, func(m *Model, ws *Workspace, inst *session.Instance) Job {
		job := m.pauseInst(ws, inst)
		return func() any { // counted when it runs: admission takes the job
			f.pauses++
			return job()
		}
	})
	f.look(t)
	return f
}

// summaryOf is the summary the file's record shows with the fixture's engine
// states.
func (f *gateFix) summaryOf(t *testing.T) flowview.Summary {
	t.Helper()
	return f.pipeSummary(f.load(t), f.draft, f.run)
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
	f.frozen = true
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
	withMod(t) // a note at submitted is sent to the session's mod, which must be there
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
			f.frozen = true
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

	// A word refused as in flight has changed nothing: an approve behind a
	// marked cancel pauses nothing, holds no launch and saves nothing.
	g := gateFixture(t, flowpipe.StateSubmitted)
	was := g.inst.GetStatus()
	saved := g.file(t)
	g.answer(5, "gate:p:submitted", "cancel")
	g.answer(6, "gate:p:submitted", "approve")
	out = g.m.Drain()
	err = replyErr(t, out.Events, 6)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p has a gate action in flight; nothing was done")
	assert.Equal(t, was, g.inst.GetStatus(), "not Loading")
	assert.Zero(t, g.pauses)
	assert.Nil(t, g.m.instByLaunch(flowpipe.LaunchOf(uint64(g.id), "p")))
	assert.Equal(t, saved, g.file(t))
	require.Len(t, out.Jobs, 1, "only the cancel's job")

	// A refusal after the mark drops it at once, before any pump.
	h := gateFixture(t, flowpipe.StateSubmitted)
	h.m.flows[h.id].gitDir = ""
	h.answer(7, "gate:p:submitted", "approve")
	assert.True(t, h.m.markPipeline(h.id, "p"), "an approve refused after its mark leaves it free at once")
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

// approve sends approve for the record's current key and pumps.
func (f *gateFix) approve(t *testing.T, req ReqID) []Event {
	t.Helper()
	f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "approve", req)
	return f.pump(t)
}

func TestApprove_WritesTheCopyPausesTheSessionAndStartsTheDraft(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	launch := flowpipe.LaunchOf(uint64(f.id), "p")

	events := f.approve(t, 9)

	require.Len(t, f.starts, 1)
	c := f.starts[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"draft", "start", "docs/p.md", "--pipeline", "p"}, c.args)
	assert.Equal(t, []string{"LOOM_FLOW_ROOT=" + flowpipe.CopyDir(f.gitDir, "p"), "LOOM_LAUNCH=" + launch}, c.env)
	assert.NotContains(t, c.env, "LOOM_LAUNCH=L1", "not the session's own launch")
	assert.NotContains(t, c.env, flow.EnvRoot+"="+f.root, "not the session's own flow root")
	assert.True(t, c.isRoot, "the copy was written before the start")
	assert.Equal(t, session.Paused, c.status, "the session was paused before the start")
	assert.Equal(t, launch, c.launch, "the launch was saved before the start")
	assert.Same(t, f.inst, c.held, "the launch was in the table before the start")

	assert.Same(t, f.inst, f.m.instByLaunch(launch), "the launch is in the table")
	r := replyFor(t, events, 9)
	require.NoError(t, r.Err)
	assert.Equal(t, f.id, r.ID)
	assert.Empty(t, f.load(t).Failure)
	assert.False(t, f.m.pipelineActing(f.id, "p"))
}

func TestApprove_ASessionAlreadyPausedIsNotPausedAgain(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.m.Pause(f.id, 3)
	require.NoError(t, replyErr(t, f.pump(t), 3))
	require.Equal(t, session.Paused, f.inst.GetStatus())
	require.Equal(t, 0, f.pauses)

	require.NoError(t, replyErr(t, f.approve(t, 4), 4))
	assert.Equal(t, 0, f.pauses, "a paused session is not paused again")
	require.Len(t, f.starts, 1)
	assert.Equal(t, session.Paused, f.inst.GetStatus())

	// The sparing side: a running session is paused, once.
	g := gateFixture(t, flowpipe.StateSubmitted)
	require.NoError(t, replyErr(t, g.approve(t, 5), 5))
	assert.Equal(t, 1, g.pauses)
}

func TestApprove_AFailedPauseStartsNothing(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	real := gatePause
	swap(t, &gatePause, func(m *Model, ws *Workspace, inst *session.Instance) Job {
		return func() any {
			return OpFailed{Instance: inst, Title: inst.Title, Op: "pause", Previous: session.Running, Err: errors.New("boom")}
		}
	})

	err := replyErr(t, f.approve(t, 5), 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the pause failed: boom")
	assert.Empty(t, f.starts)
	assert.Equal(t, session.Running, f.inst.GetStatus(), "the session is put back")
	rec := f.load(t)
	assert.Equal(t, flowpipe.StateSubmitted, rec.State)
	assert.Equal(t, "the pause failed: boom", rec.Failure)
	assert.False(t, f.m.pipelineActing(f.id, "p"))

	gatePause = real
	require.NoError(t, replyErr(t, f.approve(t, 6), 6))
	require.Len(t, f.starts, 1)
	assert.Empty(t, f.load(t).Failure)
}

func TestApprove_ARefusedStartLeavesTheGateWithItsText(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	launch := flowpipe.LaunchOf(uint64(f.id), "p")
	text := "loom flow draft start: pipeline p is drafted, not submitted; nothing was started"
	f.startErr = errors.New(text)

	err := replyErr(t, f.approve(t, 5), 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), text)
	rec := f.load(t)
	assert.Equal(t, flowpipe.StateSubmitted, rec.State)
	assert.Equal(t, text, rec.Failure)
	assert.Equal(t, launch, rec.Launch, "the launch is saved")
	assert.Same(t, f.inst, f.m.instByLaunch(launch), "and held")
	assert.Equal(t, session.Paused, f.inst.GetStatus())
	fs := f.m.flows[f.id]
	require.NotEmpty(t, fs.sums)
	card := fs.cardOf(f.id, fs.sums[0])
	require.NotNil(t, card)
	assert.True(t, strings.HasSuffix(card.Text, "the last action failed: "+text), card.Text)

	marker := filepath.Join(flowpipe.CopyDir(f.gitDir, "p"), "marker")
	require.NoError(t, os.WriteFile(marker, []byte("x"), 0o600))
	f.startErr = nil
	require.NoError(t, replyErr(t, f.approve(t, 6), 6))
	require.Len(t, f.starts, 2)
	assert.NoFileExists(t, marker, "the old copy is replaced")
	assert.Empty(t, f.load(t).Failure)
}

func TestApprove_AFailedCopyWriteChangesNothing(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	was := f.inst.GetStatus()
	swap(t, &writeFlowCopy, func(string) error { return errors.New("disk full") })

	err := replyErr(t, f.approve(t, 5), 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disk full")
	assert.Equal(t, was, f.inst.GetStatus(), "the status is put back, not left Loading")
	assert.Zero(t, f.pauses)
	assert.Empty(t, f.starts)
	assert.Equal(t, "disk full", f.load(t).Failure)
	assert.False(t, f.m.pipelineActing(f.id, "p"))
}

func TestApprove_ARefusalInTheJobRevertsTheSession(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	was := f.inst.GetStatus()
	f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "approve", 5)
	require.Equal(t, session.Loading, f.inst.GetStatus(), "admitted: the pause is taken")
	rec := f.load(t)
	rec.State, rec.Outcome, rec.EndedAt = flowpipe.StateCancelled, "cancelled", "2026-11-25T12:00:00Z"
	f.save(t, rec)
	saved := f.file(t)

	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:cancelled, not gate:p:submitted")
	assert.Equal(t, was, f.inst.GetStatus(), "not left Loading")
	assert.Zero(t, f.pauses, "the pause never ran")
	assert.Empty(t, f.starts)
	assert.NoDirExists(t, flowpipe.CopyDir(f.gitDir, "p"), "no copy was written")
	assert.Equal(t, saved, f.file(t), "a refusal saves no Failure")
	assert.True(t, f.m.markPipeline(f.id, "p"), "unmarked")
}

func TestApprove_AWordBeforeTheLookThatSeesItsStartIsRefused(t *testing.T) {
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "approve", 5)
	out := f.m.Drain()
	for _, j := range out.Jobs {
		f.m.Deliver(j())
	}
	require.Len(t, f.starts, 1)
	marker := filepath.Join(flowpipe.CopyDir(f.gitDir, "p"), "marker")
	require.NoError(t, os.WriteFile(marker, []byte("x"), 0o600))
	look := f.m.Drain() // the look the action asked for: taken, not yet run
	require.NotEmpty(t, look.Jobs)

	for i, word := range []string{"approve", "cancel"} {
		req := ReqID(10 + i)
		f.m.AnswerFlow(f.id, "p", "gate:p:submitted", word, req)
		err := replyErr(t, f.m.Drain().Events, req)
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "p has a gate action in flight; nothing was done", word)
	}
	assert.FileExists(t, marker, "the live draft's copy is not rewritten")

	for _, j := range look.Jobs {
		f.m.Deliver(j())
	}
	f.pump(t)
	assert.Equal(t, flowpipe.StateDrafting, f.load(t).State, "the look that saw the draft moved the record")

	f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "cancel", 20)
	err := replyErr(t, f.pump(t), 20)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:drafting, not gate:p:submitted")

	f.calls = nil
	f.m.AnswerFlow(f.id, "p", "gate:p:drafting", "cancel", 21)
	require.NoError(t, replyErr(t, f.pump(t), 21))
	require.Len(t, f.calls, 1)
	assert.Equal(t, []string{"draft", "cancel", "p-draft"}, f.calls[0].args)
}

func TestApprove_RefusesWhatItCannotStartFrom(t *testing.T) {
	t.Run("a busy session", func(t *testing.T) {
		f := gateFixture(t, flowpipe.StateSubmitted)
		require.NoError(t, f.inst.TransitionTo(session.Loading))
		saved := f.file(t)
		f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "approve", 5)
		require.True(t, f.m.markPipeline(f.id, "p"), "the mark is dropped at once")
		f.m.unmarkPipeline(f.id, "p")
		err := replyErr(t, f.pump(t), 5)
		require.ErrorIs(t, err, ErrRefused)
		// A Loading session is refused before approve's own checks (a look
		// serves no session that is loading); the precondition behind them
		// is the same gate Pause applies.
		assert.Contains(t, err.Error(), "the session has no worktree to read its flows from")
		assert.Equal(t, session.Loading, f.inst.GetStatus())
		assert.Zero(t, f.pauses)
		assert.Nil(t, f.m.instByLaunch(flowpipe.LaunchOf(uint64(f.id), "p")), "no launch held")
		assert.Equal(t, saved, f.file(t))
	})
	t.Run("an unknown git dir", func(t *testing.T) {
		f := gateFixture(t, flowpipe.StateSubmitted)
		f.m.flows[f.id].gitDir = ""
		was := f.inst.GetStatus()
		saved := f.file(t)
		f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "approve", 5)
		require.True(t, f.m.markPipeline(f.id, "p"), "the mark is dropped at once")
		f.m.unmarkPipeline(f.id, "p")
		err := replyErr(t, f.pump(t), 5)
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "the worktree's git directory is not known yet")
		assert.Equal(t, was, f.inst.GetStatus())
		assert.Empty(t, f.starts)
		assert.Nil(t, f.m.instByLaunch(flowpipe.LaunchOf(uint64(f.id), "p")))
		assert.Equal(t, saved, f.file(t))
	})
}

func TestWaitLaunchSaved(t *testing.T) {
	dir := t.TempDir()
	path := flowpipe.Path(dir, "p")
	rec := &flowpipe.Record{Schema: flowpipe.Schema, ID: "p", State: flowpipe.StateSubmitted, Launch: "pipeline:1:p", Submitted: "2026-11-25T11:00:00Z"}
	require.NoError(t, flowpipe.Save(path, rec))
	start := time.Now()
	require.NoError(t, waitLaunchSaved(path, "pipeline:1:p", time.Second))
	assert.Less(t, time.Since(start), 500*time.Millisecond, "a record with the launch returns at once")

	late := &flowpipe.Record{Schema: flowpipe.Schema, ID: "q", State: flowpipe.StateSubmitted, Submitted: "2026-11-25T11:00:00Z"}
	qpath := flowpipe.Path(dir, "q")
	require.NoError(t, flowpipe.Save(qpath, late))
	go func() {
		time.Sleep(50 * time.Millisecond)
		late.Launch = "pipeline:1:q"
		_ = flowpipe.Save(qpath, late)
	}()
	require.NoError(t, waitLaunchSaved(qpath, "pipeline:1:q", 2*time.Second), "a launch that appears is waited for")

	start = time.Now()
	err := waitLaunchSaved(path, "pipeline:1:other", 100*time.Millisecond)
	require.EqualError(t, err, "the launch was not saved")
	assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	assert.Less(t, time.Since(start), 2*time.Second, "bounded")
}

// outbox is the messages queued for the session's mod; it makes no link for a
// session that has none.
func (f *gateFix) outbox() []*modMessage {
	if l := f.m.mods[f.inst]; l != nil {
		return l.outbox
	}
	return nil
}

// sendBack sends a note at the first gate and pumps.
func (f *gateFix) sendBack(t *testing.T, req ReqID, note string) []Event {
	t.Helper()
	f.m.AnswerFlow(f.id, "p", "gate:p:submitted", note, req)
	return f.pump(t)
}

// copyOf writes a file into the pipeline's flow copy, as a failed approve
// leaves it.
func (f *gateFix) copyOf(t *testing.T, name string) string {
	t.Helper()
	dir := flowpipe.CopyDir(f.gitDir, "p")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	file := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	return file
}

func TestSendBack_RemovesTheRecordAndDeliversTheNote(t *testing.T) {
	withMod(t)
	f := gateFixture(t, flowpipe.StateSubmitted)

	events := f.sendBack(t, 5, "Drop story 3 and split story 4.")

	require.NoError(t, replyErr(t, events, 5))
	assert.NoFileExists(t, f.path())
	files, err := flowpipe.List(f.state)
	require.NoError(t, err)
	assert.Empty(t, files)
	box := f.outbox()
	require.Len(t, box, 1)
	assert.Equal(t, "From the owner, sending the skeleton back at the pipeline's first gate:\nDrop story 3 and split story 4.", box[0].text)
	require.NotEmpty(t, f.m.flows[f.id].sums)
	assert.Nil(t, f.m.flows[f.id].sums[0].Pipeline, "a look shows no pipeline")
}

func TestSendBack_RemovesTheCopyAnApproveLeft(t *testing.T) {
	withMod(t)
	f := gateFixture(t, flowpipe.StateSubmitted)
	file := f.copyOf(t, "marker")

	require.NoError(t, replyErr(t, f.sendBack(t, 5, "Redo it."), 5))
	assert.NoFileExists(t, file)
	assert.NoDirExists(t, flowpipe.CopyDir(f.gitDir, "p"))
	assert.DirExists(t, filepath.Join(f.gitDir, "loom-flow"), "loom-flow itself stays")

	g := gateFixture(t, flowpipe.StateSubmitted)
	require.NoDirExists(t, flowpipe.CopyDir(g.gitDir, "p"))
	require.NoError(t, replyErr(t, g.sendBack(t, 6, "Redo it."), 6), "no copy is no failure")
	assert.Len(t, g.outbox(), 1)
}

func TestSendBack_APausedSessionOrOneWithNoModIsRefusedAndKeepsTheRecord(t *testing.T) {
	t.Run("paused", func(t *testing.T) {
		withMod(t)
		f := gateFixture(t, flowpipe.StateSubmitted)
		f.m.Pause(f.id, 3)
		require.NoError(t, replyErr(t, f.pump(t), 3))
		saved := f.file(t)
		err := replyErr(t, f.sendBack(t, 5, "Redo it."), 5)
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "the session is paused: resume it before sending the skeleton back")
		assert.Equal(t, saved, f.file(t))
		assert.Empty(t, f.outbox())
		assert.True(t, f.m.markPipeline(f.id, "p"))
	})
	t.Run("no mod", func(t *testing.T) { // withMod not called: the daemon serves no mod
		f := gateFixture(t, flowpipe.StateSubmitted)
		saved := f.file(t)
		err := replyErr(t, f.sendBack(t, 5, "Redo it."), 5)
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "send to owner: "+noModReason(f.inst))
		assert.Equal(t, saved, f.file(t))
		assert.Empty(t, f.outbox())
		assert.True(t, f.m.markPipeline(f.id, "p"))
	})
	t.Run("busy", func(t *testing.T) {
		withMod(t)
		f := gateFixture(t, flowpipe.StateSubmitted)
		require.NoError(t, f.inst.TransitionTo(session.Loading))
		saved := f.file(t)
		err := replyErr(t, f.sendBack(t, 5, "Redo it."), 5)
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "the session has no worktree to read its flows from")
		assert.Equal(t, saved, f.file(t))
		assert.Empty(t, f.outbox())
		assert.True(t, f.m.markPipeline(f.id, "p"))
	})
}

func TestSendBack_AFailedRemovalSendsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a read-only directory")
	}
	withMod(t)
	f := gateFixture(t, flowpipe.StateSubmitted)
	file := f.copyOf(t, "marker")
	saved := f.file(t)
	dir := flowpipe.Dir(f.state)
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	looks := f.looks

	err := replyErr(t, f.sendBack(t, 5, "Redo it."), 5)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrRefused, "a failure, not a refusal")
	assert.Empty(t, f.outbox(), "nothing is queued")
	assert.FileExists(t, file, "the copy stays while the record does")
	assert.Equal(t, saved, f.file(t), "no Failure written")
	assert.True(t, f.m.markPipeline(f.id, "p"), "the mark is dropped at once")
	assert.Equal(t, looks, f.looks, "before any look")
	f.m.releaseGateMark(f.id, "p")

	require.NoError(t, os.Chmod(dir, 0o700))
	require.NoError(t, replyErr(t, f.sendBack(t, 6, "Redo it."), 6))
	assert.NoFileExists(t, f.path())
	assert.NoFileExists(t, file)
	assert.Len(t, f.outbox(), 1, "exactly one message, from the retry")
}

func TestSendBack_RemovesInTheOrderOfEarlierWrites(t *testing.T) {
	withMod(t)
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.m.savePipeline(f.inst, f.path(), func(rec *flowpipe.Record) bool {
		rec.Failure = "an earlier write"
		return true
	})

	events := f.sendBack(t, 5, "Redo it.")

	require.NoError(t, replyErr(t, events, 5))
	assert.NoFileExists(t, f.path(), "the earlier write did not put the record back")
	assert.Len(t, f.outbox(), 1)
}

func TestSendBack_AStaleGateKeyRemovesNothing(t *testing.T) {
	withMod(t)
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "Redo it.", 5)
	rec := f.load(t)
	rec.State, rec.Outcome, rec.EndedAt = flowpipe.StateCancelled, "cancelled", "2026-11-25T12:00:00Z"
	f.save(t, rec)
	saved := f.file(t)

	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:cancelled, not gate:p:submitted; nothing was done")
	assert.Equal(t, saved, f.file(t))
	assert.Empty(t, f.outbox())
	assert.True(t, f.m.markPipeline(f.id, "p"), "the mark is dropped")
}

func TestSendBack_ASessionKilledAfterTheRemovalGetsTheRefusal(t *testing.T) {
	withMod(t)
	f := gateFixture(t, flowpipe.StateSubmitted)
	f.m.AnswerFlow(f.id, "p", "gate:p:submitted", "Redo it.", 5)
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1, "the removal")
	f.m.Deliver(out.Jobs[0]())
	out = f.m.Drain()
	require.Len(t, out.Jobs, 2, "the copy's removal with the note, and the look the removal asked for")
	var results []any
	for _, j := range out.Jobs {
		results = append(results, j())
	}
	require.NoFileExists(t, f.path())

	f.m.removeEverywhere(f.inst)
	f.m.Sync()
	for _, r := range results {
		f.m.Deliver(r)
	}

	err := replyErr(t, f.m.Drain().Events, 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the skeleton was sent back but the session can't take the note now: ")
	assert.Empty(t, f.outbox())
}

// word sends a word at the record's current key and pumps.
func (f *gateFix) word(t *testing.T, req ReqID, word string) []Event {
	t.Helper()
	f.m.AnswerFlow(f.id, "p", gateKeyNow(f.load(t)), word, req)
	return f.pump(t)
}

func TestStart_RunsTheRunUnderTheRecordsEnvironment(t *testing.T) {
	f := gateFixture(t, flowpipe.StateDrafted)

	events := f.word(t, 5, "start")

	require.NoError(t, replyErr(t, events, 5))
	require.Len(t, f.starts, 1)
	c := f.starts[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"run", "start", "docs/p.md", "--pipeline", "p"}, c.args)
	assert.Equal(t, []string{"LOOM_FLOW_ROOT=" + flowpipe.CopyDir(f.gitDir, "p"), "LOOM_LAUNCH=" + flowpipe.LaunchOf(uint64(f.id), "p")}, c.env)
	assert.NotContains(t, c.env, "LOOM_LAUNCH=L1")
	assert.NotContains(t, c.env, flow.EnvRoot+"="+f.root)
	assert.Empty(t, f.calls, "no draft or run command besides the start")
	assert.False(t, f.m.pipelineActing(f.id, "p"))
	assert.Equal(t, flowpipe.StateRunning, f.load(t).State, "the look moved it")
}

func TestStart_ARefusedStartLeavesTheSecondGate(t *testing.T) {
	f := gateFixture(t, flowpipe.StateDrafted)
	text := "loom flow run start: pipeline p is drafting, not drafted; nothing was started"
	f.startErr = errors.New(text)

	err := replyErr(t, f.word(t, 5, "start"), 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), text)
	rec := f.load(t)
	assert.Equal(t, flowpipe.StateDrafted, rec.State)
	assert.Equal(t, text, rec.Failure)
	fs := f.m.flows[f.id]
	require.NotEmpty(t, fs.sums)
	card := fs.cardOf(f.id, fs.sums[0])
	require.NotNil(t, card)
	assert.Equal(t, FlowCardGateRun, card.Kind)
	assert.True(t, strings.HasSuffix(card.Text, "the last action failed: "+text), card.Text)

	f.startErr = nil
	require.NoError(t, replyErr(t, f.word(t, 6, "start"), 6))
	require.Len(t, f.starts, 2)
}

func TestCancel_StopsTheLiveEngineThenMarksTheRecordCancelled(t *testing.T) {
	for _, tc := range []struct {
		state string
		args  []string
	}{
		{flowpipe.StateDrafting, []string{"draft", "cancel", "p-draft"}},
		{flowpipe.StateRunning, []string{"run", "cancel", "r"}},
	} {
		t.Run(tc.state, func(t *testing.T) {
			f := gateFixture(t, tc.state)
			f.engine = 7
			f.job(7, sched.KindRun, 0, sched.Running) // the engine's job still runs
			f.look(t)
			file := f.copyOf(t, "marker")

			require.NoError(t, replyErr(t, f.word(t, 5, "cancel"), 5))

			require.Len(t, f.calls, 1)
			assert.Equal(t, tc.args, f.calls[0].args)
			assert.Equal(t, f.inst.GetWorktreePath(), f.calls[0].dir)
			assert.Equal(t, []string{"LOOM_FLOW_ROOT=" + flowpipe.CopyDir(f.gitDir, "p"), "LOOM_LAUNCH=" + flowpipe.LaunchOf(uint64(f.id), "p")}, f.calls[0].env)
			rec := f.load(t)
			assert.Equal(t, flowpipe.StateCancelled, rec.State)
			assert.Equal(t, "cancelled", rec.Outcome)
			assert.Equal(t, f.now.UTC().Format(time.RFC3339), rec.EndedAt)
			assert.Empty(t, rec.Failure)
			assert.FileExists(t, file, "the copy is the sweep's, once the engine's job has ended")
		})
	}
}

func TestCancel_AtTheGatesRunsNoEngineCommand(t *testing.T) {
	for _, state := range []string{flowpipe.StateSubmitted, flowpipe.StateDrafted} {
		t.Run(state, func(t *testing.T) {
			f := gateFixture(t, state)
			require.NoError(t, replyErr(t, f.word(t, 5, "cancel"), 5))
			assert.Empty(t, f.calls, "no cancel command with an empty id")
			assert.Empty(t, f.starts)
			assert.Equal(t, flowpipe.StateCancelled, f.load(t).State)
		})
	}
}

func TestCancel_AFailedEngineCancelLeavesTheRecordAsItWas(t *testing.T) {
	f := gateFixture(t, flowpipe.StateDrafting)
	f.err = errors.New("boom")

	err := replyErr(t, f.word(t, 5, "cancel"), 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
	rec := f.load(t)
	assert.Equal(t, flowpipe.StateDrafting, rec.State)
	assert.Equal(t, "boom", rec.Failure)
	assert.Empty(t, rec.Outcome)
	assert.False(t, f.m.pipelineActing(f.id, "p"))
}

func TestCancel_AnEngineThatEndedMeanwhileIsRefused(t *testing.T) {
	f := gateFixture(t, flowpipe.StateDrafting)
	s := f.summaryOf(t)
	s.PipelineDraft = &flowpipe.Seen{ID: "p-draft", Status: flowcore.Done} // the look's snapshot, before any move
	f.m.flows[f.id].sums = []flowview.Summary{s}
	f.m.AnswerFlow(f.id, "p", "gate:p:drafting", "cancel", 5)
	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:drafted, not gate:p:drafting")
	assert.Empty(t, f.calls)

	g := gateFixture(t, flowpipe.StateDrafting)
	s = g.summaryOf(t)
	s.PipelineDraft = nil
	g.m.flows[g.id].sums = []flowview.Summary{s}
	g.m.AnswerFlow(g.id, "p", "gate:p:drafting", "cancel", 6)
	err = replyErr(t, g.pump(t), 6)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "the pipeline's engine state is gone")
	assert.Empty(t, g.calls)
}

func TestCancel_TheMarkHoldsUntilTheCancelledSaveLands(t *testing.T) {
	f := gateFixture(t, flowpipe.StateDrafted)
	f.m.AnswerFlow(f.id, "p", "gate:p:drafted", "cancel", 5)
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1)
	f.m.Deliver(out.Jobs[0]())
	out = f.m.Drain()
	require.Len(t, out.Jobs, 1, "the cancelled save, taken and not run")

	assert.True(t, f.m.pipelineActing(f.id, "p"))
	f.m.AnswerFlow(f.id, "p", "gate:p:drafted", "start", 6)
	err := replyErr(t, f.m.Drain().Events, 6)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p has a gate action in flight; nothing was done")
	assert.Equal(t, flowpipe.StateDrafted, f.load(t).State)

	f.m.Deliver(out.Jobs[0]())
	f.pump(t)
	assert.False(t, f.m.pipelineActing(f.id, "p"), "cleared by a look started after the save")
	assert.Equal(t, flowpipe.StateCancelled, f.load(t).State)
	assert.Empty(t, f.starts)
}

// A pipeline's gate card shows only on the session the record names:
// answerGate refuses its words from any other session, so a card there would
// answer into a refusal. Its engine's own card and the unreadable card are not
// the record's.
func TestPipelineCard_ShowsOnlyOnTheSessionTheRecordNames(t *testing.T) {
	for _, state := range []string{flowpipe.StateSubmitted, flowpipe.StateDrafted, flowpipe.StateEnded} {
		f := gateFixture(t, state)
		fs := f.m.flows[f.id]
		require.NotEmpty(t, fs.sums)
		require.NotNil(t, fs.cardOf(f.id, fs.sums[0]), state)
		assert.Nil(t, fs.cardOf(f.id+1, fs.sums[0]), "%s: another session shows no card of the record", state)
	}
}

func TestDone_DismissesTheEndedRecordAndItsCardGoes(t *testing.T) {
	f := gateFixture(t, flowpipe.StateEnded)
	before := f.load(t)
	fs := f.m.flows[f.id]
	require.NotEmpty(t, fs.sums)
	card := fs.cardOf(f.id, fs.sums[0])
	require.NotNil(t, card)
	require.Equal(t, FlowCardPipelineEnded, card.Kind)

	f.m.AnswerFlow(f.id, "p", "ended:p", "done", 4)
	out := f.m.Drain()
	require.NoError(t, replyFor(t, out.Events, 4).Err, "the Reply comes at once")
	assert.False(t, f.m.pipelineActing(f.id, "p"), "done takes no mark")
	for _, j := range out.Jobs {
		f.m.Deliver(j())
	}
	f.pump(t)

	want := *before
	want.Dismissed = true
	assert.Equal(t, &want, f.load(t), "only Dismissed changed")
	fs = f.m.flows[f.id]
	require.NotEmpty(t, fs.sums)
	assert.Nil(t, fs.cardOf(f.id, fs.sums[0]), "the card goes with the next look")

	hourAgo := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(f.path(), hourAgo, hourAgo))
	f.m.AnswerFlow(f.id, "p", "ended:p", "done", 5)
	events := f.pump(t)
	require.NoError(t, replyFor(t, events, 5).Err)
	st, err := os.Stat(f.path())
	require.NoError(t, err)
	assert.True(t, st.ModTime().Before(hourAgo.Add(time.Minute)), "a second done writes nothing")
}

func TestDone_OnARecordThatIsNotEndedChangesNothing(t *testing.T) {
	f := gateFixture(t, flowpipe.StateDrafted)
	saved := f.file(t)
	f.m.AnswerFlow(f.id, "p", "ended:p", "done", 5)
	err := replyErr(t, f.pump(t), 5)
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "p's gate is gate:p:drafted, not ended:p; nothing was done")
	assert.Equal(t, saved, f.file(t))
}
