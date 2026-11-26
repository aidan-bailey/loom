package flowdraft

import (
	"fmt"
	"strconv"
	"strings"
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
