package flowcore

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// TagLine is line's value after tag ("FINDING:"), if line starts with it,
// with markdown's wrapper taken off: the run of `*` and backticks opening
// the line, closed right after the tag (**FINDING:** …) or at the line's
// end (**FINDING: …**), and a pair around the whole value (QUESTION:
// `Which?`). A code span inside the value stays whole; trimming every
// marker off both ends cut a PLAN line's closing backtick, and left a bold
// tag's value a leading space no FINDING or VERDICT read (feedback thread
// 18).
func TagLine(line, tag string) (string, bool) {
	line = strings.TrimSpace(line)
	open := markers(line)
	v, ok := strings.CutPrefix(line[len(open):], tag)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	if closing := reversed(open); closing != "" {
		if after, ok := strings.CutPrefix(v, closing); ok {
			v = after
		} else {
			v = strings.TrimSuffix(v, closing)
		}
	}
	return unwrapped(strings.TrimSpace(v)), true
}

// markers is s's leading run of markdown's `*` and backticks.
func markers(s string) string { return s[:len(s)-len(strings.TrimLeft(s, "*`"))] }

// reversed is the marker run s backwards, the run that closes it.
func reversed(s string) string {
	b := []byte(s)
	slices.Reverse(b)
	return string(b)
}

// unwrapped is v without a marker pair around the whole of it (`all of
// it`, **all of it**); a value with markers inside keeps them all, since
// its ends belong to spans of its own (`a` and `b`).
func unwrapped(v string) string {
	open := markers(v)
	closing := reversed(open)
	if open == "" || len(v) <= 2*len(open) || !strings.HasSuffix(v, closing) {
		return v
	}
	inner := v[len(open) : len(v)-len(closing)]
	if strings.ContainsAny(inner, "*`") {
		return v
	}
	return strings.TrimSpace(inner)
}

// PremiseGroup is the flagged sections of up to three stories, for one
// premise-check.
type PremiseGroup struct {
	Stories []string
	Text    string
}

var premiseHeadRE = regexp.MustCompile(`^(Preamble|Story (\S+)) \(plan:\d+\): \d+ premises, (\d+) flagged$`)

// PremiseGroups splits plan_premises.py's output into groups of up to per
// flagged sections, keeping each section's header and flag lines.
func PremiseGroups(out string, per int) []PremiseGroup {
	var groups []PremiseGroup
	var cur *PremiseGroup
	keep := false
	for _, line := range strings.Split(out, "\n") {
		if m := premiseHeadRE.FindStringSubmatch(line); m != nil {
			keep = m[3] != "0"
			if !keep {
				continue
			}
			if cur == nil || len(cur.Stories) == per {
				groups = append(groups, PremiseGroup{})
				cur = &groups[len(groups)-1]
			}
			id := m[2]
			if id == "" {
				id = "preamble"
			}
			cur.Stories = append(cur.Stories, id)
			cur.Text += line + "\n"
			continue
		}
		if keep && strings.HasPrefix(line, "  plan:") {
			cur.Text += line + "\n"
		} else if !strings.HasPrefix(line, "  ") {
			keep = false
		}
	}
	return groups
}

// PremiseVerdict is one premise-check report line.
type PremiseVerdict struct {
	Line    int
	Verdict string // HOLDS, MOVED, RENAMED, STALE, CLASH or UNSURE
	Class   string // COSMETIC, DESIGN or "-"
	Fix     string
	Text    string // the line as reported
}

var verdictRE = regexp.MustCompile(`^plan:(\d+)\s*\|\s*([A-Z]+)\s*\|\s*([A-Z-]+)\s*\|([^|]*)\|?(.*)$`)

// PremiseVerdicts reads a premise-check report's verdict lines.
func PremiseVerdicts(text string) []PremiseVerdict {
	var out []PremiseVerdict
	for _, line := range strings.Split(text, "\n") {
		line = strings.Trim(strings.TrimSpace(line), "`")
		m := verdictRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		out = append(out, PremiseVerdict{Line: n, Verdict: m[2], Class: m[3], Fix: strings.TrimSpace(m[5]), Text: line})
	}
	return out
}

// ScrubbedVar reports whether a flow command or agent job drops the variable
// name from its submitter's environment (spec §2a, 4): the parent Claude
// session's own, which tie a process to that session (its messaging bridge,
// its mod link, its effort), and which would make an owner's answer a
// manager session in a run's record.
func ScrubbedVar(name string) bool {
	switch name {
	case "CLAUDECODE", "AI_AGENT", "CLAUDE_PID", "CLAUDE_EFFORT", "CLAUDE_JOB_DIR", "LOOM_MOD_SOCKET",
		"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_BRIDGE_SESSION_ID",
		"CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN",
		"CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_EXECPATH":
		return true
	}
	return false
}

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
	// Context is the OWNER: report's CONTEXT: line (what was being done,
	// what went wrong, what the answer decides) and Options its OPTION:
	// lines, in order: the fixes the manager offers the owner. Both are
	// optional; a report without them reads as before.
	Context string   `json:",omitempty"`
	Options []Option `json:",omitempty"`
	// Lines is the report's lines, in order, whose tag is one of the tags the
	// host named to ParseVerdict, each as "<TAG> <value>" (the tag with its
	// colon: "SETTLED: K1: split"; a tag with no value is the bare tag). A
	// run's verdicts, which name none, carry none, and their memo is as it was.
	Lines []string `json:",omitempty"`
}

// OptionLine is how every manager prompt asks for an OPTION: line: an
// answer, then " — ", what it does and a brief pro and con of it, which the
// card shows under the option's button (Option.Note).
const OptionLine = "`OPTION: <an answer, in the form the question takes> — <what it does>. Pro: <what it gains>. Con: <what it costs>.`"

// Option is a fix the manager offers the owner (an OPTION: line): an answer
// in the form its question takes, and what it does with its pro and con.
// Redo marks the ready answer the engine writes when the manager's work
// failed only on form (RedoText).
type Option struct {
	Answer string `json:"answer"`
	Note   string `json:"note,omitempty"`
	Redo   bool   `json:"redo,omitempty"`
}

// OptionsMax is the most options a report gives a card, and OptionMax the
// most bytes of an option's answer and note together: every view change
// sends every client the open cards, and a card has no room for more.
const (
	OptionsMax = 6
	OptionMax  = 1 << 10
)

// addOption is options with the OPTION: line value read onto its end, unless
// options already hold OptionsMax or the option is over OptionMax, which is
// dropped whole: a cut answer would be another answer.
func addOption(options []Option, value string) []Option {
	o := ParseOption(value)
	if len(options) >= OptionsMax || len(o.Answer)+len(o.Note) > OptionMax {
		return options
	}
	return append(options, o)
}

// ParseOption reads an OPTION: line's value: the answer before its first
// " — " (else " -- "), the note after it, both trimmed. With no separator
// all of it is the answer.
func ParseOption(value string) Option {
	for _, sep := range []string{" — ", " -- "} {
		if a, n, ok := strings.Cut(value, sep); ok {
			return Option{Answer: strings.TrimSpace(a), Note: strings.TrimSpace(n)}
		}
	}
	return Option{Answer: strings.TrimSpace(value)}
}

// ParseVerdict reads report's ANSWER:, AMEND:, OWNER:, READING:,
// RECOMMEND:, CONTEXT: and OPTION: lines, each through TagLine. A report with neither an ANSWER:
// nor an OWNER: line, with both, with an empty or a second ANSWER: line, is
// an error: the engine never guesses a decision. An OWNER: line with no
// text is still an OWNER: (the question's own text is then the card's). Every
// other line that starts with one of tags (each with its colon, as TagLine
// takes it) is kept in Verdict.Lines; a line is never both.
func ParseVerdict(report string, tags []string) (Verdict, error) {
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
		} else if t, ok := TagLine(line, "CONTEXT:"); ok {
			v.Context = t
		} else if t, ok := TagLine(line, "OPTION:"); ok {
			v.Options = addOption(v.Options, t)
		} else {
			for _, tag := range tags {
				if t, ok := TagLine(line, tag); ok {
					v.Lines = append(v.Lines, strings.TrimSpace(tag+" "+t))
					break
				}
			}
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
