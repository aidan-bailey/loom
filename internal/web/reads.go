package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/subagent"
	"github.com/aidan-bailey/loom/session/transcript"
)

// The read routes: a session's conversation (GET …/turns) and its
// worktree's diff (GET …/diff). Each is a Core request whose Reply carries
// the data; none of the data is logged.

// turnsJSON is a page of a session's conversation (transcript.Page) as the
// app reads it. A text item crosses as its tree, with its Markdown beside
// it for a client that keeps it; the app draws only the tree.
type turnsJSON struct {
	Conversation string     `json:"conversation"`
	Turns        []turnJSON `json:"turns"`
	// Earlier is the before of the page before this one: null at the start
	// of the file and on a refresh's page.
	Earlier *int64 `json:"earlier"`
	Reset   bool   `json:"reset"`
	Skipped int    `json:"skipped"`
	// Agent describes the subagent whose turns the page holds; left out
	// unless the query named one (?agent=).
	Agent *agentPageJSON `json:"agent,omitempty"`
}

// agentPageJSON is a subagent page's agent (transcript.AgentInfo). State
// is one of running, finished or unknown; Missing says the agent's
// transcript file is not there, and Started is "" without a first record.
type agentPageJSON struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	Description string         `json:"description"`
	Teammate    bool           `json:"teammate"`
	State       agentPageState `json:"state"`
	Started     string         `json:"started"`
	Missing     bool           `json:"missing"`
}

type turnJSON struct {
	ID      int64      `json:"id"`
	At      string     `json:"at"`
	From    turnFrom   `json:"from"`
	Name    string     `json:"name"`
	Text    string     `json:"text"`
	Cut     bool       `json:"cut"`
	Command bool       `json:"command"`
	Partial bool       `json:"partial"`
	Items   []itemJSON `json:"items"`
}

// itemJSON is one item of a turn. Its fields follow its kind: a text item
// has blocks, text and truncated (the tree the app draws, and the Markdown
// as Claude wrote it for a client that keeps it, which the app never
// draws), a thinking item text and truncated (plain text, never a tree), a
// steps item total, failed and steps, a note text and error; each has at.
type itemJSON struct {
	Kind      itemKind   `json:"kind"`
	At        string     `json:"at"`
	Blocks    []*mdNode  `json:"blocks,omitempty"`
	Truncated bool       `json:"truncated,omitempty"`
	Text      string     `json:"text,omitempty"`
	Error     bool       `json:"error,omitempty"`
	Total     int        `json:"total,omitempty"`
	Failed    int        `json:"failed,omitempty"`
	Steps     []stepJSON `json:"steps,omitempty"`
}

// stepJSON is one tool step. Agent is the subagent an Agent/Task step
// launched, omitted when none was found; Finished says it has ended.
type stepJSON struct {
	Tool     string    `json:"tool"`
	Summary  string    `json:"summary"`
	At       string    `json:"at"`
	State    stepState `json:"state"`
	Agent    string    `json:"agent,omitempty"`
	Finished bool      `json:"finished"`
}

// patchJSON is a session's diff (git.Patch) as the app reads it. Head is the
// session branch's tip when it was read, which a land may name to land only
// that commit; Against is what the files diff the worktree against.
type patchJSON struct {
	Base    string      `json:"base"`
	Head    string      `json:"head"`
	Against diffAgainst `json:"against"`
	Files   []fileJSON  `json:"files"`
}

type fileJSON struct {
	Path    string      `json:"path"`
	OldPath string      `json:"old_path"`
	Status  fileStatus  `json:"status"`
	Binary  bool        `json:"binary"`
	Added   int         `json:"added"`
	Removed int         `json:"removed"`
	Hunks   []hunkJSON  `json:"hunks"`
	Omitted fileOmitted `json:"omitted"`
}

type hunkJSON struct {
	Header string   `json:"header"`
	Lines  []string `json:"lines"`
	Cut    []int    `json:"cut"`
}

// stamp is t in RFC 3339, in UTC, and "" for the zero time.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// turnsOf is a page as the app reads it, each text item parsed into its
// tree (buildTree) and its Markdown kept beside it.
func turnsOf(p transcript.Page) turnsJSON {
	out := turnsJSON{Conversation: p.Conversation, Turns: make([]turnJSON, 0, len(p.Turns)), Reset: p.Reset, Skipped: p.Skipped}
	if p.Earlier > 0 {
		earlier := p.Earlier
		out.Earlier = &earlier
	}
	if a := p.Agent; a != nil {
		out.Agent = &agentPageJSON{
			ID: a.ID, Type: a.Type, Description: a.Description, Teammate: a.Teammate,
			State: agentPageState(a.State), Started: stamp(a.Started), Missing: a.Missing,
		}
	}
	for _, t := range p.Turns {
		tj := turnJSON{
			ID: t.ID, At: stamp(t.At), From: turnFrom(t.From), Name: t.Name, Text: t.Text,
			Cut: t.Cut, Command: t.Command, Partial: t.Partial, Items: make([]itemJSON, 0, len(t.Items)),
		}
		for _, it := range t.Items {
			ij := itemJSON{Kind: itemKind(it.Kind), At: stamp(it.At)}
			switch it.Kind {
			case transcript.KindText:
				var cut bool
				ij.Blocks, cut = buildTree(it.Text)
				ij.Truncated = cut || it.Cut
				ij.Text = it.Text
			case transcript.KindSteps:
				ij.Total, ij.Failed = it.Total, it.Failed
				ij.Steps = make([]stepJSON, 0, len(it.Steps))
				for _, s := range it.Steps {
					ij.Steps = append(ij.Steps, stepJSON{
						Tool: s.Tool, Summary: s.Summary, At: stamp(s.At), State: stepState(s.State),
						Agent: s.Agent, Finished: s.Finished,
					})
				}
			case transcript.KindThinking:
				ij.Text, ij.Truncated = it.Text, it.Cut
			case transcript.KindNote:
				ij.Text, ij.Error = it.Text, it.Error
			}
			tj.Items = append(tj.Items, ij)
		}
		out.Turns = append(out.Turns, tj)
	}
	return out
}

// patchOf is a patch as the app reads it, with every list non-null.
func patchOf(p git.Patch) patchJSON {
	out := patchJSON{Base: p.Base, Head: p.Head, Against: diffAgainst(p.Against), Files: make([]fileJSON, 0, len(p.Files))}
	for _, f := range p.Files {
		fj := fileJSON{
			Path: f.Path, OldPath: f.OldPath, Status: fileStatus(f.Status), Binary: f.Binary,
			Added: f.Added, Removed: f.Removed, Omitted: fileOmitted(f.Omitted), Hunks: make([]hunkJSON, 0, len(f.Hunks)),
		}
		for _, h := range f.Hunks {
			hj := hunkJSON{Header: h.Header, Lines: h.Lines, Cut: h.Cut}
			if hj.Lines == nil {
				hj.Lines = []string{}
			}
			if hj.Cut == nil {
				hj.Cut = []int{}
			}
			fj.Hunks = append(fj.Hunks, hj)
		}
		out.Files = append(out.Files, fj)
	}
	return out
}

// isWorkspaceTerminal reports whether the session is a workspace terminal,
// which is no session of the app's.
func (l *Layer) isWorkspaceTerminal(id core.InstanceID) bool {
	v, _ := l.client.View(id)
	return v.IsWorkspaceTerminal
}

// readSession is the session a read route names, answered 404 when the
// path names none or a workspace terminal, which is no session of the
// app's.
func (l *Layer) readSession(w http.ResponseWriter, r *http.Request, a *actionLog) (core.InstanceID, bool) {
	id, ok := l.sessionFromPath(w, r, *a)
	if !ok {
		return 0, false
	}
	a.sessionID = id
	if l.isWorkspaceTerminal(id) {
		l.refuse(w, *a, http.StatusNotFound, "no such session")
		return 0, false
	}
	return id, true
}

// readAnswering makes a read request (readReply) and answers its failures with fail: the model's
// refusal with its status, 504 when the model did not answer within
// replyWait.
func (l *Layer) readAnswering(w http.ResponseWriter, r *http.Request, a actionLog, send func(req core.ReqID), fail func(http.ResponseWriter, actionLog, int, string)) (core.Reply, bool) {
	reply, err := l.readReply(r.Context(), a.device, send)
	if err != nil {
		status, msg := errStatus(err)
		fail(w, a, status, msg)
		return core.Reply{}, false
	}
	return reply, true
}

// readReply makes the read request send names, waits for its Reply and stops
// tracking the request (reqs.drop). Its error is the model's own, or a
// *statusError 504 when replyWait ran out.
func (l *Layer) readReply(ctx context.Context, device string, send func(req core.ReqID)) (core.Reply, error) {
	req := l.reqs.next()
	defer l.reqs.drop(req)
	send(req)
	reply, _, done := l.reqs.wait(ctx, req, device)
	switch {
	case !done:
		return core.Reply{}, &statusError{http.StatusGatewayTimeout, "loom did not answer in time"}
	case reply.Err != nil:
		return core.Reply{}, reply.Err
	}
	return reply, nil
}

// turnsParams is GET /api/v1/sessions/{id}/turns's query.
type turnsParams struct {
	Conversation string `query:"conversation"`
	Before       string `query:"before"`
	After        string `query:"after"`
	Agent        string `query:"agent"`
	Of           string `query:"of"`
}

// readTurns answers GET /api/v1/sessions/{id}/turns: a page of the
// session's conversation, as the query's conversation, before and after
// ask.
func (l *Layer) readTurns(c *call, p turnsParams) (turnsJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return turnsJSON{}, err
	}
	q, err := turnsQuery(p)
	if err != nil {
		return turnsJSON{}, &statusError{http.StatusBadRequest, err.Error()}
	}
	reply, err := c.read(func(req core.ReqID) { l.client.ReadTurns(id, q, req) })
	if err != nil {
		return turnsJSON{}, err
	}
	return turnsOf(reply.Turns), nil
}

// turnsQuery reads the turns route's query: before and after are byte
// offsets, and at most one of them is set; agent, when not empty, is a
// subagent's id (subagent.ValidAgentID), whose own turns are read in
// place of the conversation's; of, when not empty, is a conversation id
// (transcript.ValidConversationID) from the chats index, read in place of
// the one the session's launch named.
func turnsQuery(p turnsParams) (transcript.Query, error) {
	q := transcript.Query{Conversation: p.Conversation, Agent: p.Agent, Of: p.Of}
	if q.Agent != "" && !subagent.ValidAgentID(q.Agent) {
		return transcript.Query{}, fmt.Errorf("agent %q: not an agent id", q.Agent)
	}
	if q.Of != "" && !transcript.ValidConversationID(q.Of) {
		return transcript.Query{}, fmt.Errorf("of %q: not a conversation id", q.Of)
	}
	for _, c := range []struct {
		name  string
		value string
		to    *int64
	}{{"before", p.Before, &q.Before}, {"after", p.After, &q.After}} {
		if c.value == "" {
			continue
		}
		n, err := strconv.ParseInt(c.value, 10, 64)
		if err != nil || n < 0 {
			return transcript.Query{}, fmt.Errorf("%s %q: want a byte offset", c.name, c.value)
		}
		*c.to = n
	}
	if q.Before > 0 && q.After > 0 {
		return transcript.Query{}, errors.New("before and after: give at most one")
	}
	return q, nil
}

// diffAgainst is what the diff route diffs the worktree against: base (also
// "") or head (git.DiffAgainst).
type diffAgainst string

// diffParams is GET /api/v1/sessions/{id}/diff's query.
type diffParams struct {
	Against diffAgainst `query:"against"`
}

// readDiff answers GET /api/v1/sessions/{id}/diff: the session's worktree
// diff, file by file, against its base commit or, with against=head, its
// branch's head. An against that is neither is 400 before the model is asked.
func (l *Layer) readDiff(c *call, p diffParams) (patchJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return patchJSON{}, err
	}
	against, ok := git.DiffAgainst(p.Against).Normal()
	if !ok {
		return patchJSON{}, &statusError{http.StatusBadRequest, fmt.Sprintf("against %q: want %s or %s", p.Against, git.AgainstBase, git.AgainstHead)}
	}
	reply, err := c.read(func(req core.ReqID) { l.client.ReadDiff(id, against, req) })
	if err != nil {
		return patchJSON{}, err
	}
	return patchOf(reply.Diff), nil
}

// commandsJSON is a session's slash commands as the integration route reads
// them: the commands Claude lists, in its order, and when the list last
// changed (the mod posts only on a change, so not when it last checked).
type commandsJSON struct {
	Commands []commandJSON `json:"commands"`
	At       string        `json:"at"`
}

// commandJSON is one listed command: where it comes from, what it takes from
// a chat, and, when send would refuse it, why.
type commandJSON struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Source      commandSource `json:"source"`
	Plugin      string        `json:"plugin"`
	Args        commandArgs   `json:"args"`
	Runnable    bool          `json:"runnable"`
	Refusal     string        `json:"refusal"`
}

// commandsJSONOf is a view as the route answers it, its list never null.
func commandsJSONOf(v core.CommandsView) commandsJSON {
	out := commandsJSON{Commands: make([]commandJSON, 0, len(v.Entries)), At: stamp(v.At)}
	for _, e := range v.Entries {
		out.Commands = append(out.Commands, commandJSON{
			Name: e.Name, Description: e.Description, Source: commandSource(e.Source), Plugin: e.Plugin,
			Args: commandArgs(e.Args), Runnable: e.Runnable, Refusal: e.Refusal,
		})
	}
	return out
}

// readCommands answers GET /api/v1/sessions/{id}/commands: the slash
// commands the session's Claude lists, as the model labels them.
func (l *Layer) readCommands(c *call, _ struct{}) (commandsJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return commandsJSON{}, err
	}
	reply, err := c.read(func(req core.ReqID) { l.client.ReadCommands(id, req) })
	if err != nil {
		return commandsJSON{}, err
	}
	return commandsJSONOf(reply.Commands), nil
}

// getSession answers GET /api/v1/sessions/{id}: the object the stream's
// snapshot carries for the session, with its jobs. It is built from the model's
// replica, not the hub's copy: the hub learns of a session from the drain a
// moment after the replica does, and a caller that has just created a session
// must find it.
func (l *Layer) getSession(c *call, _ struct{}) (sessionJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return sessionJSON{}, err
	}
	for _, w := range l.client.Workspaces() {
		for _, v := range l.client.Views(w.ID) {
			if v.ID != id {
				continue
			}
			l.hub.mu.Lock()
			defer l.hub.mu.Unlock()
			return l.hub.fleet.withJobs(sessionOf(w.ID, v)), nil
		}
	}
	return sessionJSON{}, &statusError{http.StatusNotFound, "no such session"}
}

// workspaceEntryJSON is what a caller can name a workspace by: its registered
// name, and the label the daemon shows it under.
type workspaceEntryJSON struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// workspaceListJSON is GET /api/v1/workspaces's answer, a JSON array.
type workspaceListJSON []workspaceEntryJSON

// listWorkspaces answers GET /api/v1/workspaces: the registered workspaces the
// daemon serves, in registry order, after rereading the registry. A registry
// that can't be read is a fixed 503 (the model's error can carry a path).
func (l *Layer) listWorkspaces(_ *call, _ struct{}) (workspaceListJSON, error) {
	if err := l.client.ReloadRegistry(); err != nil {
		return nil, &statusError{http.StatusServiceUnavailable, "the workspace registry could not be read"}
	}
	served := l.client.Workspaces()
	out := workspaceListJSON{}
	for _, def := range l.client.Registry().Workspaces {
		if view, ok := servedFor(def, served); ok {
			out = append(out, workspaceEntryJSON{Name: def.Name, Label: view.Label})
		}
	}
	return out, nil
}
