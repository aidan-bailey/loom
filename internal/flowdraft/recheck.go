package flowdraft

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// The fix round's directory and files, relative to the drafts directory:
// the copies the risk re-check reads, and the seams re-check's reports.
const (
	recheckingDir    = "rechecking"
	seamsChangedFile = "findings/seams-changed.md"
	seamsRerunFile   = "findings/seams-rerun.md"
)

// seamsRecheck is the seams re-check. When the plan above its marker line (the
// names contract and the entries) differs from the copy saved when the fix
// round began, memoized as fix:contract, it is the full seams packet and recon
// again (findings/seams-rerun.md); otherwise the changed-names packet, and a
// recon only when it lists a name (findings/seams-changed.md). Its findings
// about a draft are left to the wave; one about an entry stays open for the
// owner. The summary keeps which it was and how many names changed.
func (e *engine) seamsRecheck(t *flowcore.Track) error {
	st := e.st
	var changed bool
	if !t.Recall("fix:contract", &changed) {
		diff, err := e.fx.PlanDiff(fixRoundName(st.ID))
		if err != nil {
			return err
		}
		changed = diff != ""
		if err := t.Remember("fix:contract", changed); err != nil {
			return err
		}
	}
	memo := "fix:packet:changed"
	if changed {
		memo = "fix:packet:full"
	}
	var pk packetMemo
	if !t.Recall(memo, &pk) {
		path, names, err := e.fx.Packet(!changed)
		if err != nil {
			return err
		}
		pk = packetMemo{Path: path, Names: names}
		if err := t.Remember(memo, pk); err != nil {
			return err
		}
	}
	st.Summary.SeamsFull, st.Summary.SeamsNames = changed, 0
	var brief, file string
	if changed {
		pairs, err := e.pairs(t, "rerun")
		if err != nil {
			return err
		}
		brief, file = reconBrief(st, e.profile, pk.Path, pairs), seamsRerunFile
	} else {
		st.Summary.SeamsNames = pk.Names
		if pk.Names == 0 {
			return nil
		}
		brief, file = reconChangedBrief(st, e.profile, pk.Path), seamsChangedFile
	}
	_, r, err := e.shaped(t, SeamsPrefix, "recon", "", brief, flowcore.Scope{}, e.reconShape)
	if err != nil {
		return err
	}
	n := len(st.Findings)
	if err := e.seamsFindings(r, file); err != nil {
		return err
	}
	for i := n; i < len(st.Findings); i++ {
		if f := &st.Findings[i]; !f.Entry {
			f.State = FindingWave
		}
	}
	e.derive()
	return nil
}

// recheckAsks are the Critical and Important findings of story id's review
// that are not closed: what its re-check answers FIXED or OPEN.
func (e *engine) recheckAsks(id string) []Finding {
	var out []Finding
	for _, f := range e.st.Findings {
		if f.Source == SourceReview && len(f.Stories) > 0 && f.Stories[0] == id && f.State != FindingClosed &&
			(f.Severity == "Critical" || f.Severity == "Important") {
			out = append(out, f)
		}
	}
	return out
}

// riskRecheck gives each reviewed story whose draft differs from its review
// copy (Effects.Differs, memoized as fix:differs:<id>) one fresh risk reviewer
// of the diff, all at once. The drafts are copied to rechecking/ first. Its
// answers flip the story's findings (FIXED, OPEN), a new FINDING is recorded,
// the report is appended to the story's review file, and the row says whether
// the review is clean. There is no second re-check.
func (e *engine) riskRecheck(t *flowcore.Track) error {
	st := e.st
	var again []*Story
	for i := range st.Stories {
		s := &st.Stories[i]
		if !slices.Contains(st.Summary.Reviewed, s.ID) {
			continue
		}
		var differs bool
		key := "fix:differs:" + s.ID
		if !t.Recall(key, &differs) {
			d, err := e.fx.Differs(reviewingDir, s.ID)
			if err != nil {
				return err
			}
			differs = d
			if err := t.Remember(key, differs); err != nil {
				return err
			}
		}
		if differs {
			again = append(again, s)
		}
	}
	if len(again) == 0 {
		return nil
	}
	var ids []string
	for _, s := range again {
		ids = append(ids, s.ID)
	}
	var copied bool
	if !t.Recall("fix:rechecking", &copied) {
		if err := e.fx.Copy(recheckingDir, ids); err != nil {
			return err
		}
		if err := t.Remember("fix:rechecking", true); err != nil {
			return err
		}
	}
	spans := map[string]Joined{}
	asked := map[string][]Finding{}
	reviewFiles := map[string]string{} // the review file that holds a story's earlier findings, when the review wrote one
	for _, s := range again {
		j, ok := spanOf(e.jm, s.ID)
		if !ok {
			return fmt.Errorf("the plan's join has no Story %s, whose review is to be checked again", s.ID)
		}
		spans[s.ID], asked[s.ID] = j, e.recheckAsks(s.ID)
		if e.reviews[s.ID] != "" {
			reviewFiles[s.ID] = filepath.Join(st.Drafts, reviewFileOf(s.ID))
		}
		s.Row.Review = "re-check"
	}
	reports := make([]flowcore.Report, len(again))
	err := t.Each(len(again), func(i int, ft *flowcore.Track) error {
		s := again[i]
		ft.Cur = s.ID
		brief := recheckBrief(st, e.profile, s, spans[s.ID], filepath.Join(st.Drafts, riskFile(s.ID)), asked[s.ID], reviewFiles[s.ID])
		_, r, err := e.shaped(ft, RecheckPrefix(s.ID), "risk-reviewer", "", brief, flowcore.Scope{}, e.recheckShape(asked[s.ID]))
		reports[i] = r
		return err
	})
	if err != nil {
		return err
	}
	for i, s := range again {
		if err := e.applyRecheck(s, spans[s.ID], reports[i], asked[s.ID]); err != nil {
			return err
		}
	}
	for _, s := range again {
		s.Row.Review = "clean"
		if e.seriousOpen(s.ID) {
			s.Row.Review = "findings"
		}
	}
	e.derive()
	return nil
}

// recheckShape is the shape check of a re-check: its lines read, it has a
// COVERAGE line, and it answers every finding it was asked about.
func (e *engine) recheckShape(asked []Finding) func(flowcore.Report) (string, error) {
	return func(r flowcore.Report) (string, error) {
		if _, _, err := parseReview(r.Text); err != nil {
			return err.Error(), nil
		}
		fixed, open := parseRecheck(r.Text)
		var left []string
		for _, f := range asked {
			if _, isOpen := open[f.ID]; !slices.Contains(fixed, f.ID) && !isOpen {
				left = append(left, f.ID)
			}
		}
		if len(left) > 0 {
			return fmt.Sprintf("its report leaves %s without a FIXED or an OPEN line", strings.Join(left, ", ")), nil
		}
		return "", nil
	}
}

// parseRecheck reads a re-check's answers: the ids it says are FIXED, and the
// ids that are OPEN, each with its reason (`OPEN <id>: <why>`).
func parseRecheck(text string) (fixed []string, open map[string]string) {
	open = map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if v, ok := tagLine(line, "FIXED"); ok {
			if id := recheckID(v); id != "" {
				fixed = append(fixed, id)
			}
		} else if v, ok := tagLine(line, "OPEN"); ok {
			id, why, _ := strings.Cut(v, ":")
			if id = recheckID(id); id != "" {
				open[id] = strings.TrimSpace(why)
			}
		}
	}
	return fixed, open
}

// recheckID is the finding id a FIXED or OPEN value starts with.
func recheckID(v string) string {
	f := strings.Fields(v)
	if len(f) == 0 {
		return ""
	}
	return strings.TrimSuffix(f[0], ":")
}

// applyRecheck applies story s's re-check report r: a finding it says is
// FIXED is fixed, one that is OPEN is open with its reason, each new FINDING
// is an R<story>.<n> finding (its plan line is a line of the plan as joined
// now, e.jm), and the report is appended to findings/review-S<id>.md. Only the
// findings asked (the story's own, in asked) are flipped: a FIXED or OPEN line
// for any other id is logged in the review file and changes nothing.
func (e *engine) applyRecheck(s *Story, jr Joined, r flowcore.Report, asked []Finding) error {
	fixed, open := parseRecheck(r.Text)
	wasAsked := func(id string) bool { return slices.ContainsFunc(asked, func(f Finding) bool { return f.ID == id }) }
	lines, coverage, err := parseReview(r.Text)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## The re-check of Story %s\n\n", s.ID)
	for _, id := range fixed {
		if !wasAsked(id) {
			fmt.Fprintf(&b, "FIXED %s (not asked about: ignored)\n", id)
			continue
		}
		if f := e.st.findingByID(id); f != nil {
			f.State = FindingFixed
		}
		fmt.Fprintf(&b, "FIXED %s\n", id)
	}
	var openIDs []string
	for id := range open {
		openIDs = append(openIDs, id)
	}
	slices.Sort(openIDs)
	for _, id := range openIDs {
		if !wasAsked(id) {
			fmt.Fprintf(&b, "OPEN %s: %s (not asked about: ignored)\n", id, open[id])
			continue
		}
		if f := e.st.findingByID(id); f != nil {
			f.State = FindingOpen
			f.Text += " (still open after the re-check: " + open[id] + ")"
		}
		fmt.Fprintf(&b, "OPEN %s: %s\n", id, open[id])
	}
	for _, l := range lines {
		draftLine := 0
		if l.Plan >= jr.Start && l.Plan < jr.Start+jr.Lines {
			draftLine = l.Plan - jr.Start + 1
		}
		id := e.st.addFinding(Finding{Source: SourceReview, Severity: l.Severity, Stories: []string{s.ID}, Line: draftLine, Text: l.Text})
		fmt.Fprintf(&b, "%s: FINDING %s plan:%d (draft line %d): %s\n", id, l.Severity, l.Plan, draftLine, l.Text)
	}
	fmt.Fprintf(&b, "\nCOVERAGE %s\n", coverage)
	if e.reviews == nil {
		e.reviews = map[string]string{}
	}
	e.reviews[s.ID] += b.String()
	return e.fx.Write(reviewFileOf(s.ID), e.reviews[s.ID])
}
