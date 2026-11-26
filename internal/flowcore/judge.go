package flowcore

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

// ManagerAttempts is how many times a question goes to the manager: the
// second carries the first's failure (spec §5).
const ManagerAttempts = 2

// ManagerContinues is how many times a manager step that ends at TURN_CAP is
// resumed with "continue" before it counts as unfinished (P2): a settlement
// edits more than a judgement does, and the manager's turn pin stays as it is.
const ManagerContinues = 2

const (
	turnCap      = "TURN_CAP"
	continueText = "Continue from where you stopped, and end with your report."
)

// MgrStep is the name of the manager's attempt n at the question key: a pure
// function of the key and the attempt, never of a per-pass count, since a
// replay skips every answered question. <id>-, then scope (the host's: s<id>-
// in a story, final- in the final round, "" outside both), then mgr-<the first
// 8 hex digits of the key's SHA-256>-<n>.
func MgrStep(id string, scope string, key string, n int) string {
	h := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%s-%smgr-%x-%d", id, scope, h[:4], n)
}

// Judge is a host's side of a manager step (spec §4–§6): the engine asks the
// flow:manager agent about a question the host would otherwise park on, reads
// what it left behind, and either answers the question with the manager's
// decision or readies it for the owner's card. A host builds one and passes
// its Ask and Replayed as Hooks.Judge and Hooks.Replayed (the run wraps them
// to leave a lane track's questions to the owner; the draft passes them as
// they are). Every stage of an attempt is memoized before the next one runs,
// so a restarted engine takes the same path and asks nothing twice.
type Judge struct {
	// Plan is the repo-relative file the manager may edit.
	Plan string
	// Spec is the repo-relative spec; "" makes Ask return "" at once.
	Spec string
	// Open says the plan file is uncommitted throughout (the draft): a
	// rejected edit is always dropped, an accepted one is never judged by
	// whether Dirty gained the plan, and a step whose verdict is an OWNER:
	// hand-over is not passed to Check, its edit kept for the next round (an
	// edit an earlier attempt of the question left failing Check is dropped
	// first). A step that did not finish, or whose report has neither an
	// answer nor a hand-over, is no hand-over.
	Open bool
	// Tags are the tags Verdict.Lines keeps, each with its colon as TagLine
	// takes it ("SETTLED:").
	Tags []string
	// Managed names the kinds this host's manager answers; nil is Managed. Ask
	// returns "" at once for any other kind, and Replayed records an owner's
	// answer in the spec only for these.
	Managed func(kind string) bool
	// Scope is the scope of a step's name for the track's question: "s3-",
	// "final-" or "". Nil is "".
	Scope func(t *Track) string
	// Brief is the manager step's brief for q: answers is the spec's
	// `## Answers` text, earlier the failure a second attempt is told of, or
	// "". Nil is the question's text alone.
	Brief func(q Question, answers string, earlier string) string
	// Before is called before each attempt's step is started, and not again
	// on a replay that finds the step's verdict memoized.
	Before func(t *Track, name string) error
	// Check is what the host makes of the plan after a step whose only change
	// is the plan: problem is "" when it holds, else the failure the next
	// attempt is told of; kept are lines for the notes. Nil holds always.
	Check func(t *Track, q Question, v Verdict) (problem string, kept []string, err error)
	// Land lands an accepted edit of the plan: the head after a commit, or "".
	// Nil lands nothing.
	Land func(t *Track, q Question) (head string, err error)
	// Drop saves and drops the rejected edit and is where it was saved; first
	// and last are the names of the question's first and last manager steps.
	// Nil drops nothing.
	Drop func(first string, last string) (saved string, err error)
}

// managed reports whether this host's manager answers kind.
func (j *Judge) managed(kind string) bool {
	if j.Managed != nil {
		return j.Managed(kind)
	}
	return Managed(kind)
}

// step is the name of the manager's attempt n at key on track t.
func (j *Judge) step(t *Track, key string, n int) string {
	scope := ""
	if j.Scope != nil {
		scope = j.Scope(t)
	}
	return MgrStep(t.st.ID, scope, key, n)
}

// Commit commits path alone with subject (what is "spec" or "plan", for the
// question's key) and is its head. A commit a hook refuses asks commit-failed
// as commit:<what>:<key>:<n>, n counting the refusals from 1 so that a
// memoized retry never answers the next one: retry commits again, stop stops.
func (j *Judge) Commit(t *Track, key string, what string, path string, subject string) (string, error) {
	for c := 1; ; c++ {
		qk := fmt.Sprintf("commit:%s:%s:%d", what, key, c)
		var prior string
		if t.Recall("q:"+qk, &prior) {
			if prior == WordStop {
				return "", ErrStopped
			}
			continue // retry: commit again
		}
		cm, err := t.fx.Commit(path, subject)
		if err != nil {
			return "", err
		}
		if cm.Refused == "" {
			return cm.Head, nil
		}
		_, err = t.AskNested(Question{Key: qk, Kind: KindCommitFailed,
			Text: fmt.Sprintf("A hook refused the commit of the %s (%s); the end of its output:\n%s", what, path, strings.TrimSpace(cm.Refused))})
		return "", err // ErrParked: the question is the owner's
	}
}

// AmendSpec records text, the manager's amendment or the owner's answer (who
// says which), in the spec's answers and commits the spec, memoized as
// head:amend:<key> and then amend:<key>: a replay finds the commit and takes
// its head. The entry is one line (the Effects contract).
func (j *Judge) AmendSpec(t *Track, q Question, who string, text string) error {
	var done bool
	if t.Recall("amend:"+q.Key, &done) {
		var h string
		if t.Recall("head:amend:"+q.Key, &h) && h != "" {
			t.Head = h
		}
		return nil
	}
	story := ""
	if q.Story != "" {
		story = ", Story " + q.Story
	}
	entry := fmt.Sprintf("- %s (%s%s): %s -- %s: %s", q.Key, q.Kind, story, oneLine(q.Text), who, oneLine(text))
	if err := t.fx.AmendSpec(entry); err != nil {
		return err
	}
	head, err := j.Commit(t, q.Key, "spec", j.Spec, "docs(flow): record the answer to "+q.Key+" in the spec")
	if err != nil {
		return err
	}
	if head != "" {
		t.Head = head
	}
	if err := t.Remember("head:amend:"+q.Key, head); err != nil {
		return err
	}
	return t.Remember("amend:"+q.Key, true)
}

// oneLine is s on one line, its white space collapsed.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// added is the paths in after that before does not hold, once each.
func added(after, before []string) []string {
	var out []string
	for _, p := range after {
		if !slices.Contains(before, p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
