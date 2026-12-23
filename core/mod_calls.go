package core

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
)

// jobCall matches a `loom job submit` or `loom job run` in a Bash command
// (claudemod.JobCallPattern): each match is one submit a call may account for
// when the submission doesn't name its command (subagent job results spec
// §5.2).
var jobCall = regexp.MustCompile(claudemod.JobCallPattern)

const (
	// maxModCalls caps the calls a link keeps: past it an ended one goes
	// first, then the oldest, such as a call whose ended report never came.
	maxModCalls = 256
	// endedCallKept is how long a link keeps a call after its end. A call that
	// runs in the background ends for the mod as it starts, before its `loom
	// job` has submitted anything.
	endedCallKept = time.Hour
	// callSpare is how far outside a call's run the shell of a submission may
	// have started and still be that call's: the two times are read by two
	// processes, and the calls are reported over a socket.
	callSpare = 2 * time.Second
)

// ModCall is a Bash call the loom mod reports while it runs (POST /v1/calls):
// its tool_use_id ("" when Claude gave the mod none, which names no call), the
// subagent it runs in (Claude's agentId; "" on the main loop) and its command.
// The mod reports only commands that match claudemod.JobCallPattern.
type ModCall struct {
	ID      string `json:"id"`
	Agent   string `json:"agent,omitempty"`
	Command string `json:"command"`
	// Model is the session's model as Claude's session info gives it
	// ($.session.model(): the main loop's, as /model shows it); "" from an
	// older mod or when the mod couldn't read it. A feedback note records it.
	Model string `json:"model,omitempty"`
}

// reportedCall is a call a link keeps, in flight or ended: uses is how many
// submits without a text it may still account for, one per match of jobCall in
// its command, and unquoted is its command as the shell reads it (unquoted).
// poller is the module instance that reported it. began and ended are when its
// reports came to the daemon; ended is zero while it runs. Both are wall-clock
// times with no monotonic reading (Round(0)), as the start of a shell is that
// they are compared with: Go's monotonic clock stands still while the host
// sleeps.
type reportedCall struct {
	ModCall
	poller       string
	uses         int
	unquoted     string
	began, ended time.Time
}

// ModCall records a call launch's mod reports starting, or marks it ended: it
// is kept for endedCallKept after that. at is when the report came, on the wall
// clock with no monotonic reading, which can be well before the model gets to
// it. A call already recorded stays as it is (a retried report; a call with no
// ID is never taken for one), and a command with no match is not kept. poller
// is as ModAsk's: another than the latest hello's is ErrModSuperseded.
func (m *Model) ModCall(launch, poller string, c ModCall, ended bool, at time.Time) error {
	inst, l, err := m.askLink(launch, poller)
	if err != nil {
		return err
	}
	l.calls = slices.DeleteFunc(l.calls, func(x *reportedCall) bool { return x.forgotten(at) })
	i := slices.IndexFunc(l.calls, func(x *reportedCall) bool { return x.is(c) })
	switch {
	case ended:
		if i >= 0 && l.calls[i].ended.IsZero() {
			l.calls[i].ended = at
		}
		return nil
	case i >= 0 && c.ID != "":
		return nil
	}
	uses := len(jobCall.FindAllStringIndex(c.Command, -1))
	if uses == 0 {
		return nil
	}
	if len(l.calls) >= maxModCalls {
		drop := max(0, slices.IndexFunc(l.calls, func(x *reportedCall) bool { return !x.ended.IsZero() }))
		log.For("core").Info("mod.call_dropped", "instance", inst.Title, "call", l.calls[drop].ID)
		l.calls = slices.Delete(l.calls, drop, drop+1)
	}
	l.calls = append(l.calls, &reportedCall{ModCall: c, uses: uses, unquoted: unquoted(c.Command), poller: poller, began: at})
	return nil
}

// is reports whether r, as the mod reports it, is this call: the one with its
// ID. A report with none is of a call with none that is in flight and has its
// agent and command. Which of several such calls it is doesn't matter: they
// are one agent's, and between them count for the same shells.
func (c *reportedCall) is(r ModCall) bool {
	if r.ID != "" {
		return c.ID == r.ID
	}
	return c.ID == "" && c.ended.IsZero() && c.Agent == r.Agent && c.Command == r.Command
}

// endOthersCalls marks the calls in flight that a module instance other than
// poller reported as ended now: poller's hello has replaced that instance, so
// its report of their ends would be ErrModSuperseded.
func (l *modLink) endOthersCalls(poller string) {
	now := time.Now().Round(0)
	for _, c := range l.calls {
		if c.poller != poller && c.ended.IsZero() {
			c.ended = now
		}
	}
}

// forgotten reports whether the call ended more than endedCallKept before now.
func (c *reportedCall) forgotten(now time.Time) bool {
	return !c.ended.IsZero() && now.Sub(c.ended) > endedCallKept
}

// ranAt reports whether a shell that started at start can be the call's: the
// call was running then, with callSpare on either side.
func (c *reportedCall) ranAt(start time.Time) bool {
	return !start.Before(c.began.Add(-callSpare)) && (c.ended.IsZero() || !start.After(c.ended.Add(callSpare)))
}

// callsOf is the calls reported on launch's link, oldest first; none when no
// served session's current link is that launch's, so a link for an earlier
// launch is never consulted.
func (m *Model) callsOf(launch string) []*reportedCall {
	inst := m.instByLaunch(launch)
	if inst == nil {
		return nil
	}
	l := m.mods[inst]
	if l == nil || l.launch != launch {
		return nil
	}
	return l.calls
}

// submitter is who submitted s from launch, as of now: the subagent ("" for
// the main conversation, or when loom can't tell), and the route that says
// which of these it is (RouteAgent, RouteMain or RouteUnknown).
//
// A submission that names its Bash command (Submit.Caller) came from a call of
// exactly that text which was running when its shell started (ranAt). The CLI
// gives that as a time, not as an age, so how long the request waited doesn't
// count. When every such call is one agent's, or all are the main
// conversation's, that is who submitted; none, or calls of several, is
// RouteUnknown. It never falls back to the argv then: that could only name an
// agent that did not submit it.
//
// One without falls to attribution, and spend is the call it used, whose use
// the caller spends once the job is saved; a match by text spends none.
func (m *Model) submitter(launch string, s sched.Submit, now time.Time) (agent string, route JobRoute, spend *reportedCall) {
	var found *reportedCall
	if s.Caller == nil || s.Caller.Command == "" {
		found = m.attribution(launch, s.Argv)
		spend = found
	} else {
		start := time.UnixMilli(s.Caller.StartedMS)
		for _, c := range m.callsOf(launch) {
			if c.Command != s.Caller.Command || c.forgotten(now) || !c.ranAt(start) {
				continue
			}
			if found != nil && found.Agent != c.Agent {
				return "", RouteUnknown, nil
			}
			found = c
		}
	}
	switch {
	case found == nil:
		return "", RouteUnknown, nil
	case found.Agent == "":
		return "", RouteMain, spend
	}
	return found.Agent, RouteAgent, spend
}

// attribution is the reported call that ran argv, for a submission that names
// no Bash command (submitter) and for a feedback note: the one call in flight
// on launch's link whose command holds every element of argv, as written or
// unquoted, and has a use left. nil when none does, or more than one could
// have made it: the job then reports to the session (spec §5.2). The caller
// spends the use once the job is saved.
func (m *Model) attribution(launch string, argv []string) *reportedCall {
	var found *reportedCall
	for _, c := range m.callsOf(launch) {
		if !c.ended.IsZero() || c.uses == 0 || !c.holdsAll(argv) {
			continue
		}
		if found != nil {
			return nil
		}
		found = c
	}
	return found
}

// holdsAll reports whether the call's command contains every element of
// argv, each as written or as the shell unquotes it: the shell removes the
// quotes before loom sees argv, so `sh -c 'a '"'"'b'` submits `a 'b`,
// which only the unquoted command holds. The command as written still
// counts, for what unquoted can't read ($'…').
func (c *reportedCall) holdsAll(argv []string) bool {
	for _, a := range argv {
		if !strings.Contains(c.Command, a) && !strings.Contains(c.unquoted, a) {
			return false
		}
	}
	return true
}

// hereDoc matches a here-document operator at its start, capturing the dash
// of <<- and the delimiter in whichever quotes it has.
var hereDoc = regexp.MustCompile(`^<<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([^\s;&|<>()'"\\]+))`)

// unquoted is command with the shell's quote removal applied and nothing
// expanded: single quotes dropped with their content kept as is, double
// quotes dropped with a backslash before $ ` " \ or a newline, and outside
// quotes every backslash dropped (a backslash-newline whole). A comment, and
// the body of a here document, is copied as written, since the shell removes
// no quotes there: an apostrophe in one would otherwise open a quote that
// swallows the submit after it. It reads no $'…' quoting, and an unclosed
// quote runs to the end.
func unquoted(command string) string {
	var b strings.Builder
	var docs []hereDocOp // the here documents whose bodies start at the next newline
	inWord := false      // a # inside a word starts no comment
	for i := 0; i < len(command); {
		ch := command[i]
		switch {
		case ch == '\\' && i+1 < len(command):
			if command[i+1] != '\n' {
				b.WriteByte(command[i+1])
				inWord = true
			}
			i += 2
		case ch == '\'':
			end := strings.IndexByte(command[i+1:], '\'')
			if end < 0 {
				b.WriteString(command[i+1:])
				return b.String()
			}
			b.WriteString(command[i+1 : i+1+end])
			i += end + 2
			inWord = true
		case ch == '"':
			i = doubleQuoted(&b, command, i+1)
			inWord = true
		case ch == '#' && !inWord:
			end := strings.IndexByte(command[i:], '\n')
			if end < 0 {
				end = len(command) - i
			}
			b.WriteString(command[i : i+end])
			i += end
		case strings.HasPrefix(command[i:], "<<"):
			op := hereDoc.FindStringSubmatch(command[i:])
			if op == nil { // no delimiter, as in a here string (<<<): skip both, or the second reads as an operator
				b.WriteString("<<")
				i += 2
				break
			}
			docs = append(docs, hereDocOp{delim: op[2] + op[3] + op[4], tabs: op[1] == "-"})
			b.WriteString(op[0])
			i += len(op[0])
			inWord = false
		case ch == '\n' && len(docs) > 0:
			b.WriteByte('\n')
			i = hereBodies(&b, command, i+1, docs)
			docs = nil
			inWord = false
		default:
			b.WriteByte(ch)
			i++
			inWord = !strings.ContainsRune(" \t\n;&|()<>", rune(ch))
		}
	}
	return b.String()
}

// doubleQuoted writes the double-quoted text that starts at command[i],
// unquoted, and returns the index past its closing quote.
func doubleQuoted(b *strings.Builder, command string, i int) int {
	for i < len(command) {
		ch := command[i]
		switch {
		case ch == '\\' && i+1 < len(command) && strings.IndexByte("$`\"\\\n", command[i+1]) >= 0:
			if command[i+1] != '\n' {
				b.WriteByte(command[i+1])
			}
			i += 2
		case ch == '"':
			return i + 1
		default:
			b.WriteByte(ch)
			i++
		}
	}
	return i
}

// hereDocOp is a here-document operator: its delimiter, and whether it was
// <<-, whose delimiter line may start with tabs.
type hereDocOp struct {
	delim string
	tabs  bool
}

// hereBodies copies, as written, the bodies of docs in turn, each through its
// delimiter line, from command[i], the start of the line after their
// operators, and returns the index past the last.
func hereBodies(b *strings.Builder, command string, i int, docs []hereDocOp) int {
	for _, doc := range docs {
		for i < len(command) {
			end := strings.IndexByte(command[i:], '\n')
			if end < 0 {
				end = len(command) - i
			}
			line := command[i : i+end]
			b.WriteString(line)
			i += end
			if i < len(command) {
				b.WriteByte('\n')
				i++
			}
			if doc.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == doc.delim {
				break
			}
		}
	}
	return i
}
