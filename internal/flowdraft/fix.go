package flowdraft

import (
	"fmt"
	"path/filepath"
	"slices"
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
	// prefix names the job's steps: FixPrefix when it is nil.
	prefix func(story string) string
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
		prefix := w.prefix
		if prefix == nil {
			prefix = FixPrefix
		}
		name, r, err := e.fixJob(ft, s, prefix(s.ID), fixBrief(e.st, s, e.profile, fs, w.note != "")+w.note)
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

// fixJob runs fix agent steps of story s, named from prefix, from brief until
// one reports done, and is its step name and report. A fixer that fails, or
// asks for context (a fix job's findings are decided before it starts), asks
// agent-failed on t (the owner, on a fork), and the retry or decision starts
// another.
func (e *engine) fixJob(t *flowcore.Track, s *Story, prefix, brief string) (string, flowcore.Report, error) {
	for {
		name := t.Next(prefix)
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
// begins: the triage reads whether the round changed the plan above its
// marker line (the names contract and the entries) from it.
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
// run again after the fixers and bring back as a new finding an entry finding
// that was not really fixed. When it did not (the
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
	b.WriteString("\nSettle each: `CLOSE: <finding id>: <why it is wrong>`, or `WAVE: <finding id>: <story id>[, <story id>]` for the stories whose fix waits for the wave, which runs once after the fixers. A finding you settle neither way goes to the owner. A draft an amendment of yours makes wrong needs a `FIX: <story id>: <what changed for it>` line.")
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

// waveFileOf is story id's findings/wave-S<id>.md.
func waveFileOf(id string) string { return "findings/wave-S" + id + ".md" }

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
