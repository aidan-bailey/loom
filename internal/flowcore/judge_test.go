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
