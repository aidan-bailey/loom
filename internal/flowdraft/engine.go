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

	// checks counts the batches of questions the checks have asked, from 1:
	// the keys check:<pass>:<who> and premise:<pass>:<line> hold it.
	checks int
	// jm is the join map of the plan as it was last joined.
	jm JoinMap
	// premiseLog is findings/premises.md as the checks have written it.
	premiseLog string
	// forms counts the form questions asked about each story, for their keys.
	forms map[string]int
	// reviews is each story's findings/review-S<id>.md as written.
	reviews map[string]string
	// rechecked is the ids of the findings the risk re-check raised, in
	// order: askOpen gives its Minor ones to a fixer with no card.
	rechecked []string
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
		Redo:    true,
		Tags:    []string{"SETTLED:", "CLOSE:", "SPLIT:", "FIX:", "WAVE:"},
		Managed: managed,
		Answers: flowcore.CheckDraftAnswer,
		Brief: func(q flowcore.Question, answers string, earlier string) string {
			return managerBrief(st, q, answers, earlier)
		},
		AdviceBrief: func(q flowcore.Question, answers string) string {
			return adviceBrief(st, q, answers)
		},
		Before: func(t *flowcore.Track, name string) error { return e.fx.KeepPlan(name) },
		Check:  e.check,
		Drop:   func(first string, last string) (string, error) { return e.fx.DropPlanEdit(first, last) },
	}
}

// managed reports whether the manager is asked about a question of kind in a
// draft: the run's kinds, and the draft's settle, triage, plan-check and form.
// open-finding is the owner's, with the manager's advice (Judge.Advise).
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
	changed, err := e.settle(t)
	if err != nil {
		return err
	}
	if err := e.drafting(t, changed); err != nil {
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

// finish is what follows the drafting: the join and check, the reviews, the
// fix round, the commit.
func (e *engine) finish(t *flowcore.Track) error {
	if err := e.checkStep(t); err != nil {
		return err
	}
	if err := e.reviewStep(t); err != nil {
		return err
	}
	if err := e.fixRound(t); err != nil {
		return err
	}
	return e.commit(t)
}

// fixRound is the fix round, once: it saves the plan (the triage's entry
// findings are fixed only when the round changed it), then the triage, the
// fixers and the leftover, the join and check, the wave, the join and check
// again, the risk re-check, and one question for each finding still open but
// the Minor ones the re-check raised, which go to a fixer with no card. The
// phase is fixing.
func (e *engine) fixRound(t *flowcore.Track) error {
	e.st.Phase = PhaseFixing
	var kept bool
	if !t.Recall("fix:kept", &kept) {
		if err := e.fx.KeepPlan(fixRoundName(e.st.ID)); err != nil {
			return err
		}
		if err := t.Remember("fix:kept", true); err != nil {
			return err
		}
	}
	for _, step := range []func(*flowcore.Track) error{e.fixStage, e.checkStep, e.fixWave, e.checkStep, e.riskRecheck, e.askOpen} {
		if err := step(t); err != nil {
			return err
		}
	}
	e.st.Phase = PhaseFixing
	e.derive()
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
