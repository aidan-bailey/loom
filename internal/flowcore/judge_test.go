package flowcore

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errCrash = errors.New("crash")

// says is a manager report of lines, ending as the manager's does.
func says(lines ...string) Report {
	return Report{Status: "DONE", Text: strings.Join(lines, "\n") + "\nSTATUS: DONE"}
}

// kq is the question most of the judge's tests ask.
func kq() Question { return Question{Key: "k", Kind: KindNeedsContext, Text: "Which colour?"} }

// judgeHarness is a harness whose engine has a Judge, the way a host builds
// one: a plan p.md, a spec s.md, the tags SETTLED: and CLOSE:, and a Check, a
// Land and a Drop that record their calls. Save keeps the state as a crashed
// engine would find it: disk is the last save that succeeded, and the save
// numbered failAt fails.
type judgeHarness struct {
	*harness
	j        *Judge
	failAt   int      // the save that fails, as a crash; 0 for none
	disk     []byte   // the state as the last good save wrote it
	checked  []string // the question key of each Check call
	problems []string // Check's problem for each call, in order; "" once they run out
	before   []string // the step names Before was called with
	dropped  [][2]string
}

func newJudged() *judgeHarness {
	d := &judgeHarness{harness: newHarness()}
	d.hooks.Save = func() error {
		d.saves++
		if d.failAt != 0 && d.saves == d.failAt {
			return errCrash
		}
		b, err := json.Marshal(d.st)
		d.disk = b
		return err
	}
	d.j = &Judge{
		Plan: "p.md", Spec: "s.md", Tags: []string{"SETTLED:", "CLOSE:"},
		Brief: func(q Question, answers string, earlier string) string {
			return "Question key: " + q.Key + "\nAnswers: " + answers + "\nEarlier: " + earlier
		},
		Before: func(t *Track, name string) error {
			d.before = append(d.before, name)
			return nil
		},
		Check: func(t *Track, q Question, v Verdict) (string, []string, error) {
			d.checked = append(d.checked, q.Key)
			if len(d.problems) == 0 {
				return "", nil, nil
			}
			p := d.problems[0]
			d.problems = d.problems[1:]
			return p, nil, nil
		},
		Land: func(t *Track, q Question) (string, error) {
			return d.j.Commit(t, q.Key, "plan", "p.md", "docs(flow): edit the plan for "+q.Key)
		},
		Drop: func(first string, last string) (string, error) {
			d.dropped = append(d.dropped, [2]string{first, last})
			return "/drops/" + last, nil
		},
	}
	d.hooks.Judge, d.hooks.Replayed = d.j.Ask, d.j.Replayed
	return d
}

// restart is a new engine over the state the last good save wrote.
func (d *judgeHarness) restart(t *testing.T) {
	t.Helper()
	d.failAt = 0
	d.st = newCommon()
	if d.disk != nil {
		d.st = &Common{}
		require.NoError(t, json.Unmarshal(d.disk, d.st))
	}
}

// ask is Ask of q on the main track: its answer, or the error that parked or
// stopped the run.
func (d *judgeHarness) ask(t *testing.T, q Question) (string, error) {
	t.Helper()
	var got string
	err := d.run(t, func(tr *Track) (err error) { got, err = tr.Ask(q); return err })
	return got, err
}

// judge is Judge.Ask of q on the main track, without the track's own
// parking: the answer, or "" with q's wording for the owner.
func (d *judgeHarness) judge(t *testing.T, q *Question) (string, error) {
	t.Helper()
	var got string
	err := d.run(t, func(tr *Track) (err error) { got, err = d.j.Ask(tr, q); return err })
	return got, err
}

func TestMgrStep(t *testing.T) {
	assert.Equal(t, "r-mgr-8254c329-1", MgrStep("r", "", "k", 1), "outside a story the scope is empty")
	assert.Equal(t, "r-s3-mgr-8254c329-2", MgrStep("r", "s3-", "k", 2), "a story's scope, with its dash")
	assert.Equal(t, "r-final-mgr-95de0dd5-1", MgrStep("r", "final-", "ctx:1", 1))
	assert.Equal(t, MgrStep("r", "", "k", 1), MgrStep("r", "", "k", 1), "a pure function of its inputs")
	assert.NotEqual(t, MgrStep("r", "", "k", 1), MgrStep("r", "", "j", 1))
	assert.NotEqual(t, MgrStep("r", "", "k", 1), MgrStep("r", "", "k", 2))
}

func TestJudge_CommitAsksCommitFailedWhenAHookRefuses(t *testing.T) {
	commit := func(t *testing.T, d *judgeHarness, head *string) error {
		return d.run(t, func(tr *Track) (err error) {
			*head, err = d.j.Commit(tr, "k", "plan", "p.md", "docs(flow): x")
			return err
		})
	}
	t.Run("retry commits again", func(t *testing.T) {
		d := newJudged()
		d.fx.touch("p.md")
		d.fx.refuse = 1
		var head string
		require.ErrorIs(t, commit(t, d, &head), ErrParked)
		require.NotNil(t, d.st.Question)
		assert.Equal(t, "commit:plan:k:1", d.st.Question.Key)
		assert.Equal(t, KindCommitFailed, d.st.Question.Kind)
		assert.Contains(t, d.st.Question.Text, "hook: no")
		require.NoError(t, d.st.Answer("retry", "", FromOwner, ""))
		require.NoError(t, commit(t, d, &head))
		assert.Equal(t, "c1", head)
		assert.Equal(t, []string{"p.md: docs(flow): x"}, d.fx.committed, "committed once, after the retry")
	})
	t.Run("stop stops the run", func(t *testing.T) {
		d := newJudged()
		d.fx.touch("p.md")
		d.fx.refuse = 1
		var head string
		require.ErrorIs(t, commit(t, d, &head), ErrParked)
		require.NoError(t, d.st.Answer("stop", "", FromOwner, ""))
		assert.ErrorIs(t, commit(t, d, &head), ErrStopped)
		assert.Empty(t, d.fx.committed)
	})
	t.Run("a second refusal is a question of its own", func(t *testing.T) {
		d := newJudged()
		d.fx.touch("p.md")
		d.fx.refuse = 2
		var head string
		require.ErrorIs(t, commit(t, d, &head), ErrParked)
		require.NoError(t, d.st.Answer("retry", "", FromOwner, ""))
		require.ErrorIs(t, commit(t, d, &head), ErrParked)
		assert.Equal(t, "commit:plan:k:2", d.st.Question.Key, "the memoized retry does not answer the next refusal")
	})
	t.Run("nothing to commit is the current head, and no question", func(t *testing.T) {
		d := newJudged()
		var head string
		require.NoError(t, commit(t, d, &head))
		assert.Equal(t, "h0", head)
		assert.Empty(t, d.fx.committed)
		assert.Nil(t, d.st.Question)
	})
}

func TestJudge_AmendSpecRecordsOnce(t *testing.T) {
	d := newJudged()
	q := Question{Key: "ctx:1", Kind: KindNeedsContext, Story: "3", Text: "Which\n  colour?"}
	amend := func(want string) {
		t.Helper()
		err := d.run(t, func(tr *Track) error {
			if err := d.j.AmendSpec(tr, q, "manager", "Blue.\nAlways."); err != nil {
				return err
			}
			assert.Equal(t, want, tr.Head, "the track takes the spec commit's head")
			return nil
		})
		require.NoError(t, err)
	}
	amend("c1")
	assert.Equal(t, []string{"- ctx:1 (needs-context, Story 3): Which colour? -- manager: Blue. Always."}, d.fx.specLines, "one line, a story named")
	assert.Equal(t, []string{"s.md: docs(flow): record the answer to ctx:1 in the spec"}, d.fx.committed)
	amend("c1") // a replay: the memo gives the head, and nothing is committed again
	assert.Len(t, d.fx.committed, 1)
	assert.Len(t, d.fx.specLines, 1)

	other := newJudged()
	require.NoError(t, other.run(t, func(tr *Track) error {
		return other.j.AmendSpec(tr, Question{Key: "k", Kind: KindNeedsContext, Text: "Q?"}, "owner", "A")
	}))
	assert.Equal(t, []string{"- k (needs-context): Q? -- owner: A"}, other.fx.specLines, "no story, no comma")
}

func TestJudge_TheManagersAnswerIsTheQuestionsAnswer(t *testing.T) {
	d := newJudged()
	name := MgrStep("r", "", "k", 1)
	d.fx.script(name, says("SETTLED: K1: split the names", "**CLOSE:** K2: it is wrong", "ANSWER: blue", "AMEND: Blue it is."))
	var got string
	var v Verdict
	var ok bool
	err := d.run(t, func(tr *Track) (err error) {
		if got, err = tr.Ask(kq()); err != nil {
			return err
		}
		v, ok = d.j.Verdict(tr, "k")
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "blue", got)
	require.True(t, ok, "the accepted attempt's verdict is there for the host")
	assert.Equal(t, "blue", v.Answer)
	assert.Equal(t, []string{"SETTLED: K1: split the names", "CLOSE: K2: it is wrong"}, v.Lines)
	require.Len(t, d.st.Answers, 1)
	assert.Equal(t, FromManager, d.st.Answers[0].From)
	assert.Contains(t, d.st.Agents, name, "the run, the record and the board see the step")
	assert.Equal(t, []string{name}, d.before, "Before is called once, before the step")
	assert.Contains(t, d.fx.mgrBriefs[name], "Question key: k")
	assert.True(t, strings.HasSuffix(d.fx.mgrBriefs[name], "Earlier: "), "a first attempt is told of no failure")
	assert.Equal(t, []string{"k"}, d.checked)
	assert.Equal(t, []string{"- k (needs-context): Which colour? -- manager: Blue it is."}, d.fx.specLines)
	assert.Equal(t, []string{"s.md: docs(flow): record the answer to k in the spec"}, d.fx.committed, "the spec is committed, and a plan nobody edited is not")
	assert.Equal(t, "c1", d.st.Answers[0].At, "the answer is recorded at the head the amendment took")

	var again bool
	require.NoError(t, d.run(t, func(tr *Track) error {
		_, again = d.j.Verdict(tr, "k")
		return nil
	}))
	assert.True(t, again, "a later pass reads the same verdict from the memo")
}

func TestJudge_AnOwnerHandOverHasNoVerdict(t *testing.T) {
	t.Run("an OWNER line", func(t *testing.T) {
		d := newJudged()
		d.fx.script(MgrStep("r", "", "k", 1), says("SETTLED: K1: x", "OWNER: Which tint is it?", "READING: The spec says blue once and teal once.", "RECOMMEND: blue"))
		q := kq()
		var ok bool
		err := d.run(t, func(tr *Track) (err error) {
			got, err := d.j.Ask(tr, &q)
			assert.Empty(t, got)
			_, ok = d.j.Verdict(tr, "k")
			return err
		})
		require.NoError(t, err)
		assert.Equal(t, "Which tint is it?", q.Ask)
		assert.Equal(t, "The spec says blue once and teal once.", q.Reading)
		assert.Equal(t, "blue", q.Recommend)
		assert.False(t, ok, "the owner's question has no accepted attempt, whatever lines it carried")
		assert.Empty(t, d.st.Answers)
		assert.Empty(t, d.fx.committed)
	})
	t.Run("an answer of stop is the owner's", func(t *testing.T) {
		d := newJudged()
		d.fx.script(MgrStep("r", "", "k", 1), says("CLOSE: K1: x", "ANSWER: stop"))
		q := kq()
		var ok bool
		require.NoError(t, d.run(t, func(tr *Track) error {
			_, err := d.j.Ask(tr, &q)
			_, ok = d.j.Verdict(tr, "k")
			return err
		}))
		assert.Equal(t, "The manager would stop the run, which only the owner decides.", q.Ask)
		assert.Equal(t, WordStop, q.Recommend)
		assert.False(t, ok)
	})
	t.Run("a step that did not finish, and a report that does not read", func(t *testing.T) {
		d := newJudged()
		d.fx.script(MgrStep("r", "", "k", 1), Report{Status: "failed", Why: "it ended with no result"})
		q := kq()
		_, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Equal(t, "the manager's run did not finish: it ended with no result", q.Reading)
		assert.Equal(t, []string{"/reports/" + MgrStep("r", "", "k", 1)}, q.Paths, "the card carries the manager's report")

		u := newJudged()
		u.fx.script(MgrStep("r", "", "k", 1), says("I think it is blue."))
		q = kq()
		_, err = u.judge(t, &q)
		require.NoError(t, err)
		assert.Equal(t, "the manager's report can't be read: its report has neither an ANSWER: nor an OWNER: line", q.Reading)
	})
}

func TestJudge_OnlyAManagedQuestionOfASpecIsAsked(t *testing.T) {
	t.Run("a run with no spec asks nothing", func(t *testing.T) {
		d := newJudged()
		d.j.Spec = ""
		q := kq()
		got, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Empty(t, d.fx.mgrRan)
	})
	t.Run("a kind the manager does not answer asks nothing", func(t *testing.T) {
		d := newJudged()
		q := Question{Key: "k", Kind: KindLane, Text: "The lane is dirty."}
		got, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Empty(t, d.fx.mgrRan)
		assert.Empty(t, q.Ask+q.Reading+q.Recommend, "the question is left as it was")
	})
	t.Run("a managed kind is asked", func(t *testing.T) {
		d := newJudged()
		q := kq()
		_, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Equal(t, []string{MgrStep("r", "", "k", 1)}, d.fx.mgrRan)
	})
	t.Run("the host names its own managed kinds", func(t *testing.T) {
		d := newJudged()
		d.j.Managed = func(kind string) bool { return kind == KindLane }
		lane := Question{Key: "l", Kind: KindLane, Text: "The lane is dirty."}
		_, err := d.judge(t, &lane)
		require.NoError(t, err)
		assert.Equal(t, []string{MgrStep("r", "", "l", 1)}, d.fx.mgrRan, "the host's kind is asked")
		q := kq()
		_, err = d.judge(t, &q)
		require.NoError(t, err)
		assert.Len(t, d.fx.mgrRan, 1, "and the part 1 list no longer is")
	})
	t.Run("a scope names the step", func(t *testing.T) {
		d := newJudged()
		d.j.Scope = func(t *Track) string { return StoryPrefix(t.Cur) + "-" }
		q := kq()
		require.NoError(t, d.run(t, func(tr *Track) error {
			tr.Cur = "3"
			_, err := d.j.Ask(tr, &q)
			return err
		}))
		assert.Equal(t, []string{"r-s3-mgr-8254c329-1"}, d.fx.mgrRan)
	})
}

func TestJudge_ACheckProblemGoesBackOnce(t *testing.T) {
	n1, n2 := MgrStep("r", "", "k", 1), MgrStep("r", "", "k", 2)
	bad := "check-plan fails on the plan:\nFAIL: Story 1 has no Verify line"
	t.Run("the second attempt is told of it, and its plan edit lands", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, says("ANSWER: teal"))
		d.fx.script(n2, says("ANSWER: blue"))
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		d.problems = []string{bad}
		got, err := d.ask(t, kq())
		require.NoError(t, err)
		assert.Equal(t, "blue", got)
		assert.Contains(t, d.fx.mgrBriefs[n2], "Earlier: "+bad)
		assert.Equal(t, []string{"k", "k"}, d.checked)
		assert.Equal(t, []string{"p.md: docs(flow): edit the plan for k"}, d.fx.committed, "the first attempt's edit, carried, is committed once the second holds")
		assert.Empty(t, d.dropped)
	})
	t.Run("a second failure hands the question to the owner, the edit saved and dropped", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, says("ANSWER: teal"))
		d.fx.script(n2, says("ANSWER: blue"))
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		d.problems = []string{bad, "check-plan fails on the plan:\nFAIL: Story 2 has no Files line"}
		_, err := d.ask(t, kq())
		require.ErrorIs(t, err, ErrParked)
		q := d.st.Question
		require.NotNil(t, q)
		assert.Equal(t, "check-plan fails on the plan:\nFAIL: Story 2 has no Files line", q.Reading)
		assert.Equal(t, "blue", q.Recommend, "the manager's last answer is the recommendation")
		assert.Equal(t, []string{"/drops/" + n2}, q.Paths)
		assert.Equal(t, [][2]string{{n1, n2}}, d.dropped, "dropped once, from the first step to the last")
		assert.Empty(t, d.st.Answers)
		assert.Empty(t, d.fx.committed)
	})
	t.Run("a plan nobody edited has nothing to drop", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, says("ANSWER: teal"))
		d.fx.script(n2, says("ANSWER: blue"))
		d.problems = []string{bad, "still bad"}
		_, err := d.ask(t, kq())
		require.ErrorIs(t, err, ErrParked)
		assert.Equal(t, "still bad", d.st.Question.Reading)
		assert.Empty(t, d.dropped)
		assert.Empty(t, d.st.Question.Paths)
	})
	t.Run("an answer the kind refuses is a failed attempt too", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, says("ANSWER: retry")) // a needs-context question takes text, not the word retry
		d.fx.script(n2, says("ANSWER: blue"))
		got, err := d.ask(t, kq())
		require.NoError(t, err)
		assert.Equal(t, "blue", got)
		assert.Contains(t, d.fx.mgrBriefs[n2], "Earlier: your ANSWER: is refused: ")
		assert.Equal(t, []string{"k"}, d.checked, "a refused answer is never checked: only the second attempt was")
	})
}

func TestJudge_OpenKeepsTheEditOfAHandOver(t *testing.T) {
	n1 := MgrStep("r", "", "k", 1)
	handOver := says("OWNER: Which tint is it?", "READING: The spec is silent.", "RECOMMEND: blue")
	t.Run("a hand-over is not checked, dropped or committed", func(t *testing.T) {
		d := newJudged()
		d.j.Open, d.j.Land = true, nil
		d.fx.script(n1, handOver)
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		q := kq()
		got, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Equal(t, "Which tint is it?", q.Ask)
		assert.Empty(t, d.checked, "a half-made edit is the next round's to finish")
		assert.Empty(t, d.dropped)
		assert.Contains(t, d.fx.paths, "p.md", "the edit is kept")
		assert.Equal(t, []string{n1}, d.before)
	})
	t.Run("without Open a hand-over is checked and its edit committed, as part 1 left it", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, handOver)
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		q := kq()
		_, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Equal(t, []string{"k"}, d.checked)
		assert.Equal(t, []string{"p.md: docs(flow): edit the plan for k"}, d.fx.committed)
	})
	t.Run("an accepted answer is checked, and the plan is never landed", func(t *testing.T) {
		d := newJudged()
		d.j.Open, d.j.Land = true, nil
		d.fx.script(n1, says("ANSWER: blue"))
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		got, err := d.ask(t, kq())
		require.NoError(t, err)
		assert.Equal(t, "blue", got)
		assert.Equal(t, []string{"k"}, d.checked)
		assert.Contains(t, d.fx.paths, "p.md", "the plan stays uncommitted")
		assert.Empty(t, d.fx.committed)
	})
	t.Run("a step that did not finish, or a report that does not read, is no hand-over: its edit is checked", func(t *testing.T) {
		for name, r := range map[string]Report{
			"did not finish": {Status: "failed", Why: "it ended with no result"},
			"does not read":  says("I think it is blue."),
		} {
			d := newJudged()
			d.j.Open, d.j.Land = true, nil
			d.fx.script(n1, r)
			d.fx.onManager = func(string) { d.fx.touch("p.md") }
			q := kq()
			got, err := d.judge(t, &q)
			require.NoError(t, err, name)
			assert.Empty(t, got, name)
			assert.Equal(t, []string{"k"}, d.checked, "%s: a half-made edit is checked like any step's", name)
			assert.Empty(t, d.dropped, name)
		}
	})
	t.Run("an edit that failed its check is dropped before the next attempt hands the question over", func(t *testing.T) {
		n2 := MgrStep("r", "", "k", 2)
		d := newJudged()
		d.j.Open, d.j.Land = true, nil
		d.fx.script(n1, says("ANSWER: teal"))
		d.fx.script(n2, handOver)
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		d.problems = []string{"bad A"}
		q := kq()
		got, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Equal(t, "Which tint is it?", q.Ask)
		assert.Equal(t, []string{"k"}, d.checked, "the hand-over is not checked: only the first attempt was")
		assert.Equal(t, [][2]string{{n1, n2}}, d.dropped, "the rejected edit is dropped, once, from the first step to the last")
		assert.Equal(t, []string{"/drops/" + n2}, q.Paths, "the card carries where the dropped edit was saved")
		assert.Contains(t, d.fx.mgrBriefs[n2], "Earlier: bad A")
	})
}

func TestJudge_OpenHandOverRestartedAtEverySaveIsNeverChecked(t *testing.T) {
	n1 := MgrStep("r", "", "k", 1)
	setup := func() *judgeHarness {
		d := newJudged()
		d.j.Open, d.j.Land = true, nil
		d.fx.script(n1, says("OWNER: Which tint is it?", "READING: The spec is silent.", "RECOMMEND: blue"))
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		d.problems = []string{"bad A"} // a Check that ran would fail the hand-over's edit
		return d
	}
	whole := setup()
	wq := kq()
	_, err := whole.judge(t, &wq)
	require.NoError(t, err)
	require.Equal(t, "Which tint is it?", wq.Ask)
	total := whole.saves
	require.Greater(t, total, 3, "the attempt's stages each save")
	for k := 1; k <= total; k++ {
		d := setup()
		d.failAt = k
		q := kq()
		_, err := d.judge(t, &q)
		require.ErrorIs(t, err, errCrash, "save %d", k)
		d.restart(t)
		q = kq()
		got, err := d.judge(t, &q)
		require.NoError(t, err, "save %d", k)
		assert.Empty(t, got, "save %d", k)
		assert.Empty(t, d.checked, "a hand-over is never checked, after a crash at save %d", k)
		assert.Empty(t, d.dropped, "save %d", k)
		assert.Equal(t, "Which tint is it?", q.Ask, "the card carries the hand-over after a crash at save %d", k)
		assert.Contains(t, d.fx.paths, "p.md", "the edit is kept, save %d", k)
	}
}

func TestJudge_OpenAlwaysDropsARejectedEdit(t *testing.T) {
	n1, n2 := MgrStep("r", "", "k", 1), MgrStep("r", "", "k", 2)
	d := newJudged()
	d.j.Open, d.j.Land = true, nil
	d.fx.script(n1, says("ANSWER: teal"))
	d.fx.script(n2, says("ANSWER: blue"))
	d.problems = []string{"bad A", "bad B"}
	// No step touches the plan: Dirty holds it throughout in a draft, so the
	// judge cannot see an edit and drops what it has.
	d.fx.touch("p.md")
	_, err := d.ask(t, kq())
	require.ErrorIs(t, err, ErrParked)
	assert.Equal(t, [][2]string{{n1, n2}}, d.dropped)
	assert.Equal(t, []string{n1, n2}, d.before, "Before is called ahead of each attempt's step")
	assert.Equal(t, "bad B", d.st.Question.Reading)
	assert.Equal(t, []string{"/drops/" + n2}, d.st.Question.Paths)
	assert.Contains(t, d.fx.mgrBriefs[n2], "Earlier: bad A")
}

func TestJudge_AStrayPathAsksTreeMoved(t *testing.T) {
	n1 := MgrStep("r", "", "k", 1)
	d := newJudged()
	d.fx.script(n1, says("ANSWER: blue"))
	d.fx.onManager = func(string) { d.fx.touch("x.go") }
	_, err := d.ask(t, kq())
	require.ErrorIs(t, err, ErrParked)
	q := d.st.Question
	require.NotNil(t, q)
	assert.Equal(t, "tree:"+n1, q.Key)
	assert.Equal(t, KindTreeMoved, q.Kind)
	assert.Contains(t, q.Text, "it changed x.go")
	assert.Empty(t, d.checked, "the engine changes none of it, and checks nothing")

	require.NoError(t, d.st.Answer("continue", "", FromOwner, ""))
	got, err := d.ask(t, kq())
	require.NoError(t, err)
	assert.Equal(t, "blue", got, "after continue the manager's answer stands")
	assert.Empty(t, d.checked)
	assert.Equal(t, []string{n1}, d.fx.mgrRan, "the step is not run again")
}

func TestJudge_ARestartAtEverySaveAsksTheManagerOnce(t *testing.T) {
	setup := func() *judgeHarness {
		d := newJudged()
		d.fx.script(MgrStep("r", "", "k", 1), says("ANSWER: blue", "AMEND: Blue it is."))
		d.fx.onManager = func(string) { d.fx.touch("p.md") }
		return d
	}
	whole := setup()
	got, err := whole.ask(t, kq())
	require.NoError(t, err)
	require.Equal(t, "blue", got)
	total := whole.saves
	require.Greater(t, total, 5, "the attempt's stages, the answer and the commits each save")
	for k := 1; k <= total; k++ {
		d := setup()
		d.failAt = k
		_, err := d.ask(t, kq())
		require.ErrorIs(t, err, errCrash, "save %d", k)
		d.restart(t)
		var got string
		var v Verdict
		var ok bool
		err = d.run(t, func(tr *Track) (err error) {
			if got, err = tr.Ask(kq()); err != nil {
				return err
			}
			v, ok = d.j.Verdict(tr, "k")
			return nil
		})
		require.NoError(t, err, "save %d", k)
		assert.Equal(t, "blue", got, "save %d", k)
		assert.True(t, ok, "the accepted attempt is named after a crash at save %d", k)
		assert.Equal(t, "blue", v.Answer, "save %d", k)
		assert.Equal(t, []string{"p.md: docs(flow): edit the plan for k", "s.md: docs(flow): record the answer to k in the spec"}, d.fx.committed,
			"each commit once, after a crash at save %d", k)
		assert.Len(t, d.fx.specLines, 1, "save %d", k)
		assert.Len(t, d.st.Answers, 1, "save %d", k)
	}
}

func TestJudge_ReplayedRecordsAnOwnersAnswerOnce(t *testing.T) {
	t.Run("the owner's answer to a question the manager handed over", func(t *testing.T) {
		d := newJudged() // the fake's manager says OWNER with no text
		_, err := d.ask(t, kq())
		require.ErrorIs(t, err, ErrParked)
		require.NoError(t, d.st.Answer("teal", "", FromOwner, ""))
		want := "- k (needs-context): Which colour? -- " + FromOwner + ": teal"
		for pass := 1; pass <= 2; pass++ {
			got, err := d.ask(t, kq())
			require.NoError(t, err)
			assert.Equal(t, "teal", got)
			assert.Equal(t, []string{want}, d.fx.specLines, "pass %d: recorded once", pass)
			assert.Equal(t, []string{"s.md: docs(flow): record the answer to k in the spec"}, d.fx.committed, "pass %d", pass)
		}
	})
	t.Run("an answer from the manager is recorded when it is given, not again", func(t *testing.T) {
		d := newJudged()
		d.fx.script(MgrStep("r", "", "k", 1), says("ANSWER: blue", "AMEND: Blue it is."))
		for pass := 1; pass <= 2; pass++ {
			_, err := d.ask(t, kq())
			require.NoError(t, err)
			assert.Len(t, d.fx.specLines, 1, "pass %d", pass)
			assert.Len(t, d.fx.committed, 1, "pass %d", pass)
		}
	})
	t.Run("a kind the host's manager does not answer is never recorded", func(t *testing.T) {
		d := newJudged()
		lane := Question{Key: "l", Kind: KindLane, Text: "The lane is dirty."}
		_, err := d.ask(t, lane)
		require.ErrorIs(t, err, ErrParked)
		require.NoError(t, d.st.Answer("redo", "", FromOwner, ""))
		got, err := d.ask(t, lane)
		require.NoError(t, err)
		assert.Equal(t, "redo", got)
		assert.Empty(t, d.fx.specLines)
	})
	t.Run("a question this build never asked the manager is not recorded", func(t *testing.T) {
		d := newJudged()
		d.st.Memo = map[string]json.RawMessage{"q:k": json.RawMessage(`"teal"`)}
		d.st.Answers = []Answer{{Question: kq(), Answer: "teal", From: FromOwner}}
		got, err := d.ask(t, kq())
		require.NoError(t, err)
		assert.Equal(t, "teal", got)
		assert.Empty(t, d.fx.specLines, "an older build's owner answers are replayed, not committed under a developer")
	})
	t.Run("a run with no spec records nothing", func(t *testing.T) {
		d := newJudged()
		_, err := d.ask(t, kq())
		require.ErrorIs(t, err, ErrParked)
		require.NoError(t, d.st.Answer("teal", "", FromOwner, ""))
		d.j.Spec = ""
		got, err := d.ask(t, kq())
		require.NoError(t, err)
		assert.Equal(t, "teal", got)
		assert.Empty(t, d.fx.specLines)
	})
}

func TestJudge_ReplayedTakesTheHeadTheJudgeCommitted(t *testing.T) {
	d := newJudged()
	d.fx.script(MgrStep("r", "", "k", 1), says("ANSWER: blue"))
	d.fx.onManager = func(string) { d.fx.touch("p.md") }
	_, err := d.ask(t, kq())
	require.NoError(t, err)
	require.Equal(t, []string{"p.md: docs(flow): edit the plan for k"}, d.fx.committed)
	var head string
	require.NoError(t, d.run(t, func(tr *Track) error {
		_, err := tr.Ask(kq())
		head = tr.Head
		return err
	}))
	assert.Equal(t, "c1", head, "a replay that skips the judge takes the plan commit's head")
}

func TestJudge_ATurnCapIsResumed(t *testing.T) {
	n1 := MgrStep("r", "", "k", 1)
	first := "Continue from where you stopped, and end with your report."
	second := first + " (continue 2 of 2)"
	t.Run("a step that stops at its turn cap is resumed and its report is read", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, Report{Status: "TURN_CAP"})
		d.fx.resumes[n1] = []Report{says("ANSWER: blue")}
		got, err := d.ask(t, kq())
		require.NoError(t, err)
		assert.Equal(t, "blue", got)
		assert.Equal(t, []string{n1 + ": " + first}, d.fx.resumedWith())
		assert.Equal(t, []string{n1}, d.fx.mgrRan, "no second attempt: the step finished")
	})
	t.Run("twice at most, with a text of its own each time, and then the owner", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, Report{Status: "TURN_CAP"})
		d.fx.resumes[n1] = []Report{{Status: "TURN_CAP"}, {Status: "TURN_CAP"}, says("ANSWER: blue")}
		q := kq()
		got, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Equal(t, "the manager's run did not finish: it reported TURN_CAP", q.Reading)
		assert.Equal(t, []string{n1 + ": " + first, n1 + ": " + second}, d.fx.resumedWith(), "ManagerContinues is 2")
	})
	t.Run("a step that ended well is never resumed", func(t *testing.T) {
		d := newJudged()
		d.fx.script(n1, says("ANSWER: blue"))
		_, err := d.ask(t, kq())
		require.NoError(t, err)
		assert.Empty(t, d.fx.resumedWith())
	})
	t.Run("a restart at any save reaches the same answer, each continue resumed once", func(t *testing.T) {
		setup := func() *judgeHarness {
			d := newJudged()
			d.fx.script(n1, Report{Status: "TURN_CAP"})
			d.fx.resumes[n1] = []Report{{Status: "TURN_CAP"}, says("ANSWER: blue")}
			return d
		}
		whole := setup()
		_, err := whole.ask(t, kq())
		require.NoError(t, err)
		for k := 1; k <= whole.saves; k++ {
			d := setup()
			d.failAt = k
			_, err := d.ask(t, kq())
			require.ErrorIs(t, err, errCrash, "save %d", k)
			d.restart(t)
			got, err := d.ask(t, kq())
			require.NoError(t, err, "save %d", k)
			assert.Equal(t, "blue", got, "save %d", k)
			assert.Equal(t, []string{n1 + ": " + first, n1 + ": " + second}, d.fx.resumedWith(), "save %d", k)
		}
	})
	t.Run("a restart while the second continue runs, which ends in an API error, retraces the same resumes", func(t *testing.T) {
		apiText := "The API failed and stopped you (retry 1): overloaded. Continue from where you stopped."
		setup := func() *judgeHarness {
			d := newJudged()
			d.fx.script(n1, Report{Status: "TURN_CAP"})
			d.fx.resumes[n1] = []Report{{Status: "TURN_CAP"}, {Status: AgentAPIError, Why: "overloaded"}, says("ANSWER: blue")}
			return d
		}
		whole := setup()
		_, err := whole.ask(t, kq())
		require.NoError(t, err)
		require.Equal(t, []string{n1 + ": " + first, n1 + ": " + second, n1 + ": " + apiText}, whole.fx.resumedWith())
		for k := 1; k <= whole.saves; k++ {
			d := setup()
			d.failAt = k
			_, err := d.ask(t, kq())
			require.ErrorIs(t, err, errCrash, "save %d", k)
			d.restart(t)
			got, err := d.ask(t, kq())
			require.NoError(t, err, "save %d", k)
			assert.Equal(t, "blue", got, "save %d", k)
			assert.Equal(t, []string{n1 + ": " + first, n1 + ": " + second, n1 + ": " + apiText}, d.fx.resumedWith(), "save %d", k)
			var third, fourth Report
			var hasThird, hasFourth bool
			require.NoError(t, d.run(t, func(tr *Track) error {
				hasThird = tr.Recall("resume:"+n1+":3", &third)
				hasFourth = tr.Recall("resume:"+n1+":4", &fourth)
				return nil
			}), "save %d", k)
			assert.True(t, hasThird, "the API retry is the third resume, save %d", k)
			assert.Contains(t, third.Text, "ANSWER: blue", "the third resume is the API retry's, save %d", k)
			assert.False(t, hasFourth, "a restart makes no resume the first pass did not, save %d", k)
		}
	})
}

func TestJudge_AHandOverCarriesContextOptionsAndItsStep(t *testing.T) {
	n1 := MgrStep("r", "", "k", 1)
	d := newJudged()
	d.fx.script(n1, says("OWNER: Rename or keep?", "CONTEXT: S2 renamed a field the contract names.", "READING: The spec is silent.",
		"OPTION: rename it back — keeps the contract", "OPTION: keep the new name — the contract changes", "RECOMMEND: rename it back"))
	q := Question{Key: "k", Kind: KindDesignFinding, Text: "S2's review found a renamed field."}
	_, err := d.judge(t, &q)
	require.NoError(t, err)
	assert.Equal(t, "S2 renamed a field the contract names.", q.Context)
	assert.Equal(t, []Option{{Answer: "rename it back", Note: "keeps the contract"}, {Answer: "keep the new name", Note: "the contract changes"}}, q.Options)
	assert.Equal(t, n1, q.Manager, "the card names the step whose session a discussion continues")
}

func TestJudge_OptionsTheQuestionRefusesAreDropped(t *testing.T) {
	t.Run("a hand-over's options", func(t *testing.T) {
		d := newJudged()
		d.fx.script(MgrStep("r", "", "k", 1), says("OWNER: Which?", "OPTION: stop — end it", "OPTION: retry — again",
			"OPTION: accept — it is fine", "OPTION: rename it — one fixer", "RECOMMEND: accept"))
		q := Question{Key: "k", Kind: KindDesignFinding, Text: "found"}
		_, err := d.judge(t, &q)
		require.NoError(t, err)
		assert.Equal(t, []Option{{Answer: "accept", Note: "it is fine"}, {Answer: "rename it", Note: "one fixer"}}, q.Options,
			"stop is the card's own button, and retry is no word of a design-finding")
	})
	t.Run("a draft's last round takes only continue", func(t *testing.T) {
		j := &Judge{Answers: CheckDraftAnswer}
		q := Question{Key: "k", Kind: KindTriage, Last: true}
		got := j.options(q, []Option{{Answer: "continue"}, {Answer: "rename it"}, {Answer: "stop"}})
		assert.Equal(t, []Option{{Answer: "continue"}}, got)
	})
	t.Run("the draft's words, not the run's", func(t *testing.T) {
		j := &Judge{Answers: CheckDraftAnswer}
		got := j.options(Question{Key: "k", Kind: KindTriage}, []Option{{Answer: "accept"}, {Answer: "continue"}})
		assert.Equal(t, []Option{{Answer: "continue"}}, got)
	})
}

// redoJudged is a judge as the draft builds one: Open, Redo, the draft's
// answers and kinds, no Land.
func redoJudged() *judgeHarness {
	d := newJudged()
	d.j.Open, d.j.Land, d.j.Redo, d.j.Answers = true, nil, true, CheckDraftAnswer
	d.j.Managed = func(string) bool { return true }
	d.fx.onManager = func(string) { d.fx.touch("p.md") }
	return d
}

func TestJudge_GivingUpOnFormOffersARedoFirst(t *testing.T) {
	n1, n2 := MgrStep("r", "", "k", 1), MgrStep("r", "", "k", 2)
	d := redoJudged()
	d.fx.script(n1, says("SETTLED: K1: x", "ANSWER: continue"))
	d.fx.script(n2, says("SETTLED: K1: x", "ANSWER: continue"))
	problem := "FIX: Story 2: the story id doesn't read"
	d.problems = []string{problem, problem}
	q := Question{Key: "k", Kind: KindTriage, Text: "triage"}
	_, err := d.judge(t, &q)
	require.NoError(t, err)
	require.NotEmpty(t, q.Options)
	redo := q.Options[0]
	assert.True(t, redo.Redo)
	assert.Equal(t, RedoText(n2, "/reports/"+n2, "/drops/"+n2, problem), redo.Answer)
	for _, s := range []string{n2, "/reports/" + n2, "/drops/" + n2, problem} {
		assert.Contains(t, redo.Answer, s)
	}
}

func TestJudge_GivingUpOnAnUnfinishedRunOffersNoRedo(t *testing.T) {
	n1, n2 := MgrStep("r", "", "k", 1), MgrStep("r", "", "k", 2)
	d := redoJudged()
	d.fx.script(n1, Report{Status: "failed", Why: "no result"})
	d.fx.script(n2, Report{Status: "failed", Why: "no result"})
	d.problems = []string{"bad", "bad"}
	q := Question{Key: "k", Kind: KindTriage, Text: "triage"}
	_, err := d.judge(t, &q)
	require.NoError(t, err)
	for _, o := range q.Options {
		assert.False(t, o.Redo, "a run that did not finish left no settlement to keep")
	}
}

func TestJudge_ARunsGiveUpOffersTheManagersAnswerNotARedo(t *testing.T) {
	n1, n2 := MgrStep("r", "", "k", 1), MgrStep("r", "", "k", 2)
	d := newJudged()
	d.fx.script(n1, says("ANSWER: teal"))
	d.fx.script(n2, says("ANSWER: blue"))
	d.fx.onManager = func(string) { d.fx.touch("p.md") }
	d.problems = []string{"bad A", "bad B"}
	_, err := d.ask(t, kq())
	require.ErrorIs(t, err, ErrParked)
	q := d.st.Question
	require.Len(t, q.Options, 1)
	assert.Equal(t, "blue", q.Options[0].Answer)
	assert.Contains(t, q.Options[0].Note, "its plan edit was rejected")
	assert.Contains(t, q.Options[0].Note, "bad B")
	assert.False(t, q.Options[0].Redo)
}

func TestRedoText_LeavesOutWhatItLacks(t *testing.T) {
	assert.Equal(t, "Redo: keep your settlement from s2 (its report /r), re-apply /d, and fix: bad", RedoText("s2", "/r", "/d", "bad"))
	assert.Equal(t, "Redo: keep your settlement from s2, and fix: bad", RedoText("s2", "", "", "bad"))
}

// oq is an open finding's question, which the draft hands to the owner with
// the manager's advice.
func oq() Question {
	return Question{Key: "open:M1", Kind: KindOpenFinding, Text: "M1 is still open: Story 2 never tests the overflow."}
}

// advised is d with an AdviceBrief and the draft's answer check, and
// advise is Advise then Ask of q on the main track.
func advised() *judgeHarness {
	d := newJudged()
	d.j.Answers = CheckDraftAnswer
	d.j.AdviceBrief = func(q Question, answers string) string {
		return "Advise on " + q.Key + "\nAnswers: " + answers
	}
	return d
}

func (d *judgeHarness) advise(t *testing.T, q Question) (Question, string, error) {
	t.Helper()
	var got string
	err := d.run(t, func(tr *Track) error {
		if err := d.j.Advise(tr, &q); err != nil {
			return err
		}
		var err error
		got, err = tr.Ask(q)
		return err
	})
	return q, got, err
}

func TestJudge_AdviseFillsTheOwnersCardAndAnswersNothing(t *testing.T) {
	d := advised()
	name := MgrStep("r", "", "open:M1", 1)
	d.fx.script(name, says(
		"OWNER: Add the missing test, or leave the finding to the run's review?",
		"CONTEXT: The fixer dropped the claim, and the wave put it back.",
		"READING: The spec wants every failure path tested.",
		"OPTION: accept — leaves it. Pro: no more cost. Con: the run's review must catch it.",
		"OPTION: Add a quotient-overflow test to Story 2 — a fresh fixer adds it. Pro: the claim holds. Con: one more fixer.",
		"OPTION: stop — ends the draft.",
		"RECOMMEND: Add a quotient-overflow test to Story 2"))
	_, _, err := d.advise(t, oq())
	require.ErrorIs(t, err, ErrParked, "the advice never answers: the question parks for the owner")
	q := d.st.Question
	require.NotNil(t, q)
	assert.Equal(t, "open:M1", q.Key)
	assert.Equal(t, "Add the missing test, or leave the finding to the run's review?", q.Ask)
	assert.Equal(t, "The fixer dropped the claim, and the wave put it back.", q.Context)
	assert.Equal(t, "The spec wants every failure path tested.", q.Reading)
	assert.Equal(t, "Add a quotient-overflow test to Story 2", q.Recommend)
	assert.Equal(t, []Option{
		{Answer: "accept", Note: "leaves it. Pro: no more cost. Con: the run's review must catch it."},
		{Answer: "Add a quotient-overflow test to Story 2", Note: "a fresh fixer adds it. Pro: the claim holds. Con: one more fixer."},
	}, q.Options, "stop is the card's own button")
	assert.Equal(t, name, q.Manager, "a discussion of the card resumes the advice's session")
	assert.Equal(t, []string{name}, d.fx.advised, "the advice runs read-only")
	assert.Empty(t, d.before, "an advice step edits nothing, so the host's Before is not called")
	assert.Contains(t, d.st.Agents, name, "the record and a cancel see the step")
	assert.Empty(t, d.st.Answers)
	assert.Empty(t, d.checked, "nothing is checked or landed")
	assert.Empty(t, d.fx.committed)
}

func TestJudge_AdviseOffersAnAnswerTheManagerGaveAnyway(t *testing.T) {
	d := advised()
	d.fx.script(MgrStep("r", "", "open:M1", 1), says("ANSWER: Add the test to Story 2", "AMEND: It is added."))
	_, _, err := d.advise(t, oq())
	require.ErrorIs(t, err, ErrParked)
	q := d.st.Question
	require.NotNil(t, q)
	assert.Equal(t, []Option{{Answer: "Add the test to Story 2", Note: "the manager's answer"}}, q.Options)
	assert.Equal(t, "Add the test to Story 2", q.Recommend)
	assert.Empty(t, d.st.Answers, "the manager's answer is only advice")
	assert.Empty(t, d.fx.specLines, "an advice's AMEND: records nothing")
}

func TestJudge_AdviceThatFailsLeavesTheCardWithWhy(t *testing.T) {
	d := advised()
	name := MgrStep("r", "", "open:M1", 1)
	d.fx.script(name, Report{Status: "failed", Why: "the API refused"})
	_, _, err := d.advise(t, oq())
	require.ErrorIs(t, err, ErrParked)
	q := d.st.Question
	require.NotNil(t, q)
	assert.Contains(t, q.Reading, "the manager's advice did not finish: the API refused")
	assert.Contains(t, q.Paths, "/reports/"+name, "the step's report, for the owner to read")
	assert.Empty(t, q.Options)
	assert.Equal(t, "M1 is still open: Story 2 never tests the overflow.", q.Text, "the question's own text stays the card's")
}

func TestJudge_AdviseAsksNothingWithoutASpecABriefOrOnAReplay(t *testing.T) {
	t.Run("no spec", func(t *testing.T) {
		d := advised()
		d.j.Spec = ""
		_, _, err := d.advise(t, oq())
		require.ErrorIs(t, err, ErrParked)
		assert.Empty(t, d.fx.mgrRan)
	})
	t.Run("no advice brief", func(t *testing.T) {
		d := advised()
		d.j.AdviceBrief = nil
		_, _, err := d.advise(t, oq())
		require.ErrorIs(t, err, ErrParked)
		assert.Empty(t, d.fx.mgrRan)
	})
	t.Run("an answered question", func(t *testing.T) {
		d := advised()
		_, _, err := d.advise(t, oq())
		require.ErrorIs(t, err, ErrParked)
		require.NoError(t, d.st.Answer("accept", "", FromOwner, ""))
		d.fx.mgrRan, d.fx.advised = nil, nil
		_, got, err := d.advise(t, oq())
		require.NoError(t, err)
		assert.Equal(t, "accept", got)
		assert.Empty(t, d.fx.mgrRan, "a replay of an answered question asks the manager nothing")
	})
}

func TestJudge_AdviceRestartedAtEverySaveRunsOneStep(t *testing.T) {
	name := MgrStep("r", "", "open:M1", 1)
	setup := func() *judgeHarness {
		d := advised()
		d.fx.script(name, says("OWNER: Fix it?", "OPTION: Add the test — a fixer adds it. Pro: covered. Con: cost.", "RECOMMEND: Add the test"))
		return d
	}
	whole := setup()
	_, _, err := whole.advise(t, oq())
	require.ErrorIs(t, err, ErrParked)
	want := *whole.st.Question
	total := whole.saves
	require.GreaterOrEqual(t, total, 3, "the listing, the step's first report, its verdict and the park each save")
	for k := 1; k < total; k++ {
		d := setup()
		d.failAt = k
		_, _, err := d.advise(t, oq())
		require.ErrorIs(t, err, errCrash, "save %d", k)
		d.restart(t)
		_, _, err = d.advise(t, oq())
		require.ErrorIs(t, err, ErrParked, "save %d", k)
		require.NotNil(t, d.st.Question, "save %d", k)
		assert.Equal(t, want, *d.st.Question, "the same card after a crash at save %d", k)
		assert.Equal(t, []string{name}, d.fx.mgrRan, "one step, after a crash at save %d", k)
	}
}
