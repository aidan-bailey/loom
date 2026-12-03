package flowcore

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

// ManagerAttempts is how many times a question goes to the manager: the
// second carries the first's failure (spec §5).
const ManagerAttempts = 2

// ManagerContinues is how many times a manager step that ends at TURN_CAP is
// resumed with "continue" before it counts as unfinished (P2): a settlement
// edits more than a judgement does, and the manager's turn pin stays as it is.
const ManagerContinues = 2

const (
	turnCap      = "TURN_CAP"
	continueText = "Continue from where you stopped, and end with your report."
)

// MgrStep is the name of the manager's attempt n at the question key: a pure
// function of the key and the attempt, never of a per-pass count, since a
// replay skips every answered question. <id>-, then scope (the host's: s<id>-
// in a story, final- in the final round, "" outside both), then mgr-<the first
// 8 hex digits of the key's SHA-256>-<n>.
func MgrStep(id string, scope string, key string, n int) string {
	h := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%s-%smgr-%x-%d", id, scope, h[:4], n)
}

// Judge is a host's side of a manager step (spec §4–§6): the engine asks the
// flow:manager agent about a question the host would otherwise park on, reads
// what it left behind, and either answers the question with the manager's
// decision or readies it for the owner's card. A host builds one and passes
// its Ask and Replayed as Hooks.Judge and Hooks.Replayed (the run wraps them
// to leave a lane track's questions to the owner; the draft passes them as
// they are). Every stage of an attempt is memoized before the next one runs,
// so a restarted engine takes the same path and asks nothing twice.
type Judge struct {
	// Plan is the repo-relative file the manager may edit.
	Plan string
	// Spec is the repo-relative spec; "" makes Ask return "" at once.
	Spec string
	// Open says the plan file is uncommitted throughout (the draft): a
	// rejected edit is always dropped, an accepted one is never judged by
	// whether Dirty gained the plan, and a step whose verdict is an OWNER:
	// hand-over is not passed to Check, its edit kept for the next round (an
	// edit an earlier attempt of the question left failing Check is dropped
	// first). A step that did not finish, or whose report has neither an
	// answer nor a hand-over, is no hand-over.
	Open bool
	// Tags are the tags Verdict.Lines keeps, each with its colon as TagLine
	// takes it ("SETTLED:").
	Tags []string
	// Managed names the kinds this host's manager answers; nil is Managed. Ask
	// returns "" at once for any other kind, and Replayed records an owner's
	// answer in the spec only for these.
	Managed func(kind string) bool
	// Scope is the scope of a step's name for the track's question: "s3-",
	// "final-" or "". Nil is "".
	Scope func(t *Track) string
	// Brief is the manager step's brief for q: answers is the spec's
	// `## Answers` text, earlier the failure a second attempt is told of, or
	// "". Nil is the question's text alone.
	Brief func(q Question, answers string, earlier string) string
	// Before is called before each attempt's step is started, and not again
	// on a replay that finds the step's verdict memoized. It is called again
	// on a restart that finds the step's first report (mgrfirst:) but not its
	// verdict (mgr:), so it must be idempotent.
	Before func(t *Track, name string) error
	// Answers checks the manager's ANSWER: against the question's kind: the
	// word it is, or "" for text, and the error that refuses it. Nil is
	// CheckAnswer.
	Answers func(kind, answer string) (string, error)
	// Check is what the host makes of the plan after a step whose only change
	// is the plan: problem is "" when it holds, else the failure the next
	// attempt is told of; kept are lines for the notes. Nil holds always.
	Check func(t *Track, q Question, v Verdict) (problem string, kept []string, err error)
	// Land lands an accepted edit of the plan: the head after a commit, or "".
	// Nil lands nothing.
	Land func(t *Track, q Question) (head string, err error)
	// Drop saves and drops the rejected edit and is where it was saved; first
	// and last are the names of the question's first and last manager steps.
	// Nil drops nothing.
	Drop func(first string, last string) (saved string, err error)
	// AdviceBrief is the brief of an advice step (Advise) for q, a question
	// the owner decides: answers is the spec's `## Answers` text. Nil makes
	// Advise ask nothing.
	AdviceBrief func(q Question, answers string) string
	// Redo says an owner's text answer goes back to the manager (the draft's
	// rounds, whose next round applies it): a question the judge gives up on
	// over form alone is offered a ready redo answer (RedoText). Without it
	// (the run, where an owner's text goes to the developer) the card offers
	// the manager's own answer instead, when its question takes it.
	Redo bool
}

// check is the host's check of an answer to kind: Answers, else CheckAnswer.
func (j *Judge) check(kind, answer string) (string, error) {
	if j.Answers != nil {
		return j.Answers(kind, answer)
	}
	return CheckAnswer(kind, answer)
}

// options is opts as q's card offers them: each one whose answer q takes,
// never stop (the card's own button), and on a draft's last round only
// continue, the one answer there that is not stop.
func (j *Judge) options(q Question, opts []Option) []Option {
	var out []Option
	for _, o := range opts {
		switch {
		case o.Answer == "" || o.Answer == WordStop:
			continue
		case q.Last:
			if o.Answer != WordContinue {
				continue
			}
		default:
			if _, err := j.check(q.Kind, o.Answer); err != nil {
				continue
			}
		}
		out = append(out, o)
	}
	return out
}

// RedoText is the ready answer to a question the judge gave up on over form
// alone (spec 2026-12-02 §4): keep the settlement of the manager's step
// (report, its report), re-apply the edit the engine saved (saved), and fix
// problem. A clause whose path is "" is left out.
func RedoText(step, report, saved, problem string) string {
	var b strings.Builder
	b.WriteString("Redo: keep your settlement from " + step)
	if report != "" {
		b.WriteString(" (its report " + report + ")")
	}
	if saved != "" {
		b.WriteString(", re-apply " + saved)
	}
	b.WriteString(", and fix: " + oneLine(problem))
	return b.String()
}

// managed reports whether this host's manager answers kind.
func (j *Judge) managed(kind string) bool {
	if j.Managed != nil {
		return j.Managed(kind)
	}
	return Managed(kind)
}

// step is the name of the manager's attempt n at key on track t.
func (j *Judge) step(t *Track, key string, n int) string {
	scope := ""
	if j.Scope != nil {
		scope = j.Scope(t)
	}
	return MgrStep(t.st.ID, scope, key, n)
}

// Commit commits path alone with subject (what is "spec" or "plan", for the
// question's key) and is its head. A commit a hook refuses asks commit-failed
// as commit:<what>:<key>:<n>, n counting the refusals from 1 so that a
// memoized retry never answers the next one: retry commits again, stop stops.
func (j *Judge) Commit(t *Track, key string, what string, path string, subject string) (string, error) {
	for c := 1; ; c++ {
		qk := fmt.Sprintf("commit:%s:%s:%d", what, key, c)
		var prior string
		if t.Recall("q:"+qk, &prior) {
			if prior == WordStop {
				return "", ErrStopped
			}
			continue // retry: commit again
		}
		cm, err := t.fx.Commit(path, subject)
		if err != nil {
			return "", err
		}
		if cm.Refused == "" {
			return cm.Head, nil
		}
		_, err = t.AskNested(Question{Key: qk, Kind: KindCommitFailed,
			Text: fmt.Sprintf("A hook refused the commit of the %s (%s); the end of its output:\n%s", what, path, strings.TrimSpace(cm.Refused))})
		return "", err // ErrParked: the question is the owner's
	}
}

// AmendSpec records text, the manager's amendment or the owner's answer (who
// says which), in the spec's answers and commits the spec, memoized as
// head:amend:<key> and then amend:<key>: a replay finds the commit and takes
// its head. The entry is one line (the Effects contract).
func (j *Judge) AmendSpec(t *Track, q Question, who string, text string) error {
	var done bool
	if t.Recall("amend:"+q.Key, &done) {
		var h string
		if t.Recall("head:amend:"+q.Key, &h) && h != "" {
			t.Head = h
		}
		return nil
	}
	story := ""
	if q.Story != "" {
		story = ", Story " + q.Story
	}
	entry := fmt.Sprintf("- %s (%s%s): %s -- %s: %s", q.Key, q.Kind, story, oneLine(q.Text), who, oneLine(text))
	if err := t.fx.AmendSpec(entry); err != nil {
		return err
	}
	head, err := j.Commit(t, q.Key, "spec", j.Spec, "docs(flow): record the answer to "+q.Key+" in the spec")
	if err != nil {
		return err
	}
	if head != "" {
		t.Head = head
	}
	if err := t.Remember("head:amend:"+q.Key, head); err != nil {
		return err
	}
	return t.Remember("amend:"+q.Key, true)
}

// oneLine is s on one line, its white space collapsed.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// added is the paths in after that before does not hold, once each.
func added(after, before []string) []string {
	var out []string
	for _, p := range after {
		if !slices.Contains(before, p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// problemMemo is what the engine found wrong with a manager step's plan
// edit, memoized as problem:<key>:<n>: Text is the failure ("" for none),
// PlanOpen that the plan file is still edited and uncommitted, Kept the
// lines the host's Check says it kept, and Saved where a hand-over dropped
// the edit an earlier attempt left failing Check ("" for none).
type problemMemo struct {
	Text     string   `json:"text,omitempty"`
	PlanOpen bool     `json:"plan_open,omitempty"`
	Kept     []string `json:"kept,omitempty"`
	Saved    string   `json:"saved,omitempty"`
}

// attempted is one manager attempt as the engine read it.
type attempted struct {
	name string      // the step's name
	n    int         // its number
	v    Verdict     // what it reported
	path string      // its report, for a card when it said nothing readable
	hand bool        // the verdict is an OWNER: hand-over, not a failure to answer
	pm   problemMemo // what was wrong with its plan edit
}

// Ask asks the manager about q, a kind this host's manager answers, in a run
// with a spec, up to ManagerAttempts times (spec §4). It is the answer when
// the manager gave one, recorded (and in the spec when it had an AMEND:);
// otherwise "" with q's Ask, Reading and Recommend (and Paths) filled in, for
// the track to park on. It is Hooks.Judge.
func (j *Judge) Ask(t *Track, q *Question) (string, error) {
	if j.Spec == "" || !j.managed(q.Kind) {
		return "", nil
	}
	earlier, carried := "", false
	for n := 1; ; n++ {
		a, err := j.attempt(t, *q, n, earlier, carried)
		if err != nil {
			return "", err
		}
		for _, k := range a.pm.Kept {
			t.Note(k)
		}
		problem := a.pm.Text
		switch {
		case problem == "":
			return j.verdict(t, q, a)
		case n < ManagerAttempts:
			earlier, carried = problem, a.pm.PlanOpen
		default:
			return "", j.giveUp(t, q, a, problem)
		}
	}
}

// Verdict is the verdict of the attempt Ask accepted for the question key,
// read from its mgr: memo (mgrok: names the attempt): the lines a host reads
// after Ask, or on a later pass that finds the question answered. It is false
// when the manager did not answer the question: the owner did, the manager
// handed it over, or it was never asked. A rejected attempt's lines are
// never returned.
func (j *Judge) Verdict(t *Track, key string) (Verdict, bool) {
	var n int
	if !t.Recall("mgrok:"+key, &n) {
		return Verdict{}, false
	}
	var v Verdict
	if !t.Recall(fmt.Sprintf("mgr:%s:%d", key, n), &v) {
		return Verdict{}, false
	}
	return v, true
}

// attempt is the manager's attempt n at q, each stage memoized under the
// question's key and n before the next one runs (a replay takes the same
// path): mgrdirty: and mgrhead: what was changed and where HEAD stood before
// the step, mgr: its verdict (mgrpath: its report's path, mgrhand: that it
// hands the question to the owner), changed: the paths
// it added, mgrseen: where HEAD stood after it, then problem: and after: what
// the engine made of its plan edit (afterStep). earlier is the failure the
// attempt is told of; carried says the plan was left edited and uncommitted
// by the attempt before.
func (j *Judge) attempt(t *Track, q Question, n int, earlier string, carried bool) (attempted, error) {
	name := j.step(t, q.Key, n)
	suffix := fmt.Sprintf("%s:%d", q.Key, n)
	a := attempted{name: name, n: n}
	var before []string
	if !t.Recall("mgrdirty:"+suffix, &before) {
		var err error
		if before, err = t.fx.Dirty(); err != nil {
			return a, err
		}
		if err := t.Remember("mgrdirty:"+suffix, before); err != nil {
			return a, err
		}
	}
	var headBefore string
	if !t.Recall("mgrhead:"+suffix, &headBefore) {
		var err error
		if headBefore, err = t.fx.Head(t.Dir); err != nil {
			return a, err
		}
		if err := t.Remember("mgrhead:"+suffix, headBefore); err != nil {
			return a, err
		}
	}
	if t.Recall("mgr:"+suffix, &a.v) {
		t.Recall("mgrpath:"+suffix, &a.path)
		t.Recall("mgrhand:"+suffix, &a.hand)
	} else {
		r, err := j.run(t, q, name, earlier)
		if err != nil {
			return a, err
		}
		a.v, a.hand = j.verdictOf(r)
		a.path = r.Path
		if a.path != "" {
			if err := t.Remember("mgrpath:"+suffix, a.path); err != nil {
				return a, err
			}
		}
		if a.hand {
			if err := t.Remember("mgrhand:"+suffix, true); err != nil {
				return a, err
			}
		}
		if err := t.Remember("mgr:"+suffix, a.v); err != nil {
			return a, err
		}
	}
	var changed []string
	if !t.Recall("changed:"+suffix, &changed) {
		after, err := t.fx.Dirty()
		if err != nil {
			return a, err
		}
		changed = added(after, before)
		if err := t.Remember("changed:"+suffix, changed); err != nil {
			return a, err
		}
	}
	var headAfter string
	if !t.Recall("mgrseen:"+suffix, &headAfter) {
		var err error
		if headAfter, err = t.fx.Head(t.Dir); err != nil {
			return a, err
		}
		if err := t.Remember("mgrseen:"+suffix, headAfter); err != nil {
			return a, err
		}
	}
	var head string
	if t.Recall("after:"+suffix, &head) {
		t.Recall("problem:"+suffix, &a.pm)
		if head != "" {
			t.Head = head
		}
		var h string
		if t.Recall("head:tree:"+name, &h) {
			t.Head = h
		}
		return a, nil
	}
	moved := ""
	if headAfter != headBefore { // the manager's git guard can be bypassed (spec §5)
		moved = fmt.Sprintf("HEAD moved from %s to %s during the step", headBefore, headAfter)
	}
	refused := "" // an answer the question's kind refuses is a failed attempt like a failed check
	if a.v.Answer != "" {
		check := j.Answers
		if check == nil {
			check = CheckAnswer
		}
		if _, err := check(q.Kind, a.v.Answer); err != nil {
			refused = "your ANSWER: is refused: " + err.Error()
		}
	}
	pm, head, err := j.afterStep(t, q, name, a.v, a.hand, changed, moved, carried, refused)
	if err != nil {
		return a, err
	}
	a.pm = pm
	if err := t.Remember("problem:"+suffix, pm); err != nil {
		return a, err
	}
	if err := t.Remember("after:"+suffix, head); err != nil {
		return a, err
	}
	if head != "" {
		t.Head = head
	}
	return a, nil
}

// run is the manager step name: its run is listed in the state's agents and
// saved before it starts, so a cancel, the record and the board see it, the
// host's Before runs, and the step's report is what its run ends with, past a
// usage limit or an API error (outlast). The report the step first ended with
// is memoized (mgrfirst:) before anything is resumed: after a restart the
// effect follows the run to its latest report, and the resumes a replay
// retraces (resume:<name>:<n>) are counted from the first one's.
func (j *Judge) run(t *Track, q Question, name string, earlier string) (Report, error) {
	return j.runStep(t, name, true, t.fx.Manager, func(answers string) string {
		if j.Brief != nil {
			return j.Brief(q, answers, earlier)
		}
		return q.Text
	})
}

// runStep is run for a step started with start (Effects.Manager or
// Effects.Advisor) and the brief brief makes of the spec's answers; before
// says whether the host's Before runs, which an advice step, which edits
// nothing, skips.
func (j *Judge) runStep(t *Track, name string, before bool, start func(name, brief string) (Report, error), brief func(answers string) string) (Report, error) {
	if !slices.Contains(t.st.Agents, name) {
		t.st.Agents = append(t.st.Agents, name)
		if err := t.h.Save(); err != nil {
			return Report{}, err
		}
	}
	if before && j.Before != nil {
		if err := j.Before(t, name); err != nil {
			return Report{}, err
		}
	}
	answers, err := t.fx.Answers()
	if err != nil {
		return Report{}, err
	}
	text := brief(answers)
	var r Report
	if !t.Recall("mgrfirst:"+name, &r) {
		if err := t.Wait(func() (err error) { r, err = start(name, text); return err }); err != nil {
			return r, err
		}
		if err := t.Remember("mgrfirst:"+name, r); err != nil {
			return r, err
		}
	}
	if r, err = t.outlast(name, r); err != nil {
		return r, err
	}
	// A step that ended at its turn cap is resumed, up to ManagerContinues
	// times, each resume memoized as any is. The agent-run effect follows an
	// answer already queued with the same text instead of resuming, so the
	// second continue's text differs from the first's.
	for c := 0; r.Status == turnCap && c < ManagerContinues; c++ {
		text := continueText
		if c > 0 {
			text = fmt.Sprintf("%s (continue %d of %d)", continueText, c+1, ManagerContinues)
		}
		if r, err = t.Resume(name, text); err != nil {
			return r, err
		}
	}
	return r, nil
}

// afterStep is what the engine makes of what a manager step left (spec §5).
// j.Plan and j.Spec are repo-relative, clean paths, compared with Dirty's
// paths as they are. Any path but the plan changed, or a HEAD that moved
// during the step (moved: the manager's git guard can be bypassed), asks
// tree-moved, and the engine changes none of it, the plan edit with it; after
// the owner's continue a refused answer (refused) is still the attempt's
// problem, with the plan edit open as it is below. Else a refused answer ends
// the attempt with the plan edit left open, uncommitted, for the next attempt
// or the drop. Under Open a verdict that hands the question to the owner
// (hand: an OWNER: report, not a step that did not finish or a report that
// does not read) is not checked: its edit is kept for the next round, unless
// an earlier attempt of the question (carried) left an edit failing Check, and
// then that edit is dropped first, its path the problem's Saved. Else the host's Check
// runs on the plan, whether or not it was edited (a crash between the plan's
// commit and the save leaves it clean), and the plan is landed (Land) when
// the step edited it (changed), the attempt before left it edited and
// uncommitted (carried), or the host's plan is open throughout. It is the
// step's problem and the head after the plan's commit ("" when it made none).
func (j *Judge) afterStep(t *Track, q Question, name string, v Verdict, hand bool, changed []string, moved string, carried bool, refused string) (problemMemo, string, error) {
	open := j.Open || slices.Contains(changed, j.Plan) || carried
	var strays []string
	for _, p := range changed {
		if p != j.Plan {
			strays = append(strays, p)
		}
	}
	if len(strays) > 0 || moved != "" {
		var why []string
		if moved != "" {
			why = append(why, moved)
		}
		if len(strays) > 0 {
			why = append(why, "it changed "+strings.Join(strays, ", "))
		}
		a, err := t.AskNested(Question{Key: "tree:" + name, Kind: KindTreeMoved,
			Text: fmt.Sprintf("The manager's step %s left what the engine cannot account for, and the engine changed none of it: %s", name, strings.Join(why, "; "))})
		if err != nil {
			return problemMemo{}, "", err
		}
		if a == WordStop {
			return problemMemo{}, "", ErrStopped
		}
		if _, err = t.HeadAt("tree:" + name); err != nil {
			return problemMemo{}, "", err
		}
		if refused != "" { // a refused answer is never the answer, whatever else the step did
			return problemMemo{Text: refused, PlanOpen: open}, "", nil
		}
		return problemMemo{}, "", nil
	}
	if refused != "" {
		return problemMemo{Text: refused, PlanOpen: open}, "", nil
	}
	if j.Open && hand {
		if !carried {
			return problemMemo{PlanOpen: true}, "", nil
		}
		saved, err := j.dropped(t, q.Key, name)
		if err != nil {
			return problemMemo{}, "", err
		}
		return problemMemo{Saved: saved}, "", nil
	}
	var kept []string
	if j.Check != nil {
		problem, k, err := j.Check(t, q, v)
		if err != nil {
			return problemMemo{}, "", err
		}
		if problem != "" {
			return problemMemo{Text: problem, PlanOpen: open}, "", nil
		}
		kept = k
	}
	pm := problemMemo{Kept: kept}
	if !open || j.Land == nil {
		return pm, "", nil
	}
	head, err := j.Land(t, q)
	return pm, head, err
}

// verdictOf is the verdict a manager run's report comes to: its lines; or,
// for a run that did not finish or a report that does not read, a verdict
// with no answer and no question, whose Reading says why; an ANSWER: stop,
// which is the owner's alone (spec §6), becomes an owner question. hand is
// true for a verdict that hands the question to the owner (an OWNER: report,
// an empty one too, and the stop above) and false for a failure to answer.
func (j *Judge) verdictOf(r Report) (v Verdict, hand bool) {
	if !r.Done() {
		why := r.Why
		if why == "" {
			why = "it reported " + r.Status
		}
		return Verdict{Reading: "the manager's run did not finish: " + why}, false
	}
	v, err := ParseVerdict(r.Text, j.Tags)
	if err != nil {
		return Verdict{Reading: "the manager's report can't be read: " + err.Error()}, false
	}
	if v.Answer == WordStop {
		return Verdict{Ask: "The manager would stop the run, which only the owner decides.", Reading: v.Reading, Recommend: WordStop}, true
	}
	return v, v.Answer == ""
}

// verdict settles q from a clean attempt: the manager's answer, recorded
// (and in the spec when it has an AMEND:), after the attempt is named as the
// accepted one (mgrok:), or "" with q's wording for the owner's card.
func (j *Judge) verdict(t *Track, q *Question, a attempted) (string, error) {
	v := a.v
	if v.Answer == "" {
		q.Ask, q.Reading, q.Recommend = v.Ask, v.Reading, v.Recommend
		q.Context, q.Options, q.Manager = v.Context, j.options(*q, v.Options), a.name
		if v.Ask == "" && v.Reading != "" && a.path != "" {
			q.Paths = append(slices.Clone(q.Paths), a.path) // a run that said nothing readable: its report
		}
		if a.pm.Saved != "" {
			q.Paths = append(slices.Clone(q.Paths), a.pm.Saved) // the edit an earlier attempt left failing Check
		}
		return "", nil
	}
	if err := t.Remember("mgrok:"+q.Key, a.n); err != nil {
		return "", err
	}
	if v.Amend != "" {
		if err := j.AmendSpec(t, *q, "manager", v.Amend); err != nil {
			return "", err
		}
	}
	if err := t.Answered(*q, v.Answer, FromManager); err != nil {
		return "", err
	}
	return v.Answer, nil
}

// giveUp readies q for the owner after a second failed attempt: the failure
// in Reading, the manager's last wording kept, its answer (when it gave one)
// as the recommendation, and the rejected plan edit saved and dropped.
func (j *Judge) giveUp(t *Track, q *Question, a attempted, problem string) error {
	var saved string
	if a.pm.PlanOpen {
		var err error
		if saved, err = j.dropped(t, q.Key, a.name); err != nil {
			return err
		}
		if saved != "" {
			q.Paths = append(slices.Clone(q.Paths), saved)
		}
	}
	q.Ask, q.Reading, q.Recommend = a.v.Ask, problem, a.v.Recommend
	if q.Recommend == "" {
		q.Recommend = a.v.Answer
	}
	q.Context, q.Manager = a.v.Context, a.name
	var opts []Option
	// The attempt's report read (an answer or a hand-over), so its problem
	// is one of form: a refused answer or a failed check, never a run that
	// did not finish.
	if read := a.v.Answer != "" || a.hand; read {
		switch {
		case j.Redo:
			opts = append(opts, Option{Answer: RedoText(a.name, a.path, saved, problem), Redo: true})
		case a.v.Answer != "":
			opts = append(opts, Option{Answer: a.v.Answer, Note: "the manager's answer; its plan edit was rejected: " + oneLine(problem)})
		}
	}
	q.Options = j.options(*q, append(opts, a.v.Options...))
	return nil
}

// advice is an advice step's memo (adv:<key>): its verdict and its report's
// path.
type advice struct {
	V    Verdict `json:"v"`
	Path string  `json:"path,omitempty"`
}

// Advise readies q, a question the host hands to the owner with no manager
// judgement (the draft's open-finding), with the manager's advice, in a run
// with a spec and an AdviceBrief, on the main track: one step named as q's
// first attempt (MgrStep), run read-only (Effects.Advisor), whose OWNER:
// report fills q's Ask, Context, Reading, Options and Recommend, and whose
// session a discussion of the card resumes (q.Manager). It never answers q:
// an ANSWER: the step gives anyway is offered as the first option and
// recommended. A step that did not finish, or whose report does not read,
// leaves the card with why in Reading and its report in Paths. The verdict is
// memoized (adv:<key>) before Advise returns, and a question already answered
// asks nothing, so a replay asks the manager once.
func (j *Judge) Advise(t *Track, q *Question) error {
	if j.Spec == "" || j.AdviceBrief == nil || t.forked {
		return nil
	}
	var answered string
	if t.Recall("q:"+q.Key, &answered) {
		return nil
	}
	name := j.step(t, q.Key, 1)
	var m advice
	if !t.Recall("adv:"+q.Key, &m) {
		asked := *q
		r, err := j.runStep(t, name, false, t.fx.Advisor, func(answers string) string { return j.AdviceBrief(asked, answers) })
		if err != nil {
			return err
		}
		m = advice{V: adviceOf(r), Path: r.Path}
		if err := t.Remember("adv:"+q.Key, m); err != nil {
			return err
		}
	}
	v, opts := m.V, m.V.Options
	if v.Answer != "" {
		opts = append([]Option{{Answer: v.Answer, Note: "the manager's answer"}}, opts...)
		if v.Recommend == "" {
			v.Recommend = v.Answer
		}
	}
	q.Ask, q.Context, q.Reading, q.Recommend = v.Ask, v.Context, v.Reading, v.Recommend
	q.Options, q.Manager = j.options(*q, opts), name
	if v.Ask == "" && v.Answer == "" && v.Reading != "" && m.Path != "" {
		q.Paths = append(slices.Clone(q.Paths), m.Path) // a step that said nothing readable: its report
	}
	return nil
}

// adviceOf is the verdict an advice step's report comes to: its lines, or for
// a run that did not finish or a report that does not read, a verdict whose
// Reading says why.
func adviceOf(r Report) Verdict {
	if !r.Done() {
		why := r.Why
		if why == "" {
			why = "it reported " + r.Status
		}
		return Verdict{Reading: "the manager's advice did not finish: " + why}
	}
	v, err := ParseVerdict(r.Text, nil)
	if err != nil {
		return Verdict{Reading: "the manager's advice can't be read: " + err.Error()}
	}
	return v
}

// dropped is the host's Drop for the question key, from its first manager
// step to last, memoized under the key: where it saved the edit.
func (j *Judge) dropped(t *Track, key string, last string) (string, error) {
	var saved string
	if t.Recall("drop:"+key, &saved) {
		return saved, nil
	}
	if j.Drop == nil {
		return "", nil
	}
	saved, err := j.Drop(j.step(t, key, 1), last)
	if err != nil {
		return "", err
	}
	return saved, t.Remember("drop:"+key, saved)
}

// Replayed is what the engine does when a question's answer comes from the
// memo (Hooks.Replayed): it takes the heads the manager's commits made, and
// records an owner's answer to a question this host's manager answers.
func (j *Judge) Replayed(t *Track, q Question, a string) error {
	j.restoreHeads(t, q.Key)
	return j.recordOwnerAnswer(t, q, a)
}

// restoreHeads sets the head the engine took for the question key, on a
// replay that skips the judge: a manager step's own tree decision, its plan's
// commit, the HEAD an answer took, and the spec's amendment, in that order.
func (j *Judge) restoreHeads(t *Track, key string) {
	var h string
	for n := 1; n <= ManagerAttempts; n++ {
		if t.Recall("head:tree:"+j.step(t, key, n), &h) && h != "" {
			t.Head = h
		}
		if t.Recall(fmt.Sprintf("after:%s:%d", key, n), &h) && h != "" {
			t.Head = h
		}
	}
	if t.Recall("took:"+key, &h) && h != "" {
		t.Head = h // the manager's own commits, taken with its answer
	}
	if t.Recall("head:amend:"+key, &h) && h != "" {
		t.Head = h
	}
}

// recordOwnerAnswer appends the owner's answer to a question this host's
// manager answers to the spec on the pass that reads it (spec §5), once: it is
// q's answer a, and a run with no spec, or an answer from another source,
// records none. Only a question this build asked the manager first (its
// mgrdirty: memo exists) records: a run from a build before the judge replays
// its owner answers too, and committing each into the spec before an
// in-flight agent is followed would move HEAD under that agent.
func (j *Judge) recordOwnerAnswer(t *Track, q Question, a string) error {
	if !j.managed(q.Kind) || j.Spec == "" || !j.askedManager(t, q.Key) {
		return nil
	}
	for i := len(t.st.Answers) - 1; i >= 0; i-- {
		if got := t.st.Answers[i]; got.Key == q.Key {
			if got.From != FromOwner {
				return nil
			}
			return j.AmendSpec(t, q, FromOwner, a)
		}
	}
	return nil
}

// askedManager reports whether the judge ran a manager attempt at key: its
// first memo, mgrdirty:, exists for an attempt.
func (j *Judge) askedManager(t *Track, key string) bool {
	for n := 1; n <= ManagerAttempts; n++ {
		var before []string
		if t.Recall(fmt.Sprintf("mgrdirty:%s:%d", key, n), &before) {
			return true
		}
	}
	return false
}
