package flowdraft

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// provisionalStage is the Design stage line the commit step stamps first, to
// learn the plan's line count (Effects.Stamp is the file's line count after
// the write, and the real line holds it): the real line replaces it without
// changing the count.
const provisionalStage = "**Design stage:** pending"

// DesignStage is the Design stage line for the draft st, priced as p, of a
// plan of planLines lines, on the flow copy roster, ended at end: one physical
// line, `**Design stage:** draft run <id>, <start> to <end> UTC: $<USD>
// logged, $<WithThinking> with estimated thinking; <n> plan lines, $<per
// 1,000> per 1,000 lines; skeleton review $<X>; risk review $<X>; manager
// $<X>; budget $<X>; forms: full <n> stories $<X>, ...; loom flow roster
// <roster>.` Each figure has two decimals but the budget's, which is as the
// skeleton's Budget line gives it; `budget` is left out when the state has
// none, a form with no stories is left out, and `forms:` with them all.
func DesignStage(st *State, p Priced, planLines int, roster string, end string) string {
	per := 0.0
	if planLines > 0 {
		per = p.USD / float64(planLines) * 1000
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Design stage:** draft run %s, %s to %s UTC: $%.2f logged, $%.2f with estimated thinking; %d plan lines, $%.2f per 1,000 lines; skeleton review $%.2f; risk review $%.2f; manager $%.2f",
		st.ID, st.Start, end, p.USD, p.WithThinking, planLines, per, p.Skeleton, p.Risk, p.Manager)
	if st.Budget > 0 {
		fmt.Fprintf(&b, "; budget $%s", strconv.FormatFloat(st.Budget, 'f', -1, 64))
	}
	var forms []string
	for _, f := range p.Forms {
		if f.Stories == 0 {
			continue
		}
		noun := "stories"
		if f.Stories == 1 {
			noun = "story"
		}
		forms = append(forms, fmt.Sprintf("%s %d %s $%.2f", f.Form, f.Stories, noun, f.USD))
	}
	if len(forms) > 0 {
		fmt.Fprintf(&b, "; forms: %s", strings.Join(forms, ", "))
	}
	fmt.Fprintf(&b, "; loom flow roster %s.", strings.TrimSpace(roster))
	return b.String()
}

// commit is the draft's last step: it joins and checks the plan (finalCheck:
// its file then holds the stories, and a question it raises is a manager call
// the price counts, so a draft parked there has no End), memoizes the end time
// (`end`) and sets the state's End from it, directly before the price, since
// `costs draft` prices nothing after the state's end, prices the draft from
// its agent records (Effects.Price, memoized), stamps the provisional Design
// stage line to learn the plan's line count, stamps the real line
// (DesignStage), commits the plan alone through the judge (a hook's refusal is
// a commit-failed question) with the subject `docs(flow): draft <plan stem>`,
// and fills the summary. Each effect is memoized, so a replay stamps and
// commits nothing twice. The phase is committed.
func (e *engine) commit(t *flowcore.Track) error {
	st := e.st
	if err := e.finalCheck(t); err != nil {
		return err
	}
	var end string
	if !t.Recall("end", &end) {
		end = time.Now().UTC().Format(time.RFC3339)
		if err := t.Remember("end", end); err != nil {
			return err
		}
	}
	st.End = end
	var p Priced
	if !t.Recall("commit:price", &p) {
		got, err := e.fx.Price()
		if err != nil {
			return err
		}
		p = got
		if err := t.Remember("commit:price", p); err != nil {
			return err
		}
	}
	var roster string
	if !t.Recall("commit:roster", &roster) {
		got, err := e.fx.RosterID()
		if err != nil {
			return err
		}
		roster = got
		if err := t.Remember("commit:roster", roster); err != nil {
			return err
		}
	}
	var lines int
	if !t.Recall("commit:lines", &lines) {
		var err error
		if lines, err = e.fx.Stamp(provisionalStage); err != nil {
			return err
		}
		if err := t.Remember("commit:lines", lines); err != nil {
			return err
		}
	}
	line := DesignStage(st, p, lines, roster, end)
	var stamped bool
	if !t.Recall("commit:stamped", &stamped) {
		if _, err := e.fx.Stamp(line); err != nil {
			return err
		}
		if err := t.Remember("commit:stamped", true); err != nil {
			return err
		}
	}
	st.DesignStage = line
	var head string
	if !t.Recall("commit:head", &head) {
		got, err := e.judge.Commit(t, "draft", "plan", st.Plan, "docs(flow): draft "+planStem(st.Plan))
		if err != nil {
			return err
		}
		head = got
		if err := t.Remember("commit:head", head); err != nil {
			return err
		}
	}
	if head != "" {
		t.Head = head
	}
	st.Summary.Drafted = e.drafted()
	st.Summary.USD = p.USD
	st.Summary.Sources = sourceCounts(st.Findings)
	st.Phase = PhaseCommitted
	e.derive()
	return nil
}

// planStem is the plan's file name without its directory and extension.
func planStem(plan string) string {
	return strings.TrimSuffix(filepath.Base(plan), filepath.Ext(plan))
}

// finalCheck joins the plan and runs `check-plan` on it before the price, the
// stamp and the commit, memoized as chk:check:final<n>. A join that fails on a
// draft gets that story's fix job (as Story 5's joined does whatever its fix
// flag); a check failure is a plan-check question on the plan's head, once; a
// plan that still fails after its answer is an error, and the plan is not
// committed.
func (e *engine) finalCheck(t *flowcore.Track) error {
	for attempt := 1; ; attempt++ {
		jm, err := e.joined(t, fmt.Sprintf("final%d", attempt))
		if err != nil {
			return err
		}
		e.jm = jm
		var res checkMemo
		memo := fmt.Sprintf("chk:check:final%d", attempt)
		if !t.Recall(memo, &res) {
			_, fails, _, err := e.fx.CheckPlan()
			if err != nil {
				return err
			}
			res = checkMemo{Fails: fails}
			if err := t.Remember(memo, res); err != nil {
				return err
			}
		}
		if res.Fails == "" {
			return nil
		}
		if attempt >= 2 {
			return fmt.Errorf("the plan fails its check after the answer, and is not committed:\n%s", strings.TrimSpace(res.Fails))
		}
		if err := e.planCheck(t, e.nextPass(), "head", checkItems(res.Fails, nil)); err != nil {
			return err
		}
	}
}

// sourceCounts is the findings counted by source for the summary, in the
// order skeleton, premises, seams, review, a source with no findings left out:
// an amendment is counted with the skeleton; a finding that is open,
// unapplied, left to the wave or accepted is open.
func sourceCounts(fs []Finding) []SourceCount {
	var out []SourceCount
	for _, source := range []string{SourceSkeleton, SourcePremises, SourceSeams, SourceReview} {
		c := SourceCount{Source: source}
		for _, f := range fs {
			s := f.Source
			if s == SourceAmendment {
				s = SourceSkeleton
			}
			if s != source {
				continue
			}
			c.Found++
			switch f.State {
			case FindingClosed:
				c.Closed++
			case FindingFixed:
				c.Fixed++
			default:
				c.Open++
			}
		}
		if c.Found > 0 {
			out = append(out, c)
		}
	}
	return out
}
