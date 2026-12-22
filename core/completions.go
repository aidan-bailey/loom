package core

import (
	"fmt"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
)

// Async lifecycle completions (start, recover, resume) run for seconds with
// the TUI live: by the time their result arrives the user may have
// switched workspace, or closed the tab of the one the instance belongs to.
// Their handlers therefore act on the workspace that owns the instance —
// stamped into the result at dispatch — and on the instance by identity,
// never on a client's focused workspace, list or selection. (Kill, pause
// and transition failures carry the instance and act by identity; the
// TUI's pane clients of a killed, paused or reverted instance are closed by
// the prune that follows each of them, ClientsStale.) The model drops a
// workspace (Unregister, a registry reread) only while no lifecycle job
// owns one of its sessions (busy), so the owner is still served when the
// completion arrives, and every client attaches the instance's pane
// client (the TUI's replacePane, on SessionLaunched, Started or
// Recovered) whichever workspace it shows.
//
// Nor do they move the focused workspace's selection while another flow is
// on screen: a creation flow, an inline attach or a prompt acts on the
// selection, so moving it would retarget the flow. The model has no focus,
// so that rule is the TUI's job (app.applyStarted, app.applyRecovered).

// StartResult is a start job's result (startInst): the instance, Start's
// error, and the workspace that owned it at dispatch.
type StartResult struct {
	Instance *session.Instance
	Owner    *Workspace
	Err      error
	// Notice, set only on a start that succeeded, is what it found that the
	// user must see: a base branch that has diverged from origin's.
	Notice error
}

// ResumeResult is a resume that succeeded (resumeIfLoadingInst).
// Notice, when set, is what it found that the user must see: a stash it
// forgot or could not drop (session.Notice). Relaunched says it launched
// the agent anew (session.Instance.Launches moved) rather than reattach to
// its live session, so the launch is watched for a trust prompt. A failed
// resume is an OpFailed.
type ResumeResult struct {
	Instance   *session.Instance
	Owner      *Workspace
	Notice     error
	Relaunched bool
}

// RecoverResult is a recover job's result (Recover). Placeholder is the
// Recoverable row it adopts, OldTitle its title; Recovered is the adopted
// instance, or Err why adoption failed.
type RecoverResult struct {
	Placeholder *session.Instance
	Owner       *Workspace
	OldTitle    string
	Recovered   *session.Instance
	Err         error
}

// KillResult is a finished kill (Kill): the tmux session is gone, and so
// are the worktree and the branch unless Notice says they were left. Notice
// is what the user must see of it: the refs their work was kept under, a
// worktree or a branch whose work could not be, a stash entry that could not
// be dropped.
type KillResult struct {
	Instance *session.Instance
	Title    string
	Notice   error
	// Left says that the worktree stays, for the next load to offer again.
	Left bool
	// Trash is where the kill moved the worktree for deliverKill to have
	// deleted in the background (git.RemoveTrash); "" when git removed it.
	Trash string
}

// PauseResult is a finished pause (Pause). Notice is what the pause could
// not finish but the user must see (a final save that failed).
type PauseResult struct {
	Title  string
	Notice error
}

// OpFailed is a kill, discard, pause or resume that failed: the instance
// goes back to Previous so the user can retry.
type OpFailed struct {
	Instance *session.Instance
	Title    string
	Op       string
	Previous session.Status
	Err      error
}

// MergeResult is a merge job's result (Merge).
type MergeResult struct {
	Err error
}

// resumeSkipped is a resume whose job found the instance no longer
// Loading when it ran (resumeIfLoadingInst): something moved it after the
// caller's transition, and that move owns it now, so nothing is reverted.
// It is only logged, as the skip always was (no notice), and its Reply
// carries err, so a requester never reads a skip as a success.
type resumeSkipped struct{ err error }

// promptFailed is a prompt send that failed (SendPrompt).
type promptFailed struct{ err error }

// promptSent is a started instance's initial prompt, sent or (logged)
// failed (sendInitialPrompt). owner is the start's owner, as deliverStart
// resolved it. unsent, when set, is the prompt, not sent because a trust
// prompt stayed open.
type promptSent struct {
	inst   *session.Instance
	owner  *Workspace
	unsent string
}

// owningWorkspace resolves the workspace an async completion belongs to:
// the workspace stamped at dispatch, or — for an unstamped result — the
// loaded workspace that holds inst. nil when neither is known.
func (m *Model) owningWorkspace(stamped *Workspace, inst *session.Instance) *Workspace {
	if stamped != nil {
		return stamped
	}
	return m.holding(inst)
}

// removeEverywhere removes inst (by identity) from every loaded
// workspace. Async op completions land on whatever workspace the TUI
// focuses at delivery time, which may not be the workspace that owns the
// instance — instance lists are in-memory until restart, so a missed
// removal would orphan the row (e.g. stuck in Deleting) with its backing
// resources already gone.
func (m *Model) removeEverywhere(inst *session.Instance) {
	if inst == nil {
		return
	}
	for _, ws := range m.Loaded() {
		ws.remove(inst)
	}
}

// deliverStart applies an async start's result to the workspace that owns
// the instance (see the note at the top of this file). The owner is
// served: a workspace with a session Loading is never unloaded (busy).
//
//   - Failure: the instance is removed from its owner by identity, the
//     owner saved, and the instance killed (worktree, tmux) off the
//     model's goroutine.
//   - Success: the launch is watched for a trust prompt (watchLaunch), the
//     owner is saved and the pending prompt (N flow) sent: through the loom
//     mod when the launch can have one (enqueue), else pasted by a job.
//     Started tells the TUI, which attaches the instance's client and moves
//     its selection only when that can't retarget a flow. With a prompt,
//     Started waits for the send: the mod's queued report (modQueued), or
//     the paste (deliverPromptSent) when the launch has no mod. The TUI's
//     inline attach forwards keys to the agent, and a key typed before the
//     prompt's paste and Enter would join the prompt.
func (m *Model) deliverStart(r StartResult) {
	inst := r.Instance
	owner := m.owningWorkspace(r.Owner, inst)

	if r.Err != nil {
		// The save's error first: the start's is the one the error bar
		// keeps, as when both were set in this order before.
		if owner != nil {
			owner.remove(inst)
			if err := m.saveWS(owner); err != nil {
				m.notifyErr(err)
			}
		}
		m.notifyErr(r.Err)
		m.emit(InstancesChanged{})
		// Reserve the MCP config path until the removal job reports: a
		// same-name create in the gap would write the file the job deletes.
		if inst.ConfigDir != "" {
			if m.mcpHeld == nil {
				m.mcpHeld = make(map[string]int)
			}
			m.mcpHeld[session.MCPConfigPath(inst.ConfigDir, inst.Title)]++
		}
		m.spawn(killUnstarted(inst))
		return
	}

	m.watchLaunch(inst)
	m.notifyErr(r.Notice)
	if owner != nil {
		if err := m.saveWS(owner); err != nil {
			m.notifyErr(err)
			return
		}
	}
	if prompt := inst.Prompt(); prompt != "" {
		inst.SetPrompt("")
		if _, possible := modLaunch(inst); possible {
			// Through the mod: Started follows its queued report
			// (modQueued), or the paste once the launch turns absent.
			m.enqueue(inst, &modMessage{text: prompt, asUser: true, origin: OriginFirstPrompt, cause: m.cause, owner: owner})
			return
		}
		m.spawn(m.sendInitialPrompt(inst, owner, prompt))
		return
	}
	ownerID, label := m.ownerFields(owner)
	m.emit(Started{ID: m.idOf(inst), Title: inst.Title, Owner: ownerID, OwnerLabel: label})
}

// deliverPromptSent finishes a start whose initial prompt was sent first
// (deliverStart): only now does the TUI hear of it (Started). A prompt not
// sent rides on Started (PromptNotSent) for the clients to tell: no failure
// of the start, since the session runs.
func (m *Model) deliverPromptSent(r promptSent) {
	ownerID, label := m.ownerFields(r.owner)
	m.emit(Started{ID: m.idOf(r.inst), Title: r.inst.Title, Owner: ownerID, OwnerLabel: label, PromptNotSent: r.unsent})
}

// deliverResume finishes a resume: an instance a served workspace still
// holds (a kill may have removed it meanwhile) gets a fresh pane client
// (SessionLaunched), and a relaunch is watched for a trust prompt
// (watchLaunch).
func (m *Model) deliverResume(r ResumeResult) {
	m.notifyErr(r.Notice)
	if inst := r.Instance; inst != nil && m.holding(inst) != nil {
		if r.Relaunched {
			m.watchLaunch(inst)
		}
		m.emit(SessionLaunched{ID: m.idOf(inst)})
	}
	m.emit(InstancesChanged{Relayout: true})
}

// deliverRecover puts the adopted instance in its placeholder's row in
// the workspace that owns it, by identity, so the order and the
// selection's row are unchanged, and saves. A failure reverts the
// placeholder to Recoverable so the user can retry r.
func (m *Model) deliverRecover(r RecoverResult) {
	owner := m.owningWorkspace(r.Owner, r.Placeholder)
	if r.Err != nil {
		// Put the row back into Recoverable so the user can retry r
		// (Recover flipped it to Loading for the spinner).
		if r.Placeholder != nil {
			if terr := r.Placeholder.TransitionTo(session.Recoverable); terr != nil {
				log.For("core").Warn("recover.revert_failed", "title", r.OldTitle, "err", terr)
			}
		}
		m.notifyErr(fmt.Errorf("recover %s: %w", r.OldTitle, r.Err))
		return
	}
	if owner != nil {
		if !owner.replace(r.Placeholder, r.Recovered) {
			owner.add(r.Recovered)
		}
		if err := m.saveWS(owner); err != nil {
			log.For("core").Error("recover.save_failed", "title", r.Recovered.Title, "err", err)
		}
	}
	ownerID, label := m.ownerFields(owner)
	m.emit(Recovered{ID: m.idOf(r.Recovered), Title: r.Recovered.Title, Owner: ownerID,
		Paused: r.Recovered.GetStatus() == session.Paused, OwnerLabel: label})
}

// deliverKill removes a killed instance from every loaded workspace, by
// identity: the kill ran for seconds, and the workspace the TUI showed may
// have been switched or closed meanwhile, so a missed removal would leave
// the row stuck in Deleting with its resources already gone. The terminal
// pane's shell was already ended inside the kill's job (Instance.Kill closes
// it by name), and the TUI's prune after ClientsStale releases its client.
func (m *Model) deliverKill(r KillResult) {
	// A left tree's transcripts are priced again once it is recovered, or
	// settled when it goes: settled here as well, its spend would count twice.
	ended := !r.Left && m.endCosts(r.Instance)
	m.removeEverywhere(r.Instance)
	if ended {
		// After the removal, so the pass prices the survivors alone.
		m.maybeSessionCosts()
	}
	m.notifyErr(r.Notice)
	if r.Trash != "" {
		m.spawnBackground(removeTrash(r.Trash))
	}
	m.emit(InstancesChanged{})
	m.emit(ClientsStale{})
}

// deliverPause finishes a pause; Pause already killed the session and saved,
// or reported the save it could not make (Notice).
func (m *Model) deliverPause(r PauseResult) {
	m.notifyErr(r.Notice)
	m.emit(InstancesChanged{})
	m.emit(ClientsStale{})
}

// deliverOpFailed reverts the instance of a failed kill, discard, pause or
// resume to its previous status. That status came from the same instance,
// so the reverse transition should always be allowed; if the state machine
// rejects it, log and leave the status as it is rather than mask a real
// bug. The result carries the instance itself, never a title: the
// workspace the TUI shows may have changed since the operation started.
func (m *Model) deliverOpFailed(r OpFailed) {
	if r.Instance != nil {
		if terr := r.Instance.TransitionTo(r.Previous); terr != nil {
			log.For("core").Warn("revert_transition_failed", "err", terr)
		}
		// A reverted kill or pause is active again: the TUI gives it back
		// a client, which a tick may have pruned while it was Deleting or
		// Loading. A no-op unless it is active (a reverted discard is
		// Recoverable, a reverted resume Paused).
		m.emit(Reactivated{ID: m.idOf(r.Instance)})
		// Saves made while the op ran wrote its transient status, and a
		// kill's left the Deleting record out of state.json altogether
		// (Persistable): put the reverted record back on disk now, or a
		// daemon stopped before the next save loses it. A workspace with no
		// storage (a bare test fixture's) has nothing to save.
		if ws := m.holding(r.Instance); ws != nil && ws.storage != nil {
			if err := m.saveWS(ws); err != nil {
				m.notifyErr(err)
			}
		}
	}
	log.For("core").Error("op_failed", "op", r.Op, "title", r.Title, "err", r.Err)
	m.notifyErr(r.Err)
	m.emit(InstancesChanged{})
	m.emit(ClientsStale{})
}
