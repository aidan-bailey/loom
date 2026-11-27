package flowdraft

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// ownerFileOf is story id's findings/owner-S<id>.md.
func ownerFileOf(id string) string { return "findings/owner-S" + id + ".md" }

// accept leaves finding f open by the owner's word: it is accepted, and the
// summary names it.
func (e *engine) accept(f *Finding) {
	f.State = FindingAccepted
	if !slices.Contains(e.st.Summary.Open, f.ID) {
		e.st.Summary.Open = append(e.st.Summary.Open, f.ID)
	}
}

// checkFailure says f is a failure of the join or of `check-plan` (a FAIL
// line the check step or the commit's final check recorded): a plan that fails
// it can't be committed or run, so the owner can't accept it.
func checkFailure(f *Finding) bool { return f.Source == SourcePremises && f.Severity == "FAIL" }

// ownerCard asks finding id's open-finding card (keyed open:<id>) straight to
// the owner and is the owner's answer: a decision, or accept. stop is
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
// still open or unapplied after the wave, straight to the owner (ownerCards):
// accept leaves the finding, stop stops the draft, and a typed decision goes,
// in findings/owner-S<id>.md, to one fresh fixer for each story it names. A
// finding that is a check failure takes no accept. The fixes are joined and
// checked once (a join that fails on a draft gets that story's fix job, as
// Story 5's joined does), and afterOwner settles what the check left.
func (e *engine) askOpen(t *flowcore.Track) error {
	st := e.st
	var ids []string
	for _, f := range e.pending() {
		ids = append(ids, f.ID)
	}
	work, err := e.ownerCards(t, ids)
	if err != nil {
		return err
	}
	if len(work) == 0 {
		return nil
	}
	if err := e.bundleFiles(work, "The owner's decisions", ownerFileOf, ownerNote); err != nil {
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
// other finding of work its fixer left unapplied: the owner has decided, and
// the summary names them. A check failure is never accepted.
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
