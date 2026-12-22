package core

import (
	"errors"
	"fmt"
	"time"

	cmd2 "github.com/aidan-bailey/loom/cmd"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
)

// startOwner is the workspace an instance about to start or resume
// belongs to, for stamping its result: the loaded workspace holding it,
// or fallback (the workspace the TUI shows) if none does. Resolved by
// identity, not assumed to be the focused workspace — deferred script
// actions can change focus while a creation flow is open.
func (m *Model) startOwner(inst *session.Instance, fallback *Workspace) *Workspace {
	if ws := m.holding(inst); ws != nil {
		return ws
	}
	return fallback
}

// startInst returns the job launching inst (Instance.Start(true)), reporting a
// StartResult stamped with its owner: the loaded workspace holding it,
// else fallback (the workspace the TUI shows). The owner is resolved now,
// by identity, not when the start lands, because a script's deferred
// action can change focus while a creation flow is open.
func (m *Model) startInst(inst *session.Instance, fallback *Workspace) Job {
	owner := m.startOwner(inst, fallback)
	return func() any {
		// A job, not the loop: the launch may wait for its memory load. A
		// start that launches nothing must not leave the wait for the
		// instance's next launch, which may run on the loop.
		inst.SetMemoryLoadWait(memsync.LaunchWait)
		defer inst.SetMemoryLoadWait(0)
		return startOutcome(inst, owner, inst.Start(true))
	}
}

// startOutcome turns Start's error into its result. A Notice alone means the
// session started with something to report, which deliverStart shows;
// anything else failed.
func startOutcome(inst *session.Instance, owner *Workspace, err error) StartResult {
	if n, ok := session.OnlyNotice(err); ok {
		return StartResult{Instance: inst, Owner: owner, Notice: n}
	}
	return StartResult{Instance: inst, Owner: owner, Err: err}
}

// killInst returns the (synchronous pre-step, job) pair Kill runs.
// preAction flips the instance to Deleting; killAction handles I/O off the
// model's goroutine and returns a KillResult, or an OpFailed. ws is the
// workspace holding the instance, whose storage holds the record. The
// instance's Kill ends its terminal pane's shell too (by name), so the TUI
// takes no step of its own.
func (m *Model) killInst(ws *Workspace, selected *session.Instance) (pre func(), job Job) {
	previousStatus := selected.GetStatus()
	title := selected.Title
	createdAt := selected.CreatedAt
	// The owning workspace's storage, captured here on the model's
	// goroutine: killAction runs for seconds in a job, and reading the
	// TUI's focused workspace there would race a focus change and, after a
	// workspace switch, reach another workspace's storage.
	storage := ws.storage

	preAction := func() {
		if err := selected.TransitionTo(session.Deleting); err != nil {
			log.For("core").Warn("kill.preaction_transition_failed", "err", err)
		}
	}

	killAction := func() any {
		// Never started (a script's ctx:new_instance creates a session
		// unstarted): no tmux session, worktree or branch is its own, and it
		// was never saved (Persistable). A Recoverable placeholder is
		// started, so its discard takes the path below and removes its
		// worktree.
		if !selected.Started() {
			if err := storage.DeleteInstance(title, createdAt); err != nil && !errors.Is(err, session.ErrInstanceNotFound) {
				log.For("core").Error("kill.storage_delete_failed", "title", title, "err", err)
			}
			// Kill is never called here, so a create's MCP config file would
			// stay until the next load's sweep. The instance is still on the
			// list until KillResult is delivered: no path reservation needed.
			selected.RemoveUnstartedMCPConfig()
			selected.RemoveUnstartedInstructions()
			return KillResult{Instance: selected, Title: title}
		}
		worktree, err := selected.GetGitWorktree()
		if err != nil {
			return OpFailed{Instance: selected, Title: title, Op: "delete", Previous: previousStatus, Err: err}
		}
		if worktree == nil {
			// A started workspace terminal has none (it runs in the
			// repository itself). A job must never panic: it would take
			// the TUI down from its Cmd goroutine.
			return OpFailed{Instance: selected, Title: title, Op: "delete", Previous: previousStatus, Err: fmt.Errorf("instance %s has no worktree", title)}
		}

		// A repository that is gone has no branch checked out, and asking
		// git would fail on every D (Cleanup leaves the tree and says so).
		checkedOut := false
		if !worktree.RepoGone() {
			checkedOut, err = worktree.IsBranchCheckedOut()
			if err != nil {
				return OpFailed{Instance: selected, Title: title, Op: "delete", Previous: previousStatus, Err: err}
			}
		}

		if checkedOut {
			return OpFailed{
				Instance: selected,
				Title:    title,
				Op:       "delete",
				Previous: previousStatus,
				Err:      fmt.Errorf("instance %s is currently checked out", selected.Title),
			}
		}

		// A notice is what the user must see of the kill: where it kept their
		// work, or what it left (a worktree, a stash entry). It reaches them
		// whatever else happened, and alone it means the kill succeeded.
		var notice error
		if err := selected.Kill(); err != nil {
			if n, ok := session.NoticeIn(err); ok {
				notice = n
			}
			if _, only := session.OnlyNotice(err); !only {
				// The kill was refused or did not finish, and Instance.Kill
				// put the instance back for a retry: whatever it could not
				// remove (an agent tmux could not confirm gone, a worktree
				// whose remove failed, a branch) is still there, or nothing
				// was touched at all (a lock loom respects, a session tmux
				// could not place). The row must not vanish and the record
				// must not be deleted: the next load would auto-clean a
				// clean leftover tree, offer a dirty one for recovery
				// without its launch options, and the orphan sweep may kill
				// a still-running agent. Keep the row, revert it, and show
				// the error (notices included) so the user can retry D.
				if previousStatus == session.Recoverable {
					// A discarded orphan: its worktree would reappear as
					// Recoverable at the next load.
					return OpFailed{
						Instance: selected,
						Title:    title,
						Op:       "discard",
						Previous: previousStatus,
						Err:      fmt.Errorf("discard %s: %w", title, err),
					}
				}
				return OpFailed{
					Instance: selected,
					Title:    title,
					Op:       "delete",
					Previous: previousStatus,
					Err:      err,
				}
			}
		}

		// Past this point tmux + worktree + branch are gone, or left as the
		// notice says, for the next load to offer again. Reverting
		// status on a storage error would leave a zombie in the list
		// (Ready/Running with no backing resources); return KillResult
		// regardless so the TUI matches reality.
		// ErrInstanceNotFound just means storage already agreed, so it's a
		// debug-level note rather than an error.
		if err := storage.DeleteInstance(title, createdAt); err != nil {
			if errors.Is(err, session.ErrInstanceNotFound) {
				log.For("core").Debug("kill.storage_already_absent", "title", title)
			} else {
				log.For("core").Error("kill.storage_delete_failed", "title", title, "err", err)
			}
		}

		var tree *session.LeftTreeError
		return KillResult{Instance: selected, Title: title, Notice: notice, Left: errors.As(notice, &tree), Trash: worktree.Trashed()}
	}

	return preAction, killAction
}

// removeTrash returns the job deleting path, a worktree a kill moved into
// the trash rather than waited on deleting (git.Cleanup); it takes as long
// as the tree is large, which no request waits for. A failure is logged,
// and the next load's purge (purgeWorktreeTrash) tries again.
func removeTrash(path string) Job {
	return func() any {
		if err := git.RemoveTrash(path); err != nil {
			log.For("core").Warn("worktree_trash.remove_failed", "path", path, "err", err)
		}
		return nil
	}
}

// purgeWorktreeTrash returns the job removing what cfgDir's worktree trash
// still holds: trees whose background delete a stop or crash cut short.
func purgeWorktreeTrash(cfgDir string) Job {
	return func() any {
		if n := git.PurgeWorktreeTrash(cfgDir); n > 0 {
			log.For("core").Info("worktree_trash.purged", "config_dir", cfgDir, "removed", n)
		}
		return nil
	}
}

// saveOwn returns a save of inst's record alone, in ws's storage, for
// Pause and Resume to run in their job. The job runs for seconds and must
// not read the instance list, and a save of the list as it stood at the
// request dropped every session created or recovered meanwhile; writing one
// record (Storage.SaveInstance) leaves the others on disk as they are. A
// status Persistable filters out is not saved.
func (m *Model) saveOwn(ws *Workspace, inst *session.Instance) func() error {
	storage := ws.storage
	return func() error {
		if len(Persistable([]*session.Instance{inst})) == 0 {
			return nil
		}
		return storage.SaveInstance(inst)
	}
}

// pauseInst returns the job pausing selected (Instance.Pause: save a
// checkpoint, kill the session and its terminal pane's shell, archive
// Claude's temp dir, save its own record through saveOwn), reporting a
// PauseResult, or an OpFailed reverting to the status selected has now; the
// caller moves it to Loading. ws is the workspace holding it.
func (m *Model) pauseInst(ws *Workspace, selected *session.Instance) Job {
	previousStatus := selected.GetStatus()
	pauseTitle := selected.Title
	saveFunc := m.saveOwn(ws, selected)
	return func() any {
		if err := selected.Pause(saveFunc); err != nil {
			// A Notice alone: the agent is stopped and the pause done.
			if n, only := session.OnlyNotice(err); only {
				return PauseResult{Title: pauseTitle, Notice: n}
			}
			return OpFailed{Instance: selected, Title: pauseTitle, Op: "pause", Previous: previousStatus, Err: err}
		}
		return PauseResult{Title: pauseTitle}
	}
}

// resumeIfLoadingInst returns the job of a resume whose Loading transition the
// caller makes itself (the restart-with-options flow's confirmation). The
// save and the owner are taken now; the job resumes only if inst is
// Loading when it runs (the caller's transition may have failed, e.g. a
// concurrent reconcile flip landed the instance somewhere that transition
// can't legally proceed from; the caller's confirmation step can't
// otherwise tell the job to skip), and reports a resumeSkipped otherwise.
// A resume that launched the agent anew (inst.Launches moved) says so
// (ResumeResult.Relaunched).
func (m *Model) resumeIfLoadingInst(ws *Workspace, inst *session.Instance) Job {
	saveFunc := m.saveOwn(ws, inst)
	title := inst.Title
	owner := m.startOwner(inst, ws)
	return func() any {
		if st := inst.GetStatus(); st != session.Loading {
			return resumeSkipped{err: fmt.Errorf("resume skipped: %s is no longer loading (%s)", title, st)}
		}
		launches := inst.Launches()
		// A job, not the loop; a resume that reattaches or refuses launches
		// nothing and must not leave the wait behind.
		inst.SetMemoryLoadWait(memsync.LaunchWait)
		defer inst.SetMemoryLoadWait(0)
		out := resumeOutcome(inst, title, owner, inst.Resume(saveFunc))
		if r, ok := out.(ResumeResult); ok {
			r.Relaunched = inst.Launches() != launches
			out = r
		}
		return out
	}
}

// resumeOutcome turns Resume's error into its result. A Notice alone
// means the resume succeeded with something to report, which
// deliverResume shows; anything else failed.
func resumeOutcome(inst *session.Instance, title string, owner *Workspace, err error) any {
	if n, ok := session.OnlyNotice(err); ok {
		return ResumeResult{Instance: inst, Owner: owner, Notice: n}
	}
	if err != nil {
		return OpFailed{Instance: inst, Title: title, Op: "resume", Previous: session.Paused, Err: err}
	}
	return ResumeResult{Instance: inst, Owner: owner}
}

// recoverInst moves the Recoverable placeholder inst to Loading, for the
// spinner, and returns the job adopting its orphan: it serializes the
// placeholder, flips the record to Running and runs
// session.ReconcileAndRestore (adopting the worktree, spawning tmux),
// reporting a RecoverResult owned by ws, the workspace showing inst. The
// caller must have checked that inst is Recoverable (the TUI's
// runResumeOrRecover; the Recover request's precondition): TransitionTo
// guards nothing here, since every status may move to Loading. nil when
// the transition is refused all the same.
func (m *Model) recoverInst(ws *Workspace, inst *session.Instance) Job {
	cfgDir := ""
	if ws.ctx != nil {
		cfgDir = ws.ctx.ConfigDir
	}
	data := inst.ToInstanceData()
	data.Status = session.Running
	oldTitle := inst.Title
	cmdExec := cmd2.MakeExecutor()

	// Show the spinner while ReconcileAndRestore does its blocking
	// tmux/worktree probing — same shape as Resume. deliverRecover
	// reverts to Recoverable on failure.
	if err := inst.TransitionTo(session.Loading); err != nil {
		log.For("core").Warn("recover.skipped", "err", err)
		return nil
	}
	return func() any {
		recovered, err := session.ReconcileAndRestore(data, cfgDir, cmdExec)
		return RecoverResult{Placeholder: inst, Owner: ws, OldTitle: oldTitle, Recovered: recovered, Err: err}
	}
}

// mergeInst returns the job performing the actual git merge of source's
// branch into target once the user commits a selection in the merge
// picker. Mirrors push: its MergeResult carries no error on success
// (silent, matching push's convention of treating "no error" as
// sufficient feedback) or the wrapped git error, which Deliver surfaces
// as a notice.
func (m *Model) mergeInst(target, source *session.Instance) Job {
	return func() any {
		worktree, err := target.GetGitWorktree()
		if err != nil {
			return MergeResult{Err: fmt.Errorf("merge: %w", err)}
		}
		if worktree == nil {
			// A started workspace terminal has none; a job must never
			// panic.
			return MergeResult{Err: fmt.Errorf("merge: %s has no worktree", target.Title)}
		}
		if err := worktree.Merge(source.GetBranch()); err != nil {
			return MergeResult{Err: err}
		}
		return MergeResult{}
	}
}

// mcpReleased is killUnstarted's result: the instance's MCP config path is
// no longer reserved (Model.mcpHeld).
type mcpReleased struct{ path string }

// killUnstarted returns the job running the blocking Kill of an instance
// already removed from every list (an aborted creation flow, a failed
// start); a failure is only logged. Kill does nothing for an instance that
// never started, so the job then removes its MCP config file itself, as a
// failed start's file would otherwise stay until the next load. A started
// instance is skipped, read before Kill: a successful Kill clears started,
// and the file it kept (a session started elsewhere holds the name) is not
// this call's to delete. The result releases the path's reservation.
func killUnstarted(inst *session.Instance) Job {
	if inst == nil {
		return nil
	}
	return func() any {
		started := inst.Started()
		if err := inst.Kill(); err != nil {
			log.For("core").Error("background_instance_kill_failed", "err", err)
		}
		if !started {
			inst.RemoveUnstartedMCPConfig()
			inst.RemoveUnstartedInstructions()
		}
		if inst.ConfigDir == "" {
			return nil
		}
		return mcpReleased{path: session.MCPConfigPath(inst.ConfigDir, inst.Title)}
	}
}

// sendPromptInst returns the job typing prompt into inst's agent pane and
// pressing Enter (Pane().SendPrompt: load-buffer, paste-buffer, a 100ms
// pause, Enter: three tmux subprocesses that must not block the TUI). A
// failure comes back as a notice naming the session: it arrives after the
// overlay or bar that took the text has closed, so the user must resend.
// For text the user sends to a running session: the prompt overlay, the
// quick input bar, a workbench review, a script's message with no mod. A
// trust prompt open on the pane (AgentPane.TrustPromptOpen) refuses it at
// once, pasting nothing: the Enter would confirm whatever the prompt
// selects, "No, exit" included, and someone waits on the answer. A capture
// that fails doesn't block the paste.
func (m *Model) sendPromptInst(inst *session.Instance, prompt string) Job {
	title := inst.Title
	return func() any {
		open, err := inst.Pane().TrustPromptOpen()
		if err != nil {
			log.For("core").Warn("send_prompt.trust_check_failed", "instance", title, "err", err)
		}
		if open {
			return promptFailed{err: fmt.Errorf("prompt not sent to %s: its trust prompt is open: answer it in the pane first", title)}
		}
		if err := inst.Pane().SendPrompt(prompt); err != nil {
			return promptFailed{err: fmt.Errorf("prompt not sent to %s: %w", title, err)}
		}
		return nil
	}
}

// firstPromptPollEvery is how often a start's first prompt looks again at
// a trust prompt open on its pane, and firstPromptWaitFor how long it waits
// for the person to answer it (sendInitialPrompt). The launch watch answers
// what it can within seconds of the launch, so a prompt still open is one it
// left to the person, who may be away from the pane. Vars so tests can
// shorten them; a job reads them when it is built.
var (
	firstPromptPollEvery = 500 * time.Millisecond
	firstPromptWaitFor   = 2 * time.Minute
)

// sendInitialPrompt is the send of a start's first prompt when its launch
// has no mod, or the mod's fallback (deliverStart, withoutMod). It never
// pastes into an open trust prompt (AgentPane.TrustPromptOpen), whose Enter
// would confirm whatever it selects, "No, exit" included: it waits for the
// person to answer it, looking every firstPromptPollEvery for up to
// firstPromptWaitFor, and until the loop begins to stop (stopSignal), when
// it looks once more. Still open, the prompt is not sent, and promptSent
// carries its text (unsent) to Started (PromptNotSent), for the clients to
// tell.
// A capture that fails doesn't block the paste, and a failed paste is
// logged. Either way it reports promptSent, whose delivery tells the TUI
// the start finished (Started): only after the prompt, so no key the user
// types into the attached pane can land ahead of it.
func (m *Model) sendInitialPrompt(inst *session.Instance, owner *Workspace, prompt string) Job {
	title, every, within, stopping := inst.Title, firstPromptPollEvery, firstPromptWaitFor, m.stopSignal()
	return func() any {
		if !trustPromptCleared(inst.Pane(), title, every, within, stopping) {
			log.For("core").Warn("first_prompt.trust_prompt_open", "instance", title, "prompt", prompt)
			return promptSent{inst: inst, owner: owner, unsent: prompt}
		}
		if err := inst.Pane().SendPrompt(prompt); err != nil {
			log.For("core").Error("send_prompt_failed", "err", err)
		}
		return promptSent{inst: inst, owner: owner}
	}
}

// trustPromptCleared reports whether pane shows no trust prompt open,
// looking again every every while one is, for up to within, and once more
// when stopping closes. A capture that fails counts as cleared, logged: the
// check blocks no paste it can't see a reason to.
func trustPromptCleared(pane session.AgentPane, title string, every, within time.Duration, stopping <-chan struct{}) bool {
	deadline := time.Now().Add(within)
	for {
		open, err := pane.TrustPromptOpen()
		if err != nil {
			log.For("core").Warn("first_prompt.trust_check_failed", "instance", title, "err", err)
			return true
		}
		if !open {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-time.After(every):
		case <-stopping:
			deadline = time.Now()
		}
	}
}
