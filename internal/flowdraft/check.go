package flowdraft

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// item is one thing the join, `check-plan`, its lint or a premise check
// reported about the plan: its text, the plan line it cites (0 when it cites
// none) and what kind of thing it is.
type item struct {
	Severity string // FAIL, WARN, COSMETIC, DESIGN or UNSURE
	Text     string
	Plan     int    // the plan line it cites, 0 when it cites none
	Story    string // the story the text names when it cites no line, or a marker's story
	Tier     string // light, mechanical or brief: the item is a landmine marker in a story of that tier
	Parallel bool   // it is about a **Parallel:** pair
	Design   bool   // a premise verdict the manager settles: DESIGN, UNSURE or classless
	Draft    bool   // a join failure that names a story's draft (Story)
}

var (
	// failPrefixRE is what a check's FAIL and WARN lines open with.
	failPrefixRE = regexp.MustCompile(`^(?:FAIL|WARN) \[[a-z]+\] \S+: `)
	// planLineRE reads the plan line a failure cites.
	planLineRE = regexp.MustCompile(`(?:\bline |\bplan:)(\d+)`)
	// namedStoryRE reads a story a failure names.
	namedStoryRE = regexp.MustCompile(`\bStory ([^\s:()]+)`)
	// markerFailRE reads `check-plan`'s landmine-marker failure: the story,
	// and the tier it is in.
	markerFailRE = regexp.MustCompile(`^Story (\S+) \(line \d+\): (light|mechanical|brief), but its code has `)
	// draftFileRE reads the draft a join failure names.
	draftFileRE = regexp.MustCompile(`\bS([^\s/]+?)\.md\b`)
	// joinEntryRE reads the entry a join failure names.
	joinEntryRE = regexp.MustCompile(`\bthe Story ([^\s:()]+) entry\b`)
)

// failItem is a FAIL or WARN line of `check-plan`, with its prefix taken off,
// as an item of that severity. A landmine marker carries its story and tier;
// a pair is the head's; any other carries the plan line it cites, else the
// story it names.
func failItem(severity, line string) item {
	text := failPrefixRE.ReplaceAllString(strings.TrimSpace(line), "")
	it := item{Severity: severity, Text: text}
	if m := markerFailRE.FindStringSubmatch(text); m != nil {
		it.Story, it.Tier = m[1], m[2]
		return it
	}
	if strings.Contains(text, "**Parallel:**") {
		it.Parallel = true
		return it
	}
	if m := planLineRE.FindStringSubmatch(text); m != nil {
		it.Plan, _ = strconv.Atoi(m[1])
		return it
	}
	if m := namedStoryRE.FindStringSubmatch(text); m != nil {
		it.Story = m[1]
	}
	return it
}

// joinItem is one failure line of `loom flow join`: a story's draft when it
// names `S<id>.md`, a story's entry when it names `the Story <id> entry`, and
// else the plan's head.
func joinItem(line string) item {
	text := failPrefixRE.ReplaceAllString(strings.TrimSpace(line), "")
	it := item{Severity: "FAIL", Text: text}
	if m := draftFileRE.FindStringSubmatch(text); m != nil {
		it.Story, it.Draft = m[1], true
	} else if m := joinEntryRE.FindStringSubmatch(text); m != nil {
		it.Story = m[1]
	}
	return it
}

// premiseItem is a premise check's verdict line (not a HOLDS) as an item. A
// verdict that is COSMETIC is a fix for the story's drafter; any other is the
// manager's to settle, an UNSURE one whatever class it carries and one with
// no class too, which is never guessed cosmetic.
func premiseItem(v flowcore.PremiseVerdict) item {
	it := item{Severity: v.Class, Text: v.Text, Plan: v.Line}
	if v.Class == "COSMETIC" && v.Verdict != "UNSURE" {
		return it
	}
	it.Design = true
	if v.Class != "DESIGN" {
		it.Severity = "UNSURE"
	}
	return it
}

// checkItems are the items of a `check-plan` run: each line of fails, then
// each lint warning.
func checkItems(fails string, warns []string) []item {
	var its []item
	for _, l := range textLines(fails) {
		its = append(its, failItem("FAIL", l))
	}
	for _, l := range warns {
		if l = strings.TrimSpace(l); l != "" {
			its = append(its, failItem("WARN", l))
		}
	}
	return its
}

// textLines are s's lines, trimmed, without the empty ones.
func textLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// Where an item belongs in the joined plan.
const (
	placeDraft = "draft" // a line inside a story's draft: that story's fix
	placeEntry = "entry" // a line of a story's entry: the manager's
	placeHead  = "head"  // above the first story, or in no story: the manager's
)

// where is the story and the kind of place an item belongs to; Line is the
// draft line, for placeDraft (0 when the item names the draft and no line).
type where struct {
	Story string
	Kind  string
	Line  int
}

// placeItem places it in the plan joined as jm (a plan line is of that
// plan: the join the check ran after, never the plan as it stands). A line
// inside a story's draft is that story's, as the draft line n - Start + 1; a
// line from the story's heading to its entry's last is the entry's; any other
// line is the head's. A marker is its story's entry's, a pair the head's, and
// an item with no line is placed by the story it names, when the plan has it.
func placeItem(jm JoinMap, it item, known func(string) bool) where {
	switch {
	case it.Parallel:
		return where{Kind: placeHead}
	case it.Tier != "":
		if known(it.Story) {
			return where{Story: it.Story, Kind: placeEntry}
		}
		return where{Kind: placeHead}
	case it.Plan > 0:
		for _, j := range jm.Stories {
			if it.Plan >= j.Start && it.Plan < j.Start+j.Lines {
				return where{Story: j.ID, Kind: placeDraft, Line: it.Plan - j.Start + 1}
			}
			if it.Plan >= j.Entry[0]-2 && it.Plan <= j.Entry[1] {
				return where{Story: j.ID, Kind: placeEntry}
			}
		}
	case it.Story != "" && known(it.Story):
		if it.Draft {
			return where{Story: it.Story, Kind: placeDraft}
		}
		return where{Story: it.Story, Kind: placeEntry}
	}
	return where{Kind: placeHead}
}

// spanOf is story id's range in the joined plan jm.
func spanOf(jm JoinMap, id string) (Joined, bool) {
	for _, j := range jm.Stories {
		if j.ID == id {
			return j, true
		}
	}
	return Joined{}, false
}
