package flowcore

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// A discussion of a parked question with the manager (spec
// docs/superpowers/specs/2026-12-02-manager-card-discussion-design.md §5).
// Each owner message is a turn: an agent run of its own that continues the
// manager's Claude session. The state keeps only the owner's side
// (Common.Threads); a reply is read from the turn's agent record.

// DiscussTurns is how many turns one question's discussion takes.
const DiscussTurns = 12

// DiscussMax is the longest owner message, in bytes.
const DiscussMax = 4 << 10

// Turn is one owner message of a discussion and the agent run that answers
// it. Common.Threads holds a parked question's turns by its key, beside the
// question rather than in it, so a re-park of the same question keeps them;
// Common.Answer moves them into the answer's record (Answer.Thread).
type Turn struct {
	Text string `json:"text"`
	Run  string `json:"run"`
}

// TurnName is the agent run name of turn n of the discussion of question key:
// <id>-talk-<the first 8 hex digits of the key's SHA-256>-<n>, as MgrStep
// names a manager step.
func TurnName(id, key string, n int) string {
	h := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%s-talk-%x-%d", id, h[:4], n)
}

// discussReport is how a discussion turn ends, in both prompts: the agent
// run's settle refuses a report with no STATUS line and writes no report.md.
const discussReport = "Reply in plain prose, briefly. When you would propose an answer, end with an `OPTION: <an answer, in the form the question takes> — <what it does and costs>` line for each, written to stand alone, never `stop`. You edit nothing, and nothing you say answers the question: only the owner's answer does. End your reply with `STATUS: DONE` on a line of its own."

// DiscussPrompt is a turn's prompt when it continues a session that already
// holds the question.
func DiscussPrompt(message string) string {
	return "The owner replies about the question you are discussing:\n\n" + strings.TrimSpace(message) + "\n\n" + discussReport + "\n"
}

// DiscussBrief is the first turn's brief when no manager step handled the
// question: the run or draft id, the plan, the question as its card shows it
// (takes: the form its answer takes), the spec's `## Answers` text, then the
// owner's message.
func DiscussBrief(id, plan string, q Question, takes, answers, message string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The owner is discussing a parked question of %s with you, as the manager. The spec is in your system prompt; the answers recorded since are below. The plan is %s.\n\n", id, plan)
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
	fmt.Fprintf(&b, "Its answer takes: %s.\n\n%s\n", takes, q.Text)
	for _, l := range []struct{ label, text string }{{"The manager asked", q.Ask}, {"Context", q.Context}, {"The spec says", q.Reading}} {
		if l.text != "" {
			fmt.Fprintf(&b, "\n%s: %s\n", l.label, l.text)
		}
	}
	b.WriteString("\n## The owner says\n\n" + strings.TrimSpace(message) + "\n\n" + discussReport + "\n")
	return b.String()
}

// ReadReply is a turn's report as the card shows it: its text, without its
// OPTION: lines and its STATUS: line, trimmed, and its options in order.
func ReadReply(report string) (text string, options []Option) {
	var keep []string
	for _, line := range strings.Split(report, "\n") {
		if t, ok := TagLine(line, "OPTION:"); ok {
			options = append(options, ParseOption(t))
			continue
		}
		if _, ok := TagLine(line, "STATUS:"); ok {
			continue
		}
		keep = append(keep, line)
	}
	return strings.TrimSpace(strings.Join(keep, "\n")), options
}

// DiscussedLine is the record's line for the questions of answers that were
// discussed with the manager, "Discussed: 1 question, 3 turns.", or "" when
// none was.
func DiscussedLine(answers []Answer) string {
	questions, turns := 0, 0
	for _, a := range answers {
		if len(a.Thread) > 0 {
			questions++
			turns += len(a.Thread)
		}
	}
	if questions == 0 {
		return ""
	}
	return fmt.Sprintf("Discussed: %d %s, %d %s.", questions, plural(questions, "question"), turns, plural(turns, "turn"))
}

// plural is word, with an s unless n is 1.
func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
