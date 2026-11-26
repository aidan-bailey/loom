package flowdraft

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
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

// The bounds of the checks.
const (
	// maxJoins is how many times the plan is joined after a failure before
	// the engine gives up and the draft is left for `loom flow draft resume`.
	maxJoins = 3
	// premiseGroupSize is how many stories' flags one premise check reads (the
	// run engine's grouping too).
	premiseGroupSize = 3
)

// premisesFile is what the premise checks reported, run by run.
const premisesFile = "findings/premises.md"

// joinMemo is a join's result, memoized as chk:join:<key>:<attempt>.
type joinMemo struct {
	Map   JoinMap `json:"map"`
	Fails string  `json:"fails"`
}

// checkMemo is a `check-plan` run's result, memoized as chk:check:<pass>.
type checkMemo struct {
	Fails string   `json:"fails"`
	Warns []string `json:"warns,omitempty"`
}

// nextPass is the number of the next batch of questions: the keys
// check:<pass>:<who> and premise:<pass>:<line> hold it, so that two batches
// never share a key, whose answer a replay would reuse.
func (e *engine) nextPass() int {
	e.checks++
	return e.checks
}

// checkStep is the join and check, then the same once more: the first run
// gives each draft with findings one fix job, the second is one more check
// and no second fix round, its findings staying open for the fix round.
func (e *engine) checkStep(t *flowcore.Track) error {
	if err := e.joinCheck(t, true); err != nil {
		return err
	}
	return e.joinCheck(t, false)
}

// joinCheck is one run of the join and check: it joins the drafts into the
// plan, runs `check-plan` and `premises` on it, sends the premises' flags to
// premise checks, records everything found as findings, asks the questions
// they raise (handle) and, when fix is set, gives each draft with findings
// one fix job. The phase is checking.
func (e *engine) joinCheck(t *flowcore.Track, fix bool) error {
	e.st.Phase = PhaseChecking
	pass := e.nextPass()
	jm, err := e.joined(t, strconv.Itoa(pass), fix)
	if err != nil {
		return err
	}
	e.jm = jm
	var res checkMemo
	if !t.Recall(fmt.Sprintf("chk:check:%d", pass), &res) {
		_, fails, warns, err := e.fx.CheckPlan()
		if err != nil {
			return err
		}
		res = checkMemo{Fails: fails, Warns: warns}
		if err := t.Remember(fmt.Sprintf("chk:check:%d", pass), res); err != nil {
			return err
		}
	}
	var flags string
	if !t.Recall(fmt.Sprintf("chk:flags:%d", pass), &flags) {
		if flags, err = e.fx.Premises(); err != nil {
			return err
		}
		if err := t.Remember(fmt.Sprintf("chk:flags:%d", pass), flags); err != nil {
			return err
		}
	}
	texts, err := e.premiseChecks(t, flowcore.PremiseGroups(flags, premiseGroupSize))
	if err != nil {
		return err
	}
	its := checkItems(res.Fails, res.Warns)
	if len(texts) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "## Run %d\n\n", pass)
		for _, text := range texts {
			b.WriteString(strings.TrimSpace(text) + "\n\n")
			for _, v := range flowcore.PremiseVerdicts(text) {
				if v.Verdict != "HOLDS" {
					its = append(its, premiseItem(v))
				}
			}
		}
		e.premiseLog += b.String()
		if err := e.fx.Write(premisesFile, e.premiseLog); err != nil {
			return err
		}
	}
	err = e.handle(t, pass, its, fix)
	e.derive()
	return err
}

// joined joins the drafts into the plan (Effects.Join), memoized as
// chk:join:<key>:<attempt>, and is the join map. A failure that names a draft
// is that story's finding and goes to a fix job, whether or not the run that
// joined gives fix jobs (the plan can't be checked until it joins, and the
// manager edits no draft), and the plan is joined again; every other failure
// is a plan-check question on the plan's head, and the plan is joined again
// after its answer. The third failure in a row is an error, and is not
// memoized: the draft is left for `loom flow draft resume`, which joins the
// plan again (the owner may have mended it) instead of recalling the failure.
// The third parameter is the caller's fix flag, which a join no longer reads.
func (e *engine) joined(t *flowcore.Track, key string, _ bool) (JoinMap, error) {
	for attempt := 0; ; attempt++ {
		var res joinMemo
		memo := fmt.Sprintf("chk:join:%s:%d", key, attempt)
		if !t.Recall(memo, &res) {
			jm, fails, err := e.fx.Join()
			if err != nil {
				return JoinMap{}, err
			}
			res = joinMemo{Map: jm, Fails: fails}
			if fails == "" || attempt+1 < maxJoins {
				if err := t.Remember(memo, res); err != nil {
					return JoinMap{}, err
				}
			}
		}
		if res.Fails == "" {
			return res.Map, nil
		}
		if attempt+1 >= maxJoins {
			return JoinMap{}, fmt.Errorf("the plan does not join after %d tries:\n%s", maxJoins, strings.TrimSpace(res.Fails))
		}
		var drafts, rest []item
		for _, line := range textLines(res.Fails) {
			it := joinItem(line)
			if it.Draft && e.story(it.Story) != nil {
				drafts = append(drafts, it)
			} else {
				rest = append(rest, it)
			}
		}
		if err := e.joinFailed(t, drafts, rest); err != nil {
			return JoinMap{}, err
		}
	}
}

// joinFailed handles a failed join: each story named by a draft failure gets
// one fix job for what its draft failed on, and the rest is one plan-check
// question on the plan's head.
func (e *engine) joinFailed(t *flowcore.Track, drafts, rest []item) error {
	byStory := map[string][]string{}
	for _, it := range drafts {
		byStory[it.Story] = append(byStory[it.Story], e.record(it, where{Story: it.Story, Kind: placeDraft}))
	}
	var work []fixWork
	for i := range e.st.Stories {
		if ids := byStory[e.st.Stories[i].ID]; len(ids) > 0 {
			work = append(work, fixWork{story: &e.st.Stories[i], ids: ids})
		}
	}
	if err := e.fixJobs(t, work); err != nil {
		return err
	}
	if len(rest) == 0 {
		return nil
	}
	pass := e.nextPass()
	var ids []string
	for _, it := range rest {
		ids = append(ids, e.record(it, where{Kind: placeHead}))
	}
	if err := e.planCheck(t, pass, "head", rest); err != nil {
		return err
	}
	e.mark(ids, FindingFixed)
	return nil
}

// record adds a finding for it, placed at w, and is its id. A finding in a
// story's draft carries its draft line; one in an entry or the head is an
// entry finding, for the manager.
func (e *engine) record(it item, w where) string {
	f := Finding{Source: SourcePremises, Severity: it.Severity, Text: it.Text, Entry: w.Kind != placeDraft, Line: w.Line}
	if w.Story != "" {
		f.Stories = []string{w.Story}
	}
	return e.st.addFinding(f)
}

// mark sets the state of each finding in ids.
func (e *engine) mark(ids []string, state string) {
	for _, id := range ids {
		if f := e.st.findingByID(id); f != nil {
			f.State = state
		}
	}
}

// premiseChecks sends each group's flags to one flow:premise-check, all at
// once, and is each group's report text, in group order. The groups' step
// names are taken here, on the main track, before the fork (a fork that took
// its own would name them in the order the forks start). A report that is not
// done, or has no count line, is asked about as agent-failed on the main
// track once the fork has ended, and the group is sent again under the next
// names, all of a round at once.
func (e *engine) premiseChecks(t *flowcore.Track, groups []flowcore.PremiseGroup) ([]string, error) {
	texts := make([]string, len(groups))
	briefs := make([]string, len(groups))
	pending := make([]int, len(groups))
	for i, g := range groups {
		briefs[i] = premiseBrief(e.st, g)
		pending[i] = i
	}
	for len(pending) > 0 {
		names := make([]string, len(pending))
		for j := range pending {
			names[j] = t.Next(PremisePrefix)
		}
		round := pending
		reports := make([]flowcore.Report, len(round))
		err := t.Each(len(round), func(j int, ft *flowcore.Track) error {
			r, err := ft.Agent(names[j], "premise-check", "", briefs[round[j]], flowcore.Scope{})
			reports[j] = r
			return err
		})
		if err != nil {
			return nil, err
		}
		pending = nil
		for j, i := range round {
			r := reports[j]
			switch {
			case !r.Done():
				if r.Why == "" {
					r.Why = "it reported " + r.Status
				}
			case premiseShape(r.Text) != "":
				r.Why = premiseShape(r.Text)
			default:
				texts[i] = r.Text
				continue
			}
			decision, err := t.Failed(names[j], r)
			if err != nil {
				return nil, err
			}
			briefs[i] = withDecision(briefs[i], decision)
			pending = append(pending, i)
		}
	}
	return texts, nil
}

// handle records each item as a finding, places it in the plan joined as
// e.jm, and asks what the items raise, on the main track, in this order: a
// premise-design question for each DESIGN or UNSURE verdict (its answer is
// the finding's decision, for a finding in a draft, or amends the entry; keyed
// premise:<pass>:<plan line>, and premise:<pass>:<plan line>@<n> for the nth
// verdict on one line); a form question for each story whose landmine marker is in a mechanical or
// brief story (the owner's: a story that is full afterwards goes to a fresh
// drafter, and the findings open in its old draft are closed, for they are
// about a draft that is gone); a plan-check question for each story's entry failures and one for
// the head's (the pairs the skeleton lists before and after are read when one
// is about a **Parallel:** line). When any was asked, the plan is joined
// again. With fix set, each story with findings in its draft then gets one
// fix job.
func (e *engine) handle(t *flowcore.Track, pass int, its []item, fix bool) error {
	type rec struct {
		it item
		w  where
		id string
	}
	known := func(id string) bool { return e.story(id) != nil }
	recs := make([]rec, len(its))
	for i, it := range its {
		w := placeItem(e.jm, it, known)
		recs[i] = rec{it: it, w: w, id: e.record(it, w)}
	}
	asked := false
	onLine := map[int]int{}
	for _, r := range recs {
		if !r.it.Design {
			continue
		}
		asked = true
		key := fmt.Sprintf("premise:%d:%d", pass, r.it.Plan)
		if onLine[r.it.Plan]++; onLine[r.it.Plan] > 1 {
			key = fmt.Sprintf("%s@%d", key, onLine[r.it.Plan])
		}
		text := fmt.Sprintf("`loom flow premises` flagged a premise of the plan that a premise check could not settle as cosmetic:\n%s\n\nDecide what the plan's code must do, and write the decision where the story's drafter reads it (the names contract or the story's entry); the story's fixer is given your answer.", r.it.Text)
		v, err := e.decide(t, flowcore.Question{Key: key, Kind: flowcore.KindPremiseDesign, Story: r.w.Story, Text: text})
		if err != nil {
			return err
		}
		if err := e.refresh(t, key); err != nil {
			return err
		}
		if f := e.st.findingByID(r.id); r.w.Kind == placeDraft {
			f.Text += "\nDecision: " + v.Answer
		} else {
			f.State = FindingFixed
		}
	}
	formed := map[string]bool{}
	for _, r := range recs {
		if r.w.Kind != placeEntry || (r.it.Tier != "mechanical" && r.it.Tier != "brief") || formed[r.w.Story] {
			continue
		}
		formed[r.w.Story] = true
		asked = true
		was := e.story(r.w.Story).Form
		var lines []string
		for _, o := range recs {
			if o.w.Kind == placeEntry && o.w.Story == r.w.Story && o.it.Tier != "" {
				lines = append(lines, "- "+o.it.Text)
			}
		}
		text := fmt.Sprintf("Story %s is %s, but its code holds a landmine marker its Form line's reason doesn't name:\n%s\n\nA story's Form is the owner's to choose: it becomes full (its draft goes to a fresh drafter), or the Form line's reason names the marker.", r.w.Story, r.it.Tier, strings.Join(lines, "\n"))
		if err := e.formAsk(t, r.w.Story, text); err != nil {
			return err
		}
		if e.story(r.w.Story).Form == "full" && was != "full" {
			// The story's draft was written again: what the checks found in the
			// old one (draft lines and texts) is about a draft that is gone.
			for _, o := range recs {
				if f := e.st.findingByID(o.id); o.w.Kind == placeDraft && o.w.Story == r.w.Story && f.State == FindingOpen {
					f.State = FindingClosed
					f.Text += " (closed: the story was drafted again as a full story)"
				}
			}
		}
	}
	groups := map[string][]item{}
	var who []string
	for _, r := range recs {
		if r.it.Design || r.w.Kind == placeDraft || formed[r.w.Story] && r.w.Kind == placeEntry && (r.it.Tier == "mechanical" || r.it.Tier == "brief") {
			continue
		}
		g := r.w.Story
		if r.w.Kind == placeHead || g == "" {
			g = "head"
		}
		if _, ok := groups[g]; !ok {
			who = append(who, g)
		}
		groups[g] = append(groups[g], r.it)
	}
	for _, g := range who {
		asked = true
		ask := func() error { return e.planCheck(t, pass, g, groups[g]) }
		var err error
		if slices.ContainsFunc(groups[g], func(it item) bool { return it.Parallel }) {
			err = e.watchPairs(t, fmt.Sprintf("check:%d:%s", pass, g), ask)
		} else {
			err = ask()
		}
		if err != nil {
			return err
		}
	}
	for _, r := range recs {
		if r.w.Kind != placeDraft && e.st.findingByID(r.id).State == FindingOpen {
			e.mark([]string{r.id}, FindingFixed)
		}
	}
	if asked {
		jm, err := e.joined(t, fmt.Sprintf("%dre", pass), false)
		if err != nil {
			return err
		}
		e.jm = jm
	}
	if !fix {
		return nil
	}
	var work []fixWork
	for i := range e.st.Stories {
		s := &e.st.Stories[i]
		var ids []string
		for _, r := range recs {
			if r.w.Kind == placeDraft && r.w.Story == s.ID && e.st.findingByID(r.id).State == FindingOpen {
				ids = append(ids, r.id)
			}
		}
		if len(ids) > 0 {
			work = append(work, fixWork{story: s, ids: ids})
		}
	}
	return e.fixJobs(t, work)
}

// planCheck asks the plan-check question keyed check:<pass>:<who> (who is a
// story id, or head) about its, through decide, and reads the skeleton again
// into the stories' entries (the manager amends the entry, the names contract
// or the **Parallel:** line so that the check holds).
func (e *engine) planCheck(t *flowcore.Track, pass int, who string, its []item) error {
	var b strings.Builder
	if who == "head" {
		b.WriteString("A check on the plan fails outside every story's draft:\n")
	} else {
		fmt.Fprintf(&b, "A check on Story %s's entry fails:\n", who)
	}
	for _, it := range its {
		fmt.Fprintf(&b, "- %s\n", it.Text)
	}
	b.WriteString("\nAmend the entry, the names contract or the plan's head so that the check holds, and answer with what you changed. A **Parallel:** pair the check refutes is dropped from the **Parallel:** line (its stories then run in order), and the draft's summary names it. A landmine marker in a light story is made deep, or kept light with a reason in its Review line that names the marker.\n")
	key := fmt.Sprintf("check:%d:%s", pass, who)
	q := flowcore.Question{Key: key, Kind: flowcore.KindPlanCheck, Text: b.String()}
	if who != "head" {
		q.Story = who
	}
	if _, err := e.decide(t, q); err != nil {
		return err
	}
	return e.refresh(t, key)
}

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
// is settled on the main track.
func (e *engine) redraft(t *flowcore.Track, s *Story, was string) error {
	note := fmt.Sprintf("Story %s's Form is now full (it was %s): its draft was written for a story whose plan holds no code, and a full story holds the complete code and tests. Draft it again from its entry, replacing what %s holds.", s.ID, was, filepath.Join(e.st.Drafts, draftFile(s.ID)))
	for {
		r, err := e.freshDrafter(t, s, note)
		if err != nil {
			return err
		}
		if r.Status == "NEEDS_CONTEXT" {
			if r, err = t.Settle(s.Row.Drafter, r); err != nil {
				return err
			}
		}
		if r.Done() {
			e.took(s, r)
			return nil
		}
		decision, err := t.Failed(s.Row.Drafter, r)
		if err != nil {
			return err
		}
		note = e.finishNote(s, "The drafter before you ended without a usable report.", decision)
	}
}

// watchPairs runs ask, and names in the summary each **Parallel:** pair the
// skeleton listed before it and does not list after it: the pairs the manager
// dropped. Both readings are memoized (chk:pairs:<key>:before and :after).
func (e *engine) watchPairs(t *flowcore.Track, key string, ask func() error) error {
	before, err := e.pairs(t, key+":before")
	if err != nil {
		return err
	}
	if err := ask(); err != nil {
		return err
	}
	after, err := e.pairs(t, key+":after")
	if err != nil {
		return err
	}
	for _, p := range before {
		if !slices.Contains(after, p) && !slices.Contains(e.st.Summary.Dropped, p) {
			e.st.Summary.Dropped = append(e.st.Summary.Dropped, p)
		}
	}
	return nil
}

// pairs is the **Parallel:** pairs the skeleton lists now, memoized as
// chk:pairs:<key>. A skeleton whose check fails lists none (the failing check
// is the question the manager is about to be asked, and a pair is named
// dropped only when the skeleton says it is gone).
func (e *engine) pairs(t *flowcore.Track, key string) ([]string, error) {
	var ps []string
	if t.Recall("chk:pairs:"+key, &ps) {
		return ps, nil
	}
	sk, fails, err := e.fx.Skeleton()
	if err != nil {
		return nil, err
	}
	ps = []string{}
	if fails == "" {
		ps = append(ps, sk.Parallel...)
	}
	return ps, t.Remember("chk:pairs:"+key, ps)
}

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
