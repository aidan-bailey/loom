package flowdraft

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// The files of the drafts directory the reviews write and read, relative to
// it: the seams recon's report, the copies the reviews and the re-checks
// diff against, and each story's review and risk file.
const (
	seamsFile    = "findings/seams.md"
	reviewingDir = "reviewing"
)

// reviewFileOf is story id's findings/review-S<id>.md.
func reviewFileOf(id string) string { return "findings/review-S" + id + ".md" }

// riskFile is story id's drafter's risk file.
func riskFile(id string) string { return "risk/S" + id + ".md" }

// maxSelects is how many times the selection is made again after the owner
// answers the form questions its failure raised.
const maxSelects = 3

// packetMemo is the seams packet, memoized as chk:packet.
type packetMemo struct {
	Path  string `json:"path"`
	Names int    `json:"names"`
}

// selectMemo is a `plan-review --select` run, memoized as chk:select:<n>.
type selectMemo struct {
	Sel   []Selected `json:"sel"`
	Fails string     `json:"fails"`
}

// selectOffenderRE reads the story a selection failure names: a mechanical
// or brief story whose risk file lists a task its Form reason doesn't name.
var selectOffenderRE = regexp.MustCompile(`Story (\S+) is (?:mechanical|brief) but`)

// reviewStep is the seams and the plan review. It takes the selection (whose
// form questions can draft a story again), copies every draft to reviewing/
// (the seams re-check and the risk re-check diff against the copies, so a copy
// is of the draft the reviewers read), and runs the seams packet's recon and one
// risk reviewer for each story marked review, all at once (Track.Each). Then,
// on the main track and in index order, it records the recon's findings
// (M<n>), each reviewer's (R<story>.<n>) and asks a design-finding question
// for each SPEC finding. The phase is reviewing.
func (e *engine) reviewStep(t *flowcore.Track) error {
	st := e.st
	st.Phase = PhaseReviewing
	sel, err := e.selection(t)
	if err != nil {
		return err
	}
	var copied bool
	if !t.Recall("chk:copied", &copied) {
		if err := e.fx.Copy(reviewingDir, storyIDs(st.Stories)); err != nil {
			return err
		}
		if err := t.Remember("chk:copied", true); err != nil {
			return err
		}
	}
	var pk packetMemo
	if !t.Recall("chk:packet", &pk) {
		path, names, err := e.fx.Packet(false)
		if err != nil {
			return err
		}
		pk = packetMemo{Path: path, Names: names}
		if err := t.Remember("chk:packet", pk); err != nil {
			return err
		}
	}
	pairs, err := e.pairs(t, "review")
	if err != nil {
		return err
	}
	var reviewed []*Story
	why := map[string]string{}
	spans := map[string]Joined{}
	for _, c := range sel {
		s := e.story(c.ID)
		if s == nil || !c.Review {
			continue
		}
		j, ok := spanOf(e.jm, s.ID)
		if !ok {
			return fmt.Errorf("the plan's join has no Story %s, which the selection marks for review", s.ID)
		}
		reviewed = append(reviewed, s)
		why[s.ID], spans[s.ID] = c.Why, j
	}
	reports := make([]flowcore.Report, 1+len(reviewed))
	err = t.Each(len(reports), func(i int, ft *flowcore.Track) error {
		if i == 0 {
			_, r, err := e.shaped(ft, SeamsPrefix, "recon", "", reconBrief(st, e.profile, pk.Path, pairs), flowcore.Scope{}, e.reconShape)
			reports[0] = r
			return err
		}
		s := reviewed[i-1]
		ft.Cur = s.ID
		brief := riskBrief(st, e.profile, s, spans[s.ID], why[s.ID], filepath.Join(st.Drafts, riskFile(s.ID)))
		_, r, err := e.shaped(ft, RiskPrefix(s.ID), "risk-reviewer", "", brief, flowcore.Scope{}, e.riskShape)
		reports[i] = r
		return err
	})
	if err != nil {
		return err
	}
	if err := e.seamsFindings(reports[0], seamsFile); err != nil {
		return err
	}
	for i, s := range reviewed {
		if err := e.reviewFindings(t, s, spans[s.ID], reports[i+1]); err != nil {
			return err
		}
	}
	st.Summary.Reviewed, st.Summary.Skipped = nil, nil
	for i := range st.Stories {
		s := &st.Stories[i]
		if _, ok := spans[s.ID]; !ok {
			s.Row.Review = "skipped"
			st.Summary.Skipped = append(st.Summary.Skipped, s.ID)
			continue
		}
		s.Row.Review = "clean"
		if e.seriousOpen(s.ID) {
			s.Row.Review = "findings"
		}
		st.Summary.Reviewed = append(st.Summary.Reviewed, s.ID)
	}
	e.derive()
	return nil
}

// selection is `loom flow plan-review --select`'s verdict for each story,
// memoized as chk:select:<n>. A failure that names a mechanical or brief
// story is a form question for each story it names (the story's Form is the
// owner's, as for a landmine marker), and the plan is joined and the
// selection made again; any other failure, and the third, is an error, and
// is not memoized: a resume of the draft makes the selection again.
func (e *engine) selection(t *flowcore.Track) ([]Selected, error) {
	for attempt := 1; ; attempt++ {
		var res selectMemo
		memo := fmt.Sprintf("chk:select:%d", attempt)
		fresh := !t.Recall(memo, &res)
		if fresh {
			sel, fails, err := e.fx.Select()
			if err != nil {
				return nil, err
			}
			res = selectMemo{Sel: sel, Fails: fails}
		}
		var offenders []string
		for _, m := range selectOffenderRE.FindAllStringSubmatch(res.Fails, -1) {
			if e.story(m[1]) != nil && !slices.Contains(offenders, m[1]) {
				offenders = append(offenders, m[1])
			}
		}
		if res.Fails != "" && (len(offenders) == 0 || attempt >= maxSelects) {
			// The terminal failure is not remembered: a resume selects again.
			return nil, fmt.Errorf("plan-review --select fails:\n%s", strings.TrimSpace(res.Fails))
		}
		if fresh {
			if err := t.Remember(memo, res); err != nil {
				return nil, err
			}
		}
		if res.Fails == "" {
			return res.Sel, nil
		}
		for _, id := range offenders {
			text := fmt.Sprintf("`loom flow plan-review --select` refuses the plan:\n%s\n\nA story's Form is the owner's to choose: Story %s becomes full (its draft goes to a fresh drafter and its risk review is read), or the Form line's reason names each task its drafter's risk file lists.", strings.TrimSpace(res.Fails), id)
			if err := e.formAsk(t, id, text); err != nil {
				return nil, err
			}
		}
		jm, err := e.joined(t, fmt.Sprintf("sel%d", attempt))
		if err != nil {
			return nil, err
		}
		e.jm = jm
	}
}

// reconShape is the shape check of the seams recon: its FINDING lines read,
// each names only stories the plan has (a finding about another is never given
// to a fixer, and stays open for good), and it has a COVERAGE line.
func (e *engine) reconShape(r flowcore.Report) (string, error) {
	found, _, err := parseSeams(r.Text)
	if err != nil {
		return err.Error(), nil
	}
	for _, f := range found {
		for _, id := range f.Stories {
			if e.story(id) == nil {
				return fmt.Sprintf("a FINDING line names Story %s, which the plan does not have", id), nil
			}
		}
	}
	return "", nil
}

// riskShape is the shape check of a risk review: its FINDING and SPEC lines
// read and it has a COVERAGE line.
func (e *engine) riskShape(r flowcore.Report) (string, error) {
	if _, _, err := parseReview(r.Text); err != nil {
		return err.Error(), nil
	}
	return "", nil
}

// seamsFindings records the seams recon's findings (M<n>, open) and writes
// file (findings/seams.md for the plan review's recon): each finding on a
// line with its id, then the recon's COVERAGE line.
func (e *engine) seamsFindings(r flowcore.Report, file string) error {
	found, coverage, err := parseSeams(r.Text)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# The seams recon\n\n")
	if len(found) == 0 {
		b.WriteString("FINDING none\n")
	}
	for _, f := range found {
		id := e.st.addFinding(Finding{Source: SourceSeams, Severity: f.Severity, Stories: f.Stories, Entry: f.Entry, Text: f.Text})
		var ids []string
		for _, s := range f.Stories {
			ids = append(ids, "Story "+s)
		}
		mark := ""
		if f.Entry {
			mark = " ENTRY"
		}
		fmt.Fprintf(&b, "%s: FINDING %s %s%s: %s\n", id, f.Severity, strings.Join(ids, ", "), mark, f.Text)
	}
	fmt.Fprintf(&b, "\nCOVERAGE %s\n", coverage)
	return e.fx.Write(file, b.String())
}

// reviewFindings records story s's risk review (R<story>.<n>, open; a plan
// line becomes the draft's: n - Start + 1, 0 when it is outside the story's
// lines), asks a design-finding question for each SPEC finding (keyed
// spec:<story>:<n>, n from 1; its answer is the finding's decision, and the
// finding stays open for its fixer) and writes findings/review-S<id>.md.
func (e *engine) reviewFindings(t *flowcore.Track, s *Story, jr Joined, r flowcore.Report) error {
	lines, coverage, err := parseReview(r.Text)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# The plan review of Story %s\n\n", s.ID)
	if len(lines) == 0 {
		b.WriteString("FINDING none\n")
	}
	specs := 0
	for _, l := range lines {
		draftLine := 0
		if l.Plan >= jr.Start && l.Plan < jr.Start+jr.Lines {
			draftLine = l.Plan - jr.Start + 1
		}
		id := e.st.addFinding(Finding{Source: SourceReview, Severity: l.Severity, Stories: []string{s.ID}, Line: draftLine, Text: l.Text})
		if l.Severity != "SPEC" {
			fmt.Fprintf(&b, "%s: FINDING %s plan:%d (draft line %d): %s\n", id, l.Severity, l.Plan, draftLine, l.Text)
			continue
		}
		specs++
		fmt.Fprintf(&b, "%s: SPEC plan:%d (draft line %d): %s\n", id, l.Plan, draftLine, l.Text)
		text := fmt.Sprintf("The plan review of Story %s found code that follows the spec or the entry, and the spec or entry is what is wrong (plan line %d, draft line %d):\n%s\n\nSettle it as a design question: decide what the code must do, and write the decision where the story's drafter reads it (the names contract or the entry); its fixer is given your answer.", s.ID, l.Plan, draftLine, l.Text)
		v, err := e.decide(t, flowcore.Question{Key: fmt.Sprintf("spec:%s:%d", s.ID, specs), Kind: flowcore.KindDesignFinding, Story: s.ID, Text: text, Paths: reportPaths(r.Path)})
		if err != nil {
			return err
		}
		e.st.findingByID(id).Text += "\nDecision: " + v.Answer
		fmt.Fprintf(&b, "  decision: %s\n", v.Answer)
	}
	fmt.Fprintf(&b, "\nCOVERAGE %s\n", coverage)
	if e.reviews == nil {
		e.reviews = map[string]string{}
	}
	e.reviews[s.ID] = b.String()
	return e.fx.Write(reviewFileOf(s.ID), e.reviews[s.ID])
}

// seriousOpen says story id has an open review finding that is Critical,
// Important or SPEC: its review is not clean.
func (e *engine) seriousOpen(id string) bool {
	for _, f := range e.st.Findings {
		if f.Source == SourceReview && f.State == FindingOpen && len(f.Stories) > 0 && f.Stories[0] == id &&
			(f.Severity == "Critical" || f.Severity == "Important" || f.Severity == "SPEC") {
			return true
		}
	}
	return false
}
