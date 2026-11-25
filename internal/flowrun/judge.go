package flowrun

import (
	"errors"
	"fmt"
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
