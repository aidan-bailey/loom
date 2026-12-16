package web

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/launch"
)

const (
	// maxReplyBytes is the longest reply a device may send a session, and
	// maxPromptBytes the longest first prompt of a new one.
	maxReplyBytes  = 64 << 10
	maxPromptBytes = 64 << 10
	// maxIDValue is the largest ID a request may name: IDs are JSON numbers,
	// exact in JavaScript up to 53 bits.
	maxIDValue = 1<<53 - 1
)

// noticesJSON is the body of an action that worked: the notices it raised.
type noticesJSON struct {
	Notices []noticeJSON `json:"notices"`
}

// createdJSON is the body of a create that worked.
type createdJSON struct {
	ID      core.InstanceID `json:"id"`
	Notices []noticeJSON    `json:"notices"`
}

// actionLog names one action for the log: who did what to which session.
type actionLog struct {
	device    string
	name      string
	sessionID core.InstanceID
	worker    string
}

// attrs are the log line's attributes for an action that ended as result:
// the device, the action, the session and the result, and the worker's ID
// when the action is a worker's (never a token).
func (a actionLog) attrs(result string) []any {
	attrs := []any{"device", a.device, "action", a.name, "session", uint64(a.sessionID), "result", result}
	if a.worker != "" {
		attrs = append(attrs, "worker", a.worker)
	}
	return attrs
}

// record logs the action with how it ended: the HTTP status it answered and
// a word or the refusal's text. Every answer a route gives, one that worked
// or one the layer or the model refused, comes through here or refuse, so the
// log holds the device, the action, the session and the result of each, in
// one format ("<status> <what>").
func (l *Layer) record(a actionLog, status int, what string) {
	result := fmt.Sprintf("%d %s", status, what)
	if l.onAction != nil {
		l.onAction(a, result)
		return
	}
	log.For("web").Info("web.action", a.attrs(result)...)
}

// refuse records the action's refusal and answers it with msg.
func (l *Layer) refuse(w http.ResponseWriter, a actionLog, status int, msg string) {
	l.record(a, status, msg)
	writeError(w, status, msg)
}

// modelStatus is the HTTP status a failed request earns: the session or the
// device is not there (404, 401), the daemon can't take the request (503), or
// the model refused or failed it, in words of its own (409).
func modelStatus(err error) int {
	switch {
	case errors.Is(err, core.ErrNoSession):
		return http.StatusNotFound
	case errors.Is(err, core.ErrNoDevice):
		return http.StatusUnauthorized
	case errors.Is(err, core.ErrUnavailable), errors.Is(err, core.ErrWebOff):
		return http.StatusServiceUnavailable
	}
	return http.StatusConflict
}

// pathSession is the session the path names: a decimal ID the model serves.
func (l *Layer) pathSession(r *http.Request) (core.InstanceID, bool) {
	n, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err == nil && n != 0 && n <= maxIDValue {
		if _, ok := l.client.View(core.InstanceID(n)); ok {
			return core.InstanceID(n), true
		}
	}
	return 0, false
}

// sessionFromPath is the session the path names, answered 404 when the path
// holds no decimal ID the model serves.
func (l *Layer) sessionFromPath(w http.ResponseWriter, r *http.Request, a actionLog) (core.InstanceID, bool) {
	if id, ok := l.pathSession(r); ok {
		return id, true
	}
	l.refuse(w, a, http.StatusNotFound, "no such session")
	return 0, false
}

// settle is the outcome rule of an action's request, which act and
// actCreated share: not done is errPending (the outcome follows on the
// device's stream), after the notices it was given, which are those raised
// before the request, go to the device's stream; a Reply error is returned,
// after the notices beside it that do not repeat it go to the device's
// stream; otherwise the notices are kept among the hub's recent ones and
// returned, never nil.
func (l *Layer) settle(device string, reply core.Reply, notes []noticeJSON, done bool) ([]noticeJSON, error) {
	switch {
	case !done:
		for _, n := range notes {
			l.reqs.stream(device, n)
		}
		return nil, errPending
	case reply.Err != nil:
		text := reply.Err.Error()
		for _, n := range notes {
			if n.Text != text {
				l.reqs.stream(device, n)
			}
		}
		return nil, reply.Err
	}
	l.keepNotices(notes)
	return nonNil(notes), nil
}

// keepNotices keeps the notices a response carries among the hub's recent
// ones, which the stream's snapshot sends, so a response the phone never got
// loses none (a kill's stash SHA above all). It is not for a notice that went
// to the stream, which the hub kept already.
func (l *Layer) keepNotices(notes []noticeJSON) {
	if l.hub != nil {
		l.hub.keep(notes)
	}
}

// nonNil is notes, as an empty list rather than null when there are none.
func nonNil(notes []noticeJSON) []noticeJSON {
	if notes == nil {
		return []noticeJSON{}
	}
	return notes
}

// sessionOp is the typed handler of a lifecycle request that names only the session: pause, resume, kill and push.
func (l *Layer) sessionOp(op func(core.Core, core.InstanceID, core.ReqID)) func(c *call, _ struct{}) (noticesJSON, error) {
	return func(c *call, _ struct{}) (noticesJSON, error) {
		id, err := c.session()
		if err != nil {
			return noticesJSON{}, err
		}
		return c.act(func(req core.ReqID) {
			op(l.client, id, req)
		})
	}
}

// landedJSON is a land's answer: the base branch, its tip after landing and
// whether the branch was already on it, with the request's notices.
type landedJSON struct {
	Base    string       `json:"base"`
	Head    string       `json:"head"`
	Already bool         `json:"already"`
	Notices []noticeJSON `json:"notices"`
}

// landBody is POST /api/v1/sessions/{id}/land's optional body. Head is the
// head the diff answered, the tip the owner reviewed; "" lands whatever the
// tip is.
type landBody struct {
	Head string `json:"head"`
}

// isFullSHA reports whether s is a full commit SHA as git prints it: 40
// (SHA-1) or 64 (SHA-256) lowercase hex characters.
func isFullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// landSession lands the session's branch on its local base branch; with a
// head, only while the branch's tip is still that commit (core.Land).
func (l *Layer) landSession(c *call, body landBody) (landedJSON, error) {
	id, err := c.session()
	if err != nil {
		return landedJSON{}, err
	}
	if body.Head != "" && !isFullSHA(body.Head) {
		return landedJSON{}, &statusError{http.StatusBadRequest, "head: want the full SHA the diff answered, 40 or 64 lowercase hex characters"}
	}
	notes, reply, err := c.request(func(req core.ReqID) { l.client.Land(id, body.Head, req) })
	if err != nil {
		return landedJSON{}, err
	}
	return landedJSON{Base: reply.Landing.Base, Head: reply.Landing.Head, Already: reply.Landing.Already, Notices: notes}, nil
}

// pushedJSON is a push now's answer: the branch and the full SHA pushed to
// origin, with the request's notices.
type pushedJSON struct {
	Branch  string       `json:"branch"`
	Head    string       `json:"head"`
	Notices []noticeJSON `json:"notices"`
}

// pushSession pushes the session branch's committed tip to origin (push
// now), answering what it pushed.
func (l *Layer) pushSession(c *call, _ struct{}) (pushedJSON, error) {
	id, err := c.session()
	if err != nil {
		return pushedJSON{}, err
	}
	notes, reply, err := c.request(func(req core.ReqID) { l.client.Push(id, req) })
	if err != nil {
		return pushedJSON{}, err
	}
	return pushedJSON{Branch: reply.Pushed.Branch, Head: reply.Pushed.Head, Notices: notes}, nil
}

// interruptedJSON is an interrupt's answer: whether a turn was cut, with the
// request's notices.
type interruptedJSON struct {
	Interrupted bool         `json:"interrupted"`
	Notices     []noticeJSON `json:"notices"`
}

// interruptSession cuts the session's running turn through its loom mod.
func (l *Layer) interruptSession(c *call, _ struct{}) (interruptedJSON, error) {
	id, err := c.session()
	if err != nil {
		return interruptedJSON{}, err
	}
	notes, reply, err := c.request(func(req core.ReqID) { l.client.Interrupt(id, req) })
	if err != nil {
		return interruptedJSON{}, err
	}
	return interruptedJSON{Interrupted: reply.Interrupted, Notices: notes}, nil
}

// sendBody is POST /api/v1/sessions/{id}/send. Mode is when the message
// reaches Claude while its main turn runs; "" is when_finished.
type sendBody struct {
	Text string   `json:"text"`
	Mode sendMode `json:"mode"`
}

// sendJSON is a send's answer: the ID of the message it delivered, which
// names it in the session's undelivered list and its message routes, and the
// request's notices. The ID is "" when the model's reply names none.
type sendJSON struct {
	ID      string       `json:"id"`
	Notices []noticeJSON `json:"notices"`
}

// sendReply sends the device's reply to the session through the loom mod
// (core.OriginWeb: the person's own words, no "From" line). The model checks
// the mode against the message and the mod (core.Send).
func (l *Layer) sendReply(c *call, body sendBody) (sendJSON, error) {
	id, err := c.session()
	if err != nil {
		return sendJSON{}, err
	}
	text := strings.TrimSpace(body.Text)
	if text == "" || len(text) > maxReplyBytes {
		return sendJSON{}, &statusError{http.StatusBadRequest, fmt.Sprintf("text: want 1 to %d bytes", maxReplyBytes)}
	}
	switch core.SendMode(body.Mode) {
	case "", core.SendWhenFinished, core.SendNextStep, core.SendNow:
	default:
		return sendJSON{}, &statusError{http.StatusBadRequest, "mode: want when_finished, next_step or now"}
	}
	notes, reply, err := c.request(func(req core.ReqID) {
		l.client.Send(id, core.Message{Text: text, Origin: core.OriginWeb, Mode: core.SendMode(body.Mode)}, req)
	})
	if err != nil {
		return sendJSON{}, err
	}
	return sendJSON{ID: reply.Message, Notices: notes}, nil
}

// mergeBody is POST /api/v1/sessions/{id}/merge.
type mergeBody struct {
	Source core.InstanceID `json:"source"`
}

// mergeInto merges the source session into the one in the URL, as the TUI's
// picker does; the model checks both (admit).
func (l *Layer) mergeInto(c *call, body mergeBody) (noticesJSON, error) {
	id, err := c.session()
	if err != nil {
		return noticesJSON{}, err
	}
	if body.Source == 0 || body.Source > maxIDValue {
		return noticesJSON{}, &statusError{http.StatusBadRequest, "source: want a session ID"}
	}
	if _, ok := l.client.View(body.Source); !ok {
		return noticesJSON{}, &statusError{http.StatusNotFound, "source: no such session"}
	}
	return c.act(func(req core.ReqID) {
		l.client.Merge(id, body.Source, req)
	})
}

// statusError is a refusal that knows its HTTP status.
type statusError struct {
	status int
	msg    string
}

// createBody is POST /api/v1/sessions: the overrides are optional.
type createBody struct {
	// Workspace is a served workspace's ID as a JSON number or a registered
	// workspace's name as a JSON string (workspaceOf).
	Workspace      json.RawMessage `json:"workspace"`
	Title          string          `json:"title"`
	Prompt         string          `json:"prompt"`
	Account        string          `json:"account"`
	Model          string          `json:"model"`
	PermissionMode string          `json:"permission_mode"`
	Effort         string          `json:"effort"`
	// MCPServers are the MCP servers of the session's Claude config: secrets,
	// which no log, error or notice of this layer holds.
	MCPServers map[string]mcpServerJSON `json:"mcp_servers,omitempty"`
	// Branch is an existing branch, local or on origin, to start the session
	// on instead of cutting a new one; "" cuts a new one (prepareBranch).
	Branch string `json:"branch,omitempty"`
	// Instructions is text loom puts in the session's system prompt at every
	// launch, for a Claude program only; "" for none. No log, error or
	// notice of this layer holds it.
	Instructions string `json:"instructions,omitempty"`
}

// prepareBranch readies a create's existing branch in ws (git.PrepareBranch)
// and answers its refusal: a workspace with no repository, a bad name or an
// unknown branch 400, a failed fetch 502, and every other refusal 409, each
// with the refusal's own text, which holds no git output. A check that failed
// is a fixed 500, its error in the log only.
func prepareBranch(ws core.WorkspaceView, branch string) *statusError {
	if ws.RepoPath == "" {
		// The global workspace: no repository to find the branch in.
		return &statusError{http.StatusBadRequest, "branch: the workspace has no repository"}
	}
	err := git.PrepareBranch(ws.RepoPath, branch, ws.Settings.GetBaseBranch(), nil)
	if err == nil {
		return nil
	}
	var refusal *git.BranchRefusal
	if !errors.As(err, &refusal) {
		log.For("web").Warn("create.branch_check_failed", "workspace", ws.Label, "err", err)
		return &statusError{http.StatusInternalServerError, "branch: the check failed (see serve.log)"}
	}
	switch refusal.Kind {
	case git.BranchInvalid, git.BranchNotFound:
		return &statusError{http.StatusBadRequest, refusal.Error()}
	case git.BranchFetchFailed:
		return &statusError{http.StatusBadGateway, refusal.Error()}
	default:
		return &statusError{http.StatusConflict, refusal.Error()}
	}
}

// mcpServerJSON is one stdio MCP server of a create's mcp_servers.
type mcpServerJSON struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// mcpServersOf is the servers as the model takes them, nil for none, and the
// error of session.ValidateMCPServers as it is: it starts "mcp_servers:" and
// quotes no value.
func mcpServersOf(in map[string]mcpServerJSON) (map[string]session.MCPServer, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]session.MCPServer, len(in))
	for name, s := range in {
		out[name] = session.MCPServer{Command: s.Command, Args: s.Args, Env: s.Env}
	}
	if err := session.ValidateMCPServers(out); err != nil {
		return nil, err
	}
	return out, nil
}

// workspaceOf is the workspace a create's `workspace` names. The JSON type
// picks the lookup and the two never fall through to each other: a string is a
// registered name (resolveWorkspace), even when it is all digits, and a number
// is a served workspace's ID, the global one included, read without the
// registry. Anything else, and an ID of 0 or one no workspace has, names none.
func (l *Layer) workspaceOf(raw json.RawMessage) (core.WorkspaceView, bool) {
	text := bytes.TrimSpace(raw)
	if len(text) == 0 {
		return core.WorkspaceView{}, false
	}
	switch c := text[0]; {
	case c == '"':
		var name string
		if err := json.Unmarshal(text, &name); err != nil {
			return core.WorkspaceView{}, false
		}
		return l.resolveWorkspace(name)
	case c == '-' || (c >= '0' && c <= '9'):
		n, err := strconv.ParseUint(string(text), 10, 64)
		if err != nil || n < 1 {
			return core.WorkspaceView{}, false
		}
		return l.client.Workspace(core.WorkspaceID(n))
	}
	return core.WorkspaceView{}, false
}

// resolveWorkspace is the served view of the registered workspace named name,
// exactly (no prefix, no case folding, never an ID, never the global
// workspace). It rereads the registry first; one it cannot read names nothing,
// since the layer changes nothing for a workspace it cannot confirm.
func (l *Layer) resolveWorkspace(name string) (core.WorkspaceView, bool) {
	if name == "" {
		return core.WorkspaceView{}, false
	}
	if err := l.client.ReloadRegistry(); err != nil {
		return core.WorkspaceView{}, false
	}
	return l.registeredWorkspace(name)
}

// registeredWorkspace is resolveWorkspace from the registry as the client
// last read it, with no reread.
func (l *Layer) registeredWorkspace(name string) (core.WorkspaceView, bool) {
	for _, def := range l.client.Registry().Workspaces {
		if def.Name == name {
			return servedFor(def, l.client.Workspaces())
		}
	}
	return core.WorkspaceView{}, false
}

// createSession creates and starts a session as `loom session new` does: the
// checks the TUI makes (core's), a title no row of the workspace holds, then
// the launch options (launchOptions), then the Create, whose Reply names the
// new session at once. The start plays out on the stream.
func (l *Layer) createSession(c *call, body createBody) (createdJSON, error) {
	title := strings.TrimSpace(body.Title)
	prompt := strings.TrimRight(body.Prompt, " \t\r\n")
	if len(prompt) > maxPromptBytes {
		return createdJSON{}, &statusError{http.StatusBadRequest, fmt.Sprintf("prompt: want at most %d bytes", maxPromptBytes)}
	}
	ws, ok := l.workspaceOf(body.Workspace)
	if !ok {
		return createdJSON{}, &statusError{http.StatusBadRequest, "workspace: no such workspace"}
	}
	if err := core.CheckNewTitle(title, ws); err != nil {
		return createdJSON{}, &statusError{http.StatusBadRequest, err.Error()}
	}
	program := ws.Settings.GetProgram()
	servers, err := mcpServersOf(body.MCPServers)
	if err != nil {
		return createdJSON{}, &statusError{http.StatusBadRequest, err.Error()}
	}
	if len(servers) > 0 && !session.IsClaudeProgram(program) {
		return createdJSON{}, &statusError{http.StatusBadRequest, "mcp_servers: the workspace's program is not Claude"}
	}
	// Trimmed as the prompt is, and under the prompt's limit
	// (session.MaxInstructionsBytes is maxPromptBytes).
	instructions := strings.TrimRight(body.Instructions, " \t\r\n")
	if err := session.ValidateInstructions(instructions); err != nil {
		return createdJSON{}, &statusError{http.StatusBadRequest, err.Error()}
	}
	if instructions != "" && !session.IsClaudeProgram(program) {
		return createdJSON{}, &statusError{http.StatusBadRequest, "instructions: the workspace's program is not Claude"}
	}
	if instructions != "" && session.HasPromptFileFlag(program) {
		return createdJSON{}, &statusError{http.StatusBadRequest, "instructions: the workspace's program names its own system-prompt file"}
	}
	views := l.client.Views(ws.ID)
	for _, check := range []error{core.CheckRoom(len(views)), core.CheckWritable(ws)} {
		if check != nil {
			return createdJSON{}, &statusError{http.StatusConflict, check.Error()}
		}
	}
	for _, v := range views {
		if v.Title == title {
			return createdJSON{}, &statusError{http.StatusConflict, fmt.Sprintf("%s already has a session titled %q", ws.Label, title)}
		}
	}
	l.client.ReloadAccounts()
	opts, notice, refused := l.launchOptions(ws, program, body)
	if refused != nil {
		return createdJSON{}, refused
	}
	// Last of the checks: it fetches from origin, and a refusal of an
	// earlier one should not wait on the network.
	if body.Branch != "" {
		if refused := prepareBranch(ws, body.Branch); refused != nil {
			return createdJSON{}, refused
		}
	}
	if notice != "" {
		c.notice(noticeOf(core.Notice{Info: notice}, l.now()))
	}
	// The owner is the authenticated caller's token name, from nowhere else
	// (empty for a phone's device name).
	owner, _ := callerToken(c.device)
	return c.actCreated(func(req core.ReqID) {
		l.client.Create(ws.ID, core.NewInstance{
			Title: title, Path: ws.RepoPath, Program: program, Prompt: prompt, Branch: body.Branch, Launch: opts, Start: true,
			CreatedBy: owner, MCPServers: servers, Instructions: instructions,
		}, req)
	})
}

// findSessionsParams is GET /api/v1/sessions's query.
type findSessionsParams struct {
	Workspace string `query:"workspace"`
	Title     string `query:"title"`
}

// sessionMatchJSON is one session findSessions found: its ID and when its
// record was made, to the nanosecond.
type sessionMatchJSON struct {
	ID        core.InstanceID `json:"id"`
	CreatedAt string          `json:"created_at"`
}

// sessionMatchListJSON is GET /api/v1/sessions's answer, a JSON array.
type sessionMatchListJSON []sessionMatchJSON

// findSessions answers GET /api/v1/sessions?workspace=&title=: the sessions
// of the workspace under the title, oldest first, so a caller whose create
// got no clear answer can learn whether it landed and its ID. An integration
// token sees only the sessions it created (an {id} route's ownership, which
// integrationAuthed can't check here); a phone, the owner, sees every one.
// The title is create's: trimmed, then matched exactly.
func (l *Layer) findSessions(c *call, p findSessionsParams) (sessionMatchListJSON, error) {
	ws, refused := l.lookupWorkspace(p.Workspace)
	if refused != nil {
		return nil, refused
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		return nil, &statusError{http.StatusBadRequest, "title cannot be empty"}
	}
	owner, integration := callerToken(c.device)
	var found []core.InstanceView
	for _, v := range l.client.Views(ws.ID) {
		if v.Title == title && (!integration || v.CreatedBy == owner) {
			found = append(found, v)
		}
	}
	slices.SortFunc(found, func(a, b core.InstanceView) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	out := sessionMatchListJSON{}
	for _, v := range found {
		out = append(out, sessionMatchJSON{ID: v.ID, CreatedAt: v.CreatedAt.UTC().Format(time.RFC3339Nano)})
	}
	return out, nil
}

// lookupWorkspace is the workspace a query's `workspace` names, taking what a
// create's JSON takes. A query has no types, so a name is tried first: a
// registered name made of digits alone then resolves as create's JSON string
// does, where queryWorkspace would read it as an ID. Digits that name no
// registered workspace are a served workspace's ID, as create's JSON number.
// Digits that name one workspace and are another's ID are refused, and so are
// digits while the registry can't be read, which could hold them as a name:
// a lookup that guessed would answer for the wrong workspace.
func (l *Layer) lookupWorkspace(s string) (core.WorkspaceView, *statusError) {
	none := &statusError{http.StatusBadRequest, "workspace: no such workspace"}
	if s == "" {
		return core.WorkspaceView{}, none
	}
	if strings.Trim(s, "0123456789") != "" {
		if v, ok := l.resolveWorkspace(s); ok {
			return v, nil
		}
		return core.WorkspaceView{}, none
	}
	if err := l.client.ReloadRegistry(); err != nil {
		return core.WorkspaceView{}, none
	}
	byName, named := l.registeredWorkspace(s)
	byID, numbered := l.workspaceOf(json.RawMessage(s))
	switch {
	case named && numbered && byName.ID != byID.ID:
		return core.WorkspaceView{}, &statusError{http.StatusBadRequest, fmt.Sprintf("workspace: %q is one workspace's name and another's ID", s)}
	case named:
		return byName, nil
	case numbered:
		return byID, nil
	}
	return core.WorkspaceView{}, none
}

// launchOptions are the options a new session in ws launches program with:
// what the Session Launch Options modal pre-fills (the workspace's settings,
// then core.ChooseLaunchAccount), then body's overrides. The caller reloads
// the accounts first. The notice is the modal's, when the launch moved off a
// removed account. Remote control the account's login can't use is refused,
// as `loom session new` refuses it: the app has no flag to start without it,
// so the message names the workspace's setting.
func (l *Layer) launchOptions(ws core.WorkspaceView, program string, body createBody) (launch.Options, string, *statusError) {
	for _, o := range []struct {
		name, value string
		allowed     []string
	}{
		{"model", body.Model, config.ClaudeModelAliases()},
		{"permission_mode", body.PermissionMode, config.ClaudePermissionModes},
		{"effort", body.Effort, config.ClaudeEfforts},
	} {
		if o.value != "" && !slices.Contains(o.allowed, o.value) {
			return launch.Options{}, "", &statusError{http.StatusBadRequest, fmt.Sprintf("%s %q: want one of %s", o.name, o.value, strings.Join(o.allowed, ", "))}
		}
	}
	opts, notice := core.ChooseLaunchAccount(l.client, launch.FromSettings(ws.Settings), program)
	if body.Account != "" {
		switch {
		case !session.IsClaudeProgram(program):
			return launch.Options{}, "", &statusError{http.StatusBadRequest, fmt.Sprintf("account: %s is not Claude", program)}
		case body.Account != account.DefaultName:
			if _, ok := l.client.Account(body.Account); !ok {
				return launch.Options{}, "", &statusError{http.StatusBadRequest, fmt.Sprintf("account %q is not registered", body.Account)}
			}
		}
		opts.Account = body.Account
		// The notice names the account the launch moved off to, which the
		// device's own choice replaced.
		notice = ""
	}
	if body.Model != "" {
		opts.Model = body.Model
	}
	if body.PermissionMode != "" {
		opts.PermissionMode = body.PermissionMode
	}
	if body.Effort != "" {
		opts.Effort = body.Effort
	}
	if auth := l.client.RCAuthFor(opts.Account); launch.RemoteControlBlocked(auth, launch.EffectiveRemoteControl(opts), program) {
		return launch.Options{}, "", &statusError{http.StatusConflict, fmt.Sprintf("remote control is unavailable: %s (turn it off in the workspace's settings to start without it)", auth.Reason)}
	}
	return opts, notice, nil
}

// servedFor is the view the daemon serves for the registry entry def: the
// view whose config dir is the entry's. It never matches by the view's name
// alone: a name re-registered to a new directory while the daemon still serves
// the old one under it must not resolve to the old directory, and a directory
// registered twice resolves by either entry (the daemon serves it under the
// name it first served it by). An entry with no name and a view with none (the
// global workspace) never match: a caller cannot name the global workspace.
func servedFor(def config.Workspace, served []core.WorkspaceView) (core.WorkspaceView, bool) {
	if def.Name == "" {
		return core.WorkspaceView{}, false
	}
	dir := session.CanonicalPath(config.WorkspaceConfigDir(&def))
	for _, v := range served {
		if v.Name != "" && v.ConfigDir != "" && session.CanonicalPath(v.ConfigDir) == dir {
			return v, true
		}
	}
	return core.WorkspaceView{}, false
}

// launchDefaultsJSON is what the new-session sheet pre-fills, the account
// names it offers and the lists it picks from.
type launchDefaultsJSON struct {
	Account         string   `json:"account"`
	Accounts        []string `json:"accounts"`
	Model           string   `json:"model"`
	Models          []string `json:"models"`
	PermissionMode  string   `json:"permission_mode"`
	PermissionModes []string `json:"permission_modes"`
	Effort          string   `json:"effort"`
	Efforts         []string `json:"efforts"`
	// Usage is every account's plan usage as the stream's snapshot carries
	// it (usageOf), and UsageStaleAfterS the age in seconds past which a
	// sample is old (core.UsageStaleAfter).
	Usage            []usageJSON `json:"usage"`
	UsageStaleAfterS int         `json:"usage_stale_after_s"`
	// Instructions says a create in this workspace takes `instructions`:
	// true exactly for a Claude program that names no system-prompt file
	// of its own (session.TakesInstructions). A loom from before the field
	// leaves it out, and answers 400 to a create that carries one.
	Instructions bool `json:"instructions"`
}

// launchDefaultsParams is GET /api/v1/launch-defaults's query.
type launchDefaultsParams struct {
	Workspace string `query:"workspace"`
}

// queryWorkspace is a query's `workspace` as workspaceOf reads a create's
// JSON: all digits is an ID, as a JSON number, and anything else a registered
// name, as a JSON string. A query has no types to tell the two apart, so a
// name made of digits alone reads as an ID here.
func queryWorkspace(s string) json.RawMessage {
	if s != "" && strings.Trim(s, "0123456789") == "" {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(s) // a string always encodes
	return b
}

// launchDefaults answers GET /api/v1/launch-defaults?workspace=<id or name>
// as the modal would pre-fill a new session in that workspace. The accounts
// are the registry's, for a Claude program only: any other takes no account.
// The usage is every account's, whatever the program, from the client's
// replica as the stream's snapshot has it.
func (l *Layer) launchDefaults(_ *call, p launchDefaultsParams) (launchDefaultsJSON, error) {
	ws, ok := l.workspaceOf(queryWorkspace(p.Workspace))
	if !ok {
		return launchDefaultsJSON{}, &statusError{http.StatusBadRequest, "workspace: no such workspace"}
	}
	program := ws.Settings.GetProgram()
	l.client.ReloadAccounts()
	opts, _ := core.ChooseLaunchAccount(l.client, launch.FromSettings(ws.Settings), program)
	out := launchDefaultsJSON{
		Account:          opts.Account,
		Accounts:         []string{},
		Model:            opts.Model,
		Models:           config.ClaudeModelAliases(),
		PermissionMode:   opts.PermissionMode,
		PermissionModes:  slices.Clone(config.ClaudePermissionModes),
		Effort:           opts.Effort,
		Efforts:          slices.Clone(config.ClaudeEfforts),
		UsageStaleAfterS: int(core.UsageStaleAfter / time.Second),
		Instructions:     session.TakesInstructions(program),
	}
	names := l.client.AccountNames()
	if names.Present && session.IsClaudeProgram(program) {
		out.Accounts = append(out.Accounts, names.Names...)
	}
	out.Usage = l.usageNow(names)
	return out, nil
}

// usageNow is the plan usage of the accounts names lists, from the client's
// replica, in the stream's shape (usageOf). A probe's last failure is left
// out, as the stream leaves it: the sample before it still stands.
func (l *Layer) usageNow(names core.AccountNames) []usageJSON {
	v := core.AccountsView{Names: names, Usage: make(map[string]account.Usage, len(names.Names))}
	for _, name := range names.Names {
		v.Usage[name], _ = l.client.AccountUsage(name)
	}
	return usageOf(v)
}

// deviceBody is PUT /api/v1/device: the notification settings to change; one
// left out stays as it is. Pause is "1h" (an hour from now) or "none".
type deviceBody struct {
	Waiting  *bool   `json:"waiting"`
	Finished *bool   `json:"finished"`
	Pause    *string `json:"pause"`
}

// putDevice changes the device's notification settings, only the ones the
// body names (core.NotifyChange), and answers the device as the model stored
// it.
func (l *Layer) putDevice(c *call, body deviceBody) (deviceJSON, error) {
	change := core.NotifyChange{Waiting: body.Waiting, Finished: body.Finished}
	if body.Pause != nil {
		switch *body.Pause {
		case "1h":
			until := l.now().Add(time.Hour)
			change.PausedUntil = &until
		case "none":
			change.PausedUntil = &time.Time{}
		default:
			return deviceJSON{}, &statusError{http.StatusBadRequest, `pause: want "1h" or "none"`}
		}
	}
	stored, err := l.host.SetNotify(c.device, change)
	if err != nil {
		return deviceJSON{}, err
	}
	return deviceOf(stored), nil
}

// message answers GET /api/v1/sessions/{id}/message: the tree of the
// session's last message (buildTree), from the web client's replica, with the
// text it was built from, so the app can tell it is the message it shows. A
// workspace terminal is no session of the app's.
func (l *Layer) message(c *call, _ struct{}) (messageJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return messageJSON{}, err
	}
	v, ok := l.client.View(id)
	if !ok {
		return messageJSON{}, &statusError{http.StatusNotFound, "no such session"}
	}
	out := messageJSON{Blocks: []*mdNode{}}
	if v.HasLastMessage {
		out.Text = v.LastMessage
		out.Blocks, out.Truncated = buildTree(v.LastMessage)
	}
	return out, nil
}

// quickRepliesBody is PUT /api/v1/quick-replies: the replies to offer, or
// null (or no field) for the defaults.
type quickRepliesBody struct {
	Replies []string `json:"replies"`
}

// putQuickReplies stores the quick replies every paired phone offers
// (WebHost.SetQuickReplies) and answers the list as the app reads it. A list
// the model refuses is 400 with its words; any other error is the model's
// (modelStatus), as for the device's settings.
func (l *Layer) putQuickReplies(_ *call, body quickRepliesBody) (quickRepliesJSON, error) {
	stored, err := l.host.SetQuickReplies(body.Replies)
	if err != nil {
		if errors.Is(err, core.ErrQuickReplies) {
			return quickRepliesJSON{}, &statusError{http.StatusBadRequest, err.Error()}
		}
		return quickRepliesJSON{}, err
	}
	return quickRepliesJSON{QuickReplies: resolvedQuickReplies(stored)}, nil
}

// subscriptionKeys are a subscription's keys, base64url as the browser gives them.
type subscriptionKeys struct {
	P256DH string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// subscriptionBody is POST /api/v1/device/push, in the shape of the browser's
// PushSubscription.toJSON(). Its expirationTime is read and ignored.
type subscriptionBody struct {
	Endpoint       string           `json:"endpoint"`
	ExpirationTime any              `json:"expirationTime"`
	Keys           subscriptionKeys `json:"keys"`
}

// postPush stores the device's push subscription, refused when it names a
// host the daemon would not post to or keys of the wrong size
// (core.ValidatePushSubscription), and answers the device. Padding is
// stripped from the keys first.
func (l *Layer) postPush(c *call, body subscriptionBody) (deviceJSON, error) {
	// The model takes unpadded base64url only; a browser may give padding.
	sub := core.PushSubscription{
		Endpoint: body.Endpoint,
		P256DH:   strings.TrimRight(body.Keys.P256DH, "="),
		Auth:     strings.TrimRight(body.Keys.Auth, "="),
	}
	if err := core.ValidatePushSubscription(sub); err != nil {
		return deviceJSON{}, &statusError{http.StatusBadRequest, err.Error()}
	}
	stored, err := l.host.SetPushSubscription(c.device, sub)
	if err != nil {
		return deviceJSON{}, err
	}
	return deviceOf(stored), nil
}

// deletePush drops the device's push subscription, for the app's launch
// check: Apple answers 201 to a subscription the phone has dropped, and drops
// the push, so the sender never learns of it (spec, "Push"). The model
// records the state as expired, as for a 410, which the app shows as
// notifications to turn on again; a device with no subscription is left as it
// is. It answers 204. The result names the endpoint the host holds for the
// device now (a PushResult for any other changes nothing), read with
// PushEndpoint rather than PushTargets, which leaves out a subscription that
// fails its check (a refused one loaded from web.json), though it is still
// the device's to drop. A subscription
// posted after the app decided to drop its copy but before this read is
// dropped with it, which the app's next launch check finds and posts again;
// one posted after the read keeps its new endpoint, which the result does not
// name.
func (l *Layer) deletePush(c *call, _ struct{}) (struct{}, error) {
	if endpoint := l.host.PushEndpoint(c.device); endpoint != "" {
		l.host.PushResult(c.device, endpoint, core.PushExpired)
	}
	return struct{}{}, nil
}

// deleteDevice unpairs the phone that asks: the model forgets the device
// (which ends its streams and drops its subscription) and the cookie is
// cleared. A device already gone is a device unpaired.
func (l *Layer) deleteDevice(c *call, _ struct{}) (struct{}, error) {
	if err := l.client.RevokeDevice(c.device); err != nil && !core.IsNoDevice(err, c.device) {
		return struct{}{}, err
	}
	clearDeviceCookie(c.w)
	return struct{}{}, nil
}
