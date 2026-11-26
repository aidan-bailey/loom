package flowdraft

import "github.com/aidan-bailey/loom/internal/flowcore"

// fixWork is the findings, by id, one story's fix job fixes.
type fixWork struct {
	story *Story
	ids   []string
}

// fixJobs runs one fix job a story of work, all at once (Track.Each), each a
// fresh drafter with fixBrief. A finding its fixer reported UNAPPLIED: for
// becomes unapplied, with the reason in its text; any other becomes fixed. The
// story's row names the fix step.
func (e *engine) fixJobs(t *flowcore.Track, work []fixWork) error {
	if len(work) == 0 {
		return nil
	}
	return t.Each(len(work), func(i int, ft *flowcore.Track) error {
		w := work[i]
		s := w.story
		ft.Cur = s.ID
		var fs []Finding
		for _, id := range w.ids {
			if f := e.st.findingByID(id); f != nil {
				fs = append(fs, *f)
			}
		}
		name, r, err := e.fixJob(ft, s, fixBrief(e.st, s, e.profile, fs))
		if err != nil {
			return err
		}
		s.Row.Fixer = name
		unapplied := parseDrafter(r.Text).Unapplied
		for _, id := range w.ids {
			f := e.st.findingByID(id)
			if f == nil {
				continue
			}
			if why, ok := unapplied[id]; ok {
				f.State = FindingUnapplied
				f.Text += " (unapplied: " + why + ")"
			} else {
				f.State = FindingFixed
			}
		}
		return nil
	})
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
