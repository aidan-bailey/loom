package flowrun

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Verdict is a manager report's lines (spec §4): an ANSWER: with its
// optional AMEND: (the text that records it in the spec), or an OWNER: with
// its READING: (what the spec says on it) and RECOMMEND: (the answer the
// manager would give). The engine builds a verdict with neither Answer nor
// Ask for a manager run that failed or reported nothing it can read, with
// Reading saying why: it hands the question to the owner too.
type Verdict struct {
	Answer    string
	Amend     string
	Ask       string
	Reading   string
	Recommend string
}

// ParseVerdict reads report's ANSWER:, AMEND:, OWNER:, READING: and
// RECOMMEND: lines, each through TagLine. A report with neither an ANSWER:
// nor an OWNER: line, with both, with an empty or a second ANSWER: line, is
// an error: the engine never guesses a decision. An OWNER: line with no
// text is still an OWNER: (the question's own text is then the card's).
func ParseVerdict(report string) (Verdict, error) {
	var v Verdict
	answers, owners := 0, 0
	for _, line := range strings.Split(report, "\n") {
		if t, ok := TagLine(line, "ANSWER:"); ok {
			answers++
			v.Answer = t
		} else if t, ok := TagLine(line, "AMEND:"); ok {
			v.Amend = t
		} else if t, ok := TagLine(line, "OWNER:"); ok {
			owners++
			v.Ask = t
		} else if t, ok := TagLine(line, "READING:"); ok {
			v.Reading = t
		} else if t, ok := TagLine(line, "RECOMMEND:"); ok {
			v.Recommend = t
		}
	}
	switch {
	case answers+owners == 0:
		return Verdict{}, errors.New("its report has neither an ANSWER: nor an OWNER: line")
	case answers > 0 && owners > 0:
		return Verdict{}, errors.New("its report has both an ANSWER: and an OWNER: line")
	case answers > 1:
		return Verdict{}, errors.New("its report has more than one ANSWER: line")
	case answers == 1 && v.Answer == "":
		return Verdict{}, errors.New("its ANSWER: line is empty")
	}
	return v, nil
}

// Committed is a commit the engine asked for: its head, or, when a hook
// refused it, the tail of the hook's output (capped by the effect; never
// assume it is the whole output) and no head.
type Committed struct {
	Head    string
	Refused string
}

// ManagerBrief is the brief of a manager step for question q (spec §4). The
// spec itself is the agent's cached system prompt, so the brief holds the
// answers recorded since (answers: the spec's `## Answers` text), the
// question with the form its answer takes, and how to report. earlier is
// the failure a second attempt is told of, or "".
func ManagerBrief(st *State, q Question, answers string, earlier string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Judge one question of the run %s, as the manager. The spec is in your system prompt, as it stood at the run's base commit; the answers recorded since are below. The plan is %s: it is the one file you may edit, and you never commit.\n\n", st.ID, st.Plan)
	b.WriteString("## Answers so far\n\n")
	if a := strings.TrimSpace(answers); a != "" {
		b.WriteString(a + "\n")
	} else {
		b.WriteString("None yet.\n")
	}
	b.WriteString("\n## The question\n\n")
	fmt.Fprintf(&b, "Kind: %s\n", q.Kind)
	if q.Story != "" {
		fmt.Fprintf(&b, "Story: %s\n", q.Story)
	}
	fmt.Fprintf(&b, "Question key: %s\n", q.Key)
	if len(q.Paths) > 0 {
		b.WriteString("Paths it names, which you may read:\n")
		for _, p := range q.Paths {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	fmt.Fprintf(&b, "Its answer takes: %s.\n\n%s\n", Takes(q.Kind), q.Text)
	b.WriteString("\n## Your report\n\nAnswer in the form the question takes with `ANSWER: <the decision>`, and add `AMEND: <the text that records it in the spec>` when the spec should keep it; or hand the question to the owner with `OWNER: <the question, as the owner should read it>`, `READING: <what the spec says on it>` and `RECOMMEND: <the answer you would give>`. Never answer `stop`: that is the owner's. Each value is one line. End with `STATUS: DONE`.\n")
	if e := strings.TrimSpace(earlier); e != "" {
		fmt.Fprintf(&b, "\n## Your last attempt failed\n\n%s\n\nFix it, or hand the question to the owner.\n", e)
	}
	return b.String()
}

// managerAttempts is how many times a question goes to the manager: the
// second carries the first's failure (spec §5).
const managerAttempts = 2

// problemMemo is what the engine found wrong with a manager step's plan
// edit, memoized as problem:<key>:<n>: Text is the failure ("" for none),
// PlanOpen that the plan file is still edited and uncommitted, and Kept the
// lines Restory says it kept as the run started them.
type problemMemo struct {
	Text     string   `json:"text,omitempty"`
	PlanOpen bool     `json:"plan_open,omitempty"`
	Kept     []string `json:"kept,omitempty"`
}

// attempted is one manager attempt as the engine read it.
type attempted struct {
	name string      // the step's name
	v    Verdict     // what it reported
	path string      // its report, for a card when it said nothing readable
	pm   problemMemo // what was wrong with its plan edit
}

// mgrStep is the name of the manager's attempt n at the question key: a pure
// function of the key and the attempt, never of a per-pass count, since a
// replay skips every answered question. <run>-, then s<id>- in a story or
// final- in the final round, then mgr-<the first 8 hex digits of the key's
// SHA-256>-<n>.
func (e *track) mgrStep(key string, n int) string {
	scope := ""
	switch {
	case e.cur != "":
		scope = storyPrefix(e.cur) + "-"
	case e.st.Phase == "final":
		scope = finalStory + "-"
	}
	h := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%s-%smgr-%x-%d", e.st.ID, scope, h[:4], n)
}

// questionAt is the head a question records when it parks: the main
// track's, which answer compares HEAD in the session's worktree with (spec
// §5.4), also for a lane track's question.
func (e *track) questionAt() string {
	if e.lane != nil {
		return e.main.head
	}
	return e.head
}

// answered records a as q's answer, from from, and saves; q.At is the head
// the track holds.
func (e *track) answered(q Question, a, from string) error {
	q.At = e.questionAt()
	e.st.Question, e.st.Status = &q, Parked
	if err := e.st.Answer(a, "", from, ""); err != nil {
		return err
	}
	return e.fx.Save(e.st)
}

// policy is q's answer when the engine answers it by policy, without
// parking: word, recorded as the manager's (spec §6), or the answer already
// recorded.
func (e *track) policy(q Question, word string) (string, error) {
	q.Story = e.cur
	var a string
	if e.recall("q:"+q.Key, &a) {
		return a, nil
	}
	return word, e.answered(q, word, FromManager)
}

// judge asks the manager about q, a Managed kind on the main track of a run
// with a spec, up to managerAttempts times (spec §4). It is the answer when
// the manager gave one, recorded; otherwise "" with q's Ask, Reading and
// Recommend (and Paths) filled in, for ask to park on.
func (e *track) judge(q *Question) (string, error) {
	earlier, carried := "", false
	for n := 1; ; n++ {
		a, err := e.attempt(*q, n, earlier, carried)
		if err != nil {
			return "", err
		}
		for _, k := range a.pm.Kept {
			e.note("%s", k)
		}
		problem := a.pm.Text
		switch {
		case problem == "":
			return e.verdict(q, a)
		case n < managerAttempts:
			earlier, carried = problem, a.pm.PlanOpen
		default:
			return "", e.giveUp(q, a, problem)
		}
	}
}

// attempt is the manager's attempt n at q, each stage memoized under the
// question's key and n before the next one runs (a replay takes the same
// path): mgrdirty: and mgrhead: what was changed and where HEAD stood before
// the step, mgr: its verdict (mgrpath: its report's path), changed: the paths
// it added, mgrseen: where HEAD stood after it, then problem: and after: what
// the engine made of its plan edit (afterStep). earlier is the failure the
// attempt is told of; carried says the plan was left edited and uncommitted
// by the attempt before.
func (e *track) attempt(q Question, n int, earlier string, carried bool) (attempted, error) {
	name := e.mgrStep(q.Key, n)
	suffix := fmt.Sprintf("%s:%d", q.Key, n)
	a := attempted{name: name}
	var before []string
	if !e.recall("mgrdirty:"+suffix, &before) {
		var err error
		if before, err = e.fx.Dirty(); err != nil {
			return a, err
		}
		if err := e.remember("mgrdirty:"+suffix, before); err != nil {
			return a, err
		}
	}
	var headBefore string
	if !e.recall("mgrhead:"+suffix, &headBefore) {
		var err error
		if headBefore, err = e.fx.Head(e.dir); err != nil {
			return a, err
		}
		if err := e.remember("mgrhead:"+suffix, headBefore); err != nil {
			return a, err
		}
	}
	if e.recall("mgr:"+suffix, &a.v) {
		e.recall("mgrpath:"+suffix, &a.path)
	} else {
		if !slices.Contains(e.st.Agents, name) {
			e.st.Agents = append(e.st.Agents, name)
			if err := e.fx.Save(e.st); err != nil {
				return a, err
			}
		}
		answers, err := e.fx.Answers()
		if err != nil {
			return a, err
		}
		brief := ManagerBrief(e.st, q, answers, earlier)
		var r Report
		if err := e.wait(func() (err error) { r, err = e.fx.Manager(name, brief); return err }); err != nil {
			return a, err
		}
		// A usage limit or an API error ends the step with no report to judge:
		// it is resumed like any agent run, and only its outcome is memoized.
		if r, err = e.outlast(name, r); err != nil {
			return a, err
		}
		a.v, a.path = verdictOf(r), r.Path
		if a.path != "" {
			if err := e.remember("mgrpath:"+suffix, a.path); err != nil {
				return a, err
			}
		}
		if err := e.remember("mgr:"+suffix, a.v); err != nil {
			return a, err
		}
	}
	var changed []string
	if !e.recall("changed:"+suffix, &changed) {
		after, err := e.fx.Dirty()
		if err != nil {
			return a, err
		}
		changed = added(after, before)
		if err := e.remember("changed:"+suffix, changed); err != nil {
			return a, err
		}
	}
	var headAfter string
	if !e.recall("mgrseen:"+suffix, &headAfter) {
		var err error
		if headAfter, err = e.fx.Head(e.dir); err != nil {
			return a, err
		}
		if err := e.remember("mgrseen:"+suffix, headAfter); err != nil {
			return a, err
		}
	}
	var head string
	if e.recall("after:"+suffix, &head) {
		e.recall("problem:"+suffix, &a.pm)
		if head != "" {
			e.head = head
		}
		var h string
		if e.recall("head:tree:"+name, &h) {
			e.head = h
		}
		return a, nil
	}
	moved := ""
	if headAfter != headBefore { // the manager's git guard can be bypassed (spec §5)
		moved = fmt.Sprintf("HEAD moved from %s to %s during the step", headBefore, headAfter)
	}
	refused := "" // an answer the question's kind refuses is a failed attempt like a failed check
	if a.v.Answer != "" {
		if _, err := CheckAnswer(q.Kind, a.v.Answer); err != nil {
			refused = "your ANSWER: is refused: " + err.Error()
		}
	}
	pm, head, err := e.afterStep(q, name, changed, moved, carried, refused)
	if err != nil {
		return a, err
	}
	a.pm = pm
	if err := e.remember("problem:"+suffix, pm); err != nil {
		return a, err
	}
	if err := e.remember("after:"+suffix, head); err != nil {
		return a, err
	}
	if head != "" {
		e.head = head
	}
	return a, nil
}

// afterStep is what the engine makes of what a manager step left (spec §5).
// State.Plan and State.Spec are repo-relative, clean paths, as `loom flow run
// start` normalises them, so they are compared with Dirty's paths as they
// are. Any path but the plan changed, or a HEAD that moved during the step (moved: the
// manager's git guard can be bypassed), asks tree-moved, and the engine
// changes none of it, the plan edit with it; after the owner's continue a
// refused answer (refused) is still the attempt's problem, with the plan edit
// open as it is below. Else a refused answer ends the attempt with the plan
// edit left open, uncommitted, for the next attempt or the drop; else
// check-plan runs on the plan, whether or not it
// was edited (a crash between the plan's commit and the save leaves it
// clean), Restory re-reads its stories, and the plan is committed when the
// step edited it (changed) or the attempt before left it edited and
// uncommitted (carried). It is the step's problem and the head after the
// plan's commit ("" when it made none).
func (e *track) afterStep(q Question, name string, changed []string, moved string, carried bool, refused string) (problemMemo, string, error) {
	plan := slices.Contains(changed, e.st.Plan)
	var strays []string
	for _, p := range changed {
		if p != e.st.Plan {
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
		a, err := e.askNested(Question{Key: "tree:" + name, Kind: KindTreeMoved,
			Text: fmt.Sprintf("The manager's step %s left what the engine cannot account for, and the engine changed none of it: %s", name, strings.Join(why, "; "))})
		if err != nil {
			return problemMemo{}, "", err
		}
		if a == WordStop {
			return problemMemo{}, "", errStopped
		}
		if _, err = e.headAt("tree:" + name); err != nil {
			return problemMemo{}, "", err
		}
		if refused != "" { // a refused answer is never the answer, whatever else the step did
			return problemMemo{Text: refused, PlanOpen: plan || carried}, "", nil
		}
		return problemMemo{}, "", nil
	}
	open := plan || carried
	if refused != "" {
		return problemMemo{Text: refused, PlanOpen: open}, "", nil
	}
	stories, fails, err := e.fx.CheckPlan()
	if err != nil {
		return problemMemo{}, "", err
	}
	if fails != "" {
		return problemMemo{Text: "check-plan fails on the plan:\n" + strings.TrimSpace(fails), PlanOpen: open}, "", nil
	}
	kept, err := e.st.Restory(stories)
	if err != nil {
		return problemMemo{Text: "the plan's story list changed: " + err.Error(), PlanOpen: open}, "", nil
	}
	pm := problemMemo{Kept: kept}
	if !open {
		return pm, "", nil
	}
	head, err := e.commit(q.Key, "plan", e.st.Plan, "docs(flow): edit the plan for "+q.Key)
	return pm, head, err
}

// commit commits path alone with subject (what is "spec" or "plan", for the
// question's key) and is its head. A commit a hook refuses asks commit-failed
// as commit:<what>:<key>:<n>, n counting the refusals from 1 so that a
// memoized retry never answers the next one: retry commits again, stop stops.
func (e *track) commit(key, what, path, subject string) (string, error) {
	for c := 1; ; c++ {
		qk := fmt.Sprintf("commit:%s:%s:%d", what, key, c)
		var prior string
		if e.recall("q:"+qk, &prior) {
			if prior == WordStop {
				return "", errStopped
			}
			continue // retry: commit again
		}
		cm, err := e.fx.Commit(path, subject)
		if err != nil {
			return "", err
		}
		if cm.Refused == "" {
			return cm.Head, nil
		}
		_, err = e.askNested(Question{Key: qk, Kind: KindCommitFailed,
			Text: fmt.Sprintf("A hook refused the commit of the %s (%s); the end of its output:\n%s", what, path, strings.TrimSpace(cm.Refused))})
		return "", err // errParked: the question is the owner's
	}
}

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

// verdictOf is the verdict a manager run's report comes to: its lines; or,
// for a run that did not finish or a report that does not read, a verdict
// with no answer and no question, whose Reading says why; an ANSWER: stop,
// which is the owner's alone (spec §6), becomes an owner question.
func verdictOf(r Report) Verdict {
	if !r.done() {
		why := r.Why
		if why == "" {
			why = "it reported " + r.Status
		}
		return Verdict{Reading: "the manager's run did not finish: " + why}
	}
	v, err := ParseVerdict(r.Text)
	if err != nil {
		return Verdict{Reading: "the manager's report can't be read: " + err.Error()}
	}
	if v.Answer == WordStop {
		return Verdict{Ask: "The manager would stop the run, which only the owner decides.", Reading: v.Reading, Recommend: WordStop}
	}
	return v
}

// verdict settles q from a clean attempt: the manager's answer, recorded
// (and in the spec when it has an AMEND:), or "" with q's wording for the
// owner's card.
func (e *track) verdict(q *Question, a attempted) (string, error) {
	v := a.v
	if v.Answer == "" {
		q.Ask, q.Reading, q.Recommend = v.Ask, v.Reading, v.Recommend
		if v.Ask == "" && v.Reading != "" && a.path != "" {
			q.Paths = append(slices.Clone(q.Paths), a.path) // a run that said nothing readable: its report
		}
		return "", nil
	}
	if v.Amend != "" {
		if err := e.amendSpec(*q, "manager", v.Amend); err != nil {
			return "", err
		}
	}
	if err := e.answered(*q, v.Answer, FromManager); err != nil {
		return "", err
	}
	return v.Answer, nil
}

// amendSpec records text, the manager's amendment or the owner's answer
// (who says which), in the spec's answers and commits the spec, memoized as
// head:amend:<key> and then amend:<key>: a replay finds the commit and takes
// its head. The entry is one line (the Effects contract).
func (e *track) amendSpec(q Question, who, text string) error {
	var done bool
	if e.recall("amend:"+q.Key, &done) {
		var h string
		if e.recall("head:amend:"+q.Key, &h) && h != "" {
			e.head = h
		}
		return nil
	}
	story := ""
	if q.Story != "" {
		story = ", Story " + q.Story
	}
	entry := fmt.Sprintf("- %s (%s%s): %s -- %s: %s", q.Key, q.Kind, story, oneLine(q.Text), who, oneLine(text))
	if err := e.fx.AmendSpec(entry); err != nil {
		return err
	}
	head, err := e.commit(q.Key, "spec", e.st.Spec, "docs(flow): record the answer to "+q.Key+" in the spec")
	if err != nil {
		return err
	}
	if head != "" {
		e.head = head
	}
	if err := e.remember("head:amend:"+q.Key, head); err != nil {
		return err
	}
	return e.remember("amend:"+q.Key, true)
}

// restoreHeads sets the head the engine took for the question key, on a
// replay that skips the judge: a manager step's own tree decision, its plan's
// commit, the HEAD an answer took, and the spec's amendment, in that order.
func (e *track) restoreHeads(key string) {
	var h string
	for n := 1; n <= managerAttempts; n++ {
		if e.recall("head:tree:"+e.mgrStep(key, n), &h) && h != "" {
			e.head = h
		}
		if e.recall(fmt.Sprintf("after:%s:%d", key, n), &h) && h != "" {
			e.head = h
		}
	}
	if e.recall("took:"+key, &h) && h != "" {
		e.head = h // the manager's own commits, taken with its answer
	}
	if e.recall("head:amend:"+key, &h) && h != "" {
		e.head = h
	}
}

// recordOwnerAnswer appends the owner's answer to a Managed kind's question
// to the spec on the pass that reads it (spec §5), once: it is q's answer a,
// and a run with no spec, or an answer from another source, records none.
// Only a question this build asked the manager first (its mgrdirty: memo
// exists) records: a run from a build before the judge replays its owner
// answers too, and committing each into the spec before an in-flight agent
// is followed would move HEAD under that agent.
func (e *track) recordOwnerAnswer(q Question, a string) error {
	if !Managed(q.Kind) || e.st.Spec == "" || !e.askedManager(q.Key) {
		return nil
	}
	for i := len(e.st.Answers) - 1; i >= 0; i-- {
		if got := e.st.Answers[i]; got.Key == q.Key {
			if got.From != FromOwner {
				return nil
			}
			return e.amendSpec(q, FromOwner, a)
		}
	}
	return nil
}

// askedManager reports whether the judge ran a manager attempt at key: its
// first memo, mgrdirty:, exists for an attempt.
func (e *track) askedManager(key string) bool {
	for n := 1; n <= managerAttempts; n++ {
		var before []string
		if e.recall(fmt.Sprintf("mgrdirty:%s:%d", key, n), &before) {
			return true
		}
	}
	return false
}

// giveUp readies q for the owner after a second failed attempt: the failure
// in Reading, the manager's last wording kept, its answer (when it gave one)
// as the recommendation, and the rejected plan edit saved and dropped.
func (e *track) giveUp(q *Question, a attempted, problem string) error {
	if a.pm.PlanOpen {
		saved, err := e.dropped(q.Key, a.name)
		if err != nil {
			return err
		}
		q.Paths = append(slices.Clone(q.Paths), saved)
	}
	q.Ask, q.Reading, q.Recommend = a.v.Ask, problem, a.v.Recommend
	if q.Recommend == "" {
		q.Recommend = a.v.Answer
	}
	return nil
}

// dropped is DropPlanEdit for the manager step name, memoized under the
// question's key: the path of the diff it saved.
func (e *track) dropped(key, name string) (string, error) {
	var saved string
	if e.recall("drop:"+key, &saved) {
		return saved, nil
	}
	saved, err := e.fx.DropPlanEdit(name)
	if err != nil {
		return "", err
	}
	return saved, e.remember("drop:"+key, saved)
}
