package flowrun

import (
	"fmt"
	"strings"
)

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
	b.WriteString("\n## Your report\n\nAnswer in the form the question takes with `ANSWER: <the decision>`, and add `AMEND: <the text that records it in the spec>` when the spec should keep it; or hand the question to the owner with `OWNER: <the question, as the owner should read it>`, `CONTEXT: <what was being done, what went wrong, what the answer decides>`, `READING: <what the spec says on it>`, an `OPTION: <an answer, in the form the question takes> — <what it does and costs>` line for each of two or three real fixes (never stop), and `RECOMMEND: <the option you would pick>`. Never answer `stop`: that is the owner's. Each value is one line. End with `STATUS: DONE`.\n")
	if e := strings.TrimSpace(earlier); e != "" {
		fmt.Fprintf(&b, "\n## Your last attempt failed\n\n%s\n\nFix it, or hand the question to the owner.\n", e)
	}
	return b.String()
}
