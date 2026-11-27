package flowdraft

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// fixWork is the findings, by id, one story's fix job fixes.
type fixWork struct {
	story *Story
	ids   []string
	// note is appended to the fixer's brief: the file the findings are in,
	// and what kind of job it is.
	note string
}

// fixJobs runs one fix job a story of work, all at once (Track.Each), each a
// fresh drafter with fixBrief and the bundle's note. A fork settles no finding:
// settleFixed does, on the main track, once they have all ended (a finding a
// fixer reported UNAPPLIED: for becomes unapplied, with the reason in its
// text; any other becomes fixed). The story's row names the fix step.
func (e *engine) fixJobs(t *flowcore.Track, work []fixWork) error {
	if len(work) == 0 {
		return nil
	}
	unapplied := make([]map[string]string, len(work)) // each fork's own: a fork settles no finding
	err := t.Each(len(work), func(i int, ft *flowcore.Track) error {
		w := work[i]
		s := w.story
		ft.Cur = s.ID
		var fs []Finding
		for _, id := range w.ids {
			if f := e.st.findingByID(id); f != nil {
				fs = append(fs, *f)
			}
		}
		name, r, err := e.fixJob(ft, s, fixBrief(e.st, s, e.profile, fs, w.note != "")+w.note)
		if err != nil {
			return err
		}
		s.Row.Fixer = name
		unapplied[i] = parseDrafter(r.Text).Unapplied
		return nil
	})
	if err != nil {
		return err
	}
	e.settleFixed(work, unapplied) // on the main track, in story order: a fork settles no finding
	return nil
}

// fixJob runs fix agent steps of story s from brief until one reports done,
// and is its step name and report. A fixer that fails, or asks for context
// (a fix job's findings are decided before it starts), asks agent-failed on t
// (the owner, on a fork), and the retry or decision starts another.
func (e *engine) fixJob(t *flowcore.Track, s *Story, brief string) (string, flowcore.Report, error) {
	for {
		name := t.Next(FixPrefix(s.ID))
		r, err := t.Agent(name, "drafter", "", brief, e.scope(s))
		if err != nil {
			return name, r, err
		}
		if r.Done() {
			return name, r, nil
		}
		if r.Status == "NEEDS_CONTEXT" {
			r.Why = "it asked for context in a fix job, whose findings are decided before it starts: " + gapText(r)
		}
		decision, err := t.Failed(name, r)
		if err != nil {
			return name, r, err
		}
		brief = withDecision(brief, decision)
	}
}

// indexFile lists the findings the fix round starts with, for the triage.
const indexFile = "findings/index.md"

// findingsFileOf is story id's findings/S<id>.md.
func findingsFileOf(id string) string { return "findings/S" + id + ".md" }

// fixRoundName is the name KeepPlan saves the plan under when the fix round
// begins: the seams re-check reads whether the round changed the plan above
// its marker line (the names contract and the entries) from it.
func fixRoundName(id string) string { return id + "-fixround" }

// findingLine is a finding on one line (its text's own lines follow, indented)
// with its id, source, severity, the stories it names and where it is.
func findingLine(f Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s [%s", f.ID, f.Source)
	if f.Severity != "" {
		fmt.Fprintf(&b, ", %s", f.Severity)
	}
	b.WriteString("]")
	if len(f.Stories) > 0 {
		b.WriteString(" Story " + strings.Join(f.Stories, ", Story "))
	}
	switch {
	case f.Entry:
		b.WriteString(" (entry)")
	case f.Line > 0:
		fmt.Fprintf(&b, " (draft line %d)", f.Line)
	}
	fmt.Fprintf(&b, ": %s", strings.ReplaceAll(f.Text, "\n", "\n  "))
	return b.String()
}

// findingsText is a findings file: a heading for story s and each finding on
// a line.
func findingsText(heading string, s *Story, fs []Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s of Story %s: %s\n\n", heading, s.ID, s.Title)
	for _, f := range fs {
		fmt.Fprintf(&b, "- %s\n", findingLine(f))
	}
	return b.String()
}

// pending is the findings still open or unapplied, in order.
func (e *engine) pending() []Finding {
	var out []Finding
	for _, f := range e.st.Findings {
		if f.State == FindingOpen || f.State == FindingUnapplied {
			out = append(out, f)
		}
	}
	return out
}

// bundles groups the findings in state by the stories they name (a finding
// that names two is in both bundles), in story order: only a finding about a
// story's draft, never one about an entry, and only for a story the plan has.
func (e *engine) bundles(state string) []fixWork {
	var work []fixWork
	for i := range e.st.Stories {
		s := &e.st.Stories[i]
		var ids []string
		for _, f := range e.st.Findings {
			if f.State == state && !f.Entry && slices.Contains(f.Stories, s.ID) {
				ids = append(ids, f.ID)
			}
		}
		if len(ids) > 0 {
			work = append(work, fixWork{story: s, ids: ids})
		}
	}
	return work
}

// bundleFiles writes each bundle's findings file (named by file) and sets the
// bundle's note (made from the file's absolute path by note).
func (e *engine) bundleFiles(work []fixWork, heading string, file func(string) string, note func(string) string) error {
	for i := range work {
		w := &work[i]
		var fs []Finding
		for _, id := range w.ids {
			if f := e.st.findingByID(id); f != nil {
				fs = append(fs, *f)
			}
		}
		if err := e.fx.Write(file(w.story.ID), findingsText(heading, w.story, fs)); err != nil {
			return err
		}
		w.note = note(filepath.Join(e.st.Drafts, file(w.story.ID)))
	}
	return nil
}

// settleLines applies the CLOSE: and WAVE: lines of a manager's verdict: a
// finding it closes is closed with its reason, and an open or unapplied one of
// a draft it leaves to the wave is in the wave's state for the stories of the
// line that the plan has. A WAVE: line for an entry's finding, or naming no
// story of the plan, is ignored: the finding keeps its state, for the owner.
// The owner's continue has no lines.
func (e *engine) settleLines(v flowcore.Verdict) error {
	s, err := parseSettlement(v.Lines)
	if err != nil {
		return err
	}
	for id, why := range s.Closed {
		if f := e.st.findingByID(id); f != nil {
			f.State = FindingClosed
			f.Text += " (closed: " + why + ")"
		}
	}
	for id, stories := range s.Waves {
		f := e.st.findingByID(id)
		if f == nil || f.Entry || (f.State != FindingOpen && f.State != FindingUnapplied) {
			continue // no wave fixer takes an entry, and a settled finding is not unsettled
		}
		var known []string
		for _, sid := range stories {
			if e.story(sid) != nil {
				known = append(known, sid)
			}
		}
		if len(known) == 0 {
			continue // a story the plan lacks: the finding stays the owner's
		}
		f.State = FindingWave
		f.Stories = known
	}
	return nil
}

// settleFixed settles the findings of work after its fixers have run, on the
// main track: unapplied[i] is the UNAPPLIED: map of work[i]'s fixer. A finding
// any fixer left is unapplied, with each reason appended in work's order (the
// order the forks ended in decides nothing); every other finding of work is
// fixed.
func (e *engine) settleFixed(work []fixWork, unapplied []map[string]string) {
	left := map[string]bool{}
	for _, m := range unapplied {
		for id := range m {
			left[id] = true
		}
	}
	for i, w := range work {
		for _, id := range w.ids {
			f := e.st.findingByID(id)
			if f == nil {
				continue
			}
			if why, ok := unapplied[i][id]; ok {
				f.Text += " (unapplied: " + why + ")"
			}
			f.State = FindingFixed
			if left[id] {
				f.State = FindingUnapplied
			}
		}
	}
}

// fixStage is the first half of the fix round: the triage, the fixers and the
// leftover.
func (e *engine) fixStage(t *flowcore.Track) error {
	if err := e.triage(t); err != nil {
		return err
	}
	work := e.bundles(FindingOpen)
	if err := e.bundleFiles(work, "The findings", findingsFileOf, findingsNote); err != nil {
		return err
	}
	if err := e.fixJobs(t, work); err != nil {
		return err
	}
	e.derive()
	return e.leftover(t)
}

// triage writes the open findings (an unapplied one of the check step's
// included, taken as open again) to findings/index.md and asks the triage
// question once, through decide: the manager writes each cross-story decision
// into the names contract and names each text a later story quotes, amends
// the entries the findings name, and closes each finding it judges wrong
// (CLOSE:); each FIX: line of its answer is a finding of its own, recorded by
// decide. A finding that names an entry is the manager's amendment, and is
// fixed when the triage changed the plan above its marker line, any line of
// it, the names contract's too (memoized as fix:triaged, the diff from the
// copy the round saved): the coarseness is chosen, since the join and check
// and the seams re-check run again after the fixers and bring back as a new
// finding an entry finding that was not really fixed. When it did not (the
// manager left the entries alone, or the owner continued), the finding stays
// open for the owner's question. A round with nothing open asks nothing.
func (e *engine) triage(t *flowcore.Track) error {
	st := e.st
	for i := range st.Findings {
		if st.Findings[i].State == FindingUnapplied {
			st.Findings[i].State = FindingOpen
		}
	}
	open := e.pending()
	if len(open) == 0 {
		return nil
	}
	var index strings.Builder
	index.WriteString("# The open findings\n\n")
	var ids []string
	for _, f := range open {
		fmt.Fprintf(&index, "- %s\n", findingLine(f))
		ids = append(ids, f.ID)
	}
	if err := e.fx.Write(indexFile, index.String()); err != nil {
		return err
	}
	path := filepath.Join(st.Drafts, indexFile)
	text := fmt.Sprintf("Triage the findings of the draft before its fixers start: %s lists them, numbered, each with its source, the stories it names and where it is (%s).\n\n"+
		"Write each cross-story decision into the names contract. Name there each text a later story quotes from an earlier one (its \"current\" block): every fixer leaves a named text unchanged, so fixers working at once can't break a later story's quote. A finding that names a story's entry (marked entry) is yours: amend the entry. Report `CLOSE: <finding id>: <why it is wrong>` for each finding that is wrong; a finding of a draft you leave open goes to that story's fixer, and a draft an amendment of yours makes wrong needs a `FIX: <story id>: <what changed for it>` line.",
		path, strings.Join(ids, ", "))
	v, err := e.decide(t, flowcore.Question{Key: "triage", Kind: flowcore.KindTriage, Text: text, Paths: []string{path}})
	if err != nil {
		return err
	}
	if err := e.refresh(t, "triage"); err != nil {
		return err
	}
	if err := e.settleLines(v); err != nil {
		return err
	}
	var amended bool
	if !t.Recall("fix:triaged", &amended) {
		diff, err := e.fx.PlanDiff(fixRoundName(st.ID))
		if err != nil {
			return err
		}
		amended = diff != ""
		if err := t.Remember("fix:triaged", amended); err != nil {
			return err
		}
	}
	if amended {
		for i := range st.Findings {
			if f := &st.Findings[i]; f.State == FindingOpen && f.Entry {
				f.State = FindingFixed
			}
		}
	}
	return nil
}

// leftover asks the second triage question, through decide, when a fixer left
// a finding unapplied: it settles each with CLOSE: or WAVE: <id>: <stories>. A
// finding it settles neither way stays unapplied for the owner, and a finding
// its FIX: lines make is left to the wave.
func (e *engine) leftover(t *flowcore.Track) error {
	st := e.st
	var left []Finding
	for _, f := range st.Findings {
		if f.State == FindingUnapplied {
			left = append(left, f)
		}
	}
	if len(left) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("The fixers left these findings unapplied, each with its reason:\n")
	for _, f := range left {
		fmt.Fprintf(&b, "- %s\n", findingLine(f))
	}
	b.WriteString("\nSettle each: `CLOSE: <finding id>: <why it is wrong>`, or `WAVE: <finding id>: <story id>[, <story id>]` for the stories whose fix waits for the wave, which runs once after the seams re-check. A finding you settle neither way goes to the owner. A draft an amendment of yours makes wrong needs a `FIX: <story id>: <what changed for it>` line.")
	n := len(st.Findings)
	v, err := e.decide(t, flowcore.Question{Key: "leftover", Kind: flowcore.KindTriage, Text: b.String()})
	if err != nil {
		return err
	}
	if err := e.refresh(t, "leftover"); err != nil {
		return err
	}
	if err := e.settleLines(v); err != nil {
		return err
	}
	for i := n; i < len(st.Findings); i++ {
		if f := &st.Findings[i]; f.State == FindingOpen && !f.Entry {
			f.State = FindingWave
		}
	}
	e.derive()
	return nil
}

// The fix round's directory and files, relative to the drafts directory:
// the copies the risk re-check reads, and the seams re-check's reports.
const (
	recheckingDir    = "rechecking"
	seamsChangedFile = "findings/seams-changed.md"
	seamsRerunFile   = "findings/seams-rerun.md"
)

// waveFileOf is story id's findings/wave-S<id>.md.
func waveFileOf(id string) string { return "findings/wave-S" + id + ".md" }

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

// fixWave gives each story with findings left to the wave one fresh fixer,
// once (findings/wave-S<id>.md): a finding a wave fixer reports unapplied
// stays so, for the owner. A finding still in the wave's state afterwards (an
// entry's, or one naming no story of the plan, which no wave job took) is
// unapplied too, so that the owner is asked about it. The summary keeps how
// many wave jobs ran. (Story 4b's engine has its own method wave: the drafting
// wave.)
func (e *engine) fixWave(t *flowcore.Track) error {
	work := e.bundles(FindingWave)
	e.st.Summary.WaveJobs = len(work)
	if len(work) > 0 {
		if err := e.bundleFiles(work, "The wave's findings", waveFileOf, waveNote); err != nil {
			return err
		}
		if err := e.fixJobs(t, work); err != nil {
			return err
		}
	}
	for i := range e.st.Findings {
		if f := &e.st.Findings[i]; f.State == FindingWave {
			f.State = FindingUnapplied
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

// ownerFileOf is story id's findings/owner-S<id>.md.
func ownerFileOf(id string) string { return "findings/owner-S" + id + ".md" }

// accept leaves finding f open by the owner's word: it is accepted, and the
// summary names it.
func (e *engine) accept(f *Finding) {
	f.State = FindingAccepted
	if !slices.Contains(e.st.Summary.Open, f.ID) {
		e.st.Summary.Open = append(e.st.Summary.Open, f.ID)
	}
}

// checkFailure says f is a failure of the join or of `check-plan` (a FAIL
// line the check step or the commit's final check recorded): a plan that fails
// it can't be committed or run, so the owner can't accept it.
func checkFailure(f *Finding) bool { return f.Source == SourcePremises && f.Severity == "FAIL" }

// ownerCard asks finding id's open-finding card (keyed open:<id>) straight to
// the owner and is the owner's answer: a decision, or accept. stop is
// flowcore.ErrStopped. A check failure takes no accept: the card parks again,
// under the next round's key (open:<id>:<n>), with a text that says why, until
// the owner decides or stops. It returns the answer with the question the
// owner answered, which Judge.AmendSpec records with it.
func (e *engine) ownerCard(t *flowcore.Track, id string) (string, flowcore.Question, error) {
	for round := 1; ; round++ {
		f := e.st.findingByID(id)
		check := checkFailure(f)
		var text string
		switch {
		case !check:
			text = fmt.Sprintf("This finding is still open after the fix round and the wave:\n%s\n\n`accept` leaves it (the run reviews every story in full), `stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names, whose fix is joined and checked once and is not reviewed again.", findingLine(*f))
		case round == 1:
			text = fmt.Sprintf("This check failure is still open:\n%s\n\n`stop` stops the draft, or answer with a decision: it is recorded in the spec's answers and goes to a fresh fixer of each story it names. A plan that fails check-plan can't be committed or run, so `accept` is not taken.", findingLine(*f))
		default:
			text = fmt.Sprintf("`accept` is not taken here: a plan that fails check-plan can't be committed or run. This check failure is still open:\n%s\n\n`stop` stops the draft, or answer with a decision that goes to a fresh fixer of each story it names.", findingLine(*f))
		}
		key := "open:" + id
		if round > 1 {
			key += ":" + strconv.Itoa(round)
		}
		q := flowcore.Question{Key: key, Kind: flowcore.KindOpenFinding, Text: text}
		if len(f.Stories) > 0 {
			q.Story = f.Stories[0]
		}
		a, err := t.Ask(q)
		if err != nil {
			return "", q, err
		}
		switch {
		case a == flowcore.WordStop:
			return "", q, flowcore.ErrStopped
		case a == flowcore.WordAccept && check:
			continue
		}
		return a, q, nil
	}
}

// ownerCards asks an open-finding card for each of ids, one at a time and in
// order (ownerCard). accept leaves the finding (the run reviews every story in
// full), and a typed decision is recorded in the spec's answers by
// Judge.AmendSpec (an open-finding question is not managed, so the question's
// replay records nothing) and makes the finding open again (an unapplied one is
// the fixer's again). It is the fix work: one job for each story a decision
// names, with every decision of that story's findings. A decision on a finding
// that names no story of the plan, or an entry, leaves it accepted with the
// decision in its text, but for a check failure, which takes no accept: it
// stays open, for the commit's final check.
func (e *engine) ownerCards(t *flowcore.Track, ids []string) ([]fixWork, error) {
	st := e.st
	byStory := map[string][]string{}
	for _, id := range ids {
		a, q, err := e.ownerCard(t, id)
		if err != nil {
			return nil, err
		}
		f := st.findingByID(id)
		if a == flowcore.WordAccept {
			e.accept(f)
			continue
		}
		f.Text += "\nOwner's decision: " + a
		f.State = FindingOpen // an unapplied finding the owner decided goes to a fixer, and is fixed or unapplied again afterwards
		if err := e.judge.AmendSpec(t, q, "owner", a); err != nil {
			return nil, err
		}
		var named []string
		for _, sid := range f.Stories {
			if e.story(sid) != nil && !f.Entry {
				named = append(named, sid)
			}
		}
		if len(named) == 0 {
			if !checkFailure(f) {
				e.accept(f)
			}
			continue
		}
		for _, sid := range named {
			byStory[sid] = append(byStory[sid], id)
		}
	}
	var work []fixWork
	for i := range st.Stories {
		if ids := byStory[st.Stories[i].ID]; len(ids) > 0 {
			work = append(work, fixWork{story: &st.Stories[i], ids: ids})
		}
	}
	e.derive()
	return work, nil
}

// askOpen asks one open-finding question (keyed open:<id>) for each finding
// still open or unapplied after the wave, straight to the owner (ownerCards):
// accept leaves the finding, stop stops the draft, and a typed decision goes,
// in findings/owner-S<id>.md, to one fresh fixer for each story it names. A
// finding that is a check failure takes no accept. The fixes are joined and
// checked once (a join that fails on a draft gets that story's fix job, as
// Story 5's joined does), and afterOwner settles what the check left.
func (e *engine) askOpen(t *flowcore.Track) error {
	st := e.st
	var ids []string
	for _, f := range e.pending() {
		ids = append(ids, f.ID)
	}
	work, err := e.ownerCards(t, ids)
	if err != nil {
		return err
	}
	if len(work) == 0 {
		return nil
	}
	if err := e.bundleFiles(work, "The owner's decisions", ownerFileOf, ownerNote); err != nil {
		return err
	}
	n := len(st.Findings)
	if err := e.fixJobs(t, work); err != nil {
		return err
	}
	if err := e.joinCheck(t, false); err != nil {
		return err
	}
	return e.afterOwner(t, n, work)
}

// ownerCheckFileOf is story id's findings/owner-check-S<id>.md: the owner's
// decisions on the failures the check made after the owner's first fixes.
func ownerCheckFileOf(id string) string { return "findings/owner-check-S" + id + ".md" }

// afterOwner settles what the check after the owner's fixes made (the
// findings from index n on). A check failure in a draft is an open-finding card
// of its own (ownerCards: no accept), and a decision on it goes to one fresh
// fixer of each story it names, once; that fix is not joined and checked
// again here, the commit's final check does. It then accepts every other
// finding that is still open or unapplied from index n on (those the check
// made, whichever they name, and those a question's FIX: lines made) and every
// other finding of work its fixer left unapplied: the owner has decided, and
// the summary names them. A check failure is never accepted.
func (e *engine) afterOwner(t *flowcore.Track, n int, work []fixWork) error {
	st := e.st
	var ids []string
	for i := n; i < len(st.Findings); i++ {
		if f := &st.Findings[i]; f.State == FindingOpen && checkFailure(f) && !f.Entry && len(f.Stories) > 0 {
			ids = append(ids, f.ID)
		}
	}
	more, err := e.ownerCards(t, ids)
	if err != nil {
		return err
	}
	if len(more) > 0 {
		if err := e.bundleFiles(more, "The owner's decisions on the check", ownerCheckFileOf, ownerNote); err != nil {
			return err
		}
		if err := e.fixJobs(t, more); err != nil {
			return err
		}
	}
	for i := n; i < len(st.Findings); i++ {
		if f := &st.Findings[i]; (f.State == FindingOpen || f.State == FindingUnapplied) && !checkFailure(f) {
			e.accept(f)
		}
	}
	for _, w := range work {
		for _, id := range w.ids {
			if f := st.findingByID(id); f != nil && f.State == FindingUnapplied && !checkFailure(f) {
				e.accept(f)
			}
		}
	}
	e.derive()
	return nil
}
