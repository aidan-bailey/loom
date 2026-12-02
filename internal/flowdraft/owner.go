package flowdraft

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// ownerFileOf is story id's findings/owner-S<id>.md.
func ownerFileOf(id string) string { return "findings/owner-S" + id + ".md" }

// minorFileOf is story id's findings/minor-S<id>.md: the re-check's Minor
// findings its fixer gets with no card.
func minorFileOf(id string) string { return "findings/minor-S" + id + ".md" }

// accept leaves finding f open by the owner's word: it is accepted, and the
// summary names it. A Minor finding of the re-check's, which the owner never
// saw, is accepted but not named among the owner's (Summary.Minors names it).
func (e *engine) accept(f *Finding) {
	f.State = FindingAccepted
	if !slices.Contains(e.st.Summary.Open, f.ID) && !slices.Contains(e.st.Summary.Minors, f.ID) {
		e.st.Summary.Open = append(e.st.Summary.Open, f.ID)
	}
}

// recheckMinors is the ids of the Minor findings the risk re-check raised
// that are still open, each about the draft of a story the plan has, in
// order: askOpen gives them to a fixer with no card.
func (e *engine) recheckMinors() []string {
	var out []string
	for _, id := range e.rechecked {
		f := e.st.findingByID(id)
		if f != nil && f.Severity == "Minor" && f.State == FindingOpen && !f.Entry && len(f.Stories) > 0 && e.story(f.Stories[0]) != nil {
			out = append(out, id)
		}
	}
	return out
}

// withMinors is work, the owner's decisions by story, with each of minors
// added to the job of the story it names: one job a story, in story order, so
// that no two fixers write one draft. A job that carries a Minor finding is
// named from MinorFixPrefix.
func (e *engine) withMinors(work []fixWork, minors []string) []fixWork {
	if len(minors) == 0 {
		return work
	}
	byStory := map[string][]string{}
	for _, w := range work {
		byStory[w.story.ID] = append(byStory[w.story.ID], w.ids...)
	}
	carries := map[string]bool{}
	for _, id := range minors {
		sid := e.st.findingByID(id).Stories[0]
		byStory[sid] = append(byStory[sid], id)
		carries[sid] = true
	}
	var out []fixWork
	for i := range e.st.Stories {
		s := &e.st.Stories[i]
		if ids := byStory[s.ID]; len(ids) > 0 {
			w := fixWork{story: s, ids: ids}
			if carries[s.ID] {
				w.prefix = MinorFixPrefix
			}
			out = append(out, w)
		}
	}
	return out
}

// openFiles writes each job's files and sets its note: the owner's decisions
// in findings/owner-S<id>.md (ownerNote), the re-check's Minor findings in
// findings/minor-S<id>.md (minorNote).
func (e *engine) openFiles(work []fixWork, minors []string) error {
	for i := range work {
		w := &work[i]
		var decided, minor []Finding
		for _, id := range w.ids {
			f := e.st.findingByID(id)
			if f == nil {
				continue
			}
			if slices.Contains(minors, id) {
				minor = append(minor, *f)
			} else {
				decided = append(decided, *f)
			}
		}
		w.note = ""
		if len(decided) > 0 {
			if err := e.fx.Write(ownerFileOf(w.story.ID), findingsText("The owner's decisions", w.story, decided)); err != nil {
				return err
			}
			w.note = ownerNote(filepath.Join(e.st.Drafts, ownerFileOf(w.story.ID)))
		}
		if len(minor) > 0 {
			if err := e.fx.Write(minorFileOf(w.story.ID), findingsText("The re-check's Minor findings", w.story, minor)); err != nil {
				return err
			}
			w.note += minorNote(filepath.Join(e.st.Drafts, minorFileOf(w.story.ID)), len(decided) == 0)
		}
	}
	return nil
}

// checkFailure says f is a failure of the join or of `check-plan` (a FAIL
// line the check step or the commit's final check recorded): a plan that fails
// it can't be committed or run, so the owner can't accept it.
func checkFailure(f *Finding) bool { return f.Source == SourcePremises && f.Severity == "FAIL" }

// ownerCard asks finding id's open-finding card (keyed open:<id>) of the
// owner, with the manager's advice on it (Judge.Advise: its context, two or
// three options with their pros and cons, and its pick; a check failure's
// card offers no accept), and is the owner's answer: a decision, or accept. stop is
// flowcore.ErrStopped. A check failure takes no accept: the card parks again,
// under the next round's key (open:<id>:<n>), with a text that says why, until
// the owner decides or stops. It returns the answer with the question the
// owner answered, which Judge.AmendSpec records with it.
func (e *engine) ownerCard(t *flowcore.Track, id string) (string, flowcore.Question, error) {
	for round := 1; ; round++ {
		f := e.st.findingByID(id)
		check := checkFailure(f)
		var text string
		switch {
		case !check:
			text = fmt.Sprintf("This finding is still open after the fix round and the wave:\n%s\n\n`accept` leaves it (the run reviews every story in full), `stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names, whose fix is joined and checked once and is not reviewed again.", findingLine(*f))
		case round == 1:
			text = fmt.Sprintf("This check failure is still open:\n%s\n\n`stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names. A plan that fails check-plan can't be committed or run, so `accept` is not taken.", findingLine(*f))
		default:
			text = fmt.Sprintf("`accept` is not taken here: a plan that fails check-plan can't be committed or run. This check failure is still open:\n%s\n\n`stop` stops the draft, or answer with a decision that goes to a fresh fixer of each story it names.", findingLine(*f))
		}
		key := "open:" + id
		if round > 1 {
			key += ":" + strconv.Itoa(round)
		}
		q := flowcore.Question{Key: key, Kind: flowcore.KindOpenFinding, Text: text}
		if len(f.Stories) > 0 {
			q.Story = f.Stories[0]
		}
		if err := e.judge.Advise(t, &q); err != nil {
			return "", q, err
		}
		if check {
			q.Options = slices.DeleteFunc(q.Options, func(o flowcore.Option) bool { return o.Answer == flowcore.WordAccept })
		}
		a, err := t.Ask(q)
		if err != nil {
			return "", q, err
		}
		switch {
		case a == flowcore.WordStop:
			return "", q, flowcore.ErrStopped
		case a == flowcore.WordAccept && check:
			continue
		}
		return a, q, nil
	}
}

// ownerCards asks an open-finding card for each of ids, one at a time and in
// order (ownerCard). accept leaves the finding (the run reviews every story in
// full), and a typed decision is recorded in the spec's answers by
// Judge.AmendSpec (an open-finding question is not managed, so the question's
// replay records nothing) and makes the finding open again (an unapplied one is
// the fixer's again). It is the fix work: one job for each story a decision
// names, with every decision of that story's findings. A decision on a finding
// that names no story of the plan, or an entry, leaves it accepted with the
// decision in its text, but for a check failure, which takes no accept: it
// stays open, for the commit's final check.
func (e *engine) ownerCards(t *flowcore.Track, ids []string) ([]fixWork, error) {
	st := e.st
	byStory := map[string][]string{}
	for _, id := range ids {
		a, q, err := e.ownerCard(t, id)
		if err != nil {
			return nil, err
		}
		f := st.findingByID(id)
		if a == flowcore.WordAccept {
			e.accept(f)
			continue
		}
		f.Text += "\nOwner's decision: " + a
		f.State = FindingOpen // an unapplied finding the owner decided goes to a fixer, and is fixed or unapplied again afterwards
		if err := e.judge.AmendSpec(t, q, "owner", a); err != nil {
			return nil, err
		}
		var named []string
		for _, sid := range f.Stories {
			if e.story(sid) != nil && !f.Entry {
				named = append(named, sid)
			}
		}
		if len(named) == 0 {
			if !checkFailure(f) {
				e.accept(f)
			}
			continue
		}
		for _, sid := range named {
			byStory[sid] = append(byStory[sid], id)
		}
	}
	var work []fixWork
	for i := range st.Stories {
		if ids := byStory[st.Stories[i].ID]; len(ids) > 0 {
			work = append(work, fixWork{story: &st.Stories[i], ids: ids})
		}
	}
	e.derive()
	return work, nil
}

// askOpen asks one open-finding question (keyed open:<id>) for each finding
// still open or unapplied after the wave, to the owner with the manager's
// advice (ownerCards), but a Minor finding the risk re-check raised
// (recheckMinors): accept leaves the finding, stop stops the draft, and a
// typed decision goes, in findings/owner-S<id>.md, to one fresh fixer for
// each story it names. A
// finding that is a check failure takes no accept. The re-check's Minor
// findings go, with no card, in findings/minor-S<id>.md, to the same fixer of
// the story they name (withMinors), and one it leaves unapplied is accepted by
// afterOwner; Summary.Minors names them all. The fixes are joined and checked
// once (a join that fails on a draft gets that story's fix job, as Story 5's
// joined does), and afterOwner settles what the check left. The owner's
// accepts are named afresh on every pass (Summary.Open), so a pass of this
// build over a state an older one saved names only what this one accepted.
func (e *engine) askOpen(t *flowcore.Track) error {
	st := e.st
	minors := e.recheckMinors()
	st.Summary.Open, st.Summary.Minors = nil, minors
	var ids []string
	for _, f := range e.pending() {
		if !slices.Contains(minors, f.ID) {
			ids = append(ids, f.ID)
		}
	}
	work, err := e.ownerCards(t, ids)
	if err != nil {
		return err
	}
	work = e.withMinors(work, minors)
	if len(work) == 0 {
		return nil
	}
	if err := e.openFiles(work, minors); err != nil {
		return err
	}
	n := len(st.Findings)
	if err := e.fixJobs(t, work); err != nil {
		return err
	}
	if err := e.joinCheck(t, false); err != nil {
		return err
	}
	return e.afterOwner(t, n, work)
}

// ownerCheckFileOf is story id's findings/owner-check-S<id>.md: the owner's
// decisions on the failures the check made after the owner's first fixes.
func ownerCheckFileOf(id string) string { return "findings/owner-check-S" + id + ".md" }

// afterOwner settles what the check after the owner's fixes made (the
// findings from index n on). A check failure in a draft is an open-finding card
// of its own (ownerCards: no accept), and a decision on it goes to one fresh
// fixer of each story it names, once; that fix is not joined and checked
// again here, the commit's final check does. It then accepts every other
// finding that is still open or unapplied from index n on (those the check
// made, whichever they name, and those a question's FIX: lines made) and every
// other finding of work its fixer left unapplied: the owner has decided (or,
// for a Minor finding of the re-check's, left it to the fixer), and the
// summary names them. A check failure is never accepted.
func (e *engine) afterOwner(t *flowcore.Track, n int, work []fixWork) error {
	st := e.st
	var ids []string
	for i := n; i < len(st.Findings); i++ {
		if f := &st.Findings[i]; f.State == FindingOpen && checkFailure(f) && !f.Entry && len(f.Stories) > 0 {
			ids = append(ids, f.ID)
		}
	}
	more, err := e.ownerCards(t, ids)
	if err != nil {
		return err
	}
	if len(more) > 0 {
		if err := e.bundleFiles(more, "The owner's decisions on the check", ownerCheckFileOf, ownerNote); err != nil {
			return err
		}
		if err := e.fixJobs(t, more); err != nil {
			return err
		}
	}
	for i := n; i < len(st.Findings); i++ {
		if f := &st.Findings[i]; (f.State == FindingOpen || f.State == FindingUnapplied) && !checkFailure(f) {
			e.accept(f)
		}
	}
	for _, w := range work {
		for _, id := range w.ids {
			if f := st.findingByID(id); f != nil && f.State == FindingUnapplied && !checkFailure(f) {
				e.accept(f)
			}
		}
	}
	e.derive()
	return nil
}
