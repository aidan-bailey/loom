package flowdraft

import (
	"fmt"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// The phases, Common.Phase's values; the drafting phase, `drafting <n> of
// <m>`, is PhaseDrafting.
const (
	PhaseQuestions = "questions"
	PhaseSettling  = "settling"
	PhaseChecking  = "checking"
	PhaseReviewing = "reviewing"
	PhaseFixing    = "fixing"
	PhaseCommitted = "committed"
)

// PhaseDrafting is the phase of a draft with n of m stories drafted.
func PhaseDrafting(n, m int) string { return fmt.Sprintf("drafting %d of %d", n, m) }

// The step-name prefixes, what flowcore's Engine.Next takes: Next(prefix)
// is <draft id>-<prefix><k>, so DraftPrefix("3") gives <id>-s3-draft1, then
// <id>-s3-draft2. A story's prefix comes only from its own id, so forked
// tracks that count in their own order still name the same steps on replay.
const (
	SkeletonPrefix = "skeleton"
	PremisePrefix  = "premise"
)

// DraftPrefix is the prefix of a story's drafter steps.
func DraftPrefix(story string) string { return flowcore.StoryPrefix(story) + "-draft" }

// FixPrefix is the prefix of a story's fix jobs.
func FixPrefix(story string) string { return flowcore.StoryPrefix(story) + "-fix" }

// MinorFixPrefix is the prefix of a story's fix jobs after the re-check that
// carry its Minor findings (askOpen): a prefix of their own, so a draft an
// older build parked after its owner's fixers never takes one of those
// fixers' results for a job it has not run.
func MinorFixPrefix(story string) string { return flowcore.StoryPrefix(story) + "-minorfix" }

// RiskPrefix is the prefix of a story's risk reviews.
func RiskPrefix(story string) string { return flowcore.StoryPrefix(story) + "-risk" }

// RecheckPrefix is the prefix of a story's risk re-checks.
func RecheckPrefix(story string) string { return flowcore.StoryPrefix(story) + "-recheck" }

// QuestionsName is the name under which the engine keeps the plan's copy
// from before the question round (Effects.KeepPlan): not an agent step.
func QuestionsName(id string) string { return id + "-questions" }

// The files of the drafts directory the engine reads and writes, relative
// to it.
const (
	skeletonFindingsFile = "findings/skeleton.md"
	settledDiffFile      = "settled.diff"
)

// draftFile is story id's draft.
func draftFile(id string) string { return "S" + id + ".md" }

// questionsFile is the questions file of the drafter whose story is id.
func questionsFile(id string) string { return "questions/S" + id + ".md" }
