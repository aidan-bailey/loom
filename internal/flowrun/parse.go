package flowrun

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// Review is a review report's lines (spec §5.6).
type Review struct {
	Verdict  string
	Findings []Finding
	Plan     []string
}

// findingRE reads a FINDING line's value; `design` may come bracketed, as a
// reviewer copying the notation writes it (part 3b's probe, 2026-11-06).
var findingRE = regexp.MustCompile(`^(Critical|Important|Minor)\s+(\[?design\]?\s+)?(\S+?):(\d+)(?:-\d+)?\s+(.+)$`)

// ParseReview reads a review's FINDING, PLAN and VERDICT lines. A review
// with no VERDICT line, or a FINDING line it can't read, is an error.
func ParseReview(text string) (Review, error) {
	var r Review
	for _, line := range strings.Split(text, "\n") {
		if v, ok := TagLine(line, "FINDING:"); ok {
			if noFinding(v) {
				continue
			}
			f, err := parseFinding(v)
			if err != nil {
				return Review{}, err
			}
			r.Findings = append(r.Findings, f)
		} else if v, ok := TagLine(line, "PLAN:"); ok && v != "" {
			r.Plan = append(r.Plan, v)
		} else if v, ok := TagLine(line, "VERDICT:"); ok {
			r.Verdict = v
		}
	}
	if r.Verdict != "APPROVED" && r.Verdict != "CHANGES_REQUESTED" {
		return Review{}, errors.New("its report has no VERDICT line")
	}
	return r, nil
}

// noFinding reports whether a FINDING line's value says there is none
// (`FINDING: none`), as a reviewer that found nothing may write, the way
// flow's plan-stage reviewers are told to; any other value is a finding to
// read.
func noFinding(v string) bool { return strings.EqualFold(strings.TrimSuffix(v, "."), "none") }

// parseFinding reads a FINDING line's value.
func parseFinding(v string) (Finding, error) {
	m := findingRE.FindStringSubmatch(v)
	if m == nil {
		return Finding{}, fmt.Errorf("a FINDING line it can't read: %q", v)
	}
	n, _ := strconv.Atoi(m[4])
	return Finding{Severity: m[1], Design: m[2] != "", File: m[3], Line: n, Fix: m[5]}, nil
}

// DocPass is a doc writer's report lines (the doc pass's spec, §4): how
// many DOC and LESSON lines it wrote, and its FINDING lines.
type DocPass struct {
	Docs, Lessons int
	Findings      []Finding
}

// ParseDocs reads a doc writer's DOC, LESSON and FINDING lines. A FINDING
// line it can't read is an error, as in a review; a finding's design flag
// is dropped, since the spec already decided what the code should do.
func ParseDocs(text string) (DocPass, error) {
	var d DocPass
	for _, line := range strings.Split(text, "\n") {
		if v, ok := TagLine(line, "DOC:"); ok && v != "" {
			d.Docs++
		} else if v, ok := TagLine(line, "LESSON:"); ok && v != "" {
			d.Lessons++
		} else if v, ok := TagLine(line, "FINDING:"); ok && !noFinding(v) {
			f, err := parseFinding(v)
			if err != nil {
				return DocPass{}, err
			}
			f.Design = false
			d.Findings = append(d.Findings, f)
		}
	}
	return d, nil
}

// Blocking reports whether r found a Critical or an Important.
func (r Review) Blocking() bool { return len(blocking(r.Findings)) > 0 }

func blocking(fs []Finding) []Finding {
	var out []Finding
	for _, f := range fs {
		if f.Severity != "Minor" {
			out = append(out, f)
		}
	}
	return out
}

// Counts is r's Critical, Important and Minor counts.
func (r Review) Counts() [3]int {
	var c [3]int
	for _, f := range r.Findings {
		switch f.Severity {
		case "Critical":
			c[0]++
		case "Important":
			c[1]++
		default:
			c[2]++
		}
	}
	return c
}

// Minors is r's Minor findings.
func (r Review) Minors() []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Severity == "Minor" {
			out = append(out, f)
		}
	}
	return out
}

// Deviations counts a developer report's DEVIATION lines.
func Deviations(text string) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		if v, ok := TagLine(line, "DEVIATION:"); ok && v != "" {
			n++
		}
	}
	return n
}

// The premise-check parsers and the manager's verdict are flowcore's; the
// types are aliases and the functions forward.
type (
	// PremiseGroup is flowcore.PremiseGroup.
	PremiseGroup = flowcore.PremiseGroup
	// PremiseVerdict is flowcore.PremiseVerdict.
	PremiseVerdict = flowcore.PremiseVerdict
	// Verdict is flowcore.Verdict.
	Verdict = flowcore.Verdict
)

// TagLine is flowcore.TagLine.
func TagLine(line, tag string) (string, bool) { return flowcore.TagLine(line, tag) }

// PremiseGroups is flowcore.PremiseGroups.
func PremiseGroups(out string, per int) []PremiseGroup { return flowcore.PremiseGroups(out, per) }

// PremiseVerdicts is flowcore.PremiseVerdicts.
func PremiseVerdicts(text string) []PremiseVerdict { return flowcore.PremiseVerdicts(text) }

// ScrubbedVar is flowcore.ScrubbedVar.
func ScrubbedVar(name string) bool { return flowcore.ScrubbedVar(name) }

// ParseVerdict is flowcore.ParseVerdict with no host tags.
func ParseVerdict(report string) (Verdict, error) { return flowcore.ParseVerdict(report, nil) }
