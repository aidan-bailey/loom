package flowcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// within fails the test when f has not returned in ten seconds: a track
// waiting on a job nobody ends hangs the engine, which has no timeout of its
// own, and a hung test names nothing.
func within(t *testing.T, f func()) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		f()
	}()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the engine did not return in 10s")
	}
}

func newCommon() *Common {
	return &Common{Schema: 1, ID: "r", Status: Running, Plan: "p.md", Spec: "s.md", Base: "h0"}
}

// harness is an engine's inputs: a state, a fake and the hooks a test plugs
// in before it runs. saves counts Save, which only the engine's lock holder
// calls.
type harness struct {
	st    *Common
	fx    *fakeFX
	hooks Hooks
	saves int
}

func newHarness() *harness {
	h := &harness{st: newCommon(), fx: newFake()}
	h.hooks.Save = func() error { h.saves++; return nil }
	return h
}

// engine is a fresh engine over the harness's state, as a restart makes one.
func (h *harness) engine() *Engine { return New(h.st, h.fx, h.hooks) }

// run is Run on a fresh engine, once every goroutine it started has ended.
func (h *harness) run(t *testing.T, main func(tr *Track) error) error {
	t.Helper()
	e := h.engine()
	var err error
	within(t, func() {
		err = e.Run(main)
		e.Drain()
	})
	return err
}

// agent runs one agent step on tr and records its report in *got.
func agent(tr *Track, name string, got *Report) error {
	r, err := tr.Agent(name, "dev", "high", "brief", Scope{})
	if got != nil {
		*got = r
	}
	return err
}

func TestRun_ReturnsTheFirstOutcome(t *testing.T) {
	boom := errors.New("boom")
	for name, want := range map[string]error{"the main track ended": nil, "it parked": ErrParked, "the manager stopped it": ErrStopped, "it failed": boom} {
		t.Run(name, func(t *testing.T) {
			h := newHarness()
			err := h.run(t, func(*Track) error { return want })
			if want == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, want)
		})
	}
}

func TestRun_StartsTheMainTrackAtTheBaseInTheSessionsWorktree(t *testing.T) {
	h := newHarness()
	var head, dir string
	require.NoError(t, h.run(t, func(tr *Track) error { head, dir = tr.Head, tr.Dir; return nil }))
	assert.Equal(t, "h0", head)
	assert.Equal(t, "", dir)
}

func TestAgent_IsMemoizedAndReplays(t *testing.T) {
	h := newHarness()
	var got Report
	require.NoError(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a1", &got) }))
	assert.Equal(t, "DONE", got.Status)
	assert.Equal(t, []string{"r-a1"}, h.fx.agentsRun())
	assert.Equal(t, []string{"r-a1"}, h.st.Agents, "the run is listed before it starts, so a cancel and the board see it")
	require.NoError(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a1", &got) }), "a restart over the same state")
	assert.Equal(t, []string{"r-a1"}, h.fx.agentsRun(), "a memoized step is not dispatched again")
	assert.Equal(t, []string{"r-a1"}, h.st.Agents)
}

func TestAgent_ChecksTheTreeOnlyBeforeAFreshDispatch(t *testing.T) {
	h := newHarness()
	var checked []string
	h.hooks.CheckTree = func(tr *Track, name string) error { checked = append(checked, name); return nil }
	h.fx.started["r-b"] = true // followed after a restart: its own commits moved HEAD
	require.NoError(t, h.run(t, func(tr *Track) error {
		if err := agent(tr, "r-a", nil); err != nil {
			return err
		}
		return agent(tr, "r-b", nil)
	}))
	assert.Equal(t, []string{"r-a"}, checked, "a fresh dispatch is checked, a followed one is not")
	assert.Equal(t, []string{"r-a", "r-b"}, h.fx.agentsRun())

	h2 := newHarness()
	h2.hooks.CheckTree = func(*Track, string) error { return ErrParked }
	assert.ErrorIs(t, h2.run(t, func(tr *Track) error { return agent(tr, "r-a", nil) }), ErrParked)
	assert.Empty(t, h2.fx.agentsRun(), "a failed tree check dispatches nothing")
}

func TestAgent_RetakesTheHeadTheTreeCheckTook(t *testing.T) {
	h := newHarness()
	h.st.Memo = map[string]json.RawMessage{
		"head:tree:r-a":  json.RawMessage(`"h5"`),
		"head:adopt:r-b": json.RawMessage(`"abcdef0123456789"`),
	}
	var heads []string
	require.NoError(t, h.run(t, func(tr *Track) error {
		for _, name := range []string{"r-a", "r-b", "r-c"} {
			if err := agent(tr, name, nil); err != nil {
				return err
			}
			heads = append(heads, tr.Head)
		}
		return nil
	}))
	assert.Equal(t, []string{"h5", "abcdef0123456789", "abcdef0123456789"}, heads, "r-c's check took nothing, so the head stays")
	assert.Equal(t, []string{"took the spec and plan commits up to abcdef012 before r-b"}, h.st.Notes)
}

func TestAgent_RunsAndReadsHeadInTheTracksDir(t *testing.T) {
	h := newHarness()
	h.fx.head = "h9"
	require.NoError(t, h.run(t, func(tr *Track) error {
		lane := tr.NewTrack("/lanes/a", "h3")
		if err := agent(lane, "r-a", nil); err != nil {
			return err
		}
		if _, err := lane.HeadAt("k"); err != nil {
			return err
		}
		assert.Equal(t, "h9", lane.Head)
		assert.Equal(t, "h0", tr.Head, "the main track's head is its own")
		return nil
	}))
	assert.Equal(t, "/lanes/a", h.fx.ranIn["r-a"])
	assert.Equal(t, "/lanes/a", h.fx.headDir)
}

func TestHeadAt_MemoizesTheHead(t *testing.T) {
	h := newHarness()
	h.fx.head = "h1"
	var first, second string
	require.NoError(t, h.run(t, func(tr *Track) error {
		var err error
		if first, err = tr.HeadAt("k"); err != nil {
			return err
		}
		h.fx.head = "h2"
		second, err = tr.HeadAt("k")
		return err
	}))
	assert.Equal(t, "h1", first)
	assert.Equal(t, "h1", second, "the head under a key is read once")
}

func TestRemember_SavesAndRecallReadsItBack(t *testing.T) {
	h := newHarness()
	type result struct{ N int }
	var got result
	var ok, missing bool
	require.NoError(t, h.run(t, func(tr *Track) error {
		before := h.saves
		if err := tr.Remember("k", result{N: 4}); err != nil {
			return err
		}
		assert.Equal(t, before+1, h.saves, "a memo is saved with the state")
		ok = tr.Recall("k", &got)
		missing = tr.Recall("none", &got)
		return nil
	}))
	assert.True(t, ok)
	assert.Equal(t, result{N: 4}, got)
	assert.False(t, missing)
}

func TestNext_NamesAttemptsByPrefix(t *testing.T) {
	h := newHarness()
	var names []string
	require.NoError(t, h.run(t, func(tr *Track) error {
		names = []string{tr.Next("s1-dev"), tr.Next("s1-dev"), tr.Next("s2-dev")}
		return nil
	}))
	assert.Equal(t, []string{"r-s1-dev1", "r-s1-dev2", "r-s2-dev1"}, names)
}

func TestAsk_ParksCountsAndAsksTheJudge(t *testing.T) {
	q := Question{Key: "k1", Kind: KindBlocked, Text: "which?"}
	t.Run("parks on the owner with the story, the head and what the judge filled in", func(t *testing.T) {
		h := newHarness()
		var counted []bool
		h.hooks.Asked = func(tr *Track, q *Question, c bool) { q.Story = tr.Cur; counted = append(counted, c) }
		h.hooks.QuestionAt = func(*Track) string { return "main-head" }
		h.hooks.Judge = func(tr *Track, q *Question) (string, error) {
			q.Ask, q.Recommend = "ask it", "retry"
			return "", nil
		}
		err := h.run(t, func(tr *Track) error {
			tr.Cur = "3"
			_, err := tr.Ask(q)
			return err
		})
		assert.ErrorIs(t, err, ErrParked)
		assert.Equal(t, Parked, h.st.Status)
		require.NotNil(t, h.st.Question)
		assert.Equal(t, Question{Key: "k1", Kind: KindBlocked, Text: "which?", Story: "3", At: "main-head", Ask: "ask it", Recommend: "retry"}, *h.st.Question)
		assert.Equal(t, []bool{true}, counted)
		assert.Positive(t, h.saves, "a parked question is saved")
	})
	t.Run("a nested question is not counted", func(t *testing.T) {
		h := newHarness()
		var counted []bool
		h.hooks.Asked = func(tr *Track, q *Question, c bool) { counted = append(counted, c) }
		assert.ErrorIs(t, h.run(t, func(tr *Track) error { _, err := tr.AskNested(q); return err }), ErrParked)
		assert.Equal(t, []bool{false}, counted)
	})
	t.Run("a judge's answer is the answer and parks nothing", func(t *testing.T) {
		h := newHarness()
		replays := 0
		h.hooks.Judge = func(*Track, *Question) (string, error) { return "blue", nil }
		h.hooks.Replayed = func(*Track, Question, string) error { replays++; return nil }
		var got string
		require.NoError(t, h.run(t, func(tr *Track) error {
			var err error
			got, err = tr.Ask(q)
			return err
		}))
		assert.Equal(t, "blue", got)
		assert.Nil(t, h.st.Question)
		assert.Equal(t, Running, h.st.Status)
		assert.Zero(t, replays, "the judge's own answer is not a replay")
	})
	t.Run("an answered question replays: the judge is not asked again, the host is told", func(t *testing.T) {
		h := newHarness()
		judged, replays := 0, 0
		var replayedKey, replayedAnswer string
		h.hooks.Judge = func(*Track, *Question) (string, error) { judged++; return "", nil }
		h.hooks.Replayed = func(tr *Track, q Question, a string) error {
			replays++
			replayedKey, replayedAnswer = q.Key, a
			return nil
		}
		ask := func(tr *Track) error { _, err := tr.Ask(q); return err }
		assert.ErrorIs(t, h.run(t, ask), ErrParked)
		require.NoError(t, h.st.Answer("blue", "m", FromOwner, ""))
		var got string
		require.NoError(t, h.run(t, func(tr *Track) error {
			var err error
			got, err = tr.Ask(q)
			return err
		}))
		assert.Equal(t, "blue", got)
		assert.Equal(t, 1, judged, "only the first pass asked the judge")
		assert.Equal(t, 1, replays)
		assert.Equal(t, "k1", replayedKey)
		assert.Equal(t, "blue", replayedAnswer)
	})
	t.Run("a judge that fails is the run's failure", func(t *testing.T) {
		h := newHarness()
		boom := errors.New("boom")
		h.hooks.Judge = func(*Track, *Question) (string, error) { return "", boom }
		assert.ErrorIs(t, h.run(t, func(tr *Track) error { _, err := tr.Ask(q); return err }), boom)
		assert.Nil(t, h.st.Question, "nothing parks on a failed judge")
	})
}

func TestPolicy_RecordsTheWordAsTheManagers(t *testing.T) {
	h := newHarness()
	var counted []bool
	h.hooks.Asked = func(tr *Track, q *Question, c bool) { q.Story = "2"; counted = append(counted, c) }
	q := Question{Key: "limit:r-a:1", Kind: KindUsageLimit, Text: "stopped"}
	var first, second string
	require.NoError(t, h.run(t, func(tr *Track) error {
		var err error
		if first, err = tr.Policy(q, WordWait); err != nil {
			return err
		}
		second, err = tr.Policy(q, WordWait)
		return err
	}))
	assert.Equal(t, WordWait, first)
	assert.Equal(t, WordWait, second)
	require.Len(t, h.st.Answers, 1, "the second call reads the recorded answer")
	assert.Equal(t, FromManager, h.st.Answers[0].From)
	assert.Equal(t, "2", h.st.Answers[0].Story)
	assert.Equal(t, Running, h.st.Status, "a policy answer parks nothing")
	assert.Nil(t, h.st.Question)
	assert.Equal(t, []bool{false, false}, counted, "a policy answer is not an escalation")
	assert.Empty(t, h.st.Managers, "the engine is no session")
}

func TestWait_LetsGoOfTheLockWhileItWaits(t *testing.T) {
	h := newHarness()
	ran := make(chan struct{})
	err := h.run(t, func(tr *Track) error {
		tr.Go(func() error { close(ran); return nil })
		return tr.Wait(func() error { <-ran; return nil })
	})
	assert.NoError(t, err, "Go's function needs the lock, which Wait gives up while it waits")
}

func TestWait_SteppedFollowsOnlyAStepThatEndedWell(t *testing.T) {
	h := newHarness()
	steps := 0
	h.hooks.Stepped = func() { steps++ }
	boom := errors.New("boom")
	var first, second error
	require.NoError(t, h.run(t, func(tr *Track) error {
		first = tr.Wait(func() error { return nil })
		second = tr.Wait(func() error { return boom })
		return nil
	}))
	assert.NoError(t, first)
	assert.ErrorIs(t, second, boom)
	assert.Equal(t, 1, steps)
}

func TestGo_AFailureClosesTheRunAtOnce(t *testing.T) {
	h := newHarness()
	boom := errors.New("boom")
	gate := make(chan struct{})
	var waited error
	e := h.engine()
	var err error
	within(t, func() {
		err = e.Run(func(tr *Track) error {
			tr.Go(func() error { return boom })
			waited = tr.Wait(func() error { <-gate; return nil })
			return waited
		})
	})
	assert.ErrorIs(t, err, boom, "Run returns at the first outcome, while the main track still waits")
	close(gate)
	within(t, e.Drain)
	assert.ErrorIs(t, waited, ErrClosed, "the waiting track finds the run closed")
}

func TestGo_AClosedRunStartsNothing(t *testing.T) {
	h := newHarness()
	boom := errors.New("boom")
	started := false
	err := h.run(t, func(tr *Track) error {
		tr.Finish(boom)
		tr.Go(func() error { started = true; return nil })
		return nil
	})
	assert.ErrorIs(t, err, boom)
	assert.False(t, started)
}

func TestOutlast_ResumesPastAnAPIErrorAndGivesUpAfterTheRetries(t *testing.T) {
	apiErr := Report{Status: AgentAPIError, Why: "overloaded"}
	t.Run("one error is resumed, with a note", func(t *testing.T) {
		h := newHarness()
		h.fx.reports["r-a"] = apiErr
		var got Report
		require.NoError(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a", &got) }))
		assert.Equal(t, "DONE", got.Status)
		assert.Equal(t, []string{"r-a: The API failed and stopped you (retry 1): overloaded. Continue from where you stopped."}, h.fx.resumedWith())
		assert.Equal(t, []string{"r-a: the API failed, resuming it (retry 1 of 2): overloaded"}, h.st.Notes)
	})
	t.Run("past APIRetries the report goes back as it ended", func(t *testing.T) {
		h := newHarness()
		h.fx.reports["r-a"] = apiErr
		h.fx.resumes["r-a"] = []Report{apiErr, apiErr, apiErr}
		var got Report
		require.NoError(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a", &got) }))
		assert.Equal(t, AgentAPIError, got.Status)
		assert.Len(t, h.fx.resumedWith(), APIRetries)
	})
}

func TestOutlast_UsageLimits(t *testing.T) {
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	limit := func(resets time.Time) Report {
		return Report{Status: AgentUsageLimit, Limit: &Limit{Window: "five_hour", Resets: resets, At: at}}
	}
	resumeText := "r-a: The usage limit that stopped you has reset (retry 1). Continue from where you stopped."
	t.Run("a reset within LimitWaitWithin is waited out with a note", func(t *testing.T) {
		h := newHarness()
		h.fx.reports["r-a"] = limit(at.Add(time.Hour))
		var got Report
		require.NoError(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a", &got) }))
		assert.Equal(t, "DONE", got.Status)
		assert.Equal(t, []string{resumeText}, h.fx.resumedWith())
		require.Len(t, h.st.Notes, 1)
		assert.Contains(t, h.st.Notes[0], "r-a: usage limit (")
		assert.Empty(t, h.st.Answers, "no question is asked")
	})
	t.Run("a known reset further off is answered wait by policy, recorded as the manager's", func(t *testing.T) {
		h := newHarness()
		h.fx.reports["r-a"] = limit(at.Add(7 * time.Hour))
		var got Report
		require.NoError(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a", &got) }))
		assert.Equal(t, "DONE", got.Status)
		require.Len(t, h.st.Answers, 1)
		assert.Equal(t, "limit:r-a:1", h.st.Answers[0].Key)
		assert.Equal(t, KindUsageLimit, h.st.Answers[0].Kind)
		assert.Equal(t, FromManager, h.st.Answers[0].From)
		assert.Equal(t, WordWait, h.st.Answers[0].Answer)
		assert.Equal(t, []string{resumeText}, h.fx.resumedWith())
	})
	t.Run("an unknown reset parks for the owner", func(t *testing.T) {
		h := newHarness()
		h.fx.reports["r-a"] = limit(time.Time{})
		assert.ErrorIs(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a", nil) }), ErrParked)
		require.NotNil(t, h.st.Question)
		assert.Equal(t, KindUsageLimit, h.st.Question.Kind)
		assert.Equal(t, "limit:r-a:1", h.st.Question.Key)
		assert.Empty(t, h.fx.resumedWith(), "nothing is resumed before the answer")
	})
	t.Run("a stop answer ends the run", func(t *testing.T) {
		h := newHarness()
		h.fx.reports["r-a"] = limit(time.Time{})
		h.hooks.Judge = func(*Track, *Question) (string, error) { return WordStop, nil }
		assert.ErrorIs(t, h.run(t, func(tr *Track) error { return agent(tr, "r-a", nil) }), ErrStopped)
	})
}

func TestSettle_AnswersEachQuestionAndResumes(t *testing.T) {
	h := newHarness()
	h.fx.reports["r-a"] = Report{Status: "NEEDS_CONTEXT", Question: "Which table?", Path: "/agents/r-a/report.md"}
	var asked []Question
	h.hooks.Judge = func(tr *Track, q *Question) (string, error) { asked = append(asked, *q); return "the users table", nil }
	var got Report
	require.NoError(t, h.run(t, func(tr *Track) error {
		r, err := tr.Agent("r-a", "dev", "", "b", Scope{})
		if err != nil {
			return err
		}
		got, err = tr.Settle("r-a", r)
		return err
	}))
	assert.Equal(t, "DONE", got.Status)
	require.Len(t, asked, 1)
	assert.Equal(t, "ctx:r-a:1", asked[0].Key)
	assert.Equal(t, KindNeedsContext, asked[0].Kind)
	assert.Equal(t, "Which table?", asked[0].Text)
	assert.Equal(t, []string{"/agents/r-a/report.md"}, asked[0].Paths)
	assert.Equal(t, []string{"r-a: the users table"}, h.fx.resumedWith())
}

func TestFailed_ReadsTheDecision(t *testing.T) {
	for _, c := range []struct {
		answer, want string
		err          error
	}{
		{WordRetry, "", nil},
		{WordStop, "", ErrStopped},
		{"use the other table", "use the other table", nil},
	} {
		t.Run(c.answer, func(t *testing.T) {
			h := newHarness()
			var asked Question
			h.hooks.Judge = func(tr *Track, q *Question) (string, error) { asked = *q; return c.answer, nil }
			var got string
			err := h.run(t, func(tr *Track) error {
				var err error
				got, err = tr.Failed("r-a", Report{Status: "failed", Why: "the job died", Path: "/agents/r-a/report.md"})
				return err
			})
			assert.Equal(t, Question{Key: "failed:r-a", Kind: KindAgentFailed, Text: "r-a ended without a usable report: the job died", Paths: []string{"/agents/r-a/report.md"}}, asked)
			if c.err != nil {
				assert.ErrorIs(t, err, c.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
	t.Run("a report with no why says what it reported", func(t *testing.T) {
		h := newHarness()
		var asked Question
		h.hooks.Judge = func(tr *Track, q *Question) (string, error) { asked = *q; return WordRetry, nil }
		require.NoError(t, h.run(t, func(tr *Track) error { _, err := tr.Failed("r-a", Report{Status: "TURN_CAP"}); return err }))
		assert.Equal(t, "r-a ended without a usable report: it reported TURN_CAP", asked.Text)
		assert.Empty(t, asked.Paths)
	})
}

func TestStoryPrefix(t *testing.T) {
	for id, want := range map[string]string{"3": "s3", "2b": "s2b", "1.2": "s1.2", "a/b c": "sa-b-c", "": "s"} {
		assert.Equal(t, want, StoryPrefix(id), "%q", id)
	}
}

func TestReport_Done(t *testing.T) {
	assert.True(t, Report{Status: "DONE"}.Done())
	assert.True(t, Report{Status: "DONE_WITH_CONCERNS"}.Done())
	for _, s := range []string{"NEEDS_CONTEXT", "BLOCKED", "TURN_CAP", "USAGE_LIMIT", "failed", "cancelled", ""} {
		assert.False(t, Report{Status: s}.Done(), s)
	}
}

func TestEach_RunsEveryForkAtOnce(t *testing.T) {
	h := newHarness()
	h.fx.entered, h.fx.release = make(chan string, 3), make(chan struct{})
	go func() { // every fork is inside Agent before any is let go
		for i := 0; i < 3; i++ {
			<-h.fx.entered
		}
		close(h.fx.release)
	}()
	counter := 0
	require.NoError(t, h.run(t, func(tr *Track) error {
		return tr.Each(3, func(i int, f *Track) error {
			counter++ // engine code under the lock: a fork outside it is a race
			return agent(f, fmt.Sprintf("r-a%d", i), nil)
		})
	}))
	ran := h.fx.agentsRun()
	sort.Strings(ran)
	assert.Equal(t, []string{"r-a0", "r-a1", "r-a2"}, ran)
	assert.Equal(t, 3, counter)
}

func TestEach_ReturnsTheFirstErrorInIndexOrder(t *testing.T) {
	errB, errC := errors.New("b"), errors.New("c")
	h := newHarness()
	two := make(chan struct{})
	var got error
	require.NoError(t, h.run(t, func(tr *Track) error {
		got = tr.Each(3, func(i int, f *Track) error {
			switch i {
			case 2:
				defer close(two)
				return errC
			case 1:
				if err := f.Wait(func() error { <-two; return nil }); err != nil { // fork 1 ends after fork 2
					return err
				}
				return errB
			}
			return nil
		})
		return nil
	}))
	assert.Equal(t, errB, got, "the lowest index's error, not the first to end")

	called := false
	require.NoError(t, newHarness().run(t, func(tr *Track) error {
		got = tr.Each(0, func(int, *Track) error { called = true; return nil })
		return nil
	}))
	assert.NoError(t, got)
	assert.False(t, called, "no forks, no calls")
}

func TestEach_AppendsNotesInIndexOrder(t *testing.T) {
	forks := func(tr *Track) error {
		done := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
		return tr.Each(3, func(i int, f *Track) error {
			if i < 2 { // fork i ends after fork i+1
				if err := f.Wait(func() error { <-done[i+1]; return nil }); err != nil {
					return err
				}
			}
			f.Note(fmt.Sprintf("note %d", i))
			close(done[i])
			return nil
		})
	}
	t.Run("into the run's notes", func(t *testing.T) {
		h := newHarness()
		require.NoError(t, h.run(t, forks))
		assert.Equal(t, []string{"note 0", "note 1", "note 2"}, h.st.Notes, "the order of the forks, not of their ends")
	})
	t.Run("through the host's hook, on the calling track", func(t *testing.T) {
		h := newHarness()
		var got []string
		var main *Track
		h.hooks.Note = func(tr *Track, line string) { got = append(got, line); assert.Same(t, main, tr) }
		require.NoError(t, h.run(t, func(tr *Track) error { main = tr; return forks(tr) }))
		assert.Equal(t, []string{"note 0", "note 1", "note 2"}, got)
		assert.Empty(t, h.st.Notes)
	})
}

func TestEach_OnlyTheFirstForkedQuestionParks(t *testing.T) {
	t.Run("a lone fork's question parks the run", func(t *testing.T) {
		h := newHarness()
		var got error
		_ = h.run(t, func(tr *Track) error {
			got = tr.Each(1, func(i int, f *Track) error {
				_, err := f.Ask(Question{Key: "k0", Kind: KindBlocked, Text: "x"})
				return err
			})
			return got
		})
		assert.ErrorIs(t, got, ErrParked)
		require.NotNil(t, h.st.Question)
		assert.Equal(t, "k0", h.st.Question.Key)
		assert.Equal(t, Parked, h.st.Status)
	})
	t.Run("a second fork's question leaves the first's", func(t *testing.T) {
		h := newHarness()
		asked0 := make(chan struct{})
		var got error
		_ = h.run(t, func(tr *Track) error {
			got = tr.Each(2, func(i int, f *Track) error {
				if i == 0 {
					defer close(asked0)
					_, err := f.Ask(Question{Key: "k0", Kind: KindBlocked, Text: "x"})
					return err
				}
				if err := f.Wait(func() error { <-asked0; return nil }); err != nil {
					return err
				}
				_, err := f.Ask(Question{Key: "k1", Kind: KindBlocked, Text: "y"})
				return err
			})
			return got
		})
		assert.ErrorIs(t, got, ErrParked)
		require.NotNil(t, h.st.Question)
		assert.Equal(t, "k0", h.st.Question.Key, "the card the owner sees is the first fork's")
	})
	t.Run("a policy answer on another fork leaves the open question and the park", func(t *testing.T) {
		h := newHarness()
		at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
		h.fx.reports["r-b"] = Report{Status: AgentUsageLimit, Limit: &Limit{Window: "five_hour", Resets: at.Add(7 * time.Hour), At: at}}
		asked0 := make(chan struct{})
		var got error
		var report Report
		_ = h.run(t, func(tr *Track) error {
			got = tr.Each(2, func(i int, f *Track) error {
				if i == 0 {
					defer close(asked0)
					_, err := f.Ask(Question{Key: "k0", Kind: KindBlocked, Text: "x"})
					return err
				}
				if err := f.Wait(func() error { <-asked0; return nil }); err != nil {
					return err
				}
				return agent(f, "r-b", &report) // a known reset past LimitWaitWithin: waited out by policy
			})
			return got
		})
		assert.ErrorIs(t, got, ErrParked)
		assert.Equal(t, "DONE", report.Status, "the policy answer let fork 1 go on")
		require.NotNil(t, h.st.Question, "the policy answer must not clear the open question")
		assert.Equal(t, "k0", h.st.Question.Key)
		assert.Equal(t, Parked, h.st.Status, "the run stays parked for the owner")
		require.Len(t, h.st.Answers, 1)
		assert.Equal(t, "limit:r-b:1", h.st.Answers[0].Key)
		assert.Equal(t, FromManager, h.st.Answers[0].From)
		assert.Contains(t, h.st.Memo, "q:limit:r-b:1", "the policy answer is memoized, so a replay reads it")
		assert.NotContains(t, h.st.Memo, "q:k0")
	})
}

func TestEach_AForkedAskNeverReachesTheJudge(t *testing.T) {
	h := newHarness()
	h.st.Memo = map[string]json.RawMessage{"q:mr": json.RawMessage(`"red"`), "q:fr": json.RawMessage(`"blue"`)}
	judged, replays := 0, 0
	h.hooks.Judge = func(*Track, *Question) (string, error) { judged++; return "x", nil }
	h.hooks.Replayed = func(*Track, Question, string) error { replays++; return nil }
	var main1, main2, memoed string
	var forked error
	require.NoError(t, h.run(t, func(tr *Track) error {
		var err error
		if main1, err = tr.Ask(Question{Key: "m1", Kind: KindBlocked}); err != nil {
			return err
		}
		if main2, err = tr.Ask(Question{Key: "mr", Kind: KindBlocked}); err != nil {
			return err
		}
		forked = tr.Each(2, func(i int, f *Track) error {
			if i == 0 {
				var err error
				memoed, err = f.Ask(Question{Key: "fr", Kind: KindBlocked})
				return err
			}
			_, err := f.Ask(Question{Key: "f1", Kind: KindBlocked})
			return err
		})
		return nil
	}))
	assert.Equal(t, "x", main1, "the main track's question is judged")
	assert.Equal(t, "red", main2)
	assert.Equal(t, "blue", memoed, "a forked track reads a memoized answer")
	assert.ErrorIs(t, forked, ErrParked, "a forked question the memo lacks parks for the owner, whatever the judge would say")
	assert.Equal(t, 1, judged, "only the main track's question reached the judge")
	assert.Equal(t, 1, replays, "only the main track's replay reached the host")
}

func TestEach_AClosedRunIsErrClosed(t *testing.T) {
	boom := errors.New("boom")
	t.Run("closed before the forks start", func(t *testing.T) {
		h := newHarness()
		called := false
		var got error
		err := h.run(t, func(tr *Track) error {
			tr.Finish(boom)
			got = tr.Each(2, func(int, *Track) error { called = true; return nil })
			return nil
		})
		assert.ErrorIs(t, err, boom)
		assert.ErrorIs(t, got, ErrClosed)
		assert.False(t, called)
	})
	t.Run("closed while they run", func(t *testing.T) {
		h := newHarness()
		var got error
		err := h.run(t, func(tr *Track) error {
			got = tr.Each(1, func(i int, f *Track) error { f.Finish(boom); return nil })
			return nil
		})
		assert.ErrorIs(t, err, boom)
		assert.ErrorIs(t, got, ErrClosed, "the caller finds the run closed, not the fork's nil")
	})
}

func TestEach_AForkStartsWhereItsParentIs(t *testing.T) {
	h := newHarness()
	h.fx.head = "h9"
	require.NoError(t, h.run(t, func(tr *Track) error {
		tr.Cur = "3"
		parent := tr.NewTrack("/lanes/a", "h3")
		parent.Cur = "4"
		assert.False(t, parent.Forked())
		return parent.Each(1, func(i int, f *Track) error {
			assert.True(t, f.Forked())
			assert.Equal(t, "/lanes/a", f.Dir)
			assert.Equal(t, "h3", f.Head)
			assert.Equal(t, "4", f.Cur)
			if _, err := f.HeadAt("k"); err != nil {
				return err
			}
			assert.Equal(t, "h9", f.Head)
			assert.Equal(t, "h3", parent.Head, "a fork's head is its own")
			return nil
		})
	}))
}

func TestShort_IsNineCharactersAtMost(t *testing.T) {
	assert.Equal(t, "0123456789"[:9], Short("0123456789"))
	assert.Equal(t, "abc", Short("abc"))
}

func TestClosed_IsClosedOnceTheRunHas(t *testing.T) {
	h := newHarness()
	e := h.engine()
	var open bool
	within(t, func() {
		require.NoError(t, e.Run(func(*Track) error {
			select {
			case <-e.Closed():
			default:
				open = true
			}
			return nil
		}))
		e.Drain()
	})
	assert.True(t, open, "open while the main track runs")
	select {
	case <-e.Closed():
	default:
		t.Fatal("not closed once the run ended")
	}
}
