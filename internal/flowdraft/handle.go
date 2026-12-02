package flowdraft

import (
	"fmt"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// recorded is an item, the place it belongs to in the plan joined as e.jm, and
// the id of the finding recorded for it.
type recorded struct {
	it item
	w  where
	id string
}

// handle records each item as a finding, places it in the plan joined as
// e.jm, and asks what the items raise, on the main track, in this order: a
// premise-design question for each DESIGN or UNSURE verdict (askPremises), a
// form question for each story whose landmine marker is in a mechanical or
// brief story (askForms) and a plan-check question for each story's entry
// failures and one for the head's (askPlanChecks). When any was asked, the
// plan is joined again. With fix set, each story with findings in its draft
// then gets one fix job (fixOpen).
func (e *engine) handle(t *flowcore.Track, pass int, its []item, fix bool) error {
	known := func(id string) bool { return e.story(id) != nil }
	recs := make([]recorded, len(its))
	for i, it := range its {
		w := placeItem(e.jm, it, known)
		recs[i] = recorded{it: it, w: w, id: e.record(it, w)}
	}
	asked, err := e.askPremises(t, pass, recs)
	if err != nil {
		return err
	}
	formed, askedForm, err := e.askForms(t, recs)
	if err != nil {
		return err
	}
	askedCheck, err := e.askPlanChecks(t, pass, recs, formed)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.w.Kind != placeDraft && e.st.findingByID(r.id).State == FindingOpen {
			e.mark([]string{r.id}, FindingFixed)
		}
	}
	if asked || askedForm || askedCheck {
		jm, err := e.joined(t, fmt.Sprintf("%dre", pass))
		if err != nil {
			return err
		}
		e.jm = jm
	}
	if !fix {
		return nil
	}
	return e.fixOpen(t, recs)
}

// askPremises asks a premise-design question for each DESIGN or UNSURE
// verdict of recs (its answer is the finding's decision, for a finding in a
// draft, or amends the entry; keyed premise:<pass>:<plan line>, and
// premise:<pass>:<plan line>@<n> for the nth verdict on one line), and says
// whether it asked any.
func (e *engine) askPremises(t *flowcore.Track, pass int, recs []recorded) (bool, error) {
	asked := false
	onLine := map[int]int{}
	for _, r := range recs {
		if !r.it.Design {
			continue
		}
		asked = true
		key := fmt.Sprintf("premise:%d:%d", pass, r.it.Plan)
		if onLine[r.it.Plan]++; onLine[r.it.Plan] > 1 {
			key = fmt.Sprintf("%s@%d", key, onLine[r.it.Plan])
		}
		text := fmt.Sprintf("`loom flow premises` flagged a premise of the plan that a premise check could not settle as cosmetic:\n%s\n\nDecide what the plan's code must do, and write the decision where the story's drafter reads it (the names contract or the story's entry); the story's fixer is given your answer.", r.it.Text)
		v, err := e.decide(t, flowcore.Question{Key: key, Kind: flowcore.KindPremiseDesign, Story: r.w.Story, Text: text})
		if err != nil {
			return asked, err
		}
		if err := e.refresh(t, key); err != nil {
			return asked, err
		}
		if f := e.st.findingByID(r.id); r.w.Kind == placeDraft {
			f.Text += "\nDecision: " + decisionText(v.Answer)
		} else {
			f.State = FindingFixed
		}
	}
	return asked, nil
}

// continueDecision is what a fixer reads for an owner's `continue` on a design
// finding or premise: the word alone is no instruction.
const continueDecision = "go on as the draft stands: the owner chose no change for this finding"

// decisionText is the decision a fixer is given for a verdict's answer: the
// answer, except that the word `continue` (the owner's, or a manager's
// `ANSWER: continue`, which reads the same) becomes continueDecision.
func decisionText(answer string) string {
	if answer == flowcore.WordContinue {
		return continueDecision
	}
	return answer
}

// askForms asks a form question for each story whose landmine marker is in a
// mechanical or brief story (the owner's: a story that is full afterwards goes
// to a fresh drafter, and the findings open in its old draft are closed, for
// they are about a draft that is gone). It is the stories asked about, and
// whether any was.
func (e *engine) askForms(t *flowcore.Track, recs []recorded) (map[string]bool, bool, error) {
	formed := map[string]bool{}
	for _, r := range recs {
		if r.w.Kind != placeEntry || (r.it.Tier != "mechanical" && r.it.Tier != "brief") || formed[r.w.Story] {
			continue
		}
		formed[r.w.Story] = true
		was := e.story(r.w.Story).Form
		var lines []string
		for _, o := range recs {
			if o.w.Kind == placeEntry && o.w.Story == r.w.Story && o.it.Tier != "" {
				lines = append(lines, "- "+o.it.Text)
			}
		}
		text := fmt.Sprintf("Story %s is %s, but its code holds a landmine marker its Form line's reason doesn't name:\n%s\n\nA story's Form is the owner's to choose: it becomes full (its draft goes to a fresh drafter), or the Form line's reason names the marker.", r.w.Story, r.it.Tier, strings.Join(lines, "\n"))
		if err := e.formAsk(t, r.w.Story, text); err != nil {
			return formed, true, err
		}
		if e.story(r.w.Story).Form == "full" && was != "full" {
			// The story's draft was written again: what the checks found in the
			// old one (draft lines and texts) is about a draft that is gone.
			for _, o := range recs {
				if f := e.st.findingByID(o.id); o.w.Kind == placeDraft && o.w.Story == r.w.Story && f.State == FindingOpen {
					f.State = FindingClosed
					f.Text += " (closed: the story was drafted again as a full story)"
				}
			}
		}
	}
	return formed, len(formed) > 0, nil
}

// askPlanChecks asks a plan-check question for each story's entry failures
// and one for the head's, in the order the stories first appear (the pairs the
// skeleton lists before and after are read when one is about a **Parallel:**
// line). Premise verdicts, draft lines and the markers of the stories formed
// are not asked here. It says whether it asked any.
func (e *engine) askPlanChecks(t *flowcore.Track, pass int, recs []recorded, formed map[string]bool) (bool, error) {
	groups := map[string][]item{}
	var who []string
	for _, r := range recs {
		if r.it.Design || r.w.Kind == placeDraft || formed[r.w.Story] && r.w.Kind == placeEntry && (r.it.Tier == "mechanical" || r.it.Tier == "brief") {
			continue
		}
		g := r.w.Story
		if r.w.Kind == placeHead || g == "" {
			g = "head"
		}
		if _, ok := groups[g]; !ok {
			who = append(who, g)
		}
		groups[g] = append(groups[g], r.it)
	}
	for _, g := range who {
		ask := func() error { return e.planCheck(t, pass, g, groups[g]) }
		var err error
		if slices.ContainsFunc(groups[g], func(it item) bool { return it.Parallel }) {
			err = e.watchPairs(t, fmt.Sprintf("check:%d:%s", pass, g), ask)
		} else {
			err = ask()
		}
		if err != nil {
			return true, err
		}
	}
	return len(who) > 0, nil
}

// fixOpen gives each story with an open finding of recs in its draft one fix
// job.
func (e *engine) fixOpen(t *flowcore.Track, recs []recorded) error {
	var work []fixWork
	for i := range e.st.Stories {
		s := &e.st.Stories[i]
		var ids []string
		for _, r := range recs {
			if r.w.Kind == placeDraft && r.w.Story == s.ID && e.st.findingByID(r.id).State == FindingOpen {
				ids = append(ids, r.id)
			}
		}
		if len(ids) > 0 {
			work = append(work, fixWork{story: s, ids: ids})
		}
	}
	return e.fixJobs(t, work)
}
