package flowrun

import "github.com/aidan-bailey/loom/internal/flowcore"

// The question kinds (spec §5.4) and the answer words are flowcore's, with
// the table of what each kind takes.
const (
	KindNeedsContext  = flowcore.KindNeedsContext
	KindBlocked       = flowcore.KindBlocked
	KindDesignFinding = flowcore.KindDesignFinding
	KindPremiseDesign = flowcore.KindPremiseDesign
	KindUnresolved    = flowcore.KindUnresolved
	KindGateFailure   = flowcore.KindGateFailure
	KindAgentFailed   = flowcore.KindAgentFailed
	KindTreeMoved     = flowcore.KindTreeMoved
	KindDocsStrayed   = flowcore.KindDocsStrayed
	KindCommitFailed  = flowcore.KindCommitFailed
	KindUsageLimit    = flowcore.KindUsageLimit
	KindLane          = flowcore.KindLane

	WordStop     = flowcore.WordStop
	WordAccept   = flowcore.WordAccept
	WordRetry    = flowcore.WordRetry
	WordContinue = flowcore.WordContinue
	WordWait     = flowcore.WordWait
	WordRedo     = flowcore.WordRedo
)

// CheckAnswer is flowcore.CheckAnswer.
func CheckAnswer(kind, answer string) (string, error) { return flowcore.CheckAnswer(kind, answer) }

// Takes is flowcore.Takes.
func Takes(kind string) string { return flowcore.Takes(kind) }

// AnswerForm is flowcore.AnswerForm.
func AnswerForm(kind string) (words []string, text bool) { return flowcore.AnswerForm(kind) }

// Managed is flowcore.Managed.
func Managed(kind string) bool { return flowcore.Managed(kind) }
