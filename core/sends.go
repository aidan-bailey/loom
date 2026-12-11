package core

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
)

// A session's undelivered list (InstanceView.Undelivered) holds the web and
// CLI messages its Claude has not read yet: those in its link's outbox (held
// or waiting for the mod), those the mod reported queued but not yet started
// (modLink.unstarted), and those that failed, kept for failedKeep so a client
// can tell a lost message from a delivered one. A message leaves it when its
// turn starts or completes, when it is cancelled, or, failed, after
// failedKeep.
const (
	// failedKeep is how long a failed message stays listed.
	failedKeep = 10 * time.Minute
	// lostAfter is how long after a turn ends a message that turn should have
	// carried may still report started (settleSends).
	lostAfter = 5 * time.Second
	// sendLostWhy is why a queued message no turn carried failed.
	sendLostWhy = "loom lost track of it"
)

// UndeliveredView is one message a session's Claude has not read yet
// (InstanceView.Undelivered). Text is as the sender wrote it, before a CLI
// message's "From" line; Queued is when Send took it. Held says it waits for
// the main turn to end and can still be cancelled (CancelMessage). Failed,
// when set, is why it will never be delivered.
type UndeliveredView struct {
	ID     string
	Text   string
	Mode   SendMode
	Queued time.Time
	Held   bool
	Failed string
}

// failedSend is a listed message that failed, and when, kept by the model
// for failedKeep under its instance's ID, so it outlives the link.
type failedSend struct {
	view UndeliveredView
	at   time.Time
}

// undeliveredView is msg as the list shows it.
func (msg *modMessage) undeliveredView(held bool) UndeliveredView {
	mode := msg.mode
	if mode == "" {
		mode = SendWhenFinished
	}
	return UndeliveredView{ID: msg.id, Text: msg.display, Mode: mode, Queued: msg.queued, Held: held}
}

// undeliveredOf is inst's undelivered list, oldest first by Queued; nil for
// none. id is inst's ID.
func (m *Model) undeliveredOf(inst *session.Instance, id InstanceID) []UndeliveredView {
	var out []UndeliveredView
	if l := m.mods[inst]; l != nil {
		for _, msg := range l.outbox {
			if msg.listed {
				out = append(out, msg.undeliveredView(l.held(msg)))
			}
		}
		for _, msg := range l.unstarted {
			out = append(out, msg.undeliveredView(false))
		}
	}
	for _, f := range m.failedSends[id] {
		out = append(out, f.view)
	}
	slices.SortStableFunc(out, func(a, b UndeliveredView) int { return a.Queued.Compare(b.Queued) })
	return out
}

// sendFailed settles msg, which will never be delivered: a listed message is
// kept as failed (keepFailed), and its sender hears err, by a Notice on its
// request when it already had its Reply (a held message, or one the mod
// queued), else by a refusal. err reads "send to <title>: <why>", and the
// list shows the why.
func (m *Model) sendFailed(inst *session.Instance, msg *modMessage, err error) {
	m.keepFailed(inst, msg, strings.TrimPrefix(err.Error(), "send to "+inst.Title+": "))
	if !msg.replied {
		m.refuse(msg.req, m.idOf(inst), err)
		return
	}
	if msg.req != 0 {
		m.causedBy(0, func() { m.emit(Notice{Req: msg.req, Err: err}) })
	}
}

// keepFailed lists msg, if listed, as failed for why, until failedKeep has
// passed.
func (m *Model) keepFailed(inst *session.Instance, msg *modMessage, why string) {
	if !msg.listed {
		return
	}
	v := msg.undeliveredView(false)
	v.Failed = why
	if m.failedSends == nil {
		m.failedSends = map[InstanceID][]failedSend{}
	}
	id := m.idOf(inst)
	m.failedSends[id] = append(m.failedSends[id], failedSend{view: v, at: time.Now()})
	m.sendsMoved = true
}

// failUnstarted fails every message l's mod queued that has not started, as
// l's launch ends or its mod goes (why): Claude may have it in its queue, so
// it is never pasted, and a sender waiting for its turn hears once, here
// rather than from endTurns.
func (m *Model) failUnstarted(inst *session.Instance, l *modLink, why string) {
	unstarted := l.unstarted
	l.unstarted = nil
	for _, msg := range unstarted {
		delete(l.turning, msg.id)
		m.sendFailed(inst, msg, fmt.Errorf("send to %s: %s before its turn ended", inst.Title, why))
	}
}

// dropUnstarted takes the message id off l's queued-not-started list and
// returns it; nil when it is not there.
func (m *Model) dropUnstarted(l *modLink, id string) *modMessage {
	for i, msg := range l.unstarted {
		if msg.id == id {
			l.unstarted = slices.Delete(l.unstarted, i, i+1)
			m.sendsMoved = true
			return msg
		}
	}
	return nil
}

// settleSends, on the hook timer (modTick), fails as lost each queued
// message that a turn which started after it was queued completed without
// carrying, once lostAfter has passed since that turn ended (Claude carries
// every queued prompt in its next turn, and the mod claims what it keeps by
// that turn's end, so a carried one has started by then), and drops failed
// entries older than failedKeep. Either wakes the clients past noWake.
func (m *Model) settleSends(now time.Time) {
	for inst, l := range m.mods {
		if len(l.unstarted) == 0 || l.turnEnded.IsZero() || now.Sub(l.turnEnded) < lostAfter {
			continue
		}
		var lost []*modMessage
		l.unstarted = slices.DeleteFunc(l.unstarted, func(msg *modMessage) bool {
			if msg.queuedAt < l.startsAtEnd {
				lost = append(lost, msg)
				return true
			}
			return false
		})
		for _, msg := range lost {
			log.For("core").Info("mod.message_lost", "instance", inst.Title, "id", msg.id)
			delete(l.turning, msg.id)
			m.sendFailed(inst, msg, fmt.Errorf("send to %s: %s", inst.Title, sendLostWhy))
		}
	}
	for id, fs := range m.failedSends {
		kept := slices.DeleteFunc(fs, func(f failedSend) bool { return now.Sub(f.at) > failedKeep })
		switch {
		case len(kept) == len(fs):
			continue
		case len(kept) == 0:
			delete(m.failedSends, id)
		default:
			m.failedSends[id] = kept
		}
		m.sendsMoved = true
	}
	if m.sendsMoved {
		m.sendsMoved, m.noWake = false, false
	}
}

// CancelMessage takes the held message msg (InstanceView.Undelivered, Held)
// out of the session id's outbox before it reaches Claude: it leaves the list
// at once, and a sender waiting for its turn hears it was cancelled. Refused
// as send's precondition refuses, and for a message no longer held (a poll
// handed it to the mod, or the mod queued it), one that goes at once, one
// that failed, or an unknown one. The refusals name no `loom` command.
func (m *Model) CancelMessage(id InstanceID, msg string, req ReqID) {
	inst, _, ok := m.admit(opCancelMsg, id, req)
	if !ok {
		return
	}
	refuse := func(why string) {
		m.refuse(req, id, fmt.Errorf("%s %s: %s", opCancelMsg, inst.Title, why))
	}
	if l := m.mods[inst]; l != nil {
		for _, out := range l.outbox {
			if out.id != msg {
				continue
			}
			switch {
			case out.offered:
				refuse("the message was already handed to Claude")
			case !l.held(out):
				refuse("only a message waiting for the turn to end can be cancelled")
			default:
				l.take(msg)
				m.sendsMoved = true
				log.For("core").Info("mod.message_cancelled", "instance", inst.Title, "id", msg)
				if out.wait && out.req != 0 {
					m.causedBy(0, func() {
						m.emit(Notice{Req: out.req, Err: fmt.Errorf("send to %s: the message was cancelled before it was delivered", inst.Title)})
					})
				}
				m.reply(req, Reply{ID: id})
			}
			return
		}
		if slices.ContainsFunc(l.unstarted, func(u *modMessage) bool { return u.id == msg }) {
			refuse("the message was already handed to Claude")
			return
		}
	}
	if slices.ContainsFunc(m.failedSends[id], func(f failedSend) bool { return f.view.ID == msg }) {
		refuse("the message already failed")
		return
	}
	refuse(fmt.Sprintf("no message %s waits to be delivered", msg))
}
