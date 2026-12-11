package core

import (
	"fmt"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
)

// Interrupt cuts the session id's running main turn through its loom mod, as
// Esc does in Claude: the mod aborts the turn it tracks ($.turn.abort). The
// interrupt queues behind any message already waiting for the mod, so a send
// followed by an interrupt delivers the message first. The Reply comes when
// the mod reports the outcome: Interrupted when a turn was cut, not when none
// ran (with a Notice first when a subagent still works), or a refusal when
// Claude would not cut it. It is refused at once for a session not started or
// Paused (opInterrupt's precondition), one busy (Loading), another program
// than Claude, a launch without a live mod or with a mod too old to
// interrupt, and a session asking something (interruptRefusal). An
// interrupt the mod can't take is refused, never pasted. Its refusals name
// no `loom` command, so they read the same for the CLI and the web.
func (m *Model) Interrupt(id InstanceID, req ReqID) {
	inst, _, ok := m.admit(opInterrupt, id, req)
	if !ok {
		return
	}
	why := ""
	switch {
	case inst.GetStatus() == session.Loading:
		why = "the session is busy (starting, resuming or pausing): interrupt again once it runs"
	case !session.IsClaudeProgram(inst.Program()):
		why = fmt.Sprintf("it runs %s, not Claude: only a Claude session's turn can be interrupted", programName(inst.Program()))
	default:
		l := m.linkFor(inst)
		switch {
		case l.live != modLive:
			why = interruptNoModReason(inst, l)
		case !l.canInterrupt:
			why = "its loom mod is older than this daemon and cannot interrupt a turn: pause and resume it to relaunch it with a loom mod that can"
		default:
			why = interruptRefusal(inst, l)
		}
	}
	if why != "" {
		m.refuse(req, id, fmt.Errorf("%s %s: %s", opInterrupt, inst.Title, why))
		return
	}
	m.enqueue(inst, &modMessage{interrupt: true, req: req})
}

// interruptRefusal is why inst, whose link is l, can't take an interrupt
// while it asks something: the mod holds an open ask (a subagent's
// included), or its status is Prompting (a dialog the mod does not hold,
// such as an unpaired permission). An abort would close Claude's dialog and
// leave loom's ask open. "" when neither holds. A nil l holds no ask.
func interruptRefusal(inst *session.Instance, l *modLink) string {
	if (l != nil && len(l.asks) > 0) || inst.GetStatus() == session.Prompting {
		return "it is asking something: answer that instead"
	}
	return ""
}

// interruptNoModReason says why inst's launch, whose link l is not live,
// has no loom mod to interrupt through, in noModReason's order: the daemon
// serves no mod, the session predates this daemon, the launch has no hooks,
// the mod has not said hello yet, or it never will. Its words name no `loom`
// command and no terminal, so the CLI and the web share them.
func interruptNoModReason(inst *session.Instance, l *modLink) string {
	launch, hooked := inst.HookLaunch()
	switch {
	case session.ModSocket() == "":
		return "this loom daemon serves no loom mod, so it cannot interrupt a turn"
	case inst.Launches() == 0:
		return "it was launched before this daemon started and its loom mod has not said hello: pause and resume it to relaunch it with the mod"
	case launch != "" && !hooked:
		return "it runs without loom's hooks, so it has no loom mod"
	case l.live == modPending:
		return "its loom mod has not said hello yet (the session is still starting): interrupt again once it runs"
	default:
		return "its Claude runs without the loom mod (an older Claude, or the mod did not load)"
	}
}

// interruptOf removes the interrupt id names and returns it: from turning,
// where its queued report put it, or else from the outbox, when that report
// was lost. nil, removing nothing, when id names no interrupt.
func (l *modLink) interruptOf(id string) *modMessage {
	if msg := l.turning[id]; msg != nil {
		if !msg.interrupt {
			return nil
		}
		delete(l.turning, id)
		return msg
	}
	for _, msg := range l.outbox {
		if msg.id == id {
			if !msg.interrupt {
				return nil
			}
			return l.take(id)
		}
	}
	return nil
}

// interruptOutcome settles the interrupt ev reports on, and reports whether
// ev was one's (false: modComplete or modFailed settles it). "aborted"
// records when the turn was cut and replies Interrupted; "idle" replies that
// none ran, after a Notice when a subagent still works (loom shows such a
// session Running, so the person learns why nothing changed; skipped for
// request 0, which no client waits on); a failure, or
// a reason this daemon does not know, is refused. Never pasted, never
// Answered.
func (m *Model) interruptOutcome(inst *session.Instance, l *modLink, ev ModEvent) bool {
	msg := l.interruptOf(ev.ID)
	if msg == nil {
		return false
	}
	id := m.idOf(inst)
	switch {
	case ev.Kind == "failed":
		m.refuseInterrupt(inst, msg, "Claude would not interrupt the turn: "+ev.Error)
	case ev.Reason == "aborted":
		l.interrupted = time.Now()
		log.For("core").Info("mod.interrupted", "instance", inst.Title, "turn", ev.TurnID)
		m.reply(msg.req, Reply{ID: id, Interrupted: true})
	case ev.Reason == "idle":
		if msg.req != 0 && subagentsWorking(inst) {
			m.causedBy(msg.req, func() {
				m.emit(Notice{Req: msg.req, Info: inst.Title + " had no turn running; its subagents are still working and will report when they finish"})
			})
		}
		m.reply(msg.req, Reply{ID: id})
	default:
		m.refuseInterrupt(inst, msg, fmt.Sprintf("the loom mod answered %q, which this daemon does not know", ev.Reason))
	}
	return true
}

// subagentsWorking reports whether any of inst's subagents is not idle.
func subagentsWorking(inst *session.Instance) bool {
	for _, a := range inst.Subagents() {
		if !a.Idle {
			return true
		}
	}
	return false
}

// refuseInterrupt answers the interrupt msg on inst with a refusal saying
// why: one a link that ends or is given up held, or one Claude would not
// carry out. It is never pasted or replayed.
func (m *Model) refuseInterrupt(inst *session.Instance, msg *modMessage, why string) {
	m.refuse(msg.req, m.idOf(inst), fmt.Errorf("%s %s: %s", opInterrupt, inst.Title, why))
}

// interruptedAt is when the mod last reported cutting inst's turn on its
// current launch, zero for none. A link made for an earlier launch, or one of
// a session not started or Paused, reads zero at once: modTick drops or
// replaces such a link only inside a hook tick that wakes no client, so the
// stale time would otherwise be published, and sent again after a resume. A
// model with no links (ViewForTest's) reads zero.
func (m *Model) interruptedAt(inst *session.Instance) time.Time {
	l := m.mods[inst]
	if l == nil || !inst.Started() || inst.Paused() {
		return time.Time{}
	}
	if launch, hooked := inst.HookLaunch(); !hooked || launch != l.launch {
		return time.Time{}
	}
	return l.interrupted
}
