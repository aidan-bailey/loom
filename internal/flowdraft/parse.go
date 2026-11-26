package flowdraft

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// bulletRE is a list bullet at the start of a line: `- `, `* `, `+ `, or a
// number and a `.` or `)`.
var bulletRE = regexp.MustCompile(`^([-*+]|\d+[.)])\s+`)

// tagLine is flowcore.TagLine with a leading list bullet taken off: a report
// line that starts `- FINDING`, `* FINDING` or `1. FINDING` is still a
// FINDING line, and a line the reader skipped would lose a finding silently.
func tagLine(line, tag string) (string, bool) {
	return flowcore.TagLine(bulletRE.ReplaceAllString(strings.TrimSpace(line), ""), tag)
}

// questionHeadings are the five lists of a question round's file, in order.
var questionHeadings = []string{"## Names used", "## Names defined", "## Proposed", "## Entry lines", "## Size"}

// checkQuestions is nil when text is a questions file: the five headings,
// each once and in order, each followed by a line (`none` for an empty
// list). It reads no list's content; a file that fails goes to a fresh
// drafter with the same brief, since the engine never guesses what it holds.
func checkQuestions(text string) error {
	at, body := -1, false
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "## ") {
			if at >= 0 && !body {
				return fmt.Errorf("the list under %q is empty: it says none when it has nothing", questionHeadings[at])
			}
			if at+1 >= len(questionHeadings) || t != questionHeadings[at+1] {
				return fmt.Errorf("the heading %q is not the next of the five lists (%s)", t, strings.Join(questionHeadings, ", "))
			}
			at, body = at+1, false
			continue
		}
		if at >= 0 && t != "" {
			body = true
		}
	}
	switch {
	case at < len(questionHeadings)-1:
		return fmt.Errorf("it stops before %q: a questions file holds the five lists %s", questionHeadings[at+1], strings.Join(questionHeadings, ", "))
	case !body:
		return fmt.Errorf("the list under %q is empty: it says none when it has nothing", questionHeadings[at])
	}
	return nil
}

// reviewFindingRE reads a skeleton review's FINDING value: a severity, what
// the finding is about (SPEC §<section>, CONTRACT <name> or ENTRY Story <id>
// <line>), and the rest after the first colon and a space.
var reviewFindingRE = regexp.MustCompile(`^(Critical|Important)\s+(SPEC|CONTRACT|ENTRY)\s+(.+?):\s+(.+)$`)

// entryStoryRE reads the story id of an ENTRY finding's subject: `Story <id>`
// and what the line is, an id being letters and digits in dotted parts, so
// that `Story 4,` or `Story 4's` is no id.
var entryStoryRE = regexp.MustCompile(`^Story\s+([0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)(?:\s|$)`)

// parseSkeletonReview reads a skeleton review's FINDING lines and its
// COVERAGE line. The findings come back unnumbered (the caller numbers them
// with addFinding): Source skeleton, the severity, the story an ENTRY
// finding names, and Text the kind, the subject and the rest (`SPEC §5: ...`).
// A FINDING line it can't read (an ENTRY finding whose subject is not
// `Story <id>` included), or a report with no COVERAGE line, is an error.
func parseSkeletonReview(text string) (found []Finding, coverage string, err error) {
	for _, line := range strings.Split(text, "\n") {
		if v, ok := tagLine(line, "FINDING"); ok {
			if strings.EqualFold(strings.TrimSuffix(v, "."), "none") {
				continue
			}
			m := reviewFindingRE.FindStringSubmatch(v)
			if m == nil {
				return nil, "", fmt.Errorf("a FINDING line it can't read: %q", v)
			}
			f := Finding{Source: SourceSkeleton, Severity: m[1], Entry: m[2] == "ENTRY", Text: m[2] + " " + m[3] + ": " + m[4]}
			if f.Entry {
				s := entryStoryRE.FindStringSubmatch(m[3])
				if s == nil {
					return nil, "", fmt.Errorf("an ENTRY finding names its story as `ENTRY Story <id> <line>`: %q", v)
				}
				f.Stories = []string{s[1]}
			}
			found = append(found, f)
		} else if v, ok := tagLine(line, "COVERAGE"); ok && v != "" {
			coverage = v
		}
	}
	if coverage == "" {
		return nil, "", errors.New("its report has no COVERAGE line")
	}
	return found, coverage, nil
}

// skeletonFile is the text of findings/skeleton.md: each finding on a line
// with its id (the caller has numbered them: found[i].ID), then the
// reviewer's COVERAGE line.
func skeletonFile(found []Finding, coverage string) string {
	var b strings.Builder
	b.WriteString("# The skeleton review\n\n")
	if len(found) == 0 {
		b.WriteString("FINDING none\n")
	}
	for _, f := range found {
		fmt.Fprintf(&b, "%s: FINDING %s %s\n", f.ID, f.Severity, f.Text)
	}
	fmt.Fprintf(&b, "\nCOVERAGE %s\n", coverage)
	return b.String()
}

// settlement is the manager's settlement lines: Settled and Closed map a
// finding id to what changed or why it is wrong, Splits are the accepted
// splits, Fixes the drafts an amendment touches, and Waves the stories a
// finding is left to the wave.
type settlement struct {
	Settled, Closed map[string]string
	Splits          []Split
	Fixes           []Fix
	Waves           map[string][]string
}

// Split is an accepted split: Story's entry becomes the halves A and B.
type Split struct {
	Story, A, B string
}

// Fix is a draft an amendment touches: the story and what changed for it.
type Fix struct {
	Story, Text string
}

// parseSettlement reads lines, a manager verdict's Verdict.Lines (each a tag,
// a space and its value), for SETTLED:, CLOSE:, SPLIT:, FIX: and WAVE:; any
// other line is none of its business. A line it can't read, a finding named
// twice or both settled and closed (or closed and waved), and a story split
// twice are errors, which the judge's check hands back to the manager.
func parseSettlement(lines []string) (settlement, error) {
	s := settlement{Settled: map[string]string{}, Closed: map[string]string{}, Waves: map[string][]string{}}
	for _, line := range lines {
		if v, ok := tagLine(line, "SETTLED:"); ok {
			id, text, err := idAndText("SETTLED:", v)
			if err != nil {
				return settlement{}, err
			}
			if _, dup := s.Settled[id]; dup {
				return settlement{}, fmt.Errorf("%s is settled twice", id)
			}
			if _, both := s.Closed[id]; both {
				return settlement{}, fmt.Errorf("%s is both settled and closed", id)
			}
			s.Settled[id] = text
		} else if v, ok := tagLine(line, "CLOSE:"); ok {
			id, text, err := idAndText("CLOSE:", v)
			if err != nil {
				return settlement{}, err
			}
			if _, dup := s.Closed[id]; dup {
				return settlement{}, fmt.Errorf("%s is closed twice", id)
			}
			if _, both := s.Settled[id]; both {
				return settlement{}, fmt.Errorf("%s is both settled and closed", id)
			}
			if _, both := s.Waves[id]; both {
				return settlement{}, fmt.Errorf("%s is both closed and left to the wave", id)
			}
			s.Closed[id] = text
		} else if v, ok := tagLine(line, "SPLIT:"); ok {
			story, halves, err := idAndText("SPLIT:", v)
			if err != nil {
				return settlement{}, err
			}
			a, b, _ := strings.Cut(halves, ",")
			a, b = strings.TrimSpace(a), strings.TrimSpace(b)
			if a == "" || b == "" || a == b || strings.ContainsAny(a+b, ", \t") {
				return settlement{}, fmt.Errorf("a SPLIT: line names two different halves, as `SPLIT: <story id>: <half id>, <half id>`: %q", v)
			}
			for _, sp := range s.Splits {
				if sp.Story == story {
					return settlement{}, fmt.Errorf("Story %s is split twice", story)
				}
			}
			s.Splits = append(s.Splits, Split{Story: story, A: a, B: b})
		} else if v, ok := tagLine(line, "FIX:"); ok {
			story, text, err := idAndText("FIX:", v)
			if err != nil {
				return settlement{}, err
			}
			s.Fixes = append(s.Fixes, Fix{Story: story, Text: text})
		} else if v, ok := tagLine(line, "WAVE:"); ok {
			id, list, err := idAndText("WAVE:", v)
			if err != nil {
				return settlement{}, err
			}
			if _, dup := s.Waves[id]; dup {
				return settlement{}, fmt.Errorf("%s is left to the wave twice", id)
			}
			if _, both := s.Closed[id]; both {
				return settlement{}, fmt.Errorf("%s is both closed and left to the wave", id)
			}
			var stories []string
			for _, st := range strings.Split(list, ",") {
				st = strings.TrimSpace(st)
				if st == "" || strings.ContainsAny(st, " \t") {
					return settlement{}, fmt.Errorf("a WAVE: line names stories, as `WAVE: <finding id>: <story id>[, <story id>]`: %q", v)
				}
				stories = append(stories, st)
			}
			s.Waves[id] = stories
		}
	}
	return s, nil
}

// idAndText splits a settlement line's value at its first colon: an id with
// no whitespace in it, and a text that is not empty.
func idAndText(tag, v string) (id, text string, err error) {
	id, text, ok := strings.Cut(v, ":")
	id, text = strings.TrimSpace(id), strings.TrimSpace(text)
	if !ok || id == "" || text == "" || strings.ContainsAny(id, " \t") {
		return "", "", fmt.Errorf("a %s line is `%s <id>: <text>`: %q", tag, tag, v)
	}
	return id, text, nil
}

// drafterLines is what a drafter's report says besides its status: the
// entry lines that cannot hold (each `<the entry line>: <why>`), the
// findings it left unapplied by id with why, and the gap it ends on.
type drafterLines struct {
	Entries   []string
	Unapplied map[string]string
	Question  string
}

// parseDrafter reads a drafter's ENTRY:, UNAPPLIED: and QUESTION: lines. An
// empty value is no line, and the last QUESTION: is the gap.
func parseDrafter(text string) drafterLines {
	d := drafterLines{Unapplied: map[string]string{}}
	for _, line := range strings.Split(text, "\n") {
		if v, ok := tagLine(line, "ENTRY:"); ok {
			if v != "" {
				d.Entries = append(d.Entries, v)
			}
		} else if v, ok := tagLine(line, "UNAPPLIED:"); ok {
			id, why, _ := strings.Cut(v, ":")
			if id = strings.TrimSpace(id); id != "" {
				d.Unapplied[id] = strings.TrimSpace(why)
			}
		} else if v, ok := tagLine(line, "QUESTION:"); ok && v != "" {
			d.Question = v
		}
	}
	return d
}

// seamsFinding is one FINDING line of the seams recon: the stories it names,
// whether it is about a story's entry rather than its draft, and the defect.
type seamsFinding struct {
	Severity string
	Stories  []string
	Entry    bool
	Text     string
}

// parseSeams reads a seams recon's FINDING lines (`FINDING <Critical|
// Important> Story <id>[, Story <id>] [ENTRY]: <the defect>`; `FINDING none`
// is no finding) and its COVERAGE line. A FINDING line it can't read, or a
// report with no COVERAGE line, is an error: the engine never guesses what a
// recon meant, and a fresh recon replaces one whose report fails.
func parseSeams(text string) (found []seamsFinding, coverage string, err error) {
	for _, line := range strings.Split(text, "\n") {
		if v, ok := tagLine(line, "FINDING"); ok {
			if strings.EqualFold(strings.TrimSuffix(v, "."), "none") {
				continue
			}
			f, err := parseSeamsFinding(v)
			if err != nil {
				return nil, "", err
			}
			found = append(found, f)
		} else if v, ok := tagLine(line, "COVERAGE"); ok && v != "" {
			coverage = v
		}
	}
	if coverage == "" {
		return nil, "", errors.New("its report has no COVERAGE line")
	}
	return found, coverage, nil
}

// parseSeamsFinding reads the value of one seams FINDING line.
func parseSeamsFinding(v string) (seamsFinding, error) {
	bad := fmt.Errorf("a FINDING line it can't read, which is `FINDING <Critical|Important> Story <id>[, Story <id>] [ENTRY]: <the defect>`: %q", v)
	head, text, ok := strings.Cut(v, ":")
	fields := strings.Fields(head)
	if !ok || len(fields) < 3 || (fields[0] != "Critical" && fields[0] != "Important") {
		return seamsFinding{}, bad
	}
	f := seamsFinding{Severity: fields[0], Text: strings.TrimSpace(text)}
	rest := strings.Join(fields[1:], " ")
	if r, cut := strings.CutSuffix(rest, " ENTRY"); cut {
		rest, f.Entry = r, true
	}
	for _, part := range strings.Split(rest, ",") {
		id, ok := strings.CutPrefix(strings.TrimSpace(part), "Story ")
		id = strings.TrimSpace(id)
		if !ok || id == "" || strings.ContainsAny(id, " \t") {
			return seamsFinding{}, bad
		}
		f.Stories = append(f.Stories, id)
	}
	if f.Text == "" {
		return seamsFinding{}, bad
	}
	return f, nil
}

// reviewLine is one finding of a risk review: its severity (Critical,
// Important, Minor or SPEC), the plan line it cites and the defect with its
// fix direction.
type reviewLine struct {
	Severity string
	Plan     int
	Text     string
}

var (
	// riskFindingRE reads a risk review's FINDING value.
	riskFindingRE = regexp.MustCompile(`^(Critical|Important|Minor)\s+plan:(\d+):\s+(.+)$`)
	// reviewSpecRE reads a risk review's SPEC value.
	reviewSpecRE = regexp.MustCompile(`^plan:(\d+):\s+(.+)$`)
)

// parseReview reads a risk review's FINDING and SPEC lines and its COVERAGE
// line (`FINDING none` is no finding; a re-check's FIXED and OPEN lines are
// not read here). A line it can't read, or a report with no COVERAGE line, is
// an error: the review goes to a fresh reviewer.
func parseReview(text string) (lines []reviewLine, coverage string, err error) {
	for _, line := range strings.Split(text, "\n") {
		if v, ok := tagLine(line, "FINDING"); ok {
			if strings.EqualFold(strings.TrimSuffix(v, "."), "none") {
				continue
			}
			m := riskFindingRE.FindStringSubmatch(v)
			if m == nil {
				return nil, "", fmt.Errorf("a FINDING line it can't read, which is `FINDING <Critical|Important|Minor> plan:<n>: <the defect>`: %q", v)
			}
			n, _ := strconv.Atoi(m[2])
			lines = append(lines, reviewLine{Severity: m[1], Plan: n, Text: m[3]})
		} else if v, ok := tagLine(line, "SPEC"); ok && strings.HasPrefix(v, "plan:") {
			m := reviewSpecRE.FindStringSubmatch(v)
			if m == nil {
				return nil, "", fmt.Errorf("a SPEC line it can't read, which is `SPEC plan:<n>: <what the spec or entry mandates>`: %q", v)
			}
			n, _ := strconv.Atoi(m[1])
			lines = append(lines, reviewLine{Severity: "SPEC", Plan: n, Text: m[2]})
		} else if v, ok := tagLine(line, "COVERAGE"); ok && v != "" {
			coverage = v
		}
	}
	if coverage == "" {
		return nil, "", errors.New("its report has no COVERAGE line")
	}
	return lines, coverage, nil
}

// premiseCountRE finds a premise check's closing count line, `N flags: ...`.
var premiseCountRE = regexp.MustCompile(`(?m)^\W*\d+ flags?\W*:`)

// premiseShape is "" when a premise check's report has its count line, and
// else why it has not: a check cut short by its turns reports only the
// verdicts it reached, and its flags would be lost silently.
func premiseShape(text string) string {
	if premiseCountRE.MatchString(text) {
		return ""
	}
	return "its report has no count line (`N flags: X hold, Y cosmetic, Z design, W unsure`)"
}
