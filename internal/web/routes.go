package web

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/core"
)

// The route table. Every JSON route under /api/v1 is declared once, as a
// route: its method and path, whether it is open, the action its log line
// names, the generated client's name for it, its success status, its
// documentation, the types of its query, body and answer, and the handler.
// Registration (registerRoutes) wraps every route that is not open in
// authed, so a route cannot be added without it, and the generator reads the
// same table for the app's types.

// spec is what one table entry declares.
type spec struct {
	method string // "GET", "POST", "PUT" or "DELETE"
	path   string // the ServeMux pattern's path
	open   bool   // served without authed: the pair route and the worker's join and binary, which authenticate themselves
	worker bool   // served behind workerAuthed, not authed: a worker's bearer credential, never the cookie
	log    string // the action its log line names, "" when the handler logs for itself
	client string // the generated TS function's name, lowerCamelCase, unique in the table
	ok     int    // the success status: 200, 201 or 204, or 101 for a WebSocket upgrade (a page entry)
	doc    string // what the route does and refuses, limits included, in one to three sentences

	// integration also mounts the route on the integration listener, behind
	// integrationAuthed (an integration token's bearer, never the cookie). The
	// phone listener serves it as any other route, and the generated files do
	// not change.
	integration bool

	// optionalBody lets a route that takes a body be called with none: an
	// empty body reaches the handler as the zero value, and any other is held
	// to readJSON's rules. The generated client's body argument is optional.
	optionalBody bool
}

// route is one entry of the table.
type route struct {
	spec  spec
	query reflect.Type // the decoded query's type, nil for none
	body  reflect.Type // the decoded body's type, nil for none
	resp  reflect.Type // the success body's type, nil for a 204 or a page route
	page  bool         // an HTML page the generated client only builds the URL of
	serve deviceHandler
}

// errPending is act's and actCreated's "still running" outcome: the wait ran
// out, and the request's outcome follows on the device's stream.
var errPending = errors.New("the request is still running")

// pendingJSON is the 202 body.
type pendingJSON struct {
	Pending bool `json:"pending"`
}

// Error makes a refusal that knows its status an error, so a typed handler
// returns it and the adapter answers its status and text.
func (e *statusError) Error() string { return e.msg }

// errStatus is the HTTP status err earns and the text it answers: a
// statusError's own, otherwise the status modelStatus gives and err's text.
func errStatus(err error) (int, string) {
	var se *statusError
	if errors.As(err, &se) {
		return se.status, se.msg
	}
	return modelStatus(err), err.Error()
}

// call is a typed handler's request.
type call struct {
	l      *Layer
	w      http.ResponseWriter // for headers and cookies only: the adapter writes the body
	r      *http.Request
	device string // the paired device's name, "" on an open route
	a      actionLog

	// pre holds the notices raised before the request (notice).
	pre []noticeJSON

	// id and idErr are session's answer, once idKnown.
	id      core.InstanceID
	idErr   error
	idKnown bool
}

// session is the session {id} names, setting the log line's session: a
// *statusError 404 "no such session" when the path holds no decimal ID the
// model serves. A second call returns the first one's answer.
func (c *call) session() (core.InstanceID, error) {
	if !c.idKnown {
		c.idKnown = true
		if id, ok := c.l.pathSession(c.r); ok {
			c.id = id
			c.a.sessionID = id
		} else {
			c.idErr = &statusError{http.StatusNotFound, "no such session"}
		}
	}
	return c.id, c.idErr
}

// readSession is session for a read route: a workspace terminal is no
// session of the app's, so it is 404 as an unknown one is.
func (c *call) readSession() (core.InstanceID, error) {
	id, err := c.session()
	if err != nil {
		return 0, err
	}
	if c.l.isWorkspaceTerminal(id) {
		return 0, &statusError{http.StatusNotFound, "no such session"}
	}
	return id, nil
}

// setAction replaces the log line's action, for a route whose action
// depends on the path.
func (c *call) setAction(name string) { c.a.name = name }

// notice adds a notice raised before the request (create's launch-account
// notice), which act and actCreated put ahead of the Reply's.
func (c *call) notice(n noticeJSON) { c.pre = append(c.pre, n) }

// request makes the request send names with the layer's next request ID,
// waits for it, and settles it with the notices raised before it (c.notice)
// ahead of the Reply's.
func (c *call) request(send func(req core.ReqID)) ([]noticeJSON, core.Reply, error) {
	req := c.l.reqs.next()
	send(req)
	reply, notes, done := c.l.reqs.wait(c.r.Context(), req, c.device)
	notes, err := c.l.settle(c.device, reply, slices.Concat(c.pre, notes), done)
	return notes, reply, err
}

// act is the layer's request and wait for an action: the notices on success (kept among the
// hub's recent ones), errPending when the wait runs out (the notices raised
// before the request go to the device's stream), and the Reply's error
// otherwise, its other notices sent to the device's stream.
func (c *call) act(send func(req core.ReqID)) (noticesJSON, error) {
	notes, _, err := c.request(send)
	if err != nil {
		return noticesJSON{}, err
	}
	return noticesJSON{Notices: notes}, nil
}

// actCreated is act for a create: the answer names the new session, which
// the log line carries too.
func (c *call) actCreated(send func(req core.ReqID)) (createdJSON, error) {
	notes, reply, err := c.request(send)
	if err != nil {
		return createdJSON{}, err
	}
	c.a.sessionID = reply.ID
	return createdJSON{ID: reply.ID, Notices: notes}, nil
}

// read is readReply's wait for a typed read route: the Reply, untracked once
// answered, or the model's error, or a *statusError 504 when replyWait ran
// out.
func (c *call) read(send func(req core.ReqID)) (core.Reply, error) {
	return c.l.readReply(c.r.Context(), c.device, send)
}

// typed is a JSON route. A path holding {id} has its session resolved first,
// answering its 404 before any decode and putting the session on the log
// line, as the handlers did when each resolved its own. In is struct{} when
// the route takes neither query nor body; otherwise a GET reads its query
// into In (readQuery) and any other method decodes its body (readJSON, a
// failure being 400). The handler's value is answered with the route's
// status; errPending as 202; a *statusError with its status and text; any
// other error with the status modelStatus gives it. Every answer is logged
// unless the route's log name is empty.
func typed[In, Out any](l *Layer, s spec, h func(c *call, in In) (Out, error)) route {
	rt := route{spec: s}
	if t := reflect.TypeFor[In](); t != reflect.TypeFor[struct{}]() {
		if s.method == http.MethodGet {
			rt.query = t
		} else {
			rt.body = t
		}
	}
	if s.ok != http.StatusNoContent {
		rt.resp = reflect.TypeFor[Out]()
	}
	rt.serve = func(w http.ResponseWriter, r *http.Request, device string) {
		c := &call{l: l, w: w, r: r, device: device, a: actionLog{device: device, name: s.log}}
		logged := s.log != ""
		refuse := func(status int, msg string) {
			if logged {
				l.refuse(w, c.a, status, msg)
				return
			}
			writeError(w, status, msg)
		}
		fail := func(err error) {
			if errors.Is(err, errPending) {
				if _, integ := callerToken(device); integ {
					// An integration caller has no stream for the outcome to follow
					// on, so it is told the wait ran out; the request is not
					// cancelled.
					refuse(http.StatusServiceUnavailable, "the request did not finish in time")
					return
				}
				if logged {
					l.record(c.a, http.StatusAccepted, "pending")
				}
				writeJSON(w, http.StatusAccepted, pendingJSON{Pending: true})
				return
			}
			status, msg := errStatus(err)
			refuse(status, msg)
		}
		if strings.Contains(s.path, "{id}") {
			if _, err := c.session(); err != nil {
				fail(err)
				return
			}
		}
		var in In
		switch {
		case rt.query != nil:
			readQuery(r, &in)
		case rt.body != nil:
			read := readJSON
			if s.optionalBody {
				read = readOptionalJSON
			}
			if err := read(r, &in); err != nil {
				refuse(http.StatusBadRequest, "bad request: "+err.Error())
				return
			}
		}
		out, err := h(c, in)
		if err != nil {
			fail(err)
			return
		}
		if logged {
			what := "ok"
			if s.ok == http.StatusCreated {
				what = "created"
			}
			l.record(c.a, s.ok, what)
		}
		if s.ok == http.StatusNoContent {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, s.ok, out)
	}
	return rt
}

// page is a hand-served route: an HTML page the generated client only builds
// the URL of. Its handler answers for itself, in the page's own failures.
func page(_ *Layer, s spec, h deviceHandler) route {
	return route{spec: s, page: true, serve: h}
}

// readQuery sets each string field of the struct v points to from the query
// parameter its `query:"<name>"` tag names; a parameter with no field is
// ignored, and a field whose parameter is absent is set empty. A query type
// holds only string fields: TestRoutes_QueryTypesHoldOnlyStrings checks every
// entry of the table.
func readQuery(r *http.Request, v any) {
	rv := reflect.ValueOf(v).Elem()
	values := r.URL.Query()
	for i := range rv.NumField() {
		name, ok := rv.Type().Field(i).Tag.Lookup("query")
		if !ok || rv.Field(i).Kind() != reflect.String {
			continue
		}
		rv.Field(i).SetString(values.Get(name))
	}
}

// lifecycleDoc is the doc of a lifecycle route that names only the session.
func lifecycleDoc(request string) string {
	return "The " + request + " request of the session: 200 with its notices, 409 with the model's own words when it refuses, and 202 `{\"pending\": true}` when it is still running after " + strconv.Itoa(int(replyWait/time.Second)) + " s, its outcome then arriving on the stream."
}

// routes is the table, in registration order.
func (l *Layer) routes() []route {
	return []route{
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/send", integration: true, log: "send", client: "send", ok: http.StatusOK,
			doc: "`{text, mode}`: sends the text to the session through its loom mod as the person's own words (`core.OriginWeb`); a reply that is an allowed slash command runs it, and its result arrives as a notice. The text is 1 byte to 64 KiB after trimming, else 400. `mode` is `when_finished` (the default: once the running turn ends), `next_step` or `now` (not available yet), else 400. A `next_step` message reaches Claude as context on its next tool result, which Claude reads but may treat as tool output and not act on. The answer's `id` names the message in the session's `undelivered`, where only a `held` one can be cancelled.",
		}, l.sendReply),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/messages/{msg}/{action}", integration: true, log: "message_action", client: "messageAction", ok: http.StatusOK,
			doc: "An action on one of the session's undelivered messages (`undelivered` on the session; `msg` is its `id`, which `send` answered): `action` is `cancel`, which takes a message that is still `held` out before it reaches Claude, and whoever sent it with `--wait` hears it was cancelled. Any other action is 404 (`no such action`), a `msg` that is not 16 hex digits 400, and a refusal (a message no longer held, already handed to Claude, failed, or unknown, or a session whose mod is gone) the model's 409 with its words.",
		}, l.messageAction),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/merge", log: "merge", client: "merge", ok: http.StatusOK,
			doc: "`{source}`: merges the session `source` names into the session in the URL, as the TUI's picker does. A `source` that is no session ID is 400, one that names no session 404, and a merge the model refuses 409 with its words.",
		}, l.mergeInto),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/pause", integration: true, log: "pause", client: "pause", ok: http.StatusOK,
			doc: lifecycleDoc("pause"),
		}, l.sessionOp(core.Core.Pause)),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/resume", integration: true, log: "resume", client: "resume", ok: http.StatusOK,
			doc: lifecycleDoc("resume"),
		}, l.sessionOp(core.Core.Resume)),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/kill", integration: true, log: "kill", client: "kill", ok: http.StatusOK,
			doc: lifecycleDoc("kill"),
		}, l.sessionOp(core.Core.Kill)),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/push", integration: true, log: "push", client: "push", ok: http.StatusOK,
			doc: "Pushes the session branch's committed tip to `origin` with a plain push of that exact commit, never committing, forcing or opening a browser; refused for the workspace's base branch. `{branch, head, notices}`, `head` the full SHA pushed. A push of the session already running is waited for, then one fresh push answers. A refusal or a failed push is 409 with the model's words. Past " + strconv.Itoa(int(replyWait/time.Second)) + " s it is 202 `{\"pending\": true}` for a phone and 503 for a token.",
		}, l.pushSession),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/land", integration: true, log: "land", client: "land", ok: http.StatusOK, optionalBody: true,
			doc: "Fast-forwards the workspace's local base branch to the session branch's tip, pushing nothing; a checked-out base runs its post-merge hook. An optional `{head}` (the diff's `head`) lands only that commit, 400 unless 40 or 64 lowercase hex; no body or an empty `head` lands any tip. `{base, head, already, notices}`, `already` if the branch was on it before. Refused with the model's 409 and its words, changing nothing: a tip other than `head`, a paused, unstarted or busy session, uncommitted files in either tree, a branch with no commits or not cut from the base, a base that moved, being rebased or bisected, or none local. Past " + strconv.Itoa(int(replyWait/time.Second)) + " s it is 202 `{\"pending\": true}` for a phone and 503 for a token.",
		}, l.landSession),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/interrupt", integration: true, log: "interrupt", client: "interrupt", ok: http.StatusOK,
			doc: "Interrupts the session's running turn through its loom mod, as Esc would: the work so far stays and queued messages run next. `{interrupted, notices}`, `interrupted` false when no turn was running (nothing changes). It cuts the main turn only: shell commands it ran and subagents carry on and report in later turns. 409 with the model's words while an ask or dialog is open, or for a session not running Claude or without a live loom mod; past " + strconv.Itoa(int(replyWait/time.Second)) + " s it is 202 `{\"pending\": true}` for a phone and 503 for a token.",
		}, l.interruptSession),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/message", log: "message", client: "message", ok: http.StatusOK,
			doc: "The session's last message as a tree of plain nodes (`markdown.go`) with the text it was built from: `{text, blocks, truncated}`. No screen draws it now, and the route stays. A workspace terminal is no session of the app's: 404.",
		}, l.message),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/turns", integration: true, log: "turns", client: "turns", ok: http.StatusOK,
			doc: "A page of the session's conversation: `{conversation, turns, earlier, reset, skipped}` and, on a subagent's page, `agent`; one not begun yet (no transcript named or written) is an empty page. `before` (the page before, from a page's `earlier`) and `after` (the turns from a turn's `id` on) are byte offsets, at most one set, else 400; `agent` reads that subagent's transcript instead (an id Claude could not have written is 400), and `of` another conversation of the session, an `id` from its chats index (a lowercase UUID, else 400), with `agent` its subagent. A text item has its tree (`blocks`) and its Markdown (`text`); a page holds at most 10 turns and, past its newest, 256 KiB of text.",
		}, l.readTurns),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/chats", integration: true, log: "chats", client: "chats", ok: http.StatusOK,
			doc: "The index of the session's chats, for a caller that copies them before the session goes: `{conversations, agents}`, every conversation transcript in the session's Claude project dir (`{id, entrypoint, current, started, updated, bytes}`; `entrypoint` is Claude's own, `cli` interactive, `sdk-cli` headless) and every subagent's (`{id, conversation, type, description, teammate, state, started, missing, bytes}`), each ordered by `started`; read each with the turns route's `of` (and `agent`). A session that never wrote a chat answers both lists empty; one whose chats loom cannot find for sure (several project dirs match, or Claude's projects dir cannot be read) is 409 with the model's words.",
		}, l.readChats),
		page(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/chats/archive", integration: true, log: "chats_archive", client: "chatsArchive", ok: http.StatusOK,
			doc: "A download, not a page: the session's chat archive, every file of its Claude project dir as loom snapshots it (entries Claude's cleanup deleted kept), refreshed first, as `application/zip` with a `Content-Disposition` file name and the zip's `ETag`; a `Range` request resumes it (206) only with `If-Range` set to that `ETag`, and a replaced zip is sent whole (200). `Loom-Chat-Archive: fallback` marks a fallback export, written beside the workspace while loom's archive dir is unwritable. Refused as JSON: 404 no such session, 409 with the model's words for a session with no chats or a snapshot that failed, 504 when the snapshot is still being written after " + strconv.Itoa(int(replyWait/time.Second)) + " s (it finishes on its own: retry).",
		}, l.readChatsArchive),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/diff", integration: true, log: "diff", client: "diff", ok: http.StatusOK,
			doc: "The session's worktree diff: `{base, head, against, files}`. `against` is `base` (the default: committed and uncommitted work against the session's base commit) or `head` (only what is not committed, untracked files included, against `head`), else 400; an answer without `against` is from a loom that ignored it and diffed against the base. `base` is the base commit and `head` the full SHA of the branch's tip, read before the diff, in both. A file is `{path, old_path, status, binary, added, removed, hunks, omitted}`. A diff keeps at most 1 MiB of lines, 5,000 lines a file and 2,000 bytes a line; `omitted` is `lines` or `budget` when a file's hunks were dropped.",
		}, l.readDiff),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/commands", integration: true, log: "commands", client: "commands", ok: http.StatusOK,
			doc: "The commands the session's Claude offers, as its `/` lists them, kept current while it runs (a skill within a poll round when its `.claude/skills` folder existed at launch; otherwise a skill or command file once `/reload-skills` runs): `{commands, at}` (`at` is when the list last changed), a command `{name, description, source, plugin, args, runnable, refusal}`; `source` is Claude's (`builtin`, `plugin`, `user`, `mcp`) with a user command found in the project as `project`, and `runnable` false carries in `refusal` why a send is refused. A session not running, not Claude, or whose loom mod has not listed its commands is the model's 409.",
		}, l.readCommands),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/jobs/{job}/log", integration: true, log: "job_log", client: "jobLog", ok: http.StatusOK,
			doc: "A job of the session's output, from the byte offset `after` or, when `after` is absent, its tail: `{text, start, end, cut, reset}`, at most 64 KiB, cleaned for display. An `after` past the file's end answers a fresh tail with `reset`. A malformed `job` or `after` is 400; a job that is not the session's, or that the queue no longer holds, is the model's 409.",
		}, l.readJobLog),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/flow", integration: true, log: "flow", client: "flow", ok: http.StatusOK,
			doc: "The board of the flow whose plan (or spec, in design) is `plan` in the session's worktree: `{summary, stages, base, start, end, premise, stories, final, question, kept, others, costs}`. No `plan` is 400, and a session with no worktree the model's 409.",
		}, l.readFlow),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/flow/doc", integration: true, log: "flow-doc", client: "flowDoc", ok: http.StatusOK,
			doc: "One of the flow's documents as its tree, `{path, blocks, cut}`, each heading with its source `line`; at most 1 MiB and 40,000 nodes. `doc` is `spec`, `skeleton`, `plan`, `record`, `drafts-state` or `report:<agent run>`, and the model refuses any other with 409; a missing `plan` or `doc` is 400.",
		}, l.readFlowDoc),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/flows", log: "flows", client: "flows", ok: http.StatusOK,
			doc: "Every session's flows and the host's past runs: `{live, past}`, a live one `{session, title, flow}`, a past one `{key, file, stem, plan, stories, ended, end, usd, unreadable}`, newest first.",
		}, l.readFlows),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/flow/answer", integration: true, log: "flow-answer", client: "flowAnswer", ok: http.StatusOK,
			doc: "`{run, key, answer}`: the owner's answer to the open question `key` of the flow run `run`, as `loom flow run answer` takes it for a run and `loom flow draft answer` for a draft, by the engine the flow shows. A missing or empty field is 400, and the model's refusal (a run that is not the session's, a question that is no longer open, a command that failed) is the model's 409 with its words.",
		}, l.answerFlow),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/flow/resume", log: "flow-resume", client: "flowResume", ok: http.StatusOK,
			doc: "`{run}`: queues the engine of a flow run whose engine is lost again, as `loom flow run resume` does for a run and `loom flow draft resume` for a draft. An empty `run` is 400 and the model's refusal 409.",
		}, l.resumeFlow),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/flow/discuss", log: "flow-discuss", client: "flowDiscuss", ok: http.StatusOK,
			doc: "`{run, key, text}`: the owner's message to the manager about the open question `key` of the flow run `run`, as `loom flow run discuss` takes it for a run and `loom flow draft discuss` for a draft. It answers once the turn is queued; the reply shows on the card's `thread`. A missing or empty field is 400, and the model's refusal (a text over 4 KiB, a run that is not the session's, a question that is no longer open, a turn still replying, a command that failed) is the model's 409 with its words.",
		}, l.discussFlow),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/jobs/{job}/{action}", log: "job_control", client: "jobControl", ok: http.StatusOK,
			doc: "A control of one of the session's jobs (the job controls spec): `action` is `start` (start a queued job now, past the queue's fit), `park` or `unpark` (a waiting job), `pause` or `resume` (a running one). Any other action is 404 (`no such action`), a malformed `job` 400, and a refusal, a job that is not the session's included, the model's 409.",
		}, l.jobControl),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions/{id}/asks/{ask}/answer", integration: true, log: "answer", client: "answer", ok: http.StatusOK,
			doc: "`{answers}` (each question's `labels`, `other` and `note`, by its text), `{chat, chat_text}`, or `{allow, suggestion}` / `{allow: false, message}`: answers one of the session's asks. 200 once the session's loom mod took the answer, 409 with the model's words for every refusal; an `ask` ID over 128 bytes, more than 8 answers or 8 labels a question, or a text over 64 KiB is 400.",
		}, l.answerAsk),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/sessions", integration: true, log: "create", client: "create", ok: http.StatusCreated,
			doc: "`{workspace, title, prompt}` (`workspace` an ID number or a registered name string) and optional `account`, `model`, `permission_mode`, `effort`, `mcp_servers` (`{<name>: {command, args, env}}`, at most 8), `instructions` (system-prompt text; both Claude only) and `branch`, an existing branch, local or on origin (fetched first): creates and starts a session owned by the asking token; 201 `{id, notices}`. A prompt or `instructions` over 64 KiB, a bad override, `mcp_servers` or branch name, or a branch nowhere is 400; a full or read-only workspace, a taken title, blocked remote control, the base branch (or an unresolvable one), or a branch checked out or diverged is 409; a failed fetch is 502.",
		}, l.createSession),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions", integration: true, log: "find_sessions", client: "findSessions", ok: http.StatusOK,
			doc: "`?workspace=<name or ID>&title=<title>`: the workspace's sessions under the title, so a caller whose create got no clear answer can learn whether it landed: `[{id, created_at}]` (RFC 3339 to the nanosecond, UTC), oldest first, `[]` for none. A token sees only the sessions it created, a phone every one. `workspace` is a registered name, or a served workspace's ID when it is all digits and no workspace has that name; the title is trimmed as create trims it, then matched exactly. A missing parameter, an unknown workspace, or digits that are one workspace's name and another's ID is 400.",
		}, l.findSessions),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/launch-defaults", integration: true, log: "launch-defaults", client: "launchDefaults", ok: http.StatusOK,
			doc: "`?workspace=<id or name>` (all digits is an ID, anything else a registered name): what the new-session sheet pre-fills (`account`, `model`, `permission_mode`, `effort`) and the choices it offers (`accounts`, `models`, `permission_modes`, `efforts`), from the account registry, `config.ClaudeModelAliases()`, `config.ClaudePermissionModes` and `config.ClaudeEfforts`, so the app hard-codes none; and every account's plan usage as the stream's snapshot carries it (`usage`, `usage_stale_after_s`); and `instructions`, true when a create in the workspace takes `instructions` (its program is Claude; a loom from before the field leaves it out). An unknown workspace is 400.",
		}, l.launchDefaults),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/workspaces", log: "workspaces", client: "workspaces", ok: http.StatusOK, integration: true,
			doc: "`[{name, label}]`: the registered workspaces the daemon serves, in registry order, after rereading the registry. The unnamed global workspace is left out. An unreadable registry is 503.",
		}, l.listWorkspaces),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}", log: "session", client: "session", ok: http.StatusOK, integration: true,
			doc: "The `Session` object the stream's snapshot carries, with its jobs. `head` is its branch's tip, a full SHA read every 3 s while it runs and once after a pause, `\"\"` while unknown. `usage` is its spend, `{account, usd, usd_thinking, unpriced, tokens, by_model, plan, at}`, at API list prices (not a bill), `plan` an estimate in percentage points of its lifetime share of `five_hour` and `seven_day`; null for no Claude or no readable transcript. `push` is `{auto, head, at, error, error_at}`: whether its workspace pushes on commit, the last SHA pushed since the daemon started and when, and the latest failure (`\"\"` once one succeeds) and when. An unknown session or a workspace terminal is 404.",
		}, l.getSession),
		typed(l, spec{
			method: http.MethodPut, path: "/api/v1/weaver", log: "weaver", client: "putWeaver", ok: http.StatusNoContent, integration: true,
			doc: "`{url, api_key}`: Weaver's origin (no path) and a `wvk_` Loom Agent key, which the daemon stores and uses for memory sync; 204, or 400 with a text that quotes neither value.",
		}, l.putWeaver),
		typed(l, spec{
			method: http.MethodDelete, path: "/api/v1/weaver", log: "weaver", client: "deleteWeaver", ok: http.StatusNoContent, integration: true,
			doc: "Forgets Weaver's URL and key; memory sync stops. 204.",
		}, l.deleteWeaver),
		typed(l, spec{
			method: http.MethodPut, path: "/api/v1/device", log: "notify", client: "putDevice", ok: http.StatusOK,
			doc: "`{waiting, finished, pause}`: this device's notification settings, each field optional and a missing one left as it is; `pause` is `\"1h\"` (until an hour from now) or `\"none\"` (ends a pause), any other value is 400. Answers the device as the model stored it.",
		}, l.putDevice),
		typed(l, spec{
			method: http.MethodPut, path: "/api/v1/quick-replies", log: "quick-replies", client: "putQuickReplies", ok: http.StatusOK,
			doc: "`{replies}`: the quick replies every paired phone offers above its reply box, or `null` (or no field) for the defaults; a list `core.NormalizeQuickReplies` refuses is 400 with its words. Answers `{quick_replies}`, the list as the app reads it.",
		}, l.putQuickReplies),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/device/push", log: "subscribe", client: "postPush", ok: http.StatusOK,
			doc: "The browser's `PushSubscription.toJSON()`: stores this device's push subscription and answers the device. An endpoint that is not `https`, over 2 KiB, or not on `web.push.apple.com`, `fcm.googleapis.com`, `updates.push.services.mozilla.com` or a host ending in `.notify.windows.com`, with a user or a port but 443, or keys of the wrong size, is 400.",
		}, l.postPush),
		typed(l, spec{
			method: http.MethodDelete, path: "/api/v1/device/push", log: "unsubscribe", client: "deletePush", ok: http.StatusNoContent,
			doc: "Drops this phone's push subscription, which the model records as expired; the app asks for it when it finds on a launch that the phone holds none or may not notify. 204.",
		}, l.deletePush),
		typed(l, spec{
			method: http.MethodDelete, path: "/api/v1/device", log: "unpair", client: "deleteDevice", ok: http.StatusNoContent,
			doc: "Unpairs this phone: the model forgets the device, which ends its streams and drops its subscription, and the cookie is cleared. 204, a device already gone included.",
		}, l.deleteDevice),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/pair", open: true, client: "pair", ok: http.StatusOK,
			doc: "`{code}`: trades a pairing code for the device cookie and answers `{\"device\": \"<name>\"}`. The one route served without a cookie. A wrong or used code is 400, too many wrong ones 429, a name taken or 16 devices paired 409, the web off 503, and any other failure a fixed 500.",
		}, l.pair),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/push-key", client: "pushKey", ok: http.StatusOK,
			doc: "The VAPID public key the app subscribes with, as unpadded base64url: `{key}`. 503 when push is not available.",
		}, l.pushKey),
		page(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/mockup", log: "mockup", client: "mockup", ok: http.StatusOK,
			doc: "The page the session's brainstorm companion serves now, as HTML under `mockupCSP` with `Cache-Control: no-store`, for the app's iframe. A refusal (409: no companion, or a page refused) or a timeout (504) is a small HTML page that says why, under the same policy.",
		}, l.readMockup),
		typed(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/mockup/page", integration: true, log: "mockup_page", client: "mockupPage", ok: http.StatusOK,
			doc: "The page the session's brainstorm companion serves now as JSON, for a caller that draws it in a sandboxed frame of its own: `{screen, changed, html}`, `html` as the companion served it (at most 1 MiB), unedited and never logged. The read refreshes the session's `mockup`, clearing it when no companion is found. 409 with the model's words when no companion runs in the session's worktree or its page is refused; 504 when the model does not answer in " + strconv.Itoa(int(replyWait/time.Second)) + " s.",
		}, l.readMockupPage),
		page(l, spec{
			method: http.MethodGet, path: "/api/v1/sessions/{id}/terminal", log: "terminal", client: "terminal", ok: http.StatusSwitchingProtocols,
			doc: "A WebSocket upgrade, not a page, to the session's worktree shell, which the model starts when it is not there: binary frames carry terminal bytes, and the app's first text frame `{\"resize\":{\"cols\":n,\"rows\":n}}` opens the attach. Refused before the upgrade, as JSON: 426 not a WebSocket upgrade, 400 for a handshake without version 13 and one 16-byte key, 403 without one accepted `Origin` or while the terminal is off, 404 no such session, 429 past 4 a device or 16 in all, 503 stopping or device unread, 409 with the model's words, 504 no answer, 500 no shell. An ending is a close frame, 4001 to 4007 or 1001.",
		}, l.terminal),
		typed(l, spec{
			method: http.MethodPost, path: "/api/v1/worker/join", open: true, log: "worker_join", client: "joinWorker", ok: http.StatusOK,
			doc: "`{token, build, arch}`: a worker trades its single-use enrollment token for its ID and credential, `{worker, credential}`; every later worker route takes the credential as `Authorization: Bearer`. Served with no cookie and no Origin check. A wrong, used or expired token is 401 `the enrollment token is not valid` (any number of wrong tokens, since a wrong token locks nothing), a platform the daemon has no binary for (`arch`, GOOS/GOARCH) 400 with the daemon's own, 8 workers already enrolled 409, a store left alone (fixed text, the cause in the log) or a stopping daemon 503, a field over 256 bytes 400, and any other failure a fixed 500.",
		}, l.joinWorker),
		page(l, spec{
			method: http.MethodGet, path: "/api/v1/worker/binary", open: true, log: "worker_binary", client: "workerBinary", ok: http.StatusOK,
			doc: "A download, not a page: the daemon's own running binary as `application/octet-stream`, for a worker to install before or after it joins. Served with no cookie; the handler takes `Authorization: Bearer` with an enrolled worker's credential or a pending enrollment token. A request with the device cookie is 400, one with no such bearer 401, and a daemon that does not run on Linux answers 501 `workers need a Linux daemon`.",
		}, l.workerBinary),
		page(l, spec{
			method: http.MethodGet, path: "/api/v1/worker/jobs/{job}/source", worker: true, log: "worker_source", client: "workerSource", ok: http.StatusOK,
			doc: "A download, not a page: one part of the source of a job the model offered this worker, `?attempt=<n>&part=bundle|patch`, as `application/octet-stream`. Takes the worker's `Authorization: Bearer` credential, never the cookie: a request with the cookie is 400 and one with no enrolled credential 401. A malformed `job`, `attempt` or `part` is 400, and a job not running on this worker at that attempt, a snapshot not yet done or a part that does not exist is 404, and a stopping daemon 503.",
		}, l.workerSource),
		page(l, spec{
			method: http.MethodGet, path: "/api/v1/worker/connect", worker: true, log: "worker_connect", client: "workerConnect", ok: http.StatusSwitchingProtocols,
			doc: "A WebSocket upgrade, not a page: a worker's control channel of JSON text frames (`remote/wire`, at most 1 MiB). Takes the worker's `Authorization: Bearer` credential, never the cookie, and checks no `Origin`. The first frame is its `hello` within 10 s; each later frame is reported to the model, whose answer and orders (offer, cancel, drain) come back on the channel. Refused before the upgrade, as JSON: 426 not an upgrade, 400 a bad handshake or the cookie, 401 no enrolled credential, 429 past 8 workers, 503 stopping. A second connection of a worker replaces the first. Endings are close codes: 4101 no hello, 4102 replaced, 4103 bad frame, 4104 credential revoked, 4105 daemon stopping.",
		}, l.workerConnect),
	}
}

// registerRoutes mounts every entry of the table on m (mountRoutes).
func (l *Layer) registerRoutes(m *http.ServeMux) {
	l.mountRoutes(m, l.routes())
}

// mountRoutes mounts routes on m at their method and path, each wrapped in
// the authentication its kind names: workerAuthed for a worker route, no
// wrapper for an open one (served with no device, which authenticates itself
// or needs nothing), and authed for every other, so a route declared without
// either flag is a browser's.
func (l *Layer) mountRoutes(m *http.ServeMux, routes []route) {
	for _, rt := range routes {
		var h http.Handler
		switch {
		case rt.spec.open:
			h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { rt.serve(w, r, "") })
		case rt.spec.worker:
			h = l.workerAuthed(rt.serve)
		default:
			h = l.authed(rt.serve)
		}
		m.Handle(rt.spec.method+" "+rt.spec.path, h)
	}
}
