package flowdraft

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// waves groups the stories, by index in the list, by the longest chain of
// **Drafts after:** ids the list holds: wave 0 has none, and a story is a wave
// after the last story it names. An id no story has is ignored; a cycle is an
// error.
func (e *engine) waves() ([][]int, error) {
	stories := e.st.Stories
	at := map[string]int{}
	for i, s := range stories {
		at[s.ID] = i
	}
	level := make([]int, len(stories))
	for pass := 0; ; pass++ {
		if pass > len(stories) {
			return nil, errors.New("the stories' **Drafts after:** lines make a cycle")
		}
		moved := false
		for i, s := range stories {
			for _, a := range s.After {
				if j, ok := at[a]; ok && level[i] < level[j]+1 {
					level[i], moved = level[j]+1, true
				}
			}
		}
		if !moved {
			break
		}
	}
	var waves [][]int
	for i, l := range level {
		for len(waves) <= l {
			waves = append(waves, nil)
		}
		waves[l] = append(waves[l], i)
	}
	return waves, nil
}

// drafted is how many stories' drafters have reported their drafts done.
func (e *engine) drafted() int {
	n := 0
	for _, s := range e.st.Stories {
		if s.Row.Drafted {
			n++
		}
	}
	return n
}

// drafting resumes each question-round drafter with the settled contract,
// and starts a fresh one for a story that has none (a split's second half),
// in waves by **Drafts after:**. changed says settled.diff has lines. After
// the waves it asks a plan-check question for each story whose report holds
// ENTRY: lines.
func (e *engine) drafting(t *flowcore.Track, changed bool) error {
	waves, err := e.waves()
	if err != nil {
		return err
	}
	for _, wave := range waves {
		e.st.Phase = PhaseDrafting(e.drafted(), len(e.st.Stories))
		if err := e.wave(t, wave, changed); err != nil {
			return err
		}
	}
	e.st.Phase = PhaseDrafting(e.drafted(), len(e.st.Stories))
	return e.entries(t)
}

// wave runs one wave's drafters at once, each on a fork, then answers the
// gaps they report.
func (e *engine) wave(t *flowcore.Track, wave []int, changed bool) error {
	st := e.st
	err := t.Each(len(wave), func(i int, ft *flowcore.Track) error {
		s := &st.Stories[wave[i]]
		ft.Cur = s.ID
		var r flowcore.Report
		var err error
		if d := e.drafters[s.ID]; d != nil {
			r, err = e.resumeDrafter(ft, s, d.name, resumeBrief(st, s, changed))
		} else {
			r, err = e.freshDrafter(ft, s, e.freshNote(s, changed))
		}
		if err != nil {
			return err
		}
		e.took(s, r)
		return nil
	})
	if err != nil {
		return err
	}
	return e.gaps(t, wave)
}

// took records r as story s's drafter's latest report.
func (e *engine) took(s *Story, r flowcore.Report) {
	e.drafters[s.ID] = &drafterRun{name: s.Row.Drafter, report: r}
	s.Row.Drafted = r.Done()
}

// freshNote is what a fresh drafter is told besides its brief: that its story
// is a split's second half, and where the settlement's diff is.
func (e *engine) freshNote(s *Story, changed bool) string {
	var b strings.Builder
	for _, sp := range e.splits {
		if sp.B == s.ID {
			fmt.Fprintf(&b, "Story %s was split out of Story %s in the settlement: draft only the half your entry names; the drafter of Story %s drafts the other.", s.ID, sp.Story, sp.A)
		}
	}
	if changed {
		fmt.Fprintf(&b, " The lines the settlement changed are the unified diff in %s: read it.", filepath.Join(e.st.Drafts, settledDiffFile))
	}
	return strings.TrimSpace(b.String())
}

// freshDrafter runs a new drafter step of story s from the drafting brief
// plus extra, with no question round, and is its report once it is done or
// asks for context. A drafter that fails asks agent-failed on t (the manager
// on the main track, the owner on a fork) and the retry or decision starts
// another. It sets s.Row.Drafter to the step it ended with.
func (e *engine) freshDrafter(t *flowcore.Track, s *Story, extra string) (flowcore.Report, error) {
	brief := draftBrief(e.st, s, e.profile)
	if extra != "" {
		brief += "\n" + extra + "\n"
	}
	for {
		name := t.Next(DraftPrefix(s.ID))
		r, err := t.Agent(name, "drafter", s.Effort, brief, e.scope(s))
		if err != nil {
			return r, err
		}
		s.Row.Drafter = name
		if r.Done() || r.Status == "NEEDS_CONTEXT" {
			return r, nil
		}
		decision, err := t.Failed(name, r)
		if err != nil {
			return r, err
		}
		brief = withDecision(brief, decision)
	}
}

// resumeDrafter resumes story s's drafter name with text, and is its report
// once it is done or asks for context. A resume that ends otherwise asks
// agent-failed, and the retry or decision starts a fresh drafter to finish the
// draft.
func (e *engine) resumeDrafter(t *flowcore.Track, s *Story, name, text string) (flowcore.Report, error) {
	r, err := t.Resume(name, text)
	if err != nil {
		return r, err
	}
	if r.Done() || r.Status == "NEEDS_CONTEXT" {
		return r, nil
	}
	decision, err := t.Failed(name, r)
	if err != nil {
		return r, err
	}
	return e.freshDrafter(t, s, e.finishNote(s, "The drafter before you ended without a usable report.", decision))
}

// finishNote tells a replacement drafter to finish its predecessor's draft.
func (e *engine) finishNote(s *Story, why, decision string) string {
	note := fmt.Sprintf("%s Finish %s without redoing what is there.", why, filepath.Join(e.st.Drafts, draftFile(s.ID)))
	if decision != "" {
		note += " The decision on what went wrong: " + decision
	}
	return note
}

// gapText is the question a drafter that asks for context ends on.
func gapText(r flowcore.Report) string {
	if r.Question != "" {
		return r.Question
	}
	if q := parseDrafter(r.Text).Question; q != "" {
		return q
	}
	return "The drafter reported NEEDS_CONTEXT without saying what it needs."
}

// gaps answers the wave's drafters that ended on NEEDS_CONTEXT: the manager is
// asked each gap in story order, on the main track once the wave's forks have
// ended (needs-context, keyed ctx:<step>:<pass>), and each drafter is resumed
// with its answer, all at once, for at most maxGapPasses passes of its own:
// the passes are counted for each drafter step, so a drafter that replaces
// another (a failed resume, an owner's retry) begins at its first pass. A
// drafter still at NEEDS_CONTEXT after its passes, once no other drafter of the
// wave has a pass left, is agent-failed, asked on a fork so that the owner
// answers it; its retry or decision starts a fresh drafter.
func (e *engine) gaps(t *flowcore.Track, wave []int) error {
	st := e.st
	passes := map[string]int{}
	for {
		var open, spent []*Story
		for _, i := range wave {
			s := &st.Stories[i]
			d := e.drafters[s.ID]
			if d.report.Status != "NEEDS_CONTEXT" {
				continue
			}
			if passes[d.name] >= maxGapPasses {
				spent = append(spent, s)
			} else {
				open = append(open, s)
			}
		}
		if len(open) == 0 {
			if len(spent) == 0 {
				return nil
			}
			if err := e.stuck(t, spent); err != nil {
				return err
			}
			continue
		}
		answers := make([]string, len(open))
		for j, s := range open {
			d := e.drafters[s.ID]
			pass := passes[d.name] + 1
			v, err := e.decide(t, flowcore.Question{Key: fmt.Sprintf("ctx:%s:%d", d.name, pass), Kind: flowcore.KindNeedsContext, Story: s.ID, Text: gapText(d.report), Paths: reportPaths(d.report.Path)})
			if err != nil {
				return err
			}
			passes[d.name] = pass
			answers[j] = gapAnswer(pass, v)
		}
		err := t.Each(len(open), func(j int, ft *flowcore.Track) error {
			s := open[j]
			ft.Cur = s.ID
			r, err := e.resumeDrafter(ft, s, e.drafters[s.ID].name, answers[j])
			if err != nil {
				return err
			}
			e.took(s, r)
			return nil
		})
		if err != nil {
			return err
		}
	}
}

// gapAnswer is what a drafter at NEEDS_CONTEXT is resumed with after pass: the
// answer, or, when the owner's continue ended the question with no answer to
// give, the word to go on without one (the literal "continue" is no answer).
func gapAnswer(pass int, v flowcore.Verdict) string {
	if v.Answer == flowcore.WordContinue {
		return fmt.Sprintf("There is no answer to your question (pass %d of %d): the owner says to go on without one. Make the smallest assumption that lets you finish the draft, and keep to it.", pass, maxGapPasses)
	}
	return fmt.Sprintf("The answer to your question (pass %d of %d): %s", pass, maxGapPasses, v.Answer)
}

// stuck asks agent-failed, on a fork each, for the drafters still at
// NEEDS_CONTEXT after the passes, and starts a fresh drafter for each retry.
func (e *engine) stuck(t *flowcore.Track, open []*Story) error {
	return t.Each(len(open), func(j int, ft *flowcore.Track) error {
		s := open[j]
		ft.Cur = s.ID
		d := e.drafters[s.ID]
		r := d.report
		r.Why = fmt.Sprintf("it still reports NEEDS_CONTEXT after %d passes of answers", maxGapPasses)
		decision, err := ft.Failed(d.name, r)
		if err != nil {
			return err
		}
		r, err = e.freshDrafter(ft, s, e.finishNote(s, fmt.Sprintf("The drafter before you kept asking for context after %d answers.", maxGapPasses), decision))
		if err != nil {
			return err
		}
		e.took(s, r)
		return nil
	})
}

// entries asks a plan-check question (keyed entry:<story>) for each story
// whose drafter reported entry lines that cannot hold, in story order, on the
// main track. The manager amends the entry or the contract; the entry fields
// are then read again from the skeleton, and the FIX: lines of its answer
// became findings in decide.
func (e *engine) entries(t *flowcore.Track) error {
	for i := range e.st.Stories {
		s := &e.st.Stories[i]
		d := e.drafters[s.ID]
		lines := parseDrafter(d.report.Text)
		if len(lines.Entries) == 0 {
			continue
		}
		var text strings.Builder
		fmt.Fprintf(&text, "The drafter of Story %s reports entry lines that cannot hold:\n", s.ID)
		for _, l := range lines.Entries {
			fmt.Fprintf(&text, "- %s\n", l)
		}
		text.WriteString("Amend the entry (a file the story's code needs, reuse included, goes on its Files line) or the names contract so that it holds, and answer with what you changed.")
		q := flowcore.Question{Key: "entry:" + s.ID, Kind: flowcore.KindPlanCheck, Story: s.ID, Text: text.String(), Paths: reportPaths(d.report.Path)}
		if _, err := e.decide(t, q); err != nil {
			return err
		}
		if err := e.refresh(t, q.Key); err != nil {
			return err
		}
	}
	return nil
}

// refresh reads the skeleton again, memoized as skeleton:<key>, into the
// stories' entry fields (title, tier, form, files, after, markers and the
// effort they give). The story list is the same: a plan-check answer may not
// change it. Rows stay.
func (e *engine) refresh(t *flowcore.Track, key string) error {
	var sk Skeleton
	if !t.Recall("skeleton:"+key, &sk) {
		got, fails, err := e.fx.Skeleton()
		if err != nil {
			return err
		}
		if fails != "" {
			return fmt.Errorf("the skeleton check fails after %s:\n%s", key, strings.TrimSpace(fails))
		}
		if err := t.Remember("skeleton:"+key, got); err != nil {
			return err
		}
		sk = got
	}
	for _, en := range sk.Stories {
		if s := e.story(en.ID); s != nil {
			row := s.Row
			*s = en.Story()
			s.Row = row
		}
	}
	return nil
}
