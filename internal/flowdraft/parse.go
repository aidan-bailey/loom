package flowdraft

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// tagLine is flowcore.TagLine with a leading list bullet taken off: a report
// line that starts `- FINDING` is still a FINDING line, and a line the reader
// skipped would lose a finding silently.
func tagLine(line, tag string) (string, bool) {
	return flowcore.TagLine(strings.TrimPrefix(strings.TrimSpace(line), "- "), tag)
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

// entryStoryRE reads the story id of an ENTRY finding's subject.
var entryStoryRE = regexp.MustCompile(`^Story\s+(\S+)`)

// parseSkeletonReview reads a skeleton review's FINDING lines and its
// COVERAGE line. The findings come back unnumbered (the caller numbers them
// with addFinding): Source skeleton, the severity, the story an ENTRY
// finding names, and Text the kind, the subject and the rest (`SPEC §5: ...`).
// A FINDING line it can't read, or a report with no COVERAGE line, is an
// error.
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
				if s := entryStoryRE.FindStringSubmatch(m[3]); s != nil {
					f.Stories = []string{s[1]}
				}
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
