package flowcore

import (
	"fmt"
	"slices"
	"strings"
)

// The question kinds (spec §5.4).
const (
	KindNeedsContext  = "needs-context"
	KindBlocked       = "blocked-decision"
	KindDesignFinding = "design-finding"
	KindPremiseDesign = "premise-design"
	KindUnresolved    = "unresolved-findings"
	KindGateFailure   = "gate-failure"
	KindAgentFailed   = "agent-failed"
	KindTreeMoved     = "tree-moved"
	KindDocsStrayed   = "docs-strayed"
	// KindCommitFailed is a spec or plan commit a hook refused (the judge
	// step, spec §5); it takes retry or stop, and goes straight to the owner.
	KindCommitFailed = "commit-failed"
	// KindUsageLimit is an agent stopped on a usage limit that resets more
	// than LimitWaitWithin away, or at a time it didn't say (usage-limit
	// hold spec §3).
	KindUsageLimit = "usage-limit"
	// KindLane is a laned story's lane left dirty, or a pick of its commits
	// that conflicted (parallel pairs spec §5.6).
	KindLane = "lane"
	// KindSettle is the draft's settlement after its question round: the
	// manager edits the skeleton, and the owner's answer is applied in the
	// next round (flow pipeline part 2, P5).
	KindSettle = "settle"
	// KindTriage is the draft's judgement before its fixers run, and again
	// for what they left unapplied.
	KindTriage = "triage"
	// KindPlanCheck is a check failure on the skeleton, or an entry line a
	// drafter says cannot hold.
	KindPlanCheck = "plan-check"
	// KindForm is a landmine marker in a mechanical or brief story, whose
	// Form line is the owner's to choose: full, or a reason for the line.
	KindForm = "form"
	// KindOpenFinding is a finding still open after the wave, which goes to
	// the owner with the manager's advice (Judge.Advise), never its answer.
	KindOpenFinding = "open-finding"
)

// The answer words.
const (
	WordStop     = "stop"
	WordAccept   = "accept"
	WordRetry    = "retry"
	WordContinue = "continue"
	// WordWait resubmits a step a usage limit stopped; the queue holds it
	// until the limit resets.
	WordWait = "wait"
	// WordRedo runs a laned story's developer again in the session's
	// worktree (parallel pairs spec §5.6).
	WordRedo = "redo"
	// WordFull keeps a story's Form `full` (a `form` question's answer).
	WordFull = "full"
)

var allWords = []string{WordStop, WordAccept, WordRetry, WordContinue, WordWait, WordRedo, WordFull}

// takes is each kind's words, and whether it takes text (a decision).
var takes = map[string]struct {
	words []string
	text  bool
}{
	KindNeedsContext:  {nil, true},
	KindBlocked:       {[]string{WordStop}, true},
	KindDesignFinding: {[]string{WordAccept, WordStop}, true},
	KindPremiseDesign: {[]string{WordStop}, true},
	KindUnresolved:    {[]string{WordAccept, WordStop}, true},
	KindGateFailure:   {[]string{WordRetry, WordAccept, WordStop}, true},
	KindAgentFailed:   {[]string{WordRetry, WordStop}, true},
	KindTreeMoved:     {[]string{WordContinue, WordStop}, false},
	KindDocsStrayed:   {[]string{WordAccept, WordStop}, true},
	KindUsageLimit:    {[]string{WordWait, WordStop}, false},
	KindLane:          {[]string{WordRetry, WordRedo, WordStop}, false},
	KindCommitFailed:  {[]string{WordRetry, WordStop}, false},
	KindSettle:        {[]string{WordContinue, WordStop}, true},
	KindTriage:        {[]string{WordContinue, WordStop}, true},
	KindPlanCheck:     {[]string{WordContinue, WordStop}, true},
	KindForm:          {[]string{WordFull, WordContinue, WordStop}, true},
	KindOpenFinding:   {[]string{WordAccept, WordStop}, true},
}

// answerKinds is a kind's words and text in the draft engine: a draft asks
// these seven through its rounds (decide), where `continue` means "go on as
// it stands" and `accept` is no word (flow pipeline part 2, answers of
// 2026-11-27); every other kind keeps its words. The table has the draft's
// own entries only.
var answerKinds = map[string]struct {
	words []string
	text  bool
}{
	KindSettle:        {[]string{WordContinue, WordStop}, true},
	KindTriage:        {[]string{WordContinue, WordStop}, true},
	KindPlanCheck:     {[]string{WordContinue, WordStop}, true},
	KindForm:          {[]string{WordFull, WordContinue, WordStop}, true},
	KindNeedsContext:  {[]string{WordContinue, WordStop}, true},
	KindPremiseDesign: {[]string{WordContinue, WordStop}, true},
	KindDesignFinding: {[]string{WordContinue, WordStop}, true},
}

// lookup is what kind takes: the draft's own entry when draft is set and it
// has one, else the run's.
func lookup(kind string, draft bool) (struct {
	words []string
	text  bool
}, bool) {
	if draft {
		if t, ok := answerKinds[kind]; ok {
			return t, true
		}
	}
	t, ok := takes[kind]
	return t, ok
}

// CheckAnswer checks answer against kind: the word it is, or "" for a text
// answer. An answer that is exactly a word is that word.
func CheckAnswer(kind, answer string) (string, error) { return checkAnswer(kind, answer, false) }

// CheckDraftAnswer is CheckAnswer for a question the draft engine asked: the
// seven kinds of its rounds take a decision, continue or stop (form also
// full), and accept is refused with the word that means it.
func CheckDraftAnswer(kind, answer string) (string, error) { return checkAnswer(kind, answer, true) }

func checkAnswer(kind, answer string, draft bool) (string, error) {
	t, ok := lookup(kind, draft)
	if !ok {
		return "", fmt.Errorf("unknown question kind %q", kind)
	}
	a := strings.TrimSpace(answer)
	switch {
	case a == "":
		return "", fmt.Errorf("the answer is empty")
	case slices.Contains(t.words, a):
		return a, nil
	case slices.Contains(allWords, a):
		hint := ""
		if draft && a == WordAccept {
			hint = " (continue goes on as it stands)"
		}
		return "", fmt.Errorf("a %s question doesn't take %q; it takes %s%s", kind, a, wordsOf(kind, draft), hint)
	case !t.text:
		return "", fmt.Errorf("a %s question takes only %s", kind, wordsOf(kind, draft))
	}
	return "", nil
}

// Takes is what kind takes, for the manager: "a decision, accept or stop".
func Takes(kind string) string { return wordsOf(kind, false) }

// DraftTakes is Takes for a question the draft engine asked.
func DraftTakes(kind string) string { return wordsOf(kind, true) }

func wordsOf(kind string, draft bool) string {
	t, _ := lookup(kind, draft)
	var parts []string
	if kind == KindNeedsContext && !draft {
		parts = append(parts, "an answer")
	} else if t.text {
		parts = append(parts, "a decision")
	}
	parts = append(parts, t.words...)
	switch len(parts) {
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " or " + parts[1]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
}

// AnswerForm is what an answer to kind may be: the words, in the order takes
// lists them, and whether it takes free text, for a client that draws the
// form (a button a word, a field for text). An unknown kind takes text.
func AnswerForm(kind string) (words []string, text bool) { return answerForm(kind, false) }

// DraftAnswerForm is AnswerForm for a question the draft engine asked.
func DraftAnswerForm(kind string) (words []string, text bool) { return answerForm(kind, true) }

func answerForm(kind string, draft bool) (words []string, text bool) {
	t, ok := lookup(kind, draft)
	if !ok {
		return nil, true
	}
	return slices.Clone(t.words), t.text
}

// managed is the kinds the manager is asked first (spec §6). usage-limit is
// answered by policy; lane, tree-moved and commit-failed need hands in the
// worktree or are the owner's alone.
var managed = []string{KindNeedsContext, KindBlocked, KindDesignFinding, KindPremiseDesign, KindUnresolved, KindGateFailure, KindAgentFailed, KindDocsStrayed}

// Managed reports whether the manager is asked about a question of kind
// before it parks for the owner.
func Managed(kind string) bool { return slices.Contains(managed, kind) }
