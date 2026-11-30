package script

import (
	"sync/atomic"

	"github.com/aidan-bailey/loom/core"
)

// IntentID is the handle a script uses to await an intent's
// completion. The engine yields it from cs.actions.* primitives; the
// host later calls Engine.Resume(id, value) once the matching UI
// flow resolves.
type IntentID uint64

var nextIntentID uint64

// newIntentID allocates a fresh, process-unique IntentID. Monotonic so
// debug traces read in the order intents were created.
func newIntentID() IntentID {
	return IntentID(atomic.AddUint64(&nextIntentID, 1))
}

// NewIntentID is the exported form for callers outside the package
// (notably the app layer's scriptHost.Enqueue).
func NewIntentID() IntentID { return newIntentID() }

// Intent is the marker interface every script-enqueued UI operation
// implements. The private intent() method keeps the set closed — only
// types declared in this file can satisfy it, which lets the app
// layer's type switch be exhaustive without an explicit default case.
type Intent interface{ intent() }

// AttachPane identifies which pane an attach-style intent targets.
// Used by InlineAttachIntent, FullscreenAttachIntent, and
// QuickInputIntent so callers don't need to carry separate types per
// pane variant.
type AttachPane int

const (
	// AttachPaneAgent targets the agent pane (top of the split-pane).
	AttachPaneAgent AttachPane = iota
	// AttachPaneTerminal targets the auxiliary terminal pane (bottom).
	AttachPaneTerminal
)

// QuitIntent requests app shutdown. Fulfilled by the app layer's
// top-level tea.Quit return.
type QuitIntent struct{}

// PushSelectedIntent asks the app to push the selected instance's
// branch to origin. Confirm=true prompts via a confirmation overlay
// before running the push.
type PushSelectedIntent struct{ Confirm bool }

// KillSelectedIntent asks the app to kill and clean up the selected
// instance. Confirm=true gates the destructive action behind an overlay.
type KillSelectedIntent struct{ Confirm bool }

// StashIntent asks the app to pause the selected instance: its agent stops
// and its worktree is kept. Confirm gates the operation; Help opens the
// explanatory overlay instead of pausing.
type StashIntent struct{ Confirm, Help bool }

// ResumeIntent asks the app to resume the selected paused instance.
type ResumeIntent struct{}

// RestartWithOptionsIntent asks the app to open the Session Launch
// Options modal for the selected Paused instance, seeded from its
// current (reverse-parsed) launch options, so the user can change them
// before resuming.
type RestartWithOptionsIntent struct{}

// OpenReviewIntent asks the app to open the workbench on the review
// tab for the selected instance (code review over the worktree diff).
type OpenReviewIntent struct{}

// NewInstanceIntent asks the app to open the new-instance overlay.
// Prompt=true collects a starter prompt after the title. Title
// pre-fills the title field when non-empty.
type NewInstanceIntent struct {
	Prompt bool
	Title  string
}

// ShowHelpIntent opens the help overlay.
type ShowHelpIntent struct{}

// WorkspacePickerIntent opens the workspace-picker overlay for
// switching between registered workspaces.
type WorkspacePickerIntent struct{}

// SettingsIntent opens the settings overlay for editing config.json fields.
type SettingsIntent struct{}

// AnswerFlowCardIntent opens the answer overlay on the selected session's
// first flow card (the question its run parked on for the owner).
type AnswerFlowCardIntent struct{}

// InlineAttachIntent asks the app to inline-attach to the named pane
// (keystrokes route to tmux until the user detaches with ctrl+q).
type InlineAttachIntent struct{ Pane AttachPane }

// FullscreenAttachIntent asks the app to full-screen attach to the
// named pane via tea.ExecProcess.
type FullscreenAttachIntent struct{ Pane AttachPane }

// QuickInputIntent opens the quick-input bar targeting the named pane.
// Text typed there is sent to the backing tmux session on Enter.
type QuickInputIntent struct{ Pane AttachPane }

// ToggleFileExplorerIntent opens the file explorer overlay scoped to
// the currently-selected instance's worktree (or workspace repo, for
// workspace terminals). The overlay lists files via session/files
// and invokes $EDITOR on Enter.
type ToggleFileExplorerIntent struct{}

// MergeSessionsIntent asks the app to open the merge-session picker for
// the currently-selected instance. The picker itself (and the merge it
// performs on commit) run entirely as plain Go state-handler code once
// opened — this intent's only job is getting the picker on screen.
type MergeSessionsIntent struct{}

// NewFromIssueIntent asks the app to open the GitHub issue picker; the
// chosen issue seeds a new session's title and prompt.
type NewFromIssueIntent struct{}

// InstanceOpIntent runs a lifecycle operation on an instance through the
// model: inst:kill(), inst:pause(), inst:resume() and inst:send_prompt().
// The host resumes the coroutine with the outcome once the model replies:
// on success the session's view after it, which becomes the view of the
// instance the method was called on (the method returns nothing), an
// error message the Lua method raises otherwise.
type InstanceOpIntent struct {
	ID    core.InstanceID
	Title string
	Op    string // "kill", "pause", "resume", "send_prompt"
	Text  string // send_prompt's text
}

// CreateInstanceIntent creates an instance, unstarted, in the workspace
// the dispatch began in (ctx:new_instance). The host resumes the coroutine
// with the new instance, or an error message ctx:new_instance raises.
type CreateInstanceIntent struct {
	Title, Program, Path, Prompt, Branch string
}

// ResumeValue is what the call that yielded returns when its coroutine is
// resumed: nothing (the zero value), an error message (Err, which the
// yielding method raises), or an instance: ctx:new_instance's result, or
// the view a lifecycle call's instance takes (Engine.luaValue).
type ResumeValue struct {
	Err      string
	Instance *core.InstanceView
}

func (QuitIntent) intent()               {}
func (PushSelectedIntent) intent()       {}
func (KillSelectedIntent) intent()       {}
func (StashIntent) intent()              {}
func (ResumeIntent) intent()             {}
func (RestartWithOptionsIntent) intent() {}
func (OpenReviewIntent) intent()         {}
func (NewInstanceIntent) intent()        {}
func (ShowHelpIntent) intent()           {}
func (WorkspacePickerIntent) intent()    {}
func (SettingsIntent) intent()           {}
func (AnswerFlowCardIntent) intent()     {}
func (InlineAttachIntent) intent()       {}
func (FullscreenAttachIntent) intent()   {}
func (QuickInputIntent) intent()         {}
func (ToggleFileExplorerIntent) intent() {}
func (MergeSessionsIntent) intent()      {}
func (NewFromIssueIntent) intent()       {}
func (InstanceOpIntent) intent()         {}
func (CreateInstanceIntent) intent()     {}
