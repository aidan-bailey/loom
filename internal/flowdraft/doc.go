package flowdraft

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// StateDoc is the state as markdown, for the `drafts-state` document: the
// phase, the start and the base, the Design stage line once it is written, a
// table a story (tier, form, effort, drafter, what was settled, its open
// findings, its plan review, its fixer), the open question, and, once the
// draft has ended, the summary.
func StateDoc(st *State) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Draft state: %s\n\n", st.ID)
	fmt.Fprintf(&b, "**Phase:** %s\n", st.Phase)
	fmt.Fprintf(&b, "**Status:** %s. **Started:** %s. **Base:** %s.", st.Status, st.Start, st.Base)
	if st.End != "" {
		fmt.Fprintf(&b, " **Ended:** %s.", st.End)
	}
	b.WriteString("\n")
	if st.DesignStage != "" {
		b.WriteString(st.DesignStage + "\n")
	}
	b.WriteString("\n| Story | Tier | Form | Effort | Drafter | Settled | Findings | Plan review | Fixer |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range st.Stories {
		form, effort := s.Form, s.Effort
		if form == "" {
			form = "full"
		}
		if effort == "" {
			effort = "high"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %d | %d | %s | %s |\n", s.ID, s.Tier, form, effort, s.Row.Drafter, s.Row.Settled, s.Row.Findings, s.Row.Review, s.Row.Fixer)
	}
	if q := st.Question; q != nil {
		b.WriteString("\n## Open question\n\n")
		fmt.Fprintf(&b, "`%s` (%s", q.Key, q.Kind)
		if q.Story != "" {
			fmt.Fprintf(&b, ", Story %s", q.Story)
		}
		b.WriteString(")\n\n" + strings.TrimSpace(q.Text) + "\n")
		if q.Ask != "" {
			fmt.Fprintf(&b, "\nAsk: %s\n", q.Ask)
		}
		if q.Reading != "" {
			fmt.Fprintf(&b, "Reading: %s\n", q.Reading)
		}
		if q.Recommend != "" {
			fmt.Fprintf(&b, "Recommend: %s\n", q.Recommend)
		}
	}
	if flowcore.Ended(st.Status) {
		b.WriteString("\n## Summary\n\n" + SummaryText(st))
	}
	return b.String()
}

// SummaryText is the draft's summary as text, the part of StateDoc after its
// table, and what `loom flow draft show` prints once the draft has ended: how
// many stories were drafted, each source's findings and what became of them,
// which stories the plan review read and which it skipped, the wave's jobs,
// the **Parallel:** pairs dropped, the findings the owner left
// open, the re-check's Minor findings sent to a fixer with no card (when there were
// any) and those of them left open, and the cost against the budget. It is
// never empty.
func SummaryText(st *State) string {
	sm := st.Summary
	var b strings.Builder
	fmt.Fprintf(&b, "Drafted %d of %d stories.\n", sm.Drafted, len(st.Stories))
	var found []string
	for _, c := range sm.Sources {
		if c.Found > 0 {
			found = append(found, fmt.Sprintf("%s %d found (%d closed, %d fixed, %d open)", c.Source, c.Found, c.Closed, c.Fixed, c.Open))
		}
	}
	if len(found) == 0 {
		b.WriteString("Findings: none.\n")
	} else {
		fmt.Fprintf(&b, "Findings: %s.\n", strings.Join(found, "; "))
	}
	fmt.Fprintf(&b, "Plan review: read %s; skipped %s.\n", storyList(sm.Reviewed), storyList(sm.Skipped))
	fmt.Fprintf(&b, "Fix wave: %d wave jobs.\n", sm.WaveJobs)
	fmt.Fprintf(&b, "Parallel pairs dropped: %s.\n", listOrNone(sm.Dropped))
	fmt.Fprintf(&b, "Left open by the owner: %s.\n", listOrNone(sm.Open))
	if len(sm.Minors) > 0 {
		var left []string
		for _, id := range sm.Minors {
			if f := st.findingByID(id); f != nil && f.State == FindingAccepted {
				left = append(left, id)
			}
		}
		fmt.Fprintf(&b, "Re-check Minors sent to a fixer with no card: %s; left open: %s.\n", strings.Join(sm.Minors, ", "), listOrNone(left))
	}
	if l := flowcore.DiscussedLine(st.Answers); l != "" {
		b.WriteString(l + "\n")
	}
	fmt.Fprintf(&b, "Cost: $%.2f", sm.USD)
	b.WriteString(flowcore.PartialNote(sm.UnpricedModels))
	if st.Budget > 0 {
		fmt.Fprintf(&b, " against a budget of $%s", strconv.FormatFloat(st.Budget, 'f', -1, 64))
	}
	b.WriteString(".\n")
	return b.String()
}

// storyList is ids as `Story 1, Story 2`, or `none`.
func storyList(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return "Story " + strings.Join(ids, ", Story ")
}

// listOrNone is xs joined by commas, or `none`.
func listOrNone(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}
