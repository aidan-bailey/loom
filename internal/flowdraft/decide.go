package flowdraft

import (
	"fmt"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// check is the judge's Check: the skeleton as the manager's step left it, held
// to the draft's rules (problem).
func (e *engine) check(t *flowcore.Track, q flowcore.Question, v flowcore.Verdict) (string, []string, error) {
	problem, err := e.problem(q, v, false)
	return problem, nil, err
}

// problem is what is wrong with the skeleton as it stands, after v answered
// q, or "": the skeleton check (which also holds the story budget), the
// story-list rule, and, for a manager's verdict (owner false), the rule on its
// settlement lines. The owner's continue (owner true) has no lines, and may
// change the list at the settlement.
func (e *engine) problem(q flowcore.Question, v flowcore.Verdict, owner bool) (string, error) {
	sk, fails, err := e.fx.Skeleton()
	if err != nil {
		return "", err
	}
	if fails != "" {
		return "check-plan --skeleton fails on the skeleton:\n" + strings.TrimSpace(fails), nil
	}
	if p := e.listProblem(q, v, sk, owner); p != "" {
		return p, nil
	}
	if owner {
		return "", nil
	}
	return e.linesProblem(q, v), nil
}

// listProblem is what is wrong with the story list sk holds: only the
// settlement changes the list, and only as the SPLIT: lines of its settlement
// say (a split replaces a story by its two halves, in place). An owner's
// continue at the settlement may leave any list that is not empty: the
// engine drafts what is new and drops what is gone.
func (e *engine) listProblem(q flowcore.Question, v flowcore.Verdict, sk Skeleton, owner bool) string {
	have := make([]string, len(sk.Stories))
	for i, en := range sk.Stories {
		have[i] = en.ID
	}
	var want []string
	switch {
	case q.Kind == flowcore.KindSettle && owner:
		if len(have) == 0 {
			return "the skeleton lists no story"
		}
		return ""
	case q.Kind == flowcore.KindSettle:
		s, err := parseSettlement(v.Lines)
		if err != nil {
			return "" // linesProblem says so
		}
		var problem string
		if want, problem = e.afterSplits(s.Splits); problem != "" {
			return problem
		}
	default:
		want = storyIDs(e.st.Stories)
	}
	if !slices.Equal(have, want) {
		return fmt.Sprintf("the story list is now %s, and it must be %s: only a SPLIT: line of the settlement changes it", strings.Join(have, ", "), strings.Join(want, ", "))
	}
	return ""
}

// afterSplits is the story list with each split applied, or what is wrong
// with a split: a story the skeleton does not list, a second half that takes
// the story's own id (the first half may keep it, the second never does: the
// story's drafter and row belong to the first half), or a half whose id
// another story has.
func (e *engine) afterSplits(splits []Split) ([]string, string) {
	have := storyIDs(e.st.Stories)
	for _, sp := range splits {
		if !slices.Contains(have, sp.Story) {
			return nil, fmt.Sprintf("SPLIT: names Story %s, which the skeleton does not list", sp.Story)
		}
		if sp.B == sp.Story {
			return nil, fmt.Sprintf("SPLIT: %s: %s, %s gives the second half the story's own id: the story keeps its id only in the first half", sp.Story, sp.A, sp.B)
		}
	}
	var want []string
	for _, id := range have {
		replaced := false
		for _, sp := range splits {
			if sp.Story == id {
				want = append(want, sp.A, sp.B)
				replaced = true
			}
		}
		if !replaced {
			want = append(want, id)
		}
	}
	sorted := slices.Clone(want)
	slices.Sort(sorted)
	if len(slices.Compact(sorted)) != len(want) {
		return nil, fmt.Sprintf("the splits make the story list %s, which names a story twice", strings.Join(want, ", "))
	}
	return want, ""
}

// linesProblem is what is wrong with a manager's verdict v for q: lines that
// do not read, a finding or a story no finding or story answers to, a
// settlement that leaves a finding of the skeleton review out, an answer that
// is the owner's, and the first round of a form question, which is always the
// owner's.
func (e *engine) linesProblem(q flowcore.Question, v flowcore.Verdict) string {
	if v.Answer == flowcore.WordContinue || v.Answer == flowcore.WordStop {
		return "continue and stop are the owner's: report OWNER: when you would answer either"
	}
	s, err := parseSettlement(v.Lines)
	if err != nil {
		return "your settlement lines don't read: " + err.Error()
	}
	var unknown []string
	for _, m := range []map[string]string{s.Settled, s.Closed} {
		for id := range m {
			if e.st.findingByID(id) == nil {
				unknown = append(unknown, id)
			}
		}
	}
	for id := range s.Waves {
		if e.st.findingByID(id) == nil {
			unknown = append(unknown, id)
		}
	}
	slices.Sort(unknown)
	if unknown = slices.Compact(unknown); len(unknown) > 0 {
		return fmt.Sprintf("your lines name %s, which is no finding of the draft", strings.Join(unknown, ", "))
	}
	for _, f := range s.Fixes {
		if e.story(f.Story) == nil {
			return fmt.Sprintf("FIX: names Story %s, which the skeleton does not list", f.Story)
		}
	}
	if q.Kind == flowcore.KindSettle {
		var left []string
		for _, f := range e.st.Findings {
			if f.Source != SourceSkeleton || f.State != FindingOpen {
				continue
			}
			_, settled := s.Settled[f.ID]
			_, closed := s.Closed[f.ID]
			if !settled && !closed {
				left = append(left, f.ID)
			}
		}
		if len(left) > 0 {
			return fmt.Sprintf("your report leaves %s without a SETTLED: or CLOSE: line; every finding of findings/skeleton.md needs one of the two", strings.Join(left, ", "))
		}
	}
	if q.Kind == flowcore.KindForm && roundOf(q.Key) == 1 {
		return "a form question's first round is the owner's: report OWNER:, never ANSWER:"
	}
	return ""
}

// storyIDs is the stories' ids, in order.
func storyIDs(stories []Story) []string {
	out := make([]string, len(stories))
	for i, s := range stories {
		out[i] = s.ID
	}
	return out
}

// story is the story with id in the state's list, or nil.
func (e *engine) story(id string) *Story {
	for i := range e.st.Stories {
		if e.st.Stories[i].ID == id {
			return &e.st.Stories[i]
		}
	}
	return nil
}

// decide asks q, a question the manager answers, in rounds, each keyed
// <key>:<n> (n from 1). A round the manager answers ends it, with the verdict
// the judge accepted (its Lines too), and each FIX: line of that verdict
// becomes an F<n> finding (this is the only place that records them). A round
// the owner answers with text is followed by the next round, whose manager
// call applies the answer (the judge recorded it in the spec); stop is
// flowcore.ErrStopped. The owner's continue runs the skeleton check on the
// skeleton as it stands: when it holds, decide is Verdict{Answer: "continue"}
// with no Lines; when it does not, the same round is asked again, under the
// key <key>@<k>:<n> and with the failure in its text, and the manager reads
// the failure first. The fifth round's question has Last set: it is the
// owner's alone and takes only stop or continue, whatever its kind (judged
// leaves the manager out of it); any other answer to it is an error.
func (e *engine) decide(t *flowcore.Track, q flowcore.Question) (flowcore.Verdict, error) {
	base := q.Key
	round, redo, failure := 1, 0, ""
	for {
		key := fmt.Sprintf("%s:%d", base, round)
		if redo > 0 {
			key = fmt.Sprintf("%s@%d:%d", base, redo, round)
		}
		rq := q
		rq.Key = key
		rq.Last = round >= maxRounds
		if failure != "" {
			rq.Text = q.Text + "\n\nAfter the last answer the skeleton as it stands fails its check:\n" + failure + "\nFix it, then answer again."
		}
		a, err := t.Ask(rq)
		if err != nil {
			return flowcore.Verdict{}, err
		}
		if v, ok := e.judge.Verdict(t, key); ok {
			return v, e.recordFixes(v)
		}
		switch a {
		case flowcore.WordStop:
			return flowcore.Verdict{}, flowcore.ErrStopped
		case flowcore.WordContinue:
			var problem string
			if !t.Recall("cont:"+key, &problem) {
				if problem, err = e.problem(rq, flowcore.Verdict{Answer: a}, true); err != nil {
					return flowcore.Verdict{}, err
				}
				if err := t.Remember("cont:"+key, problem); err != nil {
					return flowcore.Verdict{}, err
				}
			}
			if problem == "" {
				return flowcore.Verdict{Answer: a}, nil
			}
			failure, redo = problem, redo+1
			continue
		}
		if round >= maxRounds {
			return flowcore.Verdict{}, fmt.Errorf("the owner's answer to the fifth round of %s is %q, and that round takes only stop or continue", base, a)
		}
		round, failure = round+1, ""
	}
}

// recordFixes records an F<n> finding for each FIX: line of v.
func (e *engine) recordFixes(v flowcore.Verdict) error {
	s, err := parseSettlement(v.Lines)
	if err != nil {
		return err
	}
	for _, f := range s.Fixes {
		e.st.addFinding(Finding{Source: SourceAmendment, Stories: []string{f.Story}, Text: f.Text})
	}
	return nil
}
