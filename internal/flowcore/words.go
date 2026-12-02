package flowcore

// What each word does to the question it answers, for the owner's card
// (spec docs/superpowers/specs/2026-12-02-manager-card-discussion-design.md
// §3). The engines own these lines, not the manager, which could misstate
// what an engine does with a word. Each line is written from the code that
// handles the word: internal/flowrun/engine.go and Track.Failed for the run,
// internal/flowdraft's decide, drafting and ownerCards for the draft.

// runStop is stop in a run.
const runStop = "ends the run here; what it committed stays"

// draftStop is stop in a draft, whatever the kind.
const draftStop = "ends the draft here; the skeleton and the drafts so far stay as they are"

// lastContinue is continue on a draft's last round, and on any draft kind
// without a line of its own: the engine runs the question's check on the
// skeleton as it stands, so the owner edits it by hand first.
const lastContinue = "runs the question's check on the skeleton as it stands (edit it by hand first) and goes on; it asks again when the check fails"

// runMeanings is each run kind's words.
var runMeanings = map[string]map[string]string{
	KindBlocked:       {WordStop: runStop},
	KindDesignFinding: {WordAccept: "leaves the design findings open and goes on; the fixers fix only the other findings", WordStop: runStop},
	KindPremiseDesign: {WordStop: runStop},
	KindUnresolved:    {WordAccept: "accepts the findings left open and goes on to the story's next step", WordStop: runStop},
	KindGateFailure: {
		WordRetry:  "runs the story's gates again as the tree stands",
		WordAccept: "accepts the failing gates and goes on; the final gates may fail the same way",
		WordStop:   runStop,
	},
	KindAgentFailed: {WordRetry: "runs the agent again from its brief", WordStop: runStop},
	KindTreeMoved:   {WordContinue: "goes on from the tree as it stands now, taking its HEAD; the engine changes none of what the step left", WordStop: runStop},
	KindDocsStrayed: {WordAccept: "keeps the doc pass's changes to the paths it listed", WordStop: runStop},
	KindUsageLimit:  {WordWait: "waits until the limit resets, then resumes the agent", WordStop: runStop},
	KindLane: {
		WordRetry: "looks at the lane again, after you fixed it by hand",
		WordRedo:  "keeps the lane and runs the story's developer again in the session's worktree",
		WordStop:  runStop,
	},
	KindCommitFailed: {WordRetry: "commits again, after you fixed what the hook refused", WordStop: runStop},
	KindOpenFinding:  {WordAccept: "leaves the finding open; the run's review reads every story in full", WordStop: draftStop},
}

// draftMeanings is each of the draft's round kinds' words but stop
// (draftStop), whose continue goes on with no decision applied once the
// skeleton's check passes.
var draftMeanings = map[string]map[string]string{
	KindSettle:        {WordContinue: "goes on with no settlement: every skeleton finding counts as fixed, and no split or contract change is made"},
	KindTriage:        {WordContinue: "ends the triage as the skeleton stands: no cross-story decisions are made, and each fixer settles its own findings"},
	KindPlanCheck:     {WordContinue: "goes on with the plan as it stands once its check passes"},
	KindForm:          {WordContinue: "goes on with the story's Form as the skeleton has it", WordFull: "keeps the story's Form full"},
	KindNeedsContext:  {WordContinue: "resumes the drafter told to go on without an answer, on the smallest assumption that lets it finish"},
	KindPremiseDesign: {WordContinue: "goes on as the skeleton stands; the flagged premise gets no fix"},
	KindDesignFinding: {WordContinue: "goes on as the skeleton stands; the finding gets no fix"},
}

// LastRoundMeaning is what word does on a draft's last round, whose question
// takes only continue and stop whatever its kind: continue runs the
// question's check on the skeleton as it stands, and stop ends the draft.
func LastRoundMeaning(word string) string {
	switch word {
	case WordContinue:
		return lastContinue
	case WordStop:
		return draftStop
	}
	return ""
}

// WordMeaning is what word does to a question of kind, in a draft when draft
// is set: one line for the owner's card, or "" for a word the kind doesn't
// take. In a draft stop always ends the draft, and continue on a kind
// without a line of its own is the last round's (lastContinue).
func WordMeaning(kind, word string, draft bool) string {
	if draft {
		if word == WordStop {
			return draftStop
		}
		if m := draftMeanings[kind][word]; m != "" {
			return m
		}
	}
	if m := runMeanings[kind][word]; m != "" {
		return m
	}
	if m := draftMeanings[kind][word]; m != "" {
		return m
	}
	switch {
	case draft && word == WordContinue:
		return lastContinue
	case word == WordStop:
		if _, ok := takes[kind]; ok {
			return runStop
		}
	}
	return ""
}
