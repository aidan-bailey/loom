package core

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
)

// modGrace is how long after a launch's SessionStart (or the daemon's start
// serving the mod, whichever is later: modsSince) its loom mod has to say
// hello before the launch counts as having none (modAbsent). It covers the
// worst reconnect after a daemon restart: a mod mid-way through its longest
// backoff (5 s) when the socket starts listening, then a hello that beats
// the hook scan adopting its launch and gets a 404, costing another 5 s
// backoff, then the scan and the hello's round trips.
const modGrace = 15 * time.Second

// modStartCap bounds how long a hooked launch that has reported no
// SessionStart counts as still starting, from its link's creation (or the
// daemon's boot, whichever is later): Claude may sit at a trust prompt left
// to the person, or its settings may stop hooks (disableAllHooks, managed
// allowManagedHooksOnly), so the SessionStart never comes. Past it the
// launch has no mod (modAbsent), and what waits for one falls back. Generous,
// since a first start can take a while (plugins, MCP servers) and the
// fallback pastes into whatever the pane shows.
const modStartCap = 60 * time.Second

// ModPollTimeout is how long a live loom mod may go without saying hello or
// polling its inbox before its launch counts as having none (modAbsent): its
// socket was removed, its module unloaded, or Claude's hooks worker died. A
// mod that works never goes this long: it polls again at once after each
// answer, a held poll ends within the server's hold
// (internal/modserver.DefaultHold), and after a failure the mod retries
// within 5 s, after waiting at most 5 s for its command list.
// internal/modserver's tests keep the hold plus those two 5 s under it.
const ModPollTimeout = 45 * time.Second

// ErrModUnknownLaunch answers a mod whose launch no served instance holds now:
// its session relaunched or left loom, or the hook scan has not yet read a
// restored session's launch. The mod retries.
var ErrModUnknownLaunch = errors.New("no session holds this launch")

// ErrModSuperseded answers a module instance a newer one has replaced: a poll
// naming another poller than the recorded hello's, or a hello from an
// instance loaded before the recorded one. The superseded instance stops
// polling (a reloaded module's old pump, which would otherwise wake the new
// one's held poll with each of its own, and be woken by them).
var ErrModSuperseded = errors.New("a newer loom mod polls for this launch")

// Origin says who sent a message, which decides how the mod submits it and
// what happens when the session's launch has no live mod.
type Origin string

const (
	// OriginCLI is `loom session send`: framed, and refused without a mod.
	OriginCLI Origin = "cli"
	// OriginScript is Lua's inst:send_prompt: the person's own words, and
	// pasted without a mod, as SendPrompt does.
	OriginScript Origin = "script"
	// OriginFirstPrompt is an N flow's first prompt, which only the daemon
	// sends (deliverStart): the person's own words, pasted without a mod.
	OriginFirstPrompt Origin = "first-prompt"
	// OriginWeb is a reply typed in the web app (internal/web): the person's
	// own words with no "From" line, as a script's, but refused as a CLI
	// message is (empty, for a program other than Claude, without a live
	// mod) and never pasted. The phone shows a refusal as it is, so each reads
	// in words that name no `loom` command (emptyReason, webNoModReason).
	OriginWeb Origin = "web"
	// OriginJob is a work-queue job's end (core/queue_notice.go): no "From"
	// line and not the person's words. Like a CLI message it goes only
	// through a live mod, but only the model sends it (Send refuses it): where
	// a CLI message is refused, a job's notice is recorded on its job as
	// undelivered, and it is never pasted (withoutMod).
	OriginJob Origin = "job"
	// OriginWatch is an issue watcher's nudge (core/watch_actions.go),
	// signed "From loom-watch:" by sendWatchNudge, and not the person's
	// words. Like a job's notice it goes
	// only through a live mod and only the model sends it (Send refuses it);
	// a nudge the mod can't take is reported to the watcher's status
	// (modMessage.onUndelivered) and never pasted.
	OriginWatch Origin = "watch"
)

// SendMode says when a message reaches a session's Claude while its main
// turn runs. Only a web or CLI message that is no slash command takes one
// other than the default (Send).
type SendMode string

const (
	// SendWhenFinished waits for the main turn to end: the model holds the
	// message while the mod reports the turn busy (modLink.held). "" means
	// it too.
	SendWhenFinished SendMode = "when_finished"
	// SendNextStep goes to the mod at once, which hands it to the model with
	// the next main-loop tool result (modMessage.context), else submits it
	// at the turn's end. A mod that doesn't report turns can't take it.
	SendNextStep SendMode = "next_step"
	// SendNow stops the running turn and goes first. Not available yet: Send
	// refuses it.
	SendNow SendMode = "now"
)

// known reports whether Send knows the mode.
func (mode SendMode) known() bool {
	return mode == SendWhenFinished || mode == SendNextStep || mode == SendNow
}

// Message is a message for a session's Claude, delivered through the loom mod
// (Send).
type Message struct {
	Text string
	// From names the sender on a line before a CLI message's text. A CLI
	// message whose Launch the model serves is signed by that session
	// instead (signer), whatever From says.
	From string
	// Launch is the sending shell's $LOOM_LAUNCH, "" outside a session loom
	// launched: the model resolves it to the session that sends (signer).
	Launch string
	// Wait asks for Answered when the turn that carries the message ends.
	Wait   bool
	Origin Origin
	// Mode says when the message goes while the main turn runs; "" is
	// SendWhenFinished.
	Mode SendMode
}

// takesModes reports whether a message of origin o may take a send mode
// other than the default: the web's and the CLI's, the senders a person
// drives.
func (o Origin) takesModes() bool {
	return o == OriginWeb || o == OriginCLI
}

// nextStepContext is the text the model reads after a tool result for a
// next_step message whose submitted text is composed: the web's is the
// person's words, the CLI's the signed message.
func (o Origin) nextStepContext(composed string) string {
	if o == OriginWeb {
		return "The person sent this while you were working:\n\n" + composed
	}
	return "A message arrived while you were working:\n\n" + composed
}

// predatesModesWhy is why a mode other than the default is refused for a
// launch whose mod does not report turns. It names no `loom` command, so the
// phone can show it as it is.
const predatesModesWhy = "its loom mod predates send modes: pause and resume it to relaunch it with the new mod"

// needsMod reports whether a message of origin o goes only through a live
// mod: a CLI message and a web one are refused where a script's is pasted, a
// job's notice recorded as undelivered.
func (o Origin) needsMod() bool {
	return o == OriginCLI || o == OriginWeb || o == OriginJob || o == OriginWatch
}

// emptyReason is why an empty message of origin o is refused. A web refusal
// reads for the phone, which shows it as it is.
func (o Origin) emptyReason() string {
	if o == OriginWeb {
		return "there is nothing to send"
	}
	return "the message is empty"
}

// compose is the text the mod submits for msg: a CLI message names its sender
// on a line of its own.
func (msg Message) compose() string {
	if msg.Origin == OriginCLI && msg.From != "" {
		return "From " + msg.From + ":\n\n" + msg.Text
	}
	return msg.Text
}

// Send delivers msg to the session id's Claude through the loom mod
// (enqueue): queued behind any running turn or open dialog, never typed into
// the pane; messages that wait through the same turn are answered together,
// as one turn. The Reply comes once the mod has queued it, or at once with a
// refusal: a session not started or Paused (opSend's precondition), one busy
// (Loading: a start or resume is launching it, and its link would be the old
// launch's, or a pause is stopping it), an origin no sender may use, or
// (OriginCLI, OriginWeb) an empty message, another program than Claude or a
// launch without a live mod. A script's message is pasted instead on such a
// launch, as SendPrompt does, and so is a script's empty one on any launch. A
// web message is the person's own words (asUser) with no "From" line, and its
// refusals read for the phone (they name no `loom` command). With Wait,
// Answered follows when the turn that carries the message ends. A CLI or web
// message that is a slash command (parseCommand) goes to the mod as one, to
// run in place of a prompt, once the mod's list allows it (commandRefusal),
// and its run comes back to the sender (modComplete).
//
// Mode says when a web or CLI message goes while the main turn runs: a
// when_finished one ("" too) is held while the mod reports the turn busy
// (modLink.held), and its sender hears at once, since the turn can outlast
// the request; a next_step one goes to the mod at once, with the context
// the model reads after a tool result (ModMessage.Context). A mode Send
// doesn't know is refused, as is any but the default for a slash command or
// another origin, now (not available yet), and next_step to a live mod that
// doesn't report turns (one still pending is refused at the poll that finds
// it can't take it). The Reply names the message (Reply.Message).
func (m *Model) Send(id InstanceID, msg Message, req ReqID) {
	inst, _, ok := m.admit(opSend, id, req)
	if !ok {
		return
	}
	switch {
	case inst.GetStatus() == session.Loading:
		m.refuse(req, id, fmt.Errorf("%s %s: the session is busy (starting, resuming or pausing): send again once it runs", opSend, inst.Title))
		return
	case strings.TrimSpace(msg.Text) == "" && msg.Origin.needsMod():
		m.refuse(req, id, fmt.Errorf("send to %s: %s", inst.Title, msg.Origin.emptyReason()))
		return
	case (!msg.Origin.needsMod() && msg.Origin != OriginScript) || msg.Origin == OriginJob || msg.Origin == OriginWatch:
		// OriginJob is the queue's own (sendJobNotice) and OriginWatch the
		// watcher's (sendWatchNudge): no client sends one.
		m.refuse(req, id, fmt.Errorf("send to %s: %q is no sender's origin", inst.Title, msg.Origin))
		return
	case msg.Origin.needsMod() && !session.IsClaudeProgram(inst.Program()):
		m.refuse(req, id, fmt.Errorf("send to %s: %s", inst.Title, noModReasonFor(msg.Origin, inst)))
		return
	}
	if msg.Mode == "" {
		msg.Mode = SendWhenFinished
	}
	if why := m.modeRefusal(inst, msg); why != "" {
		m.refuse(req, id, fmt.Errorf("send to %s: %s", inst.Title, why))
		return
	}
	_, isCommand := msg.command()
	if msg.Origin == OriginCLI && !isCommand {
		// A slash command takes no --from (commandRefusal) and so is never
		// signed.
		msg.From = m.signer(msg)
	}
	out := &modMessage{text: msg.compose(), asUser: msg.Origin == OriginScript || msg.Origin == OriginWeb, origin: msg.Origin, req: req, wait: msg.Wait,
		mode: msg.Mode, display: msg.Text, queued: time.Now()}
	if msg.Origin.takesModes() && !isCommand {
		out.context = msg.Origin.nextStepContext(out.text)
	}
	if cmd, ok := msg.command(); ok {
		// A launch with no mod is refused below, as any message is.
		if l := m.linkFor(inst); l.live != modAbsent {
			if why := commandRefusal(msg, cmd, l); why != "" {
				m.refuse(req, id, fmt.Errorf("send to %s: %s", inst.Title, why))
				return
			}
		}
		out.text, out.command, out.args = msg.Text, cmd.name, cmd.args
	}
	if strings.TrimSpace(msg.Text) == "" {
		// A script's empty send_prompt presses Enter, as it did before the
		// mod: Lua's API keeps it, and the mod has nothing to submit.
		m.withoutMod(inst, out, "")
		return
	}
	m.enqueue(inst, out)
}

// modeRefusal is why msg's mode can't go to inst, "" when it can: Send
// refuses a mode it doesn't know, any but the default for a slash command
// (Claude's command queue runs it once idle) or for an origin other than
// the web's and the CLI's, now (not available yet), and next_step to a live
// mod that does not report turns.
func (m *Model) modeRefusal(inst *session.Instance, msg Message) string {
	_, isCommand := msg.command()
	switch {
	case !msg.Mode.known():
		return fmt.Sprintf("%q is not a send mode", msg.Mode)
	case msg.Mode == SendWhenFinished:
		return ""
	case isCommand:
		return "a slash command runs once Claude is idle, so it takes no other send mode"
	case !msg.Origin.takesModes():
		return fmt.Sprintf("a %s message takes no send mode", msg.Origin)
	case msg.Mode == SendNow:
		return "now is not available yet"
	}
	if l := m.linkFor(inst); l.live == modLive && !l.turns {
		return predatesModesWhy
	}
	return ""
}

// ModHello is what a mod says when it starts or reconnects.
type ModHello struct {
	Mod     int    `json:"mod"`
	Claude  string `json:"claude"`
	Session string `json:"session"`
	// Poller names the module instance saying hello: a random ID each
	// loaded module mints once, so a reloaded one has a new one. Its polls
	// carry it (ModInbox), and only the recorded hello's poller may poll. ""
	// from an older mod, which names none.
	Poller string `json:"poller,omitempty"`
	// Loaded is when that instance loaded, in Unix milliseconds: of two
	// instances still pumping (a reload's old one after a daemon restart,
	// both saying hello again on their own backoff), the one loaded last
	// wins whichever hello lands last. 0 from an older mod.
	Loaded int64 `json:"loaded,omitempty"`
	// Commands are the slash commands the session's Claude lists
	// ($.command.list()), with their sources. nil from an older mod, which
	// can't run one, so the model hands it none (commandRefusal).
	Commands []ModCommand `json:"commands,omitempty"`
	// Agents says the mod reports `loom job` Bash calls (ModCall) and can
	// send a message to a subagent (ModMessage.Agent). false from an older
	// mod, which gets a subagent's job notice as the session's (subagent job
	// results spec §5.3).
	Agents bool `json:"agents,omitempty"`
	// Interrupt says the mod can cut the session's running turn
	// (ModMessage.Interrupt, $.turn.abort). false from an older mod, which is
	// never handed an interrupt (it would submit one as an empty prompt).
	Interrupt bool `json:"interrupt,omitempty"`
	// Turns says the mod reports the main loop's turn state (Busy and Turn
	// here, each inbox poll's, and "turn" events: ModTurn) and takes send
	// modes (ModMessage.Mode). false from an older mod, which gets every
	// message at once and can't take next_step.
	Turns bool `json:"turns,omitempty"`
	// Busy says a main turn runs, as of the sequence number Turn: the link
	// keeps the state with the highest Turn (setTurn).
	Busy bool  `json:"busy,omitempty"`
	Turn int64 `json:"turn,omitempty"`
}

// ModCommand is one slash command a mod lists (its hello, ModCommands): its
// name, without the slash, where Claude says it comes from (builtin, plugin,
// user or mcp), the one line Claude's typeahead shows for it, and the plugin
// that added it, when Claude knows. An older mod sends only the name and
// source.
type ModCommand struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	Description string `json:"description,omitempty"`
	Plugin      string `json:"plugin,omitempty"`
}

// ModMessage is a message as the mod's inbox hands it out.
type ModMessage struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	AsUser bool   `json:"asUser,omitempty"`
	// Command, when set, is a slash command's name for the mod to run with
	// Args ($.command.run) in place of submitting Text.
	Command string `json:"command,omitempty"`
	Args    string `json:"args,omitempty"`
	// Agent, when set, is the subagent (its agentId) the mod sends Text to
	// ($.session.send) in place of submitting it (subagent job results spec
	// §5.3).
	Agent string `json:"agent,omitempty"`
	// Interrupt, when set, asks the mod to cut the session's running main
	// turn in place of submitting anything, and its Text is "". The mod
	// reports queued, then complete with Reason "aborted" (and the TurnID) or
	// "idle" (no turn ran), or failed. false for every other message; a mod
	// whose hello lacked ModHello.Interrupt is never handed one.
	Interrupt bool `json:"interrupt,omitempty"`
	// Mode is "" for a message to submit as it comes, or "next_step" for one
	// the mod hands to the model with the next main-loop tool result, as
	// Context, else submits at the turn's end.
	Mode    string `json:"mode,omitempty"`
	Context string `json:"context,omitempty"`
}

// ModEvent is one thing a mod reports about a message: queued (handed to
// Claude), started (its turn began), complete (its turn ended: Text is the
// answer, Reason why) or failed (Error). Claude merges the messages queued
// during one turn into the next, so several messages can report one turn
// (the same TurnID and answer): each is settled by its own ID. Kind "turn"
// names no message: it reports the main loop's turn state (Busy, as of the
// sequence number Turn), as ModTurn does.
type ModEvent struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	TurnID string `json:"turnId,omitempty"`
	Text   string `json:"text,omitempty"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
	Busy   bool   `json:"busy,omitempty"`
	Turn   int64  `json:"turn,omitempty"`
}

// ModHost is the model as the loom mod's server reaches it
// (internal/modserver). Each call names the launch the mod runs in
// (LOOM_LAUNCH); one no served instance holds now is ErrModUnknownLaunch.
// *Loop implements it. A mod that reports turns (ModHello.Turns) has its
// when_finished web and CLI messages held out of ModInbox while its main
// turn runs, and gets next_step ones at once with their context.
type ModHost interface {
	ModHello(launch string, hello ModHello) error
	// ModTurn takes the main loop's turn state an inbox poll carries (busy,
	// as of the sequence number turn), before the poll reads the inbox, so a
	// turn's end it reports releases what was held into the same answer.
	// poller is as ModInbox's.
	ModTurn(launch, poller string, busy bool, turn int64) error
	// ModInbox returns the messages waiting for launch, and a channel that
	// closes when that may have changed (a message arrived, a newer poll
	// superseded this one, the launch ended). A nil channel means the
	// daemon is stopping. poller names the polling module instance
	// (ModHello.Poller); one the latest hello did not name is
	// ErrModSuperseded.
	ModInbox(launch, poller string) ([]ModMessage, <-chan struct{}, error)
	ModEvents(launch string, events []ModEvent) error
	// ModAsk holds an ask the mod posts (ErrModBadAsk for one it can't
	// hold, ErrModAskClosed for one that closed); ModAnswer is its answer,
	// or the channel a held poll waits on (nil: the daemon is stopping;
	// ErrModUnknownAsk, ErrModAskClosed); ModAskClosed closes one Claude's
	// own dialog answered. poller is as ModInbox's.
	ModAsk(launch, poller string, ask ModAsk) error
	ModAnswer(launch, poller, ask string) (json.RawMessage, <-chan struct{}, error)
	ModAskClosed(launch, poller, ask, how string) error
	// ModCall records a Bash call the mod reports starting, or marks it
	// ended; poller is as ModInbox's.
	ModCall(launch, poller string, c ModCall, ended bool) error
	// ModCommands records the slash commands the mod lists after its hello,
	// in place of the last list; poller is as ModInbox's.
	ModCommands(launch, poller string, commands []ModCommand) error
	// ModsServing says the server listens from now, so every launch's
	// grace runs from here at the earliest.
	ModsServing()
}

// programName is program's command name: "aider" for "/usr/bin/aider --model
// x".
func programName(program string) string {
	f := strings.Fields(program)
	if len(f) == 0 {
		return program
	}
	return filepath.Base(f[0])
}

// modLiveness is whether a launch has a loom mod.
type modLiveness int

const (
	modPending modLiveness = iota // launched; no hello yet
	modLive                       // the mod said hello
	modAbsent                     // no mod: not offered, or no hello within the grace
)

// modMessage is a message for a session's mod.
type modMessage struct {
	id     string
	text   string
	asUser bool
	origin Origin
	req    ReqID // the sender's request; 0 for none
	wait   bool  // the sender waits for the turn's end (Answered)
	// command and args, for a slash command, are what the mod runs in place
	// of submitting text; its run comes back to the sender (modComplete).
	command, args string
	// offered is set once an inbox poll has handed the message to the mod,
	// which may have submitted it whether or not its report arrived.
	offered bool
	// cause and owner finish a first prompt's start: the Create's request,
	// which Started carries, and the start's owner.
	cause ReqID
	owner *Workspace
	// job is the queue job a job notice (OriginJob) reports on: its fate is
	// recorded there (noteNotice).
	job sched.JobID
	// agent is the subagent a job notice goes to (sched.Record.Agent). The
	// inbox hands it to a mod that can send to subagents (modLink.agents),
	// and gives anything else the session's copy (ModInbox).
	agent string
	// onUndelivered, for a watcher nudge (OriginWatch), is called on the loop
	// with why the message will not be queued (withoutMod, undelivered).
	onUndelivered func(why string)
	// interrupt marks an interrupt (Interrupt): no text and no origin. It is
	// answered when the mod reports its outcome (interruptOutcome), and a
	// link that ends first refuses it (refuseInterrupt), never pasting it.
	interrupt bool
	// mode is when the message goes while the main turn runs (Send);
	// "" is SendWhenFinished. display is the text as the sender wrote it,
	// before a CLI message's "From" line; context, for a web or CLI
	// message, is what the model reads after a tool result when it goes
	// next_step (Origin.nextStepContext); queued is when Send took it.
	mode    SendMode
	display string
	context string
	queued  time.Time
	// replied is set once the sender has had its Reply: a message held when
	// it was enqueued, or that became held later, gets it at once
	// (replyHeld), and its queued report replies nothing more (modQueued).
	replied bool
	// listed is set when the message entered the outbox as one a client can
	// list (listable).
	listed bool
	// queuedAt is the link's turnStarts when the mod reported the message
	// queued: a turn that started later and ended without its started
	// report leaves it lost (settleSends).
	queuedAt int
}

// listable reports whether msg is a message a person sent (web or CLI)
// that is no slash command: one the model may hold, and clients list.
func (msg *modMessage) listable() bool {
	return msg.origin.takesModes() && msg.command == ""
}

// modLink is what the model knows of one instance's current launch and its
// mod.
type modLink struct {
	launch  string
	live    modLiveness
	outbox  []*modMessage          // waiting for the mod, oldest first
	turning map[string]*modMessage // queued with Wait, or interrupts: waiting for their turn's end or outcome, by ID
	wake    chan struct{}
	// heard is when the mod last said hello or polled its inbox: a live
	// link silent for ModPollTimeout turns absent (modTick).
	heard time.Time
	// poller is the module instance the recorded hello named
	// (ModHello.Poller), "" for none: only it polls (ModInbox). loaded is
	// that instance's load time (ModHello.Loaded), 0 for none: a hello from
	// an instance loaded earlier is refused (ModHello).
	poller string
	loaded int64
	// commands are the slash commands the mod last listed (its hello, or a
	// later ModCommands), by name: true for a built-in (commandsOf). nil
	// before a list, or after a hello that listed none (an older mod).
	// listed are the same list's entries in Claude's order (listedOf), and
	// listedAt when it was recorded; all three change together
	// (recordCommands).
	commands map[string]bool
	listed   []ModCommand
	listedAt time.Time
	// agents is the recorded hello's ModHello.Agents: the mod can send to a
	// subagent. calls are the `loom job` Bash calls it reported, in flight or
	// ended within the last hour, oldest first (core/mod_calls.go).
	agents bool
	calls  []*reportedCall
	// canInterrupt is the recorded hello's ModHello.Interrupt: the mod can
	// cut a turn (Interrupt). interrupted is when the mod last reported a
	// turn it cut on this launch, zero for none; a new link (a relaunch)
	// starts zero.
	canInterrupt bool
	interrupted  time.Time
	// since is when the link was made: the model met the launch then, as a
	// start or relaunch delivered or a message or mod named it. A launch
	// that reports no SessionStart is still starting only up to
	// modStartCap from it (pastModGrace).
	since time.Time
	// asks are the open asks the mod holds, oldest first (core/asks.go);
	// closedAsks remembers the closed ones, oldest first in closedOrder, so
	// a re-post never reopens one.
	asks        []*modAsk
	closedAsks  map[string]bool
	closedOrder []string
	// turns is the recorded hello's ModHello.Turns: the mod reports the main
	// loop's turn state and takes send modes. busy is that state as of the
	// highest sequence number reported, turn (setTurn). turnStarts counts
	// the idle-to-busy flips; turnEnded is when the last turn ended, and
	// startsAtEnd the turnStarts value then.
	turns       bool
	busy        bool
	turn        int64
	turnStarts  int
	turnEnded   time.Time
	startsAtEnd int
	// unstarted are the listed messages the mod reported queued whose turn
	// has not started yet, oldest first: Claude has them in its queue, or
	// the mod keeps a next_step one for the turn's next step.
	unstarted []*modMessage
}

// held reports whether msg waits in l's outbox for the main turn to end:
// a when_finished web or CLI message, while the mod reports turns and says
// a turn runs, that no poll has handed the mod yet (an offered one may be
// in Claude's queue already).
func (l *modLink) held(msg *modMessage) bool {
	return l.turns && l.busy && msg.listable() && !msg.offered &&
		(msg.mode == SendWhenFinished || msg.mode == "")
}

func newModLink(launch string, live modLiveness) *modLink {
	return &modLink{launch: launch, live: live, turning: map[string]*modMessage{}, wake: make(chan struct{}), since: time.Now()}
}

// poke ends a held poll (its channel closes) and arms the next.
func (l *modLink) poke() {
	close(l.wake)
	l.wake = make(chan struct{})
}

// take removes the message id from the outbox and returns it; nil when none
// waits there.
func (l *modLink) take(id string) *modMessage {
	for i, msg := range l.outbox {
		if msg.id == id {
			l.outbox = append(l.outbox[:i], l.outbox[i+1:]...)
			return msg
		}
	}
	return nil
}

// newModMessageID is a message's ID: random, so IDs stay unique across daemon
// restarts, which the mod's duplicate check relies on.
func newModMessageID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// modLaunch is inst's current launch, and whether it can have a mod: a daemon
// serves the mod (session.ModSocket), the program is Claude, and the launch is
// hooked, or not yet known ("": a restored instance before its first scan).
func modLaunch(inst *session.Instance) (launch string, possible bool) {
	launch, hooked := inst.HookLaunch()
	if session.ModSocket() == "" || !session.IsClaudeProgram(inst.Program()) {
		return launch, false
	}
	return launch, hooked || launch == ""
}

// linkFor is inst's link for its current launch. A link for an earlier launch
// ends (endLink) and a new one starts, pending, or absent when the launch can't
// have a mod; a link made before a restored instance's scan takes the launch
// the scan read.
func (m *Model) linkFor(inst *session.Instance) *modLink {
	launch, possible := modLaunch(inst)
	l := m.mods[inst]
	switch {
	case l != nil && l.launch == launch:
		return l
	case l != nil && l.launch == "" && possible:
		l.launch = launch
		return l
	case l != nil:
		m.endLink(inst, l, "the session relaunched")
	}
	live := modPending
	if !possible || m.modsStopped {
		live = modAbsent
	}
	l = newModLink(launch, live)
	if m.mods == nil {
		m.mods = map[*session.Instance]*modLink{}
	}
	m.mods[inst] = l
	return l
}

// signer is the name a CLI message is signed with: the session whose launch
// sent it and its workspace, as "<title> (workspace <label>)", with "main"
// for a workspace's main session; else, outside a launch the model serves,
// the sender's own --from. The daemon signs, so a session can't sign as
// another, and a receiver (and auto mode's classifier, reading its prompt)
// sees which session and workspace a request came from.
func (m *Model) signer(msg Message) string {
	inst := m.instByLaunch(msg.Launch)
	if inst == nil {
		return msg.From
	}
	title := inst.Title
	if inst.IsWorkspaceTerminal {
		title = "main"
	}
	return title + " (workspace " + m.holding(inst).Label() + ")"
}

// instByLaunch is the served instance whose current launch is launch. A
// pipeline's launch (flowpipe.ParseLaunch accepts it) resolves only through
// the session's table of pipeline launches (holdLaunch and each delivered
// flow look), to that session whatever its status, and to nil when the table
// lacks it, never by falling through to the hook launches; every other launch
// is the one a session's hooks report.
func (m *Model) instByLaunch(launch string) *session.Instance {
	if launch == "" {
		return nil
	}
	if sess, _, ok := flowpipe.ParseLaunch(launch); ok {
		id := InstanceID(sess)
		inst, _ := m.lookup(id)
		if fs := m.flows[id]; inst != nil && fs != nil {
			if _, held := fs.launches[launch]; held {
				return inst
			}
		}
		return nil
	}
	for _, ws := range m.workspaces {
		for _, inst := range ws.insts {
			if id, hooked := inst.HookLaunch(); hooked && id == launch {
				return inst
			}
		}
	}
	return nil
}

// enqueue hands msg to inst's mod: into the outbox while the launch's mod is
// pending or live, or at once to the fallback when it has none. A message
// held there (modLink.held) wakes no poll, and its sender hears at once
// (replyHeld).
func (m *Model) enqueue(inst *session.Instance, msg *modMessage) {
	msg.id = newModMessageID()
	l := m.linkFor(inst)
	if l.live == modAbsent {
		m.withoutMod(inst, msg, "")
		return
	}
	msg.listed = msg.listable()
	l.outbox = append(l.outbox, msg)
	if l.held(msg) {
		m.replyHeld(inst, l)
		return
	}
	l.poke()
}

// replyHeld answers the sender of each message held in l's outbox that has
// not had its Reply: a held message can wait a whole turn, past the time a
// sender's request waits.
func (m *Model) replyHeld(inst *session.Instance, l *modLink) {
	for _, msg := range l.outbox {
		if l.held(msg) && !msg.replied {
			msg.replied = true
			m.reply(msg.req, Reply{ID: m.idOf(inst), Message: msg.id})
		}
	}
}

// setTurn applies a turn state the mod reports (a hello, an inbox poll, a
// "turn" event): busy, as of the sequence number turn. Only a report newer
// than the last applied counts, so a stale poll the server re-runs after a
// wake can't undo a newer event. A flip moves the sends for the clients
// (sendsMoved); a turn's end also pokes the poll, so the mod polls again and
// takes what was held. A report that changes nothing pokes nothing.
func (m *Model) setTurn(inst *session.Instance, l *modLink, busy bool, turn int64) {
	if turn <= l.turn {
		return
	}
	l.turn = turn
	m.flipTurn(inst, l, busy)
}

// flipTurn sets l's busy state, doing what a flip does: an idle-to-busy one
// counts a turn's start, a busy-to-idle one records the turn's end and pokes
// the poll. Either moves the sends for the clients.
func (m *Model) flipTurn(inst *session.Instance, l *modLink, busy bool) {
	if busy == l.busy {
		return
	}
	log.DebugKV("core.mod.turn", "instance", inst.Title, "busy", busy, "turn", l.turn)
	l.busy = busy
	m.sendsMoved = true
	if busy {
		l.turnStarts++
		return
	}
	l.turnEnded, l.startsAtEnd = time.Now(), l.turnStarts
	l.poke()
}

// resetTurn takes the turn state a new module instance's hello reports
// (busy, as of its sequence number turn) as it is: its sequence starts again,
// and the change counts no turn's start or end, since the old instance's
// turn may run on (a reload mid-turn), so a message Claude already queued is
// not settled as lost before a turn the new instance saw start has ended
// (settleSends). A change still moves the sends, and an idle one pokes the
// poll, so what was held goes.
func (m *Model) resetTurn(inst *session.Instance, l *modLink, busy bool, turn int64) {
	l.turn = turn
	if busy == l.busy {
		return
	}
	log.DebugKV("core.mod.turn_reset", "instance", inst.Title, "busy", busy, "turn", turn)
	l.busy = busy
	m.sendsMoved = true
	if !busy {
		l.poke()
	}
}

// withoutMod delivers msg the way it goes when inst's launch has no live mod:
// a CLI or web message is refused (sendFailed: a listed one stays listed as
// failed, and a sender already answered hears by a Notice), a script's is
// pasted (SendPrompt's job, answering its request), and a first prompt is
// pasted as a start always sent it (sendInitialPrompt, whose promptSent
// emits Started). why, when set, says
// why the mod did not deliver it, for the CLI's or the web's refusal; "" is a
// launch that never had a mod. The web's refusal words a launch with no mod
// (webNoModReason) and the daemon's stop (modsStoppedWhy) for the phone, which
// shows them as they are; any other why is already plain.
func (m *Model) withoutMod(inst *session.Instance, msg *modMessage, why string) {
	id := m.idOf(inst)
	switch msg.origin {
	case OriginCLI:
		if why == "" {
			why = noModReason(inst)
		}
		m.sendFailed(inst, msg, fmt.Errorf("send to %s: %s", inst.Title, why))
	case OriginWeb:
		switch why {
		case "":
			why = webNoModReason(inst)
		case modsStoppedWhy:
			why = "the loom daemon is stopping, so the message was not sent"
		}
		m.sendFailed(inst, msg, fmt.Errorf("send to %s: %s", inst.Title, why))
	case OriginScript:
		m.causedBy(0, func() { m.spawn(m.track(msg.req, id, m.sendPromptInst(inst, msg.text))) })
	case OriginFirstPrompt:
		m.causedBy(msg.cause, func() { m.spawn(m.sendInitialPrompt(inst, msg.owner, msg.text)) })
	case OriginJob:
		if why == "" {
			why = jobNoModReason(inst)
		}
		m.noteNotice(msg.job, sched.NoticeUndelivered, why)
	case OriginWatch:
		if why == "" {
			why = jobNoModReason(inst)
		}
		if msg.onUndelivered != nil {
			msg.onUndelivered(why)
		}
	}
}

// noModReason says why inst's launch has no live mod, and what to do, for a
// CLI message refused there: it runs another program than Claude, the daemon
// serves no mod (Windows, or a socket path too long), the session was
// launched before this daemon started and its mod has not said hello (an
// older loom's launch, common after an upgrade, or a mod that failed: a
// pause and resume relaunches it with the mod), its launch has no hooks, or
// its Claude never said hello. Launches counts this process's launches only,
// so it can't tell an older loom's launch from a mod that failed.
func noModReason(inst *session.Instance) string {
	launch, hooked := inst.HookLaunch()
	switch {
	case !session.IsClaudeProgram(inst.Program()):
		return fmt.Sprintf("it runs %s, not Claude: loom session send reaches only Claude", programName(inst.Program()))
	case session.ModSocket() == "":
		return "this loom daemon serves no loom mod (on Windows, or where its socket path would be too long): attach and type instead"
	case inst.Launches() == 0:
		return "it was launched before this daemon started and its loom mod has not said hello: pause and resume it to relaunch it with the mod, or attach and type instead"
	case launch != "" && !hooked:
		return "it runs without loom's hooks (its program passes its own --settings, or its hooks folder could not be prepared), so it has no loom mod: attach and type instead"
	default:
		return "its Claude runs without the loom mod (an older Claude, or the mod did not load): attach and type instead"
	}
}

// noModReasonFor is noModReason for a message of origin o: a web message gets
// webNoModReason's words, the others the CLI's.
func noModReasonFor(o Origin, inst *session.Instance) string {
	if o == OriginWeb {
		return webNoModReason(inst)
	}
	return noModReason(inst)
}

// webNoModReason is noModReason's reason in words for the phone, which shows
// the model's text as it is: the same causes in the same order, but naming no
// `loom` command and no terminal to attach to. A session that predates the
// daemon is told to pause and resume it, which the app can do.
func webNoModReason(inst *session.Instance) string {
	launch, hooked := inst.HookLaunch()
	switch {
	case !session.IsClaudeProgram(inst.Program()):
		return fmt.Sprintf("it runs %s, not Claude: only a Claude session takes a reply from the app", programName(inst.Program()))
	case session.ModSocket() == "":
		return "this loom daemon serves no loom mod, so it cannot deliver a reply"
	case inst.Launches() == 0:
		return "it was launched before this daemon started and its loom mod has not said hello: pause and resume it to relaunch it with the mod"
	case launch != "" && !hooked:
		return "it runs without loom's hooks, so it has no loom mod"
	default:
		return "its Claude runs without the loom mod (an older Claude, or the mod did not load)"
	}
}

// modsStoppedWhy is the reason ModsStop gives modGone: the daemon is stopping.
// withoutMod words it again for a web message.
const modsStoppedWhy = "the loom daemon stopped"

// endLink settles everything l holds once its launch is over: a sender whose
// message was never queued hears why (undelivered), a queued message that
// has not started fails (failUnstarted), an interrupt is refused
// (refuseInterrupt), and a sender waiting for a turn's end gets a Notice. A
// held poll ends. why says what happened ("the session stopped").
func (m *Model) endLink(inst *session.Instance, l *modLink, why string) {
	m.causedBy(0, func() {
		for _, msg := range l.outbox {
			if msg.interrupt {
				m.refuseInterrupt(inst, msg, why+" before the interrupt reached it")
				continue
			}
			m.undelivered(inst, msg, why+" before the message reached it")
		}
		m.failUnstarted(inst, l, why)
		m.endTurns(inst, l, why)
		m.dropAsks(inst, l, why)
	})
	l.outbox, l.turning, l.calls = nil, map[string]*modMessage{}, nil
	l.poke()
}

// undelivered settles a message that will not be queued and must not be
// pasted either: its sender hears why (sendFailed), and a first prompt
// finishes its start as a failed paste does (logged, then Started).
func (m *Model) undelivered(inst *session.Instance, msg *modMessage, why string) {
	if msg.origin == OriginWatch {
		if msg.onUndelivered != nil {
			msg.onUndelivered(why)
		}
		return
	}
	if msg.origin == OriginJob {
		m.noteNotice(msg.job, sched.NoticeUndelivered, why)
		return
	}
	if msg.origin == OriginFirstPrompt {
		log.For("core").Warn("mod.first_prompt_undelivered", "instance", inst.Title, "why", why)
		m.causedBy(msg.cause, func() { m.deliverPromptSent(promptSent{inst: inst, owner: msg.owner}) })
		return
	}
	m.sendFailed(inst, msg, fmt.Errorf("send to %s: %s", inst.Title, why))
}

// endTurns tells every sender waiting for a turn's end on l that it will not
// hear it, because of why, and forgets them. An interrupt awaiting its
// outcome is refused instead, since its Reply is still owed.
func (m *Model) endTurns(inst *session.Instance, l *modLink, why string) {
	for _, msg := range l.turning {
		if msg.interrupt {
			// Its Reply is still owed, so it is the refusal.
			m.refuseInterrupt(inst, msg, why+" before Claude said whether a turn was cut")
			continue
		}
		if msg.command != "" {
			m.emit(Notice{Req: msg.req, Err: fmt.Errorf("send to %s: %s before /%s ran", inst.Title, why, msg.command)})
			continue
		}
		m.emit(Notice{Req: msg.req, Err: fmt.Errorf("send to %s: %s before its turn ended", inst.Title, why)})
	}
	l.turning = map[string]*modMessage{}
}

// modGone turns l's launch absent and settles what it holds: a message the
// mod never took goes as a modless launch's would (withoutMod, for why); one
// it took may have reached Claude, so it is never pasted (undelivered); one
// it queued that has not started fails (failUnstarted); an interrupt is
// refused either way (refuseInterrupt); and every turn's waiter hears it
// will not end. A held poll ends.
func (m *Model) modGone(inst *session.Instance, l *modLink, why string) {
	l.live = modAbsent
	out := l.outbox
	l.outbox = nil
	took := why
	if took == "" {
		took = "the loom mod went away"
	}
	m.causedBy(0, func() {
		for _, msg := range out {
			switch {
			case msg.interrupt && msg.offered:
				m.refuseInterrupt(inst, msg, took+" after it took the interrupt, which may or may not have cut the turn")
				continue
			case msg.interrupt:
				m.refuseInterrupt(inst, msg, took+" before the interrupt reached it")
				continue
			}
			if msg.offered {
				m.undelivered(inst, msg, took+" after it took the message, which may or may not have reached Claude")
				continue
			}
			m.withoutMod(inst, msg, why)
		}
		m.failUnstarted(inst, l, took)
		m.endTurns(inst, l, took)
		m.dropAsks(inst, l, took)
	})
	l.poke()
}

// modTick settles each link by its instance: one that left the model or
// stopped running ends; a relaunch ends the old launch's (linkFor); a pending
// launch past its grace, or a live one silent for ModPollTimeout, turns
// absent (modGone). A later hello makes it live again. Then the sends settle
// (settleSends): queued messages no turn carried fail as lost, and failed
// ones past failedKeep leave the list. The hook timer runs it (HookTick).
func (m *Model) modTick(now time.Time) {
	m.askTick(now)
	for inst, l := range m.mods {
		st := inst.GetStatus()
		switch {
		case m.holding(inst) == nil:
			m.endLink(inst, l, "the session left loom")
			delete(m.mods, inst)
		case !inst.Started() || st == session.Paused || st == session.Recoverable:
			m.endLink(inst, l, "the session stopped")
			delete(m.mods, inst)
		default:
			l = m.linkFor(inst)
			switch {
			case l.live == modPending && m.pastModGrace(inst, l, now):
				log.For("core").Info("mod.absent", "instance", inst.Title, "launch", l.launch)
				m.modGone(inst, l, "")
			case l.live == modLive && now.Sub(l.heard) >= ModPollTimeout:
				log.For("core").Warn("mod.silent", "instance", inst.Title, "launch", l.launch, "heard", l.heard)
				m.modGone(inst, l, "the loom mod stopped answering")
			}
		}
	}
	m.settleSends(now)
}

// ModsServing notes that the daemon's mod socket listens from now: the grace
// of every launch runs from here at the earliest (modsSince), since no mod
// could reach the daemon before.
func (m *Model) ModsServing() { m.modsSince = time.Now() }

// ModsStop settles every link as the daemon stops, after its mod server has
// closed, so no mod can queue what the links hold (modGone, "the loom daemon
// stopped"): what no mod took is pasted, a CLI or web message refused, what a
// mod took never pasted, and a turn's waiter told. The pastes are jobs, which the
// stop's quiesce waits for, as it waited for a first prompt's paste before
// the mod. Every launch counts as having none from now on (modsStopped).
func (m *Model) ModsStop() {
	m.modsStopped = true
	for inst, l := range m.mods {
		m.modGone(inst, l, modsStoppedWhy)
	}
	log.For("core").Info("mod.stopped", "links", len(m.mods))
}

// pastModGrace reports whether inst's launch, whose link is l, has had its
// grace: modGrace since its SessionStart or the daemon's boot, whichever is
// later. A launch that has not reported its SessionStart is still starting (a
// trust prompt, say), but only up to modStartCap from the later of l's
// creation and the boot: its hooks may never report one. A restored launch no
// scan has adopted ("") times its grace from the boot alone: a hooked one is
// adopted at its first scan, well inside the grace, so one still unadopted
// then has no hooks (its program passes its own --settings, or its folder was
// never prepared or was swept) and will never report a SessionStart.
func (m *Model) pastModGrace(inst *session.Instance, l *modLink, now time.Time) bool {
	at := m.modsSince
	if launch, _ := inst.HookLaunch(); launch == "" {
		return now.Sub(at) >= modGrace
	}
	started, ok := inst.LaunchSessionStartedAt()
	if !ok {
		if l.since.After(at) {
			at = l.since
		}
		return now.Sub(at) >= modStartCap
	}
	if started.After(at) {
		at = started
	}
	return now.Sub(at) >= modGrace
}

// ModHello records that launch's mod is live, and the module instance that
// alone may poll: the one loaded last (ModHello.Loaded), whichever hello lands
// last, so a stale instance's hello after a daemon restart is
// ErrModSuperseded and records nothing. A hello naming no load time is taken
// as the latest. The Bash calls another instance left in flight end with it
// (endOthersCalls).
func (m *Model) ModHello(launch string, h ModHello) error {
	inst := m.instByLaunch(launch)
	if inst == nil {
		return ErrModUnknownLaunch
	}
	l := m.linkFor(inst)
	if m.modsStopped {
		return nil // no mod is served any more: nothing revives
	}
	if h.Loaded != 0 && h.Loaded < l.loaded {
		return ErrModSuperseded // a stale instance, still pumping: it stops
	}
	if l.live != modLive {
		log.For("core").Info("mod.live", "instance", inst.Title, "launch", launch, "mod", h.Mod, "claude", h.Claude)
	}
	if l.poller != h.Poller && l.poller != "" {
		log.For("core").Info("mod.new_poller", "instance", inst.Title, "launch", launch, "poller", h.Poller)
	}
	if l.poller != h.Poller {
		// A new module instance counts its turns from the start, and knows
		// nothing of the old one's running turn: its state is taken as it
		// says, as no turn's start or end (resetTurn).
		var turn int64
		if h.Turns {
			turn = h.Turn
		}
		m.resetTurn(inst, l, h.Turns && h.Busy, turn)
	}
	l.live = modLive
	l.heard = time.Now()
	l.poller, l.loaded = h.Poller, h.Loaded
	l.endOthersCalls(h.Poller)
	l.recordCommands(h.Commands)
	l.agents = h.Agents
	l.canInterrupt = h.Interrupt
	l.turns = h.Turns
	if h.Turns {
		m.setTurn(inst, l, h.Busy, h.Turn)
	}
	m.replyHeld(inst, l)
	return nil
}

// ModTurn applies the turn state an inbox poll carries (setTurn), and
// answers the senders of what it holds (replyHeld). The launch and poller
// are checked as ModInbox checks them, before the link is touched.
func (m *Model) ModTurn(launch, poller string, busy bool, turn int64) error {
	inst := m.instByLaunch(launch)
	if inst == nil {
		return ErrModUnknownLaunch
	}
	l := m.linkFor(inst)
	if poller != "" && l.poller != "" && poller != l.poller {
		return ErrModSuperseded
	}
	m.setTurn(inst, l, busy, turn)
	m.replyHeld(inst, l)
	return nil
}

// ModInbox returns the messages waiting for launch's mod, and the channel a
// held poll waits on. A poll supersedes any poll still held for the launch.
// A poll proves the mod is there, so it makes the link live as a hello does:
// one judged silent while it still polled (the loop stalled past
// ModPollTimeout) would otherwise stay absent, since the mod says hello again
// only after a failed call. Once the daemon stops (ModsStop) nothing revives.
// The newest module instance wins: a poll naming another poller than the
// latest hello's is ErrModSuperseded, and pokes, stamps and revives nothing,
// so two pumps on one launch never wake each other. A poll or hello that
// names none (an older mod) is accepted.
func (m *Model) ModInbox(launch, poller string) ([]ModMessage, <-chan struct{}, error) {
	inst := m.instByLaunch(launch)
	if inst == nil {
		return nil, nil, ErrModUnknownLaunch
	}
	l := m.linkFor(inst)
	if poller != "" && l.poller != "" && poller != l.poller {
		return nil, nil, ErrModSuperseded
	}
	if l.live != modLive && !m.modsStopped {
		log.For("core").Info("mod.live", "instance", inst.Title, "launch", launch, "by", "poll")
		l.live = modLive
	}
	l.poke()
	l.heard = time.Now()
	out := make([]ModMessage, 0, len(l.outbox))
	for _, msg := range append([]*modMessage(nil), l.outbox...) {
		if msg.listable() && msg.mode != SendWhenFinished && msg.mode != "" && !l.turns {
			// Enqueued while the mod was pending; the mod that polls can't
			// take its mode. Never handed over, so never pasted either.
			l.take(msg.id)
			m.causedBy(0, func() { m.undelivered(inst, msg, predatesModesWhy) })
			continue
		}
		if l.held(msg) {
			continue // the turn's end pokes the poll (setTurn)
		}
		msg.offered = true
		if msg.agent != "" && !l.agents {
			// A mod that can't send to a subagent gets the session's copy,
			// naming the subagent (spec §5.3). Decided here, not at enqueue:
			// the hello that says what the mod can do may come later.
			msg.text, msg.agent = withSubmitter(msg.text, oldModLine(msg.agent)), ""
		}
		mm := ModMessage{ID: msg.id, Text: msg.text, AsUser: msg.asUser, Command: msg.command, Args: msg.args, Agent: msg.agent, Interrupt: msg.interrupt}
		if msg.mode == SendNextStep {
			mm.Mode, mm.Context = string(SendNextStep), msg.context
		}
		out = append(out, mm)
	}
	return out, l.wake, nil
}

// ModEvents applies what launch's mod reports.
func (m *Model) ModEvents(launch string, events []ModEvent) error {
	inst := m.instByLaunch(launch)
	if inst == nil {
		return ErrModUnknownLaunch
	}
	l := m.linkFor(inst)
	for _, ev := range events {
		switch ev.Kind {
		case "queued":
			m.modQueued(inst, l, ev.ID)
		case "started":
			log.DebugKV("core.mod.started", "instance", inst.Title, "id", ev.ID, "turn", ev.TurnID)
			m.dropUnstarted(l, ev.ID) // its turn began: it is in the transcript
		case "complete":
			if !m.interruptOutcome(inst, l, ev) {
				m.modComplete(inst, l, ev)
			}
		case "failed":
			if !m.interruptOutcome(inst, l, ev) {
				m.modFailed(inst, l, ev)
			}
		case "turn":
			m.setTurn(inst, l, ev.Busy, ev.Turn)
			m.replyHeld(inst, l)
		default:
			log.For("core").Warn("mod.unknown_event", "instance", inst.Title, "kind", ev.Kind)
		}
	}
	return nil
}

// modQueued answers the sender of the message id: a first prompt's start
// finishes (Started, carrying the Create's request), any other sender gets
// its Reply unless it had it while the message was held (replied), and one
// that waits for the turn's end is kept until it comes. A listed message
// stays listed (l.unstarted) until its turn starts.
func (m *Model) modQueued(inst *session.Instance, l *modLink, id string) {
	msg := l.take(id)
	if msg == nil {
		return // reported again: the mod's report was retried
	}
	if msg.interrupt {
		// Its Reply waits for the outcome (interruptOutcome).
		l.turning[msg.id] = msg
		return
	}
	if msg.origin == OriginFirstPrompt {
		m.causedBy(msg.cause, func() { m.deliverPromptSent(promptSent{inst: inst, owner: msg.owner}) })
		return
	}
	if msg.origin == OriginJob {
		m.noteNotice(msg.job, sched.NoticeSent, "")
		return
	}
	if !msg.replied {
		msg.replied = true
		m.reply(msg.req, Reply{ID: m.idOf(inst), Message: msg.id})
	}
	if msg.listed {
		msg.queuedAt = l.turnStarts
		l.unstarted = append(l.unstarted, msg)
	}
	// A command is kept for its run's result, which its sender always hears.
	if msg.command != "" || (msg.wait && msg.req != 0) {
		l.turning[msg.id] = msg
	}
}

// modComplete hands a waiting sender its turn's answer, and a command's
// sender its run's result (commandResult): as Answered to a sender that
// waits, else as a notice of its request. The message leaves the list, if
// its started report never came.
func (m *Model) modComplete(inst *session.Instance, l *modLink, ev ModEvent) {
	m.dropUnstarted(l, ev.ID)
	msg := l.turning[ev.ID]
	if msg == nil {
		return
	}
	delete(l.turning, ev.ID)
	if msg.command != "" {
		text := commandResult(msg.command, msg.args, ev.Text)
		if msg.wait {
			m.emit(Answered{Req: msg.req, ID: m.idOf(inst), Text: text})
			return
		}
		m.emit(Notice{Req: msg.req, Info: text})
		return
	}
	m.emit(Answered{Req: msg.req, ID: m.idOf(inst), Text: ev.Text, Reason: ev.Reason})
}

// modFailed settles a message the mod could not submit: one still in the
// outbox falls back as a modless launch's would; one Claude dropped after it
// was queued is reported (to its waiter, or to every client), never pasted,
// since it may have reached Claude after all, and stays listed as failed
// (keepFailed). A failed report means the prompt never entered Claude: a
// drop is answered before it enters, and a rejected or thrown submit never
// submitted it. So pasting one still in the outbox can't deliver it twice,
// and the rule that a message the mod took is never pasted (offered,
// modGone) does not apply here.
func (m *Model) modFailed(inst *session.Instance, l *modLink, ev ModEvent) {
	if msg := l.take(ev.ID); msg != nil {
		if msg.origin == OriginJob && msg.agent != "" {
			// The subagent could not take it: the session gets it, naming
			// the subagent and why (spec §5.3). Its fate is recorded when
			// that copy is queued.
			log.For("core").Info("mod.agent_unreachable", "instance", inst.Title, "job", msg.job, "agent", msg.agent, "why", ev.Error)
			m.enqueue(inst, &modMessage{text: withSubmitter(msg.text, unreachableLine(msg.agent, ev.Error)), origin: OriginJob, job: msg.job})
			return
		}
		m.withoutMod(inst, msg, "the loom mod could not submit it: "+ev.Error)
		return
	}
	why := "Claude dropped a message loom delivered: " + ev.Error
	if msg := m.dropUnstarted(l, ev.ID); msg != nil {
		m.keepFailed(inst, msg, why)
	}
	err := fmt.Errorf("send to %s: %s", inst.Title, why)
	if msg := l.turning[ev.ID]; msg != nil {
		delete(l.turning, ev.ID)
		if msg.command != "" {
			m.emit(Notice{Req: msg.req, Err: fmt.Errorf("send to %s: /%s failed: %s", inst.Title, msg.command, ev.Error)})
			return
		}
		m.emit(Notice{Req: msg.req, Err: err})
		return
	}
	m.emit(Notice{Err: err})
}
