package flowdraft

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// reportPaths is a report's path as a question's Paths: none when it has none.
func reportPaths(p string) []string {
	if p == "" {
		return nil
	}
	return []string{p}
}

// withDecision is brief with the decision on what went wrong with the agent
// before, when there is one.
func withDecision(brief, decision string) string {
	if decision == "" {
		return brief
	}
	return brief + "\nThe decision on what went wrong with the agent before you:\n" + decision + "\n"
}

// questionRound forks one drafter a story of the start list and the skeleton
// reviewer, all at once (flowcore's Each: a fork's agent failure parks for the
// owner, and no manager is asked while they run). The plan is copied first
// (QuestionsName), once, so the settlement's diff is from the skeleton as the
// questions saw it. A questions file that is not the five lists, and a review
// with no COVERAGE line, goes to a fresh agent once. The review's findings are
// numbered K1, K2, ... and saved as findings/skeleton.md.
func (e *engine) questionRound(t *flowcore.Track) error {
	st := e.st
	st.Phase = PhaseQuestions
	var kept bool
	if !t.Recall("questions:kept", &kept) {
		if err := e.fx.KeepPlan(QuestionsName(st.ID)); err != nil {
			return err
		}
		if err := t.Remember("questions:kept", true); err != nil {
			return err
		}
	}
	n := len(st.Stories)
	var review flowcore.Report
	err := t.Each(n+1, func(i int, ft *flowcore.Track) error {
		if i == n {
			_, r, err := e.shaped(ft, SkeletonPrefix, "skeleton-reviewer", "", reviewBrief(st, e.profile), flowcore.Scope{}, e.reviewShape)
			review = r
			return err
		}
		s := &st.Stories[i]
		ft.Cur = s.ID
		name, r, err := e.shaped(ft, DraftPrefix(s.ID), "drafter", s.Effort, questionBrief(st, s, e.profile), e.scope(s), e.questionsShape(s))
		if err != nil {
			return err
		}
		s.Row.Drafter = name
		e.drafters[s.ID] = &drafterRun{name: name, report: r}
		return nil
	})
	if err != nil {
		return err
	}
	found, coverage, err := parseSkeletonReview(review.Text)
	if err != nil {
		return err
	}
	for i := range found {
		found[i].ID = st.addFinding(found[i])
	}
	e.reviewFile = skeletonFile(found, coverage)
	return e.fx.Write(skeletonFindingsFile, e.reviewFile)
}

// questionsShape is the shape check of story s's question round: its
// questions file is there and holds the five lists.
func (e *engine) questionsShape(s *Story) func(flowcore.Report) (string, error) {
	return func(flowcore.Report) (string, error) {
		file := questionsFile(s.ID)
		text, err := e.fx.Read(file)
		if err != nil {
			return "", err
		}
		if text == "" {
			return fmt.Sprintf("its questions file %s is not there", filepath.Join(e.st.Drafts, file)), nil
		}
		if err := checkQuestions(text); err != nil {
			return err.Error(), nil
		}
		return "", nil
	}
}

// reviewShape is the shape check of the skeleton review: its FINDING lines
// read and it has a COVERAGE line.
func (e *engine) reviewShape(r flowcore.Report) (string, error) {
	if _, _, err := parseSkeletonReview(r.Text); err != nil {
		return err.Error(), nil
	}
	return "", nil
}

// shaped runs the agent steps named from prefix until one reports done with a
// result that passes shape (a reason, "" when it holds), and is its name and
// report. A result that fails goes to a fresh agent with the same brief once;
// a second miss, and every other end (a failure, a report that asks for
// context where the brief allows none), asks agent-failed on t, which parks
// for the owner on a fork, and the owner's retry or decision starts another
// agent with the decision in its brief. shape's verdict is memoized
// (shape:<step>), so a replay does not read a file the run has since changed.
func (e *engine) shaped(t *flowcore.Track, prefix, role, effort, brief string, sc flowcore.Scope, shape func(flowcore.Report) (string, error)) (string, flowcore.Report, error) {
	misses := 0
	for {
		name := t.Next(prefix)
		r, err := t.Agent(name, role, effort, brief, sc)
		if err != nil {
			return name, r, err
		}
		switch {
		case r.Done():
			why, err := e.shapeOf(t, name, r, shape)
			if err != nil {
				return name, r, err
			}
			if why == "" {
				return name, r, nil
			}
			r.Why = why
			if misses == 0 {
				misses++
				continue
			}
		case r.Status == "NEEDS_CONTEXT":
			r.Why = "it reported NEEDS_CONTEXT in the question round, where its questions file is the place for its questions"
		}
		decision, err := t.Failed(name, r)
		if err != nil {
			return name, r, err
		}
		brief, misses = withDecision(brief, decision), 0
	}
}

// shapeOf is shape's verdict on agent step name's report, memoized.
func (e *engine) shapeOf(t *flowcore.Track, name string, r flowcore.Report, shape func(flowcore.Report) (string, error)) (string, error) {
	var why string
	if t.Recall("shape:"+name, &why) {
		return why, nil
	}
	why, err := shape(r)
	if err != nil {
		return "", err
	}
	return why, t.Remember("shape:"+name, why)
}

// settle asks the settle question through decide, on the main track, once
// the question round's forks have ended: the manager edits the skeleton, and
// reports a SETTLED: or CLOSE: line for every finding of the review and a
// SPLIT: line for every split. It then applies the settlement to the
// findings, takes the skeleton as it stands as the settled story list
// (memoized as skeleton:settled; the stories are that list from here on) and
// writes the plan's diff since the copy saved before the round to
// settled.diff. It is whether that diff has lines. Only the settlement may
// change the story list.
func (e *engine) settle(t *flowcore.Track) (changed bool, err error) {
	st := e.st
	st.Phase = PhaseSettling
	var paths []string
	for _, s := range st.Stories {
		paths = append(paths, filepath.Join(st.Drafts, questionsFile(s.ID)))
	}
	paths = append(paths, filepath.Join(st.Drafts, skeletonFindingsFile))
	v, err := e.decide(t, flowcore.Question{Key: "settle", Kind: flowcore.KindSettle, Text: e.settleText(), Paths: paths})
	if err != nil {
		return false, err
	}
	owner := v.Answer == flowcore.WordContinue
	var s settlement
	if !owner {
		if s, err = parseSettlement(v.Lines); err != nil {
			return false, err
		}
	}
	for i := range st.Findings {
		f := &st.Findings[i]
		if f.Source != SourceSkeleton {
			continue
		}
		if _, closed := s.Closed[f.ID]; closed {
			f.State = FindingClosed
		} else {
			f.State = FindingFixed
		}
	}
	if err := e.fx.Write(skeletonFindingsFile, e.settledFile(s, owner)); err != nil {
		return false, err
	}
	var sk Skeleton
	if !t.Recall("skeleton:settled", &sk) {
		got, fails, err := e.fx.Skeleton()
		if err != nil {
			return false, err
		}
		if fails != "" {
			return false, fmt.Errorf("the settled skeleton fails its check:\n%s", strings.TrimSpace(fails))
		}
		if err := t.Remember("skeleton:settled", got); err != nil {
			return false, err
		}
		sk = got
	}
	e.adopt(sk, s)
	if !t.Recall("settled:diff", &changed) {
		diff, err := e.fx.PlanDiff(QuestionsName(st.ID))
		if err != nil {
			return false, err
		}
		if changed = diff != ""; changed {
			if err := e.fx.Write(settledDiffFile, diff); err != nil {
				return false, err
			}
		}
		if err := t.Remember("settled:diff", changed); err != nil {
			return false, err
		}
	}
	return changed, nil
}

// settleText is the settle question: what the manager reads, the files by
// path, and the finding ids it has to name.
func (e *engine) settleText() string {
	st := e.st
	var found []string
	for _, f := range st.Findings {
		if f.Source == SourceSkeleton {
			found = append(found, f.ID)
		}
	}
	var b strings.Builder
	b.WriteString("Settle the skeleton after its question round.\n\nThe questions files, one a story:\n")
	for _, s := range st.Stories {
		fmt.Fprintf(&b, "- Story %s: %s\n", s.ID, filepath.Join(st.Drafts, questionsFile(s.ID)))
	}
	fmt.Fprintf(&b, "\nThe skeleton review, its findings numbered: %s\n", filepath.Join(st.Drafts, skeletonFindingsFile))
	if len(found) > 0 {
		fmt.Fprintf(&b, "Report a SETTLED: or CLOSE: line for each of %s.\n", strings.Join(found, ", "))
	} else {
		b.WriteString("The review found nothing to settle.\n")
	}
	b.WriteString("A SPLIT: line names every split the skeleton now holds, including one you made in an earlier round of this question.\n")
	return b.String()
}

// settledFile is findings/skeleton.md with the settlement under it: for each
// finding what was done, or why it was closed.
func (e *engine) settledFile(s settlement, owner bool) string {
	var b strings.Builder
	b.WriteString(e.reviewFile)
	b.WriteString("\n## The settlement\n\n")
	for _, f := range e.st.Findings {
		if f.Source != SourceSkeleton {
			continue
		}
		switch {
		case owner:
			fmt.Fprintf(&b, "%s: settled by the owner, by hand\n", f.ID)
		case s.Closed[f.ID] != "":
			fmt.Fprintf(&b, "%s: closed: %s\n", f.ID, s.Closed[f.ID])
		default:
			fmt.Fprintf(&b, "%s: settled: %s\n", f.ID, s.Settled[f.ID])
		}
	}
	return b.String()
}

// adopt sets the story list to sk's, the settled skeleton's. A story that was
// in the start list keeps its row; a split's first half takes the story's row
// and drafter, and its second half, like any id the start list lacked, is
// new, with no drafter. The settlement's counts go to the rows: a settled
// finding to the stories it names, a split to both halves.
func (e *engine) adopt(sk Skeleton, s settlement) {
	st := e.st
	rows := map[string]Row{}
	for _, old := range st.Stories {
		rows[old.ID] = old.Row
	}
	e.splits = s.Splits
	for _, sp := range s.Splits {
		if _, there := rows[sp.A]; there {
			continue
		}
		rows[sp.A] = rows[sp.Story]
		if d := e.drafters[sp.Story]; d != nil {
			e.drafters[sp.A] = &drafterRun{name: d.name, report: d.report}
		}
	}
	st.Stories = make([]Story, 0, len(sk.Stories))
	for _, en := range sk.Stories {
		ns := en.Story()
		ns.Row = rows[en.ID]
		if ns.Row.Review == "" {
			ns.Row.Review = "pending"
		}
		st.Stories = append(st.Stories, ns)
	}
	for id := range s.Settled {
		if f := st.findingByID(id); f != nil {
			for _, sid := range f.Stories {
				if story := e.story(sid); story != nil {
					story.Row.Settled++
				}
			}
		}
	}
	for _, sp := range s.Splits {
		for _, id := range []string{sp.A, sp.B} {
			if story := e.story(id); story != nil {
				story.Row.Settled++
			}
		}
	}
}
