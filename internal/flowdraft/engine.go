package flowdraft

import (
	"errors"
	"fmt"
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
