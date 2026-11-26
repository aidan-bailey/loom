package flowdraft

import (
	"fmt"
	"path/filepath"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// formAsk asks the form question about story id: the manager's first round is
// the owner's, the owner answers full or a reason, and the manager edits the
// entry's Form line. A story that is full afterwards, and was not, is drafted
// again by a fresh drafter. The key is form:<story>, and form:<story>@<n> for
// the nth form question about it, so that two never share one.
func (e *engine) formAsk(t *flowcore.Track, id, text string) error {
	if e.forms == nil {
		e.forms = map[string]int{}
	}
	e.forms[id]++
	key := "form:" + id
	if n := e.forms[id]; n > 1 {
		key = fmt.Sprintf("form:%s@%d", id, n)
	}
	was := e.story(id).Form
	if _, err := e.decide(t, flowcore.Question{Key: key, Kind: flowcore.KindForm, Story: id, Text: text}); err != nil {
		return err
	}
	if err := e.refresh(t, key); err != nil {
		return err
	}
	if s := e.story(id); s.Form == "full" && was != "full" {
		return e.redraft(t, s, was)
	}
	return nil
}

// redraft sends story s, whose form is now full (it was was), to a fresh
// drafter, and settles what it asks or fails on as a drafter's gap or failure
// is settled on the main track: each question of its is asked through decide
// (needs-context, keyed ctx:<step>:<pass>, at most maxGapPasses passes for each
// drafter step), and a drafter still asking after its passes is agent-failed
// and replaced.
func (e *engine) redraft(t *flowcore.Track, s *Story, was string) error {
	note := fmt.Sprintf("Story %s's Form is now full (it was %s): its draft was written for a story whose plan holds no code, and a full story holds the complete code and tests. Draft it again from its entry, replacing what %s holds.", s.ID, was, filepath.Join(e.st.Drafts, draftFile(s.ID)))
	for {
		r, err := e.freshDrafter(t, s, note)
		if err != nil {
			return err
		}
		name, pass := s.Row.Drafter, 0
		for r.Status == "NEEDS_CONTEXT" {
			if s.Row.Drafter != name {
				// A resume that failed was replaced by a fresh drafter: its
				// passes begin again.
				name, pass = s.Row.Drafter, 0
			}
			if pass >= maxGapPasses {
				break
			}
			pass++
			v, err := e.decide(t, flowcore.Question{Key: fmt.Sprintf("ctx:%s:%d", name, pass), Kind: flowcore.KindNeedsContext, Story: s.ID, Text: gapText(r), Paths: reportPaths(r.Path)})
			if err != nil {
				return err
			}
			if r, err = e.resumeDrafter(t, s, name, gapAnswer(pass, v)); err != nil {
				return err
			}
		}
		if r.Done() {
			e.took(s, r)
			return nil
		}
		r.Why = fmt.Sprintf("it still reports NEEDS_CONTEXT after %d passes of answers", maxGapPasses)
		decision, err := t.Failed(s.Row.Drafter, r)
		if err != nil {
			return err
		}
		note = e.finishNote(s, fmt.Sprintf("The drafter before you kept asking for context after %d answers.", maxGapPasses), decision)
	}
}
