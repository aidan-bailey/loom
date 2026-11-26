package flowdraft

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// The bounds of a draft (spec P11).
const (
	// maxRounds is how many rounds a managed question has: the fifth takes
	// only stop or continue, with no manager call.
	maxRounds = 5
	// maxGapPasses is how many passes of answers a wave's drafters get.
	maxGapPasses = 3
)

// engine is one pass of the draft procedure over a state. It replays: every
// step has a deterministic name and a memoized result (flowcore.Engine), so a
// restarted engine runs the procedure again and only the first unfinished
// step does anything.
type engine struct {
	st      *State
	fx      Effects
	core    *flowcore.Engine
	judge   *flowcore.Judge
	profile string

	// drafters is each story's latest drafter step and its report, this pass.
	drafters map[string]*drafterRun
	// reviewFile is the text of findings/skeleton.md before the settlement.
	reviewFile string
	// splits are the splits the settlement accepted.
	splits []Split
}

// drafterRun is a story's drafter step and the report it ended with.
type drafterRun struct {
	name   string
	report flowcore.Report
}

// Run drives st until it parks or ends, saving it after every step. It
// returns nil when st has parked or ended, and otherwise the error it could
// not get past (a lost daemon, a file it can't write), with st left running
// for `loom flow draft resume`. It ends the state itself as flowrun.Run does:
// the final status, End when it is empty, the last save.
func Run(st *State, fx Effects) error { return newEngine(st, fx).start() }

// newEngine is an engine over st; every effect it asks for is fx's. The
// draft passes the judge's Ask and Replayed as its hooks as they are: it has
// no lane track. A round past the fourth is answered by the owner alone, so
// judged leaves it out.
func newEngine(st *State, fx Effects) *engine {
	e := &engine{st: st, fx: fx, drafters: map[string]*drafterRun{}}
	e.judge = e.newJudge()
	e.core = flowcore.New(&st.Common, fx, flowcore.Hooks{
		Save:      func() error { return fx.Save(st) },
		Asked:     e.asked,
		CheckTree: e.treeChecked,
		Judge:     e.judged,
		Replayed:  e.judge.Replayed,
		Stepped:   func() { st.AutoResumed = false },
	})
	return e
}

// newJudge is the draft's side of a manager step (spec §4 to §6, P2, P5): the
// plan is the skeleton, which stays edited and uncommitted until the last
// step (Open), the manager's kinds are the draft's, a step's plan is copied
// first (KeepPlan) and a rejected edit dropped to that copy (DropPlanEdit),
// the settlement's lines are kept in the verdict, and nothing lands.
func (e *engine) newJudge() *flowcore.Judge {
	st := e.st
	return &flowcore.Judge{
		Plan:    st.Plan,
		Spec:    st.Spec,
		Open:    true,
		Tags:    []string{"SETTLED:", "CLOSE:", "SPLIT:", "FIX:", "WAVE:"},
		Managed: managed,
		Brief: func(q flowcore.Question, answers string, earlier string) string {
			return managerBrief(st, q, answers, earlier)
		},
		Before: func(t *flowcore.Track, name string) error { return e.fx.KeepPlan(name) },
		Check:  e.check,
		Drop:   func(first string, last string) (string, error) { return e.fx.DropPlanEdit(first, last) },
	}
}

// managed reports whether the manager is asked about a question of kind in a
// draft: the run's kinds, and the draft's settle, triage, plan-check and form.
// open-finding goes straight to the owner.
func managed(kind string) bool {
	switch kind {
	case flowcore.KindSettle, flowcore.KindTriage, flowcore.KindPlanCheck, flowcore.KindForm:
		return true
	}
	return flowcore.Managed(kind)
}

// asked sets the story a question belongs to from the track's, unless the
// question names one.
func (e *engine) asked(t *flowcore.Track, q *flowcore.Question, counted bool) {
	if q.Story == "" {
		q.Story = t.Cur
	}
}

// judged is the manager's answer to q (Judge.Ask: a managed kind, in a draft
// with a spec). A question at its last round (q.Last, which decide sets) goes
// to the owner with no manager call, whatever its kind and whatever its key
// ends in: a needs-context key, ctx:<step>:<pass>:<round>, has a number of
// its own before the round's.
func (e *engine) judged(t *flowcore.Track, q *flowcore.Question) (string, error) {
	if q.Last {
		return "", nil
	}
	return e.judge.Ask(t, q)
}

// treeChecked is the check before a fresh dispatch of agent run name: it
// looks at every path but the plan file, which the draft leaves edited until
// its last step. A path besides the plan parks as tree-moved, for the owner.
func (e *engine) treeChecked(t *flowcore.Track, name string) error {
	dirty, err := e.fx.Dirty()
	if err != nil {
		return err
	}
	var strays []string
	for _, p := range dirty {
		if p != e.st.Plan {
			strays = append(strays, p)
		}
	}
	if len(strays) == 0 {
		return nil
	}
	a, err := t.Ask(flowcore.Question{Key: "tree:" + name, Kind: flowcore.KindTreeMoved, Paths: strays,
		Text: fmt.Sprintf("The tree has changes besides the plan, which the draft leaves edited until its last step (%s), before it starts %s", strings.Join(strays, ", "), name)})
	if err != nil {
		return err
	}
	if a == flowcore.WordStop {
		return flowcore.ErrStopped
	}
	_, err = t.HeadAt("tree:" + name)
	return err
}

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

// start runs the procedure and ends the state: a pass that ran off the end of
// the procedure is a done draft, a stopped one a stopped draft, and a pass
// that parked is left parked.
func (e *engine) start() error {
	st := e.st
	st.Status, st.Question, st.Why = flowcore.Running, nil, ""
	st.Phase, st.Notes, st.Findings = "", nil, nil
	err := e.core.Run(e.run)
	switch {
	case errors.Is(err, flowcore.ErrParked):
		return nil
	case errors.Is(err, flowcore.ErrStopped):
		return e.end(flowcore.Stopped)
	case err != nil:
		return err
	}
	return e.end(flowcore.Done)
}

// end sets the state's final status and its end time, when it has none, and
// saves it.
func (e *engine) end(status string) error {
	e.st.Status, e.st.Question = status, nil
	if e.st.End == "" {
		e.st.End = time.Now().UTC().Format(time.RFC3339)
	}
	return e.fx.Save(e.st)
}

// run is the draft's procedure on the main track.
func (e *engine) run(t *flowcore.Track) error {
	if err := e.begin(t); err != nil {
		return err
	}
	if err := e.questionRound(t); err != nil {
		return err
	}
	if _, err := e.settle(t); err != nil {
		return err
	}
	return e.finish(t)
}

// begin saves the profile block and takes the skeleton the draft starts from,
// once each (the memos profile and skeleton:start), and sets the stories to
// that start list, whatever the plan says now: the question round forks over
// it on every pass.
func (e *engine) begin(t *flowcore.Track) error {
	e.st.Phase = PhaseQuestions
	var profile string
	if !t.Recall("profile", &profile) {
		var err error
		if profile, err = e.fx.Profile(); err != nil {
			return err
		}
		if err := t.Remember("profile", profile); err != nil {
			return err
		}
	}
	e.profile = profile
	var sk Skeleton
	if !t.Recall("skeleton:start", &sk) {
		got, fails, err := e.fx.Skeleton()
		if err != nil {
			return err
		}
		if fails != "" {
			return fmt.Errorf("the skeleton check fails, and a draft starts from a skeleton that passes it:\n%s", strings.TrimSpace(fails))
		}
		if err := t.Remember("skeleton:start", got); err != nil {
			return err
		}
		sk = got
	}
	e.setStories(sk)
	return nil
}

// setStories sets the story list to sk's entries, each with an empty row
// whose plan review is pending.
func (e *engine) setStories(sk Skeleton) {
	e.st.Stories = make([]Story, 0, len(sk.Stories))
	for _, en := range sk.Stories {
		s := en.Story()
		s.Row.Review = "pending"
		e.st.Stories = append(e.st.Stories, s)
	}
}

// finish is the end of what this story drafts: Story 5 replaces it with the
// join and check, the reviews, the fix round and the commit. It leaves the
// phase checking.
func (e *engine) finish(t *flowcore.Track) error {
	e.derive()
	e.st.Phase = PhaseChecking
	return nil
}

// derive sets each story's Row.Findings from the open findings that name it.
// Call it after changing findings.
func (e *engine) derive() {
	for i := range e.st.Stories {
		s := &e.st.Stories[i]
		s.Row.Findings = 0
		for _, f := range e.st.Findings {
			if f.State == FindingOpen && slices.Contains(f.Stories, s.ID) {
				s.Row.Findings++
			}
		}
	}
}

// scope is what a story's drafter's package rules cover: its Files.
func (e *engine) scope(s *Story) flowcore.Scope { return flowcore.Scope{Files: s.Files} }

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
