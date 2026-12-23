package web

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/costs"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/launch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// apiFixture is what an API test's daemon holds.
type apiFixture struct {
	// insts are added to the workspace "toy", never started.
	insts []*session.Instance
	// auth, when set, is the default account's remote-control auth.
	auth *session.RemoteControlAuth
	// workspaceConfig is the workspace's config.json; "" is the Claude
	// program with every other setting at its default.
	workspaceConfig string
	// stateJSON, when set, is the workspace's state.json in place of an empty
	// one.
	stateJSON string
	// webJSON, when set, is the global dir's web.json at boot, so its devices
	// are loaded as a restart finds them.
	webJSON string
	// usage is each account's usage sample, as a probe would have recorded
	// it before the loop starts.
	usage map[string]account.Usage
	// sessionUsage is the usage block of each session, by title, as a cost
	// pass would have left it before the loop starts.
	sessionUsage map[string]costs.SessionUsage
}

// recordingBackend is the loop as the server serves it, keeping what the web
// layer asked it to send.
type recordingBackend struct {
	*core.Loop
	mu          sync.Mutex
	sent        []core.Message
	interrupted []core.InstanceID
	// interruptWith, when set, answers an Interrupt in the model's place.
	interruptWith func(req core.ReqID)
	answered      []answerCall
	controls      []core.JobControl

	flowAnswers []flowAnswerCall
	flowResumes []flowResumeCall
	flowDiscuss []flowDiscussCall

	// onSend and onCancel, when set, answer a Send or a CancelMessage in
	// place of the loop, as a model with a live mod would.
	onSend   func(req core.ReqID)
	onCancel func(req core.ReqID)
	cancels  []cancelCall

	// commands, when set, is what ReadCommands answers: the loop holds a
	// job that finishes with it, in place of the model's own reading.
	commands *core.CommandsView

	// beforeCreate, when set, runs before the loop takes a Create: what
	// lands in the model between the layer's own checks and its Create.
	beforeCreate func(ws core.WorkspaceID, spec core.NewInstance)
}

func (b *recordingBackend) Create(ws core.WorkspaceID, spec core.NewInstance, req core.ReqID) {
	b.mu.Lock()
	hook := b.beforeCreate
	b.mu.Unlock()
	if hook != nil {
		hook(ws, spec)
	}
	b.Loop.Create(ws, spec, req)
}

// answerLatest is a hook for recordingBackend that answers the layer's
// latest request with the events evs makes. The server tags the request IDs
// it hands the backend with the connection (tagReq), so the hook's own is
// not the layer's.
func answerLatest(l *Layer, evs func(req core.ReqID) []core.Event) func(core.ReqID) {
	return func(core.ReqID) {
		l.reqs.mu.Lock()
		req := l.reqs.last
		l.reqs.mu.Unlock()
		l.reqs.apply(evs(req))
	}
}

// cancelCall is one CancelMessage the web layer made.
type cancelCall struct {
	id  core.InstanceID
	msg string
}

func (b *recordingBackend) CancelMessage(id core.InstanceID, msg string, req core.ReqID) {
	b.mu.Lock()
	b.cancels = append(b.cancels, cancelCall{id, msg})
	hook := b.onCancel
	b.mu.Unlock()
	if hook != nil {
		hook(req)
		return
	}
	b.Loop.CancelMessage(id, msg, req)
}

// flowAnswerCall is one AnswerFlow the web layer made, and flowResumeCall
// one ResumeFlow.
type flowAnswerCall struct {
	id               core.InstanceID
	run, key, answer string
}

type flowResumeCall struct {
	id  core.InstanceID
	run string
}

// flowDiscussCall is one DiscussFlow the web layer made.
type flowDiscussCall struct {
	id             core.InstanceID
	run, key, text string
}

func (b *recordingBackend) DiscussFlow(id core.InstanceID, run, key, text string, req core.ReqID) {
	b.mu.Lock()
	b.flowDiscuss = append(b.flowDiscuss, flowDiscussCall{id, run, key, text})
	b.mu.Unlock()
	b.Loop.DiscussFlow(id, run, key, text, req)
}

func (b *recordingBackend) AnswerFlow(id core.InstanceID, run, key, answer string, req core.ReqID) {
	b.mu.Lock()
	b.flowAnswers = append(b.flowAnswers, flowAnswerCall{id, run, key, answer})
	b.mu.Unlock()
	b.Loop.AnswerFlow(id, run, key, answer, req)
}

func (b *recordingBackend) ResumeFlow(id core.InstanceID, run string, req core.ReqID) {
	b.mu.Lock()
	b.flowResumes = append(b.flowResumes, flowResumeCall{id, run})
	b.mu.Unlock()
	b.Loop.ResumeFlow(id, run, req)
}

func (b *recordingBackend) ReadCommands(id core.InstanceID, req core.ReqID) {
	if b.commands == nil {
		b.Loop.ReadCommands(id, req)
		return
	}
	view := *b.commands
	b.Loop.SpawnForTest(func() any {
		return core.TrackedForTest(req, id, core.CommandsResultForTest(view, nil))
	}, false)
}

func (b *recordingBackend) ControlJob(c core.JobControl, req core.ReqID) {
	b.mu.Lock()
	b.controls = append(b.controls, c)
	b.mu.Unlock()
	b.Loop.ControlJob(c, req)
}

// answerCall is one Answer the web layer made.
type answerCall struct {
	ask    string
	answer core.AskAnswer
}

func (b *recordingBackend) Send(id core.InstanceID, msg core.Message, req core.ReqID) {
	b.mu.Lock()
	b.sent = append(b.sent, msg)
	hook := b.onSend
	b.mu.Unlock()
	if hook != nil {
		hook(req)
		return
	}
	b.Loop.Send(id, msg, req)
}

func (b *recordingBackend) Interrupt(id core.InstanceID, req core.ReqID) {
	b.mu.Lock()
	b.interrupted = append(b.interrupted, id)
	with := b.interruptWith
	b.mu.Unlock()
	if with != nil {
		with(req)
		return
	}
	b.Loop.Interrupt(id, req)
}

func (b *recordingBackend) Answer(id core.InstanceID, ask string, answer core.AskAnswer, req core.ReqID) {
	b.mu.Lock()
	b.answered = append(b.answered, answerCall{ask: ask, answer: answer})
	b.mu.Unlock()
	b.Loop.Answer(id, ask, answer, req)
}

// loggedAction is one action the layer recorded.
type loggedAction struct {
	device, name string
	session      core.InstanceID
	result       string
}

// apiEnv is a webStack over a model with the workspace "toy" and the
// fixture's sessions, on a loop that holds its jobs. The layer listens at
// addr, and cookie is the paired device "phone".
type apiEnv struct {
	*webStack
	t      *testing.T
	addr   string
	cookie *http.Cookie
	ws     core.WorkspaceID
	ids    map[string]core.InstanceID
	rb     *recordingBackend
	// def is the workspace "toy"'s registry entry.
	def config.Workspace

	actMu   sync.Mutex
	actions []loggedAction
}

// logged is the actions the layer has recorded so far.
func (e *apiEnv) logged() []loggedAction {
	e.actMu.Lock()
	defer e.actMu.Unlock()
	return append([]loggedAction(nil), e.actions...)
}

func newAPIEnv(t *testing.T, f apiFixture) *apiEnv {
	t.Helper()
	t.Setenv(config.EnvGlobalDir, t.TempDir())
	def := config.Workspace{Name: "toy", Path: t.TempDir()}
	cfgDir := config.WorkspaceConfigDir(&def)
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	// The registry the daemon would hold: without the file a ReloadRegistry
	// reads none, takes that for an empty registry and unloads "toy".
	require.NoError(t, config.SaveWorkspaceRegistry(&config.WorkspaceRegistry{Workspaces: []config.Workspace{def}}))
	wsConfig := f.workspaceConfig
	if wsConfig == "" {
		wsConfig = `{"default_program":"claude"}`
	}
	state := f.stateJSON
	if state == "" {
		state = `{"instances":[]}`
	}
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, config.StateFileName), []byte(state), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, config.ConfigFileName), []byte(wsConfig), 0o644))
	if f.webJSON != "" {
		require.NoError(t, os.WriteFile(filepath.Join(os.Getenv(config.EnvGlobalDir), core.WebFile), []byte(f.webJSON), 0o600))
	}
	dead := cmd_test.MockCmdExec{
		RunFunc:    func(*exec.Cmd) error { return &exec.ExitError{} },
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return nil, nil },
	}
	m := core.New(core.Options{Registry: &config.WorkspaceRegistry{Workspaces: []config.Workspace{def}}, CmdExec: dead})
	m.Boot()
	if f.auth != nil {
		m.SetRCAuth(*f.auth)
	}
	for name, u := range f.usage {
		m.SetAccountUsageForTest(name, u, nil)
	}
	var ws core.WorkspaceView
	for _, v := range m.Workspaces() {
		if v.Name == "toy" {
			ws = v
		}
	}
	require.NotZero(t, ws.ID, "the model serves the workspace")
	ids := map[string]core.InstanceID{}
	for _, inst := range f.insts {
		m.WorkspaceForTest(ws.ID).AddForTest(inst)
		ids[inst.Title] = m.IDOfForTest(inst)
	}
	for title, u := range f.sessionUsage {
		m.SetSessionUsageForTest(ids[title], u)
	}

	// newWebStack's stack, but on a loop that holds its jobs and has not
	// begun (no tick).
	s := &webStack{loop: core.StartForTest(m)}
	rb := &recordingBackend{Loop: s.loop}
	s.srv = rpc.NewServer(rb)
	t.Cleanup(func() {
		s.layer.Close()
		if s.tui != nil {
			s.tui.Close()
		}
		s.srv.Close()
		s.loop.Stop()
	})
	_ = s.loop.JobsForTest() // what the boot queued is never run
	s.start(t)
	env := &apiEnv{webStack: s, t: t, ws: ws.ID, ids: ids, rb: rb, def: def}
	s.layer.onAction = func(a actionLog, result string) {
		env.actMu.Lock()
		defer env.actMu.Unlock()
		env.actions = append(env.actions, loggedAction{device: a.device, name: a.name, session: a.sessionID, result: result})
	}
	addr, _ := s.enable(t)
	cookie := s.pair(t, addr, "phone")
	require.Eventually(t, func() bool {
		if _, ok := s.layer.client.Workspace(ws.ID); !ok {
			return false
		}
		for _, id := range ids {
			if _, ok := s.layer.client.View(id); !ok {
				return false
			}
		}
		return true
	}, 5*time.Second, 10*time.Millisecond, "the web client never saw the model's state")
	// The hub reads the device list from the drain, not from the pairing
	// route: a stream opened ahead of it is refused 503 (errDeviceUnknown).
	require.Eventually(t, func() bool {
		s.layer.hub.mu.Lock()
		defer s.layer.hub.mu.Unlock()
		_, ok := s.layer.hub.devices["phone"]
		return ok
	}, 5*time.Second, 10*time.Millisecond, "the hub never read the paired device")
	env.addr, env.cookie = addr, cookie
	return env
}

// apiInstance is a fixture session in status st, never started.
func apiInstance(t *testing.T, title string, st session.Status) *session.Instance {
	t.Helper()
	inst, err := session.NewInstance(session.InstanceOptions{Title: title, Path: t.TempDir(), Program: "claude"})
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(st))
	return inst
}

// send makes one request to the layer's listener (httpDo), carrying the
// paired device's cookie when asDevice is set, and returns the status, the
// body and the headers. A string body goes out as it is, any other as JSON.
func (e *apiEnv) send(method, path string, body any, asDevice bool) (int, []byte, http.Header) {
	e.t.Helper()
	var raw string
	switch b := body.(type) {
	case nil:
	case string:
		raw = b
	default:
		enc, err := json.Marshal(b)
		require.NoError(e.t, err)
		raw = string(enc)
	}
	var mutate []func(*http.Request)
	if asDevice {
		mutate = append(mutate, func(r *http.Request) { r.AddCookie(e.cookie) })
	}
	resp := httpDo(e.t, e.addr, method, path, raw, mutate...)
	return resp.StatusCode, []byte(bodyText(e.t, resp)), resp.Header
}

// do is send as the paired device.
func (e *apiEnv) do(method, path string, body any) (int, []byte) {
	e.t.Helper()
	status, out, _ := e.send(method, path, body, true)
	return status, out
}

// view is the session id as the web client's replica holds it.
func (e *apiEnv) view(id core.InstanceID) core.InstanceView {
	e.t.Helper()
	v, ok := e.layer.client.View(id)
	require.True(e.t, ok, "the replica holds session %d", id)
	return v
}

// apiErrorOf is the "error" of a response body.
func apiErrorOf(t *testing.T, body []byte) string {
	t.Helper()
	var v struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(body, &v), "body: %s", body)
	return v.Error
}

func TestAPI_SessionRoutesNeedADevice(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	id := env.ids["one"]

	for _, action := range []string{"send", "merge", "pause", "resume", "kill", "push"} {
		path := fmt.Sprintf("/api/v1/sessions/%d/%s", id, action)
		status, out, _ := env.send(http.MethodPost, path, map[string]any{"text": "hi", "source": 1}, false)
		assert.Equal(t, http.StatusUnauthorized, status, action)
		assert.NotEmpty(t, apiErrorOf(t, out), action)
	}
	assert.Equal(t, session.Running, env.view(id).Status, "no request reached the model")
}

func TestAPI_AnUnknownSessionIs404(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})

	for _, path := range []string{
		"/api/v1/sessions/999999/pause",
		"/api/v1/sessions/abc/kill",
		"/api/v1/sessions/0/resume",
		"/api/v1/sessions/-4/push",
		"/api/v1/sessions/9007199254740993/send", // 2^53 + 1: no JSON number holds it
	} {
		status, out := env.do(http.MethodPost, path, map[string]any{"text": "hi"})
		assert.Equal(t, http.StatusNotFound, status, path)
		assert.Equal(t, "no such session", apiErrorOf(t, out), path)
	}

	merge := fmt.Sprintf("/api/v1/sessions/%d/merge", env.ids["one"])
	status, out := env.do(http.MethodPost, merge, map[string]any{"source": 999999})
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "source: no such session", apiErrorOf(t, out))
	for _, body := range []any{map[string]any{}, map[string]any{"source": 0}, "not json"} {
		status, out = env.do(http.MethodPost, merge, body)
		assert.Equal(t, http.StatusBadRequest, status, "%v", body)
		assert.NotEmpty(t, apiErrorOf(t, out))
	}
}

func TestAPI_ARefusalIs409WithTheModelsText(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{
		apiInstance(t, "busy", session.Loading),
		apiInstance(t, "idle", session.Running),
	}})
	busy, idle := env.ids["busy"], env.ids["idle"]

	for _, c := range []struct {
		name string
		path string
		body any
		want string
	}{
		{"kill a busy session", fmt.Sprintf("/api/v1/sessions/%d/kill", busy), nil, "kill busy: the session is busy (Loading)"},
		{"pause a busy session", fmt.Sprintf("/api/v1/sessions/%d/pause", busy), nil, "pause busy: the session is busy (Loading)"},
		{"push a busy session", fmt.Sprintf("/api/v1/sessions/%d/push", busy), nil, "push busy: the session is busy (Loading)"},
		{"resume a session that is not paused", fmt.Sprintf("/api/v1/sessions/%d/resume", idle), nil, "resume idle: the session is not paused (Running)"},
		{"reply to a session that has not started", fmt.Sprintf("/api/v1/sessions/%d/send", idle), map[string]any{"text": "hi"}, "send a prompt to idle: the session has not started"},
		{"merge into a session that has not started", fmt.Sprintf("/api/v1/sessions/%d/merge", idle), map[string]any{"source": busy}, "merge into idle: the session has not started"},
	} {
		status, out := env.do(http.MethodPost, c.path, c.body)
		assert.Equal(t, http.StatusConflict, status, c.name)
		assert.Contains(t, apiErrorOf(t, out), c.want, c.name)
	}
	assert.Equal(t, session.Loading, env.view(busy).Status, "a refusal changes nothing")
	assert.Equal(t, session.Running, env.view(idle).Status)
}

func TestAPI_SendChecksTheReply(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "idle", session.Running)}})
	path := fmt.Sprintf("/api/v1/sessions/%d/send", env.ids["idle"])

	for _, c := range []struct {
		name string
		body any
	}{
		{"an empty reply", map[string]any{"text": ""}},
		{"a blank reply", map[string]any{"text": " \n\t "}},
		{"no text", map[string]any{}},
		{"a reply over 64 KiB", map[string]any{"text": strings.Repeat("a", 64<<10+1)}},
		{"a field it does not know", map[string]any{"text": "hi", "from": "me"}},
		{"a body that is not JSON", "not json"},
	} {
		status, out := env.do(http.MethodPost, path, c.body)
		assert.Equal(t, http.StatusBadRequest, status, c.name)
		assert.NotEmpty(t, apiErrorOf(t, out), c.name)
	}

	// 64 KiB exactly is the longest the model is asked to take: it refuses
	// this session in its own words, since it never started.
	status, out := env.do(http.MethodPost, path, map[string]any{"text": strings.Repeat("a", 64<<10)})
	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, apiErrorOf(t, out), "the session has not started")
}

func TestAPI_AStoppingDaemonIs503(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	id := env.ids["one"]
	env.srv.Bye()
	require.Eventually(t, env.layer.client.Stopping, 5*time.Second, 10*time.Millisecond, "the client never heard the bye")

	status, out := env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/pause", id), nil)

	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Contains(t, apiErrorOf(t, out), "unavailable")
	assert.Equal(t, session.Running, env.view(id).Status, "the model never saw it")
}

func TestAPI_APendingRequestAnswers202AndItsOutcomeGoesToTheStream(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "slow", session.Running)}})
	env.layer.reqs.timeout = 100 * time.Millisecond
	late := make(chan lateNotice, 4)
	env.layer.reqs.setLate(func(device string, n noticeJSON) { late <- lateNotice{device: device, n: n} })

	// The loop holds the pause's job, so no Reply comes within the wait.
	status, out := env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/pause", env.ids["slow"]), nil)
	assert.Equal(t, http.StatusAccepted, status)
	assert.JSONEq(t, `{"pending": true}`, string(out))

	// The job finishes after the answer: an unstarted session can't be
	// paused, so the model raises the failure as a Notice and a Reply.
	jobs := env.loop.JobsForTest()
	require.Len(t, jobs, 1)
	env.loop.DeliverForTest(jobs[0]())
	env.layer.client.ReloadAccounts() // makes the server publish what the delivery produced
	select {
	case got := <-late:
		assert.Equal(t, "phone", got.device)
		assert.True(t, got.n.Error)
		assert.Contains(t, got.n.Text, "cannot pause instance that has not been started")
	case <-time.After(5 * time.Second):
		t.Fatal("the outcome never reached the device's stream")
	}
	select {
	case again := <-late:
		t.Fatalf("the failure came twice: %+v", again)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAPI_ModelStatus(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{core.ErrNoSession, http.StatusNotFound},
		{fmt.Errorf("pause x: %w", core.ErrNoSession), http.StatusNotFound},
		{core.ErrUnavailable, http.StatusServiceUnavailable},
		{fmt.Errorf("%w: connection lost", core.ErrUnavailable), http.StatusServiceUnavailable},
		{core.ErrWebOff, http.StatusServiceUnavailable},
		{core.ErrNoDevice, http.StatusUnauthorized},
		{fmt.Errorf("%w: %q", core.ErrNoDevice, "phone"), http.StatusUnauthorized},
		{errors.New("kill x: the session is busy (Loading)"), http.StatusConflict},
		{errors.New("push x: rejected"), http.StatusConflict},
	} {
		assert.Equal(t, c.want, modelStatus(c.err), c.err.Error())
	}
}

func TestAPI_CreateAndLaunchDefaultsNeedADevice(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, _, _ := env.send(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "x"}, false)
	assert.Equal(t, http.StatusUnauthorized, status)
	status, _, _ = env.send(http.MethodGet, fmt.Sprintf("/api/v1/launch-defaults?workspace=%d", env.ws), nil, false)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Empty(t, env.layer.client.Views(env.ws), "nothing was created")
}

func TestAPI_CreateStartsASessionWithTheChosenOptions(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, out := env.do(http.MethodPost, "/api/v1/sessions", map[string]any{
		"workspace": env.ws, "title": " fresh ", "prompt": "hello\n\n",
		"model": "opus", "permission_mode": "plan", "effort": "high",
	})

	require.Equal(t, http.StatusCreated, status, string(out))
	var got struct {
		ID      core.InstanceID `json:"id"`
		Notices []noticeJSON    `json:"notices"`
	}
	require.NoError(t, json.Unmarshal(out, &got))
	assert.NotZero(t, got.ID)
	assert.NotNil(t, got.Notices, "a list, even an empty one")
	v := env.view(got.ID)
	assert.Equal(t, "fresh", v.Title, "the title is trimmed")
	assert.Equal(t, session.Loading, v.Status, "the start plays out on the stream")
	opts, _ := launch.Parse(v.Program)
	assert.Equal(t, "opus", opts.Model)
	assert.Equal(t, "plan", opts.PermissionMode)
	assert.Equal(t, "high", opts.Effort)
}

func TestAPI_CreateRefusesWhatLoomSessionNewRefuses(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "taken", session.Running)}})
	ws := env.ws

	for _, c := range []struct {
		name   string
		body   any
		status int
		want   string
	}{
		{"no workspace", map[string]any{"title": "x"}, http.StatusBadRequest, "workspace: no such workspace"},
		{"an unknown workspace", map[string]any{"workspace": 424242, "title": "x"}, http.StatusBadRequest, "workspace: no such workspace"},
		{"a blank title", map[string]any{"workspace": ws, "title": "  "}, http.StatusBadRequest, "title cannot be empty"},
		{"a title too wide", map[string]any{"workspace": ws, "title": strings.Repeat("w", core.MaxTitleWidth+1)}, http.StatusBadRequest, "title cannot be longer than"},
		{"a title the workspace holds", map[string]any{"workspace": ws, "title": "taken"}, http.StatusConflict, `already has a session titled "taken"`},
		{"a model Claude lacks", map[string]any{"workspace": ws, "title": "x", "model": "gpt"}, http.StatusBadRequest, `model "gpt": want one of`},
		{"a permission mode it lacks", map[string]any{"workspace": ws, "title": "x", "permission_mode": "yolo"}, http.StatusBadRequest, `permission_mode "yolo": want one of`},
		{"an effort it lacks", map[string]any{"workspace": ws, "title": "x", "effort": "extreme"}, http.StatusBadRequest, `effort "extreme": want one of`},
		{"an unregistered account", map[string]any{"workspace": ws, "title": "x", "account": "ghost"}, http.StatusBadRequest, `account "ghost" is not registered`},
		{"a prompt over 64 KiB", map[string]any{"workspace": ws, "title": "x", "prompt": strings.Repeat("p", 64<<10+1)}, http.StatusBadRequest, "prompt: want at most"},
		{"a field it does not know", map[string]any{"workspace": ws, "title": "x", "base": "main"}, http.StatusBadRequest, "unknown field"},
	} {
		status, out := env.do(http.MethodPost, "/api/v1/sessions", c.body)
		assert.Equal(t, c.status, status, c.name)
		assert.Contains(t, apiErrorOf(t, out), c.want, c.name)
	}
	assert.Len(t, env.layer.client.Views(ws), 1, "only the session that was there")
}

func TestAPI_CreateFollowsTheWorkspacesProgram(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"aider"}`})

	status, out := env.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "x", "account": "default"})

	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "account: aider is not Claude", apiErrorOf(t, out))
	status, out = env.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "x"})
	assert.Equal(t, http.StatusCreated, status, string(out))
}

func TestAPI_CreateRefusesWhenRemoteControlIsBlocked(t *testing.T) {
	blocked := &session.RemoteControlAuth{State: session.RemoteControlAuthBlocked, Reason: "logged in with an API key"}

	env := newAPIEnv(t, apiFixture{auth: blocked})
	status, out := env.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "rc"})
	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, apiErrorOf(t, out), "remote control is unavailable: logged in with an API key")
	assert.Empty(t, env.layer.client.Views(env.ws), "nothing was created")

	// With remote control off in the workspace, there is nothing to block.
	off := newAPIEnv(t, apiFixture{auth: blocked, workspaceConfig: `{"default_program":"claude","claude_remote_control":false}`})
	status, out = off.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": off.ws, "title": "rc"})
	assert.Equal(t, http.StatusCreated, status, string(out))
}

func TestAPI_CreateRefusesAFullWorkspace(t *testing.T) {
	var insts []*session.Instance
	for i := 0; i < core.InstanceLimit; i++ {
		insts = append(insts, apiInstance(t, fmt.Sprintf("s%d", i), session.Running))
	}
	env := newAPIEnv(t, apiFixture{insts: insts})

	status, out := env.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "one more"})

	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, apiErrorOf(t, out), "you can't create more than")
}

// apiDefaults is the body of GET /api/v1/launch-defaults.
type apiDefaults struct {
	Account          string      `json:"account"`
	Accounts         []string    `json:"accounts"`
	Model            string      `json:"model"`
	Models           []string    `json:"models"`
	PermissionMode   string      `json:"permission_mode"`
	PermissionModes  []string    `json:"permission_modes"`
	Effort           string      `json:"effort"`
	Efforts          []string    `json:"efforts"`
	Usage            []usageJSON `json:"usage"`
	UsageStaleAfterS int         `json:"usage_stale_after_s"`
}

// defaults reads the launch defaults of the fixture's workspace.
func (e *apiEnv) defaults() apiDefaults {
	e.t.Helper()
	return e.defaultsOf(strconv.FormatUint(uint64(e.ws), 10))
}

// defaultsOf reads the launch defaults of the workspace the query names.
func (e *apiEnv) defaultsOf(workspace string) apiDefaults {
	e.t.Helper()
	status, out := e.do(http.MethodGet, "/api/v1/launch-defaults?workspace="+url.QueryEscape(workspace), nil)
	require.Equal(e.t, http.StatusOK, status, string(out))
	var got apiDefaults
	require.NoError(e.t, json.Unmarshal(out, &got))
	return got
}

func TestAPI_LaunchDefaultsFollowTheWorkspace(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"claude","claude_model":"sonnet","claude_permission_mode":"plan","claude_effort":"high"}`})
	names := env.layer.client.AccountNames()
	wantAccounts, wantAccount := []string{}, ""
	if names.Present {
		wantAccounts, wantAccount = names.Names, names.Default
	}

	got := env.defaults()

	assert.Equal(t, "sonnet", got.Model)
	assert.Equal(t, "plan", got.PermissionMode)
	assert.Equal(t, "high", got.Effort)
	assert.Equal(t, wantAccount, got.Account)
	assert.NotNil(t, got.Accounts, "a list, even an empty one")
	assert.ElementsMatch(t, wantAccounts, got.Accounts)
	assert.Equal(t, config.ClaudeModelAliases(), got.Models, "the app hard-codes none of the lists")
	assert.Equal(t, config.ClaudePermissionModes, got.PermissionModes)
	assert.Equal(t, config.ClaudeEfforts, got.Efforts)
}

func TestAPI_LaunchDefaultsOfAProgramThatIsNotClaudeOfferNoAccounts(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"aider"}`})

	got := env.defaults()

	assert.Equal(t, "", got.Account)
	assert.NotNil(t, got.Accounts, "a list, even an empty one")
	assert.Empty(t, got.Accounts, "the app offers no account picker for it")
	assert.Equal(t, "default", got.Model)
	assert.Equal(t, "default", got.PermissionMode)
	assert.Equal(t, "default", got.Effort)
}

func TestAPI_LaunchDefaultsNeedAWorkspace(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	for _, query := range []string{
		"", "?workspace=", "?workspace=abc", "?workspace=0", "?workspace=424242", "?workspace=-1",
		"?workspace=to", "?workspace=Toy", "?workspace=%20toy",
	} {
		status, out := env.do(http.MethodGet, "/api/v1/launch-defaults"+query, nil)
		assert.Equal(t, http.StatusBadRequest, status, query)
		assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, out), query)
	}
}

func TestAPI_LaunchDefaultsTakeTheWorkspaceAsAnIDOrAName(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"claude","claude_model":"sonnet"}`})

	assert.Equal(t, "sonnet", env.defaults().Model, "by ID")
	assert.Equal(t, "sonnet", env.defaultsOf("toy").Model, "by name")
	env.writeRegistry(env.def, config.Workspace{Name: "alias", Path: env.def.Path})
	assert.Equal(t, "sonnet", env.defaultsOf("alias").Model, "by a name the registry gained since the boot")
}

func TestAPI_LaunchDefaultsReadDigitsAsAnIDAndAnythingElseAsAName(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"claude","claude_model":"sonnet"}`})
	digits := strconv.FormatUint(uint64(env.ws), 10)
	named := newWorkspaceDef(t, digits) // its model is the default
	env.writeRegistry(env.def, named)

	assert.Equal(t, "sonnet", env.defaultsOf(digits).Model, "all digits is the ID, never the workspace of that name")
	assert.Equal(t, "sonnet", env.defaultsOf("0"+digits).Model, "leading zeros are the same ID")

	alpha := newWorkspaceDef(t, "alpha")
	env.writeRegistry(env.def, alpha)
	assert.Equal(t, "default", env.defaultsOf("alpha").Model, "a name is the workspace of that name")
}

func TestAPI_LaunchDefaultsByANameNeedAReadableRegistryAndByAnIDDoNot(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	require.NoError(t, os.WriteFile(filepath.Join(os.Getenv(config.EnvGlobalDir), "workspaces.json"), []byte("not json"), 0o644))

	status, out := env.do(http.MethodGet, "/api/v1/launch-defaults?workspace=toy", nil)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, out))
	env.defaults()
}

func TestAPI_LaunchDefaultsCarryTheAccountsUsage(t *testing.T) {
	at := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	env := newAPIEnv(t, apiFixture{usage: map[string]account.Usage{"default": {
		Available: true, Plan: "max",
		FiveHour: &account.Window{Pct: 62, ResetsAt: at.Add(2 * time.Hour)},
		SevenDay: &account.Window{Pct: 38},
		At:       at,
	}}})
	require.True(t, env.layer.client.AccountNames().Present, "fixture: the boot loaded a registry naming default")
	require.Eventually(t, func() bool {
		u, _ := env.layer.client.AccountUsage("default")
		return u.Available
	}, 5*time.Second, 10*time.Millisecond, "fixture: the sample reached the layer's replica")

	status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/launch-defaults?workspace=%d", env.ws), nil)
	require.Equal(t, http.StatusOK, status, string(out))
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &raw))
	assert.JSONEq(t, `[{"account": "default", "plan": "max", "five_hour": {"pct": 62, "resets_at": "2026-12-08T11:30:00Z"}, "seven_day": {"pct": 38, "resets_at": ""}, "at": "2026-12-08T09:30:00Z"}]`,
		string(raw["usage"]), "the stream's usageJSON shape")
	assert.JSONEq(t, strconv.Itoa(int(core.UsageStaleAfter/time.Second)), string(raw["usage_stale_after_s"]))
	for _, field := range []string{"account", "accounts", "model", "models", "permission_mode", "permission_modes", "effort", "efforts"} {
		assert.Contains(t, raw, field, "the fields from before are all still sent")
	}
}

func TestAPI_LaunchDefaultsWithoutASampleSendAnEmptyUsageList(t *testing.T) {
	env := newAPIEnv(t, apiFixture{usage: map[string]account.Usage{"default": {Available: false, Plan: "api", At: time.Now()}}})

	status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/launch-defaults?workspace=%d", env.ws), nil)
	require.Equal(t, http.StatusOK, status, string(out))
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &raw))
	assert.JSONEq(t, `[]`, string(raw["usage"]), "a list, never null; an account without plan limits is left out")
	assert.Equal(t, int(core.UsageStaleAfter/time.Second), env.defaults().UsageStaleAfterS)
}

// notify is the paired device's notification settings in the model.
func (e *apiEnv) notify() core.NotifySettings {
	e.t.Helper()
	for _, d := range e.loop.Web().Devices {
		if d.Name == "phone" {
			return d.Notify
		}
	}
	e.t.Fatal("the model holds no device named phone")
	return core.NotifySettings{}
}

func TestAPI_DeviceRoutesNeedADevice(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	for _, c := range []struct{ method, path string }{
		{http.MethodPut, "/api/v1/device"},
		{http.MethodPost, "/api/v1/device/push"},
		{http.MethodDelete, "/api/v1/device/push"},
		{http.MethodDelete, "/api/v1/device"},
	} {
		status, _, _ := env.send(c.method, c.path, map[string]any{}, false)
		assert.Equal(t, http.StatusUnauthorized, status, c.method+" "+c.path)
	}
	assert.Len(t, env.loop.Web().Devices, 1, "nobody was unpaired")
}

func TestAPI_PutDeviceChangesOnlyWhatItNames(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	before := env.notify()

	status, out := env.do(http.MethodPut, "/api/v1/device", map[string]any{"waiting": !before.Waiting})
	require.Equal(t, http.StatusOK, status, string(out))
	var dev struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(out, &dev))
	assert.Equal(t, "phone", dev.Name)
	after := env.notify()
	assert.Equal(t, !before.Waiting, after.Waiting)
	assert.Equal(t, before.Finished, after.Finished, "a setting left out stays")
	assert.True(t, after.PausedUntil.IsZero())

	// Pausing keeps the settings it does not name.
	start := time.Now()
	status, out = env.do(http.MethodPut, "/api/v1/device", map[string]any{"pause": "1h"})
	require.Equal(t, http.StatusOK, status, string(out))
	paused := env.notify()
	assert.Equal(t, !before.Waiting, paused.Waiting)
	assert.WithinDuration(t, start.Add(time.Hour), paused.PausedUntil, time.Minute)

	status, out = env.do(http.MethodPut, "/api/v1/device", map[string]any{"pause": "none"})
	require.Equal(t, http.StatusOK, status, string(out))
	assert.True(t, env.notify().PausedUntil.IsZero())
}

func TestAPI_PutDeviceRefusesWhatItCannotUse(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	before := env.notify()

	for _, c := range []struct {
		name string
		body any
		want string
	}{
		{"a pause it has no word for", map[string]any{"pause": "2h"}, `pause: want "1h" or "none"`},
		{"a setting that is not a boolean", map[string]any{"waiting": "yes"}, "bad request"},
		{"a field it does not know", map[string]any{"vibrate": true}, "unknown field"},
		{"a body that is not JSON", "not json", "bad request"},
	} {
		status, out := env.do(http.MethodPut, "/api/v1/device", c.body)
		assert.Equal(t, http.StatusBadRequest, status, c.name)
		assert.Contains(t, apiErrorOf(t, out), c.want, c.name)
	}
	assert.Equal(t, before, env.notify(), "a refused change changes nothing")
}

// apiSubscription is a push subscription body in the shape of the browser's
// PushSubscription.toJSON(), with a real P-256 point, its keys encoded by enc.
func apiSubscription(t *testing.T, endpoint string, enc *base64.Encoding) map[string]any {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	require.NoError(t, err)
	auth := make([]byte, 16)
	_, err = rand.Read(auth)
	require.NoError(t, err)
	return map[string]any{
		"endpoint":       endpoint,
		"expirationTime": nil,
		"keys": map[string]string{
			"p256dh": enc.EncodeToString(key.PublicKey().Bytes()),
			"auth":   enc.EncodeToString(auth),
		},
	}
}

func TestAPI_PostPushStoresTheSubscription(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	devicePush := func() core.PushState {
		for _, d := range env.loop.Web().Devices {
			if d.Name == "phone" {
				return d.Push
			}
		}
		return "no device"
	}
	require.Equal(t, core.PushNone, devicePush())
	const apple = "https://web.push.apple.com/push/1"

	// A host the daemon would not post to, and a key of the wrong size, are
	// refused before the model hears of them.
	status, out := env.do(http.MethodPost, "/api/v1/device/push", apiSubscription(t, "https://evil.example.com/push/1", base64.RawURLEncoding))
	assert.Equal(t, http.StatusBadRequest, status)
	assert.NotEmpty(t, apiErrorOf(t, out))
	short := apiSubscription(t, apple, base64.RawURLEncoding)
	short["keys"] = map[string]string{"p256dh": "AAAA", "auth": "AAAA"}
	status, out = env.do(http.MethodPost, "/api/v1/device/push", short)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.NotEmpty(t, apiErrorOf(t, out))
	assert.Equal(t, core.PushNone, devicePush(), "refused: nothing stored")

	// Keys with their padding are taken: the model takes only the unpadded.
	status, out = env.do(http.MethodPost, "/api/v1/device/push", apiSubscription(t, apple, base64.URLEncoding))
	require.Equal(t, http.StatusOK, status, string(out))
	var dev struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(out, &dev))
	assert.Equal(t, "phone", dev.Name)
	assert.Equal(t, core.PushOK, devicePush())

	status, out = env.do(http.MethodPost, "/api/v1/device/push", apiSubscription(t, apple, base64.RawURLEncoding))
	assert.Equal(t, http.StatusOK, status, string(out))
}

func TestAPI_DeletePushDropsTheSubscription(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	devicePush := func(name string) core.PushState {
		for _, d := range env.loop.Web().Devices {
			if d.Name == name {
				return d.Push
			}
		}
		return "no device"
	}
	targets := func() []string {
		var names []string
		for _, t := range env.loop.PushTargets() {
			names = append(names, t.Device)
		}
		return names
	}

	// With no subscription there is nothing to drop: the state stays none.
	status, out := env.do(http.MethodDelete, "/api/v1/device/push", nil)
	require.Equal(t, http.StatusNoContent, status, string(out))
	assert.Equal(t, core.PushNone, devicePush("phone"), "nothing to expire")

	status, out = env.do(http.MethodPost, "/api/v1/device/push", apiSubscription(t, "https://web.push.apple.com/push/1", base64.RawURLEncoding))
	require.Equal(t, http.StatusOK, status, string(out))
	require.Equal(t, core.PushOK, devicePush("phone"))
	require.Equal(t, []string{"phone"}, targets(), "control: the sender would push to it")

	// A second device that sorts before the phone: the drop is the asking
	// device's only.
	env.pair(t, env.addr, "iPad")
	other := apiSubscription(t, "https://web.push.apple.com/push/2", base64.RawURLEncoding)
	keys := other["keys"].(map[string]string)
	_, err := env.loop.SetPushSubscription("iPad", core.PushSubscription{Endpoint: other["endpoint"].(string), P256DH: keys["p256dh"], Auth: keys["auth"]})
	require.NoError(t, err)
	require.Equal(t, []string{"iPad", "phone"}, targets())

	status, out = env.do(http.MethodDelete, "/api/v1/device/push", nil)
	assert.Equal(t, http.StatusNoContent, status, string(out))
	assert.Equal(t, core.PushExpired, devicePush("phone"), "the app shows notifications to turn on again")
	assert.Equal(t, core.PushOK, devicePush("iPad"), "another device's subscription is not dropped")
	assert.Equal(t, []string{"iPad"}, targets(), "nothing is pushed to the dropped subscription, still to the other")
	assert.Len(t, env.loop.Web().Devices, 2, "both stay paired")
}

// A subscription web.json holds that fails the check on load is no push
// target, and its device's state reads "failing: 0"; the app's launch check
// finds a phone with no push to drop and sends DELETE, which still records the
// subscription as expired, as the spec says, and does not leave the app to
// find the same state on every launch.
func TestAPI_DeletePushDropsASubscriptionLoadedRefused(t *testing.T) {
	token := []byte(strings.Repeat("t", 32)) // the cookie's 32 bytes; web.json holds their SHA-256
	sum := sha256.Sum256(token)
	hash := hex.EncodeToString(sum[:])
	env := newAPIEnv(t, apiFixture{webJSON: `{"version":1,"devices":[` +
		`{"name":"stale","token_sha256":"` + hash + `","paired":"2026-10-01T09:00:00Z","last_seen":"2026-10-01T09:00:00Z",` +
		`"notify":{"waiting":true,"finished":true,"paused_until":""},` +
		`"push":{"endpoint":"https://attacker.example.com/abc","p256dh":"pk","auth":"au"},"push_state":"ok"}]}`})
	devicePush := func(name string) core.PushState {
		for _, d := range env.loop.Web().Devices {
			if d.Name == name {
				return d.Push
			}
		}
		return "no device"
	}
	require.Equal(t, core.PushFailing(0), devicePush("stale"), "control: it loaded as refused")
	require.Empty(t, env.loop.PushTargets(), "control: and is no target")
	env.cookie = &http.Cookie{Name: cookieName, Value: base64.RawURLEncoding.EncodeToString(token)}

	status, out := env.do(http.MethodDelete, "/api/v1/device/push", nil)

	assert.Equal(t, http.StatusNoContent, status, string(out))
	assert.Equal(t, core.PushExpired, devicePush("stale"), "the app shows notifications to turn on again, once")
	assert.Equal(t, core.PushNone, devicePush("phone"), "the paired phone is not touched")
}

func TestAPI_DeleteDeviceUnpairsThePhone(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, out, header := env.send(http.MethodDelete, "/api/v1/device", nil, true)

	assert.Equal(t, http.StatusNoContent, status, string(out))
	cleared := false
	for _, c := range (&http.Response{Header: header}).Cookies() {
		if c.Name == cookieName {
			cleared = true
			assert.Negative(t, c.MaxAge, "the cookie is expired on the phone")
		}
	}
	assert.True(t, cleared, "the response clears the device cookie")
	assert.Empty(t, env.loop.Web().Devices)
	status, _ = env.do(http.MethodPut, "/api/v1/device", map[string]any{"waiting": true})
	assert.Equal(t, http.StatusUnauthorized, status, "the token no longer names a device")
	status, _ = env.do(http.MethodDelete, "/api/v1/device", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "and unpairing twice is refused, not an error")
}

// apiAnswer is a response, read, or the error that kept the request from
// being made or read.
type apiAnswer struct {
	status int
	header http.Header
	body   []byte
	err    error
}

// async makes the request on a goroutine of its own and returns where its
// answer will come, so a test can play the loop's part while the handler
// waits. The goroutine asserts nothing (require ends only the goroutine it
// runs on): a failure comes back in the answer, which answer checks on the
// test goroutine.
func (e *apiEnv) async(method, path string, body any) <-chan apiAnswer {
	ch := make(chan apiAnswer, 1)
	go func() {
		ch <- e.exchange(method, path, body)
	}()
	return ch
}

// exchange is do without testify: the request as the paired device, and its
// response or the error that stopped it.
func (e *apiEnv) exchange(method, path string, body any) apiAnswer {
	var raw string
	switch b := body.(type) {
	case nil:
	case string:
		raw = b
	default:
		enc, err := json.Marshal(b)
		if err != nil {
			return apiAnswer{err: err}
		}
		raw = string(enc)
	}
	req, err := http.NewRequest(method, "http://"+e.addr+path, strings.NewReader(raw))
	if err != nil {
		return apiAnswer{err: err}
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", "http://"+e.addr)
	}
	req.AddCookie(e.cookie)
	resp, err := httpClient().Do(req)
	if err != nil {
		return apiAnswer{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	return apiAnswer{status: resp.StatusCode, header: resp.Header, body: data, err: err}
}

// heldJob waits for the loop to hold a job, the handler's request having
// reached it, and returns the job.
func (e *apiEnv) heldJob() core.Job {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if jobs := e.loop.JobsForTest(); len(jobs) > 0 {
			require.Len(e.t, jobs, 1)
			return jobs[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatal("the request never reached the loop")
	return nil
}

// lastReq is the ID of the web client's latest request.
func (e *apiEnv) lastReq() core.ReqID {
	e.layer.reqs.mu.Lock()
	defer e.layer.reqs.mu.Unlock()
	return e.layer.reqs.last
}

// finish delivers a job's result as the loop would and wakes the server to
// publish what it produced.
func (e *apiEnv) finish(result any) {
	e.loop.DeliverForTest(result)
	e.layer.client.ReloadAccounts()
}

// answer waits for an async request's answer.
func (e *apiEnv) answer(ch <-chan apiAnswer) apiAnswer {
	e.t.Helper()
	select {
	case got := <-ch:
		require.NoError(e.t, got.err, "the request")
		return got
	case <-time.After(10 * time.Second):
		e.t.Fatal("the handler never answered")
		return apiAnswer{}
	}
}

// lateRecorder replaces where late notices go with a channel.
func (e *apiEnv) lateRecorder() <-chan lateNotice {
	late := make(chan lateNotice, 8)
	e.layer.reqs.setLate(func(device string, n noticeJSON) { late <- lateNotice{device: device, n: n} })
	return late
}

func TestAPI_AnOpThatWorksAnswers200WithItsNotices(t *testing.T) {
	for _, c := range []struct {
		action string
		result func(inst *session.Instance, req core.ReqID, id core.InstanceID) any
		want   []noticeJSON
	}{
		{"kill", func(inst *session.Instance, req core.ReqID, id core.InstanceID) any {
			return core.TrackedForTest(req, id, core.KillResult{Instance: inst, Title: inst.Title, Notice: errors.New("kept the stash abc123")})
		}, []noticeJSON{{Text: "kept the stash abc123", Error: true}}},
		{"pause", func(inst *session.Instance, req core.ReqID, id core.InstanceID) any {
			return core.TrackedForTest(req, id, core.PauseResult{Title: inst.Title})
		}, []noticeJSON{}},
	} {
		t.Run(c.action, func(t *testing.T) {
			inst := apiInstance(t, "one", session.Running)
			env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
			id := env.ids["one"]
			late := env.lateRecorder()

			ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/%s", id, c.action), nil)
			env.heldJob() // the request is at the loop; its job is never run
			env.finish(c.result(inst, env.lastReq(), id))
			got := env.answer(ch)

			require.Equal(t, http.StatusOK, got.status, string(got.body))
			var body struct {
				Notices []noticeJSON `json:"notices"`
			}
			require.NoError(t, json.Unmarshal(got.body, &body))
			require.NotNil(t, body.Notices, "a list, even an empty one")
			require.Len(t, body.Notices, len(c.want))
			for i, want := range c.want {
				assert.Equal(t, want.Text, body.Notices[i].Text)
				assert.Equal(t, want.Error, body.Notices[i].Error)
			}
			select {
			case n := <-late:
				t.Fatalf("a notice that rode the answer also went to the stream: %+v", n)
			case <-time.After(200 * time.Millisecond):
			}
			assert.Equal(t, []loggedAction{{device: "phone", name: c.action, session: id, result: "200 ok"}}, env.logged())
		})
	}
}

func TestAPI_AFailedOpAnswers409AndItsRepeatedNoticeStaysOffTheStream(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	id := env.ids["one"]
	late := env.lateRecorder()

	ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/pause", id), nil)
	job := env.heldJob()
	// An unstarted session can't be paused: the model raises the failure as
	// a Notice and as the Reply's error.
	env.finish(job())
	got := env.answer(ch)

	require.Equal(t, http.StatusConflict, got.status, string(got.body))
	text := apiErrorOf(t, got.body)
	assert.Contains(t, text, "cannot pause instance that has not been started")
	select {
	case n := <-late:
		t.Fatalf("the notice that repeats the error also went to the stream: %+v", n)
	case <-time.After(200 * time.Millisecond):
	}
	assert.Equal(t, []loggedAction{{device: "phone", name: "pause", session: id, result: "409 " + text}}, env.logged())
}

func TestAPI_SendCarriesTheWebOrigin(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "idle", session.Running)}})

	// The model refuses it (never started), but the call is what is pinned.
	status, _ := env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/send", env.ids["idle"]), map[string]any{"text": "  hi  "})

	assert.Equal(t, http.StatusConflict, status)
	env.rb.mu.Lock()
	defer env.rb.mu.Unlock()
	require.Len(t, env.rb.sent, 1)
	assert.Equal(t, core.Message{Text: "hi", Origin: core.OriginWeb}, env.rb.sent[0], "the person's own words, no From line")
}

func TestAPI_SendTakesAModeAndAnswersTheMessagesID(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "idle", session.Running)}})
	path := fmt.Sprintf("/api/v1/sessions/%d/send", env.ids["idle"])
	env.rb.onSend = answerLatest(env.layer, func(req core.ReqID) []core.Event {
		return []core.Event{core.Reply{Req: req, ID: env.ids["idle"], Message: "0123456789abcdef"}}
	})

	for _, c := range []struct {
		name string
		body map[string]any
		want core.SendMode
	}{
		{"no mode", map[string]any{"text": "hi"}, ""},
		{"an empty mode", map[string]any{"text": "hi", "mode": ""}, ""},
		{"when_finished", map[string]any{"text": "hi", "mode": "when_finished"}, core.SendWhenFinished},
		{"next_step", map[string]any{"text": "hi", "mode": "next_step"}, core.SendNextStep},
		{"now is passed to the model, which decides", map[string]any{"text": "hi", "mode": "now"}, core.SendNow},
	} {
		env.rb.sent = nil
		status, out := env.do(http.MethodPost, path, c.body)
		require.Equal(t, http.StatusOK, status, c.name+": "+string(out))
		var raw map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(out, &raw))
		assert.JSONEq(t, `"0123456789abcdef"`, string(raw["id"]), c.name)
		assert.JSONEq(t, `[]`, string(raw["notices"]), c.name)
		require.Len(t, env.rb.sent, 1, c.name)
		assert.Equal(t, core.Message{Text: "hi", Origin: core.OriginWeb, Mode: c.want}, env.rb.sent[0], c.name)
	}

	env.rb.sent = nil
	status, out := env.do(http.MethodPost, path, map[string]any{"text": "hi", "mode": "soon"})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "mode: want when_finished, next_step or now", apiErrorOf(t, out))
	assert.Empty(t, env.rb.sent, "an unknown mode never reaches the model")
}

func TestAPI_AMessageActionCancelsOrIsRefused(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "idle", session.Running)}})
	id := env.ids["idle"]
	const msg = "0123456789abcdef"
	base := fmt.Sprintf("/api/v1/sessions/%d/messages/", id)
	env.rb.onCancel = answerLatest(env.layer, func(req core.ReqID) []core.Event {
		return []core.Event{core.Reply{Req: req, ID: id}}
	})

	status, out := env.do(http.MethodPost, base+msg+"/cancel", nil)
	require.Equal(t, http.StatusOK, status, string(out))
	assert.JSONEq(t, `{"notices":[]}`, string(out))
	assert.Equal(t, []cancelCall{{id, msg}}, env.rb.cancels)

	env.rb.onCancel = answerLatest(env.layer, func(req core.ReqID) []core.Event {
		return []core.Event{core.Reply{Req: req, Err: errors.New("cancel idle: the message was already handed to Claude")}}
	})
	status, out = env.do(http.MethodPost, base+msg+"/cancel", nil)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "cancel idle: the message was already handed to Claude", apiErrorOf(t, out), "the model's own words")

	env.rb.cancels = nil
	status, out = env.do(http.MethodPost, base+msg+"/drop", nil)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "no such action", apiErrorOf(t, out))
	for _, bad := range []string{"XYZ", "0123456789ABCDEF", "0123456789abcdeg", "0123456789abcde"} {
		status, out = env.do(http.MethodPost, base+bad+"/cancel", nil)
		assert.Equal(t, http.StatusBadRequest, status, bad)
		assert.Contains(t, apiErrorOf(t, out), "msg:", bad)
	}
	status, _ = env.do(http.MethodPost, "/api/v1/sessions/999999/messages/"+msg+"/cancel", nil)
	assert.Equal(t, http.StatusNotFound, status, "no such session")
	assert.Empty(t, env.rb.cancels, "none of those reached the model")
}

func TestAPI_EveryAnswerIsLoggedWithItsStatus(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{
		apiInstance(t, "idle", session.Running),
		apiInstance(t, "taken", session.Running),
	}})
	idle := env.ids["idle"]
	send := fmt.Sprintf("/api/v1/sessions/%d/send", idle)
	merge := fmt.Sprintf("/api/v1/sessions/%d/merge", idle)

	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, send, "not json"},
		{http.MethodPost, send, map[string]any{"text": " "}},
		{http.MethodPost, "/api/v1/sessions/999999/kill", nil},
		{http.MethodPost, merge, map[string]any{"source": 0}},
		{http.MethodPost, merge, map[string]any{"source": 999999}},
		{http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": " "}},
		{http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "taken"}},
		{http.MethodGet, "/api/v1/launch-defaults?workspace=0", nil},
		{http.MethodPut, "/api/v1/device", map[string]any{"pause": "2h"}},
		{http.MethodPut, "/api/v1/device", map[string]any{"waiting": false}},
		{http.MethodPost, "/api/v1/device/push", map[string]any{}},
		{http.MethodDelete, "/api/v1/device/push", nil},
	} {
		env.do(c.method, c.path, c.body)
	}

	got := env.logged()
	want := []struct {
		name, result string
		session      core.InstanceID
	}{
		{"send", "400 bad request: ", idle},
		{"send", "400 text: want 1 to 65536 bytes", idle},
		{"kill", "404 no such session", 0},
		{"merge", "400 source: want a session ID", idle},
		{"merge", "404 source: no such session", idle},
		{"create", "400 title cannot be empty", 0},
		{"create", `409 toy already has a session titled "taken"`, 0},
		{"launch-defaults", "400 workspace: no such workspace", 0},
		{"notify", `400 pause: want "1h" or "none"`, 0},
		{"notify", "200 ok", 0},
		{"subscribe", "400 ", 0},
		{"unsubscribe", "204 ok", 0},
	}
	require.Len(t, got, len(want))
	for i, w := range want {
		assert.Equal(t, "phone", got[i].device, w.name)
		assert.Equal(t, w.name, got[i].name)
		assert.Equal(t, w.session, got[i].session, w.name)
		assert.True(t, strings.HasPrefix(got[i].result, w.result), "%s: %q does not begin %q", w.name, got[i].result, w.result)
	}
}

func TestAPI_ADeviceRouteFailureIsLoggedWithItsStatus(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	require.NoError(t, env.loop.RevokeDevice("phone")) // the model forgot it behind the layer's back

	// The cookie no longer names a device, so the route is not reached; call
	// the handler as authed would for a device that was there a moment ago.
	for _, c := range []struct {
		name   string
		call   func(w http.ResponseWriter, r *http.Request, device string)
		status int
	}{
		{"notify", routeNamed(t, env.layer, "putDevice").serve, http.StatusUnauthorized},
		{"subscribe", routeNamed(t, env.layer, "postPush").serve, http.StatusUnauthorized},
	} {
		body := `{"waiting": true}`
		if c.name == "subscribe" {
			enc, err := json.Marshal(apiSubscription(t, "https://web.push.apple.com/push/1", base64.RawURLEncoding))
			require.NoError(t, err)
			body = string(enc)
		}
		w := httptest.NewRecorder()
		c.call(w, httptest.NewRequest(http.MethodPut, "/api/v1/device", strings.NewReader(body)), "phone")
		assert.Equal(t, c.status, w.Code, c.name)
	}

	got := env.logged()
	require.Len(t, got, 2)
	for _, a := range got {
		assert.True(t, strings.HasPrefix(a.result, "401 "), "%s: %q holds the status in one format", a.name, a.result)
	}
}

func TestAPI_DeleteDeviceOfADeviceAlreadyGoneIs204(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	// A CLI revoke lands between authed and the handler: the model no longer
	// has the device, and tells the layer so over the wire, as text.
	require.NoError(t, env.loop.RevokeDevice("phone"))
	err := env.layer.client.RevokeDevice("phone")
	require.Error(t, err)
	require.NotErrorIs(t, err, core.ErrNoDevice, "control: the sentinel does not cross the wire")

	w := httptest.NewRecorder()
	routeNamed(t, env.layer, "deleteDevice").serve(w, httptest.NewRequest(http.MethodDelete, "/api/v1/device", nil), "phone")

	assert.Equal(t, http.StatusNoContent, w.Code, "a device already gone is a device unpaired")
	assert.Equal(t, []loggedAction{{device: "phone", name: "unpair", result: "204 ok"}}, env.logged())
}

func TestAPI_CreateTakesAPromptOf64KiBExactly(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, out := env.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "long", "prompt": strings.Repeat("p", 64<<10)})

	assert.Equal(t, http.StatusCreated, status, string(out))
}

func TestAPI_MergeRefusesASourceBeyondWhatJSONHolds(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "idle", session.Running)}})
	merge := fmt.Sprintf("/api/v1/sessions/%d/merge", env.ids["idle"])

	status, out := env.do(http.MethodPost, merge, `{"source": 9007199254740992}`) // 2^53
	assert.Equal(t, http.StatusBadRequest, status, string(out))
	assert.Equal(t, "source: want a session ID", apiErrorOf(t, out))

	// 2^53-1 is the largest ID the layer names; none holds it.
	status, out = env.do(http.MethodPost, merge, `{"source": 9007199254740991}`)
	assert.Equal(t, http.StatusNotFound, status, string(out))
	assert.Equal(t, "source: no such session", apiErrorOf(t, out))
}

func TestAPI_CreateInAWorkspaceWhoseStorageRefusesWritesIs409(t *testing.T) {
	env := newAPIEnv(t, apiFixture{stateJSON: `{"instances":{"not":"an array"}}`})
	v, ok := env.layer.client.Workspace(env.ws)
	require.True(t, ok)
	require.True(t, v.WritesRefused, "control: the fixture's storage refuses writes")

	status, out := env.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "x"})

	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, apiErrorOf(t, out), "new sessions can't be created here")
}

func TestAPI_CreateTakesTheDefaultAccountOnAClaudeWorkspace(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, out := env.do(http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": env.ws, "title": "x", "account": "default"})

	// "default" is no registered account, and still a name the layer takes.
	assert.Equal(t, http.StatusCreated, status, string(out))
}

// openStream connects the paired device's stream and reads its snapshot.
func (e *apiEnv) openStream() (*streamReader, snapshotJSON) {
	e.t.Helper()
	resp := httpDo(e.t, e.addr, http.MethodGet, "/api/v1/stream", "", func(r *http.Request) { r.AddCookie(e.cookie) })
	require.Equal(e.t, http.StatusOK, resp.StatusCode)
	s := readFrames(e.t, resp)
	return s, unframe[snapshotJSON](e.t, s.expect("snapshot"))
}

func TestAPI_AResponsesNoticesAreKeptForTheNextSnapshotAndNotSentLive(t *testing.T) {
	inst := apiInstance(t, "one", session.Running)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	id := env.ids["one"]
	live, _ := env.openStream()

	ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/kill", id), nil)
	env.heldJob()
	env.finish(core.TrackedForTest(env.lastReq(), id, core.KillResult{Instance: inst, Title: inst.Title, Notice: errors.New("kept the stash abc123")}))
	got := env.answer(ch)
	require.Equal(t, http.StatusOK, got.status, string(got.body))

	_, snap := env.openStream()
	require.Len(t, snap.Notices, 1, "kept once, though the response carried it")
	assert.Contains(t, snap.Notices[0].Text, "kept the stash abc123")
	assert.True(t, snap.Notices[0].Error)
	live.none(200 * time.Millisecond) // the response showed it; the stream would show it twice
}

func TestAPI_ACreatesNoticesAreKeptToo(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	c := newActCall(env)
	c.notice(noticeJSON{Text: "prompt not sent", At: time.Now()})

	out, err := c.actCreated(replyWith(env.layer, func(req core.ReqID) []core.Event {
		return []core.Event{core.Reply{Req: req, ID: 7}}
	}))

	require.NoError(t, err)
	assert.Equal(t, core.InstanceID(7), out.ID)
	_, snap := env.openStream()
	require.Len(t, snap.Notices, 1)
	assert.Equal(t, "prompt not sent", snap.Notices[0].Text)
}

// It pins the 202 path only: the wait runs out, so the failure reaches the
// stream and no response carries it. The 200 path, whose response carries the
// notices and keeps them, is TestAPI_AResponsesNoticesAreKeptForTheNextSnapshotAndNotSentLive
// (and the 201 path TestAPI_ACreatesNoticesAreKeptToo); the 409 path, whose
// error is dropped rather than kept, is TestAPI_AFailedOpsErrorIsNotAKeptNotice.
func TestAPI_ANoticeThatReachedTheStreamIsNotKeptAgainByTheResponse(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "slow", session.Running)}})
	env.layer.reqs.timeout = 100 * time.Millisecond

	// The wait runs out (202) and the failure, a notice and the Reply's
	// error, follows on the device's stream.
	status, _ := env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/pause", env.ids["slow"]), nil)
	require.Equal(t, http.StatusAccepted, status)
	jobs := env.loop.JobsForTest()
	require.Len(t, jobs, 1)
	env.loop.DeliverForTest(jobs[0]())
	env.layer.client.ReloadAccounts()
	require.Eventually(t, func() bool {
		env.layer.hub.mu.Lock()
		defer env.layer.hub.mu.Unlock()
		return len(env.layer.hub.notices) > 0
	}, 5*time.Second, 10*time.Millisecond)
	time.Sleep(200 * time.Millisecond)

	_, snap := env.openStream()
	require.Len(t, snap.Notices, 1, "the streamed failure is kept once")
	assert.Contains(t, snap.Notices[0].Text, "cannot pause instance that has not been started")
}

func TestAPI_AFailedOpsErrorIsNotAKeptNotice(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	id := env.ids["one"]

	ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/pause", id), nil)
	env.finish(env.heldJob()())
	require.Equal(t, http.StatusConflict, env.answer(ch).status)

	_, snap := env.openStream()
	assert.Empty(t, snap.Notices, "the 409 carries the error; the repeated notice is dropped, not kept")
}

func TestAPI_KeptResponseNoticesKeepTheLastTwentyInOrder(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	env.layer.hub.publish("notice", noticeJSON{Text: "first", At: time.Now()})
	for i := range recentNotices + 3 {
		_, err := env.layer.settle("phone", core.Reply{}, []noticeJSON{{Text: fmt.Sprintf("r%d", i), At: time.Now()}}, true)
		require.NoError(t, err)
	}

	_, snap := env.openStream()

	require.Len(t, snap.Notices, recentNotices)
	assert.Equal(t, "r3", snap.Notices[0].Text)
	assert.Equal(t, fmt.Sprintf("r%d", recentNotices+2), snap.Notices[recentNotices-1].Text)
}

// apiWithMessage is a fixture session whose Claude ended its turn saying msg,
// as a Stop hook reports it.
func apiWithMessage(t *testing.T, title, msg string) *session.Instance {
	t.Helper()
	inst := apiInstance(t, title, session.Ready)
	require.True(t, inst.ApplyHookScan(session.HookScanResult{LaunchID: "0123456789abcdef", Replayed: true, Events: []hooks.Event{
		{Name: hooks.EventStop, LastAssistantMessage: msg, At: time.Now()},
	}}))
	return inst
}

func TestAPI_TheMessageIsTheTreeOfTheLastMessage(t *testing.T) {
	msg := "# Done\n\nSee [the PR](https://github.com/o/r/pull/318).\n\nRun <script>x</script> now"
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiWithMessage(t, "one", msg), apiInstance(t, "quiet", session.Running)}})

	status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/message", env.ids["one"]), nil)

	require.Equal(t, http.StatusOK, status, "body: %s", out)
	var got messageJSON
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Equal(t, msg, got.Text, "the text the tree was built from")
	assert.False(t, got.Truncated)
	blocks, err := json.Marshal(got.Blocks)
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"t": "h", "level": 1, "c": [{"t": "text", "v": "Done"}]},
		{"t": "p", "c": [{"t": "text", "v": "See "}, {"t": "a", "href": "https://github.com/o/r/pull/318", "c": [{"t": "text", "v": "the PR"}]}, {"t": "text", "v": "."}]},
		{"t": "p", "c": [{"t": "text", "v": "Run "}, {"t": "text", "v": "<script>"}, {"t": "text", "v": "x"}, {"t": "text", "v": "</script>"}, {"t": "text", "v": " now"}]}
	]`, string(blocks), "the script is text")

	status, out = env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/message", env.ids["quiet"]), nil)
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"text": "", "blocks": [], "truncated": false}`, string(out), "no last message: an empty tree")

	status, out = env.do(http.MethodGet, "/api/v1/sessions/999999/message", nil)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "no such session", apiErrorOf(t, out))
}

func TestAPI_QuickRepliesStoreAListAndNullRestoresTheDefaults(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, out := env.do(http.MethodPut, "/api/v1/quick-replies", map[string]any{"replies": []string{" ship it ", "yes", "yes"}})
	require.Equal(t, http.StatusOK, status, "body: %s", out)
	assert.JSONEq(t, `{"quick_replies": ["ship it", "yes"]}`, string(out))
	require.Eventually(t, func() bool {
		q := env.layer.client.Web().QuickReplies
		return len(q) == 2 && q[0] == "ship it" && q[1] == "yes"
	}, 5*time.Second, 10*time.Millisecond, "the web client's replica follows the model")

	status, out = env.do(http.MethodPut, "/api/v1/quick-replies", map[string]any{"replies": []string{}})
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"quick_replies": []}`, string(out), "no chips is an empty list")

	status, out = env.do(http.MethodPut, "/api/v1/quick-replies", map[string]any{"replies": nil})
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"quick_replies": ["yes", "continue", "/compact", "/clear"]}`, string(out), "null: the defaults")
}

func TestAPI_QuickRepliesRefuseABadList(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	thirteen := make([]string, 13)
	for i := range thirteen {
		thirteen[i] = fmt.Sprintf("reply %d", i)
	}

	for _, tc := range []struct {
		name string
		body any
		want string
	}{
		{"an empty reply", map[string]any{"replies": []string{"yes", ""}}, "quick replies: reply 2 is empty"},
		{"a newline", map[string]any{"replies": []string{"one\ntwo"}}, "control character"},
		{"a reply too long", map[string]any{"replies": []string{strings.Repeat("a", 101)}}, "longer than 100 characters"},
		{"thirteen replies", map[string]any{"replies": thirteen}, "13 replies; at most 12"},
		{"a field the route does not take", map[string]any{"replys": []string{"yes"}}, "bad request"},
	} {
		status, out := env.do(http.MethodPut, "/api/v1/quick-replies", tc.body)
		assert.Equal(t, http.StatusBadRequest, status, tc.name)
		assert.Contains(t, apiErrorOf(t, out), tc.want, tc.name)
	}
	assert.Nil(t, env.layer.client.Web().QuickReplies, "nothing was stored")
}

func TestAPI_TheMessageAndTheQuickRepliesNeedADevice(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})

	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/message", env.ids["one"]), nil},
		{http.MethodPut, "/api/v1/quick-replies", map[string]any{"replies": []string{"yes"}}},
	} {
		status, _, _ := env.send(c.method, c.path, c.body, false)
		assert.Equal(t, http.StatusUnauthorized, status, c.path)
	}
}

// created POSTs a create body as the paired device and returns the answer.
func (e *apiEnv) created(body map[string]any) (int, []byte) {
	e.t.Helper()
	return e.do(http.MethodPost, "/api/v1/sessions", body)
}

// requireCreatedIn requires that out is a 201 whose session is in workspace ws.
func (e *apiEnv) requireCreatedIn(status int, out []byte, ws core.WorkspaceID) {
	e.t.Helper()
	require.Equal(e.t, http.StatusCreated, status, string(out))
	var got createdJSON
	require.NoError(e.t, json.Unmarshal(out, &got))
	for _, v := range e.layer.client.Views(ws) {
		if v.ID == got.ID {
			return
		}
	}
	e.t.Fatalf("session %d is not in workspace %d", got.ID, ws)
}

func TestAPI_CreateTakesTheWorkspaceAsANumberOrAName(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "bynumber"})
	env.requireCreatedIn(status, out, env.ws)
	status, out = env.created(map[string]any{"workspace": "toy", "title": "byname"})
	env.requireCreatedIn(status, out, env.ws)

	env.writeRegistry(env.def, config.Workspace{Name: "alias", Path: env.def.Path})
	status, out = env.created(map[string]any{"workspace": "alias", "title": "byalias"})
	env.requireCreatedIn(status, out, env.ws)
}

func TestAPI_CreateTakesAStringAsANameAndANumberAsAnIDNeverTheOtherWay(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	digits := strconv.FormatUint(uint64(env.ws), 10)
	numbered := newWorkspaceDef(t, digits)
	env.writeRegistry(env.def, numbered)

	status, out := env.created(map[string]any{"workspace": digits, "title": "bystring"})
	require.Equal(t, http.StatusCreated, status, string(out))
	var numberedWS core.WorkspaceID
	for _, v := range env.layer.client.Workspaces() {
		if v.Name == digits {
			numberedWS = v.ID
		}
	}
	require.NotZero(t, numberedWS, "the registry reload served the numbered workspace")
	require.NotEqual(t, env.ws, numberedWS)
	env.requireCreatedIn(status, out, numberedWS)
	assert.Empty(t, env.layer.client.Views(env.ws), "not in the workspace with that ID")

	status, out = env.created(map[string]any{"workspace": env.ws, "title": "bynumber"})
	env.requireCreatedIn(status, out, env.ws)

	env.writeRegistry(env.def)
	status, out = env.created(map[string]any{"workspace": digits, "title": "nosuch"})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, out))
}

func TestAPI_CreateRefusesAWorkspaceThatIsNoIDAndNoName(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	digits := strconv.FormatUint(uint64(env.ws), 10)
	for _, raw := range []string{
		`{}`, `null`, `true`, `[1]`, `""`, `"nope"`, `"to"`, `"Toy"`, `"0"`, `"` + digits + `"`,
		`0`, `-2`, `1.5`, `99999`,
	} {
		status, out := env.send2(http.MethodPost, "/api/v1/sessions", `{"workspace": `+raw+`, "title": "x"}`)
		assert.Equal(t, http.StatusBadRequest, status, raw)
		assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, out), raw)
	}
	status, out := env.send2(http.MethodPost, "/api/v1/sessions", `{"title": "x"}`)
	assert.Equal(t, http.StatusBadRequest, status, "absent")
	assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, out))
	assert.Empty(t, env.layer.client.Views(env.ws), "nothing was created")
}

// send2 is do with a raw body.
func (e *apiEnv) send2(method, path, body string) (int, []byte) {
	e.t.Helper()
	status, out, _ := e.send(method, path, body, true)
	return status, out
}

func TestAPI_CreateByANameNeedsAReadableRegistryAndByAnIDDoesNot(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	require.NoError(t, os.WriteFile(filepath.Join(os.Getenv(config.EnvGlobalDir), "workspaces.json"), []byte("not json"), 0o644))

	status, out := env.created(map[string]any{"workspace": "toy", "title": "byname"})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, out))
	assert.Empty(t, env.layer.client.Views(env.ws))

	status, out = env.created(map[string]any{"workspace": env.ws, "title": "byid"})
	env.requireCreatedIn(status, out, env.ws)
}

func TestResolveWorkspace_IsExactAndNeverTheGlobalByName(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	l := env.layer

	v, ok := l.resolveWorkspace("toy")
	require.True(t, ok)
	assert.Equal(t, env.ws, v.ID)

	var globalID core.WorkspaceID
	for _, w := range l.client.Workspaces() {
		if w.Name == "" {
			globalID = w.ID
		}
	}
	require.NotZero(t, globalID)
	for _, name := range []string{"", "0", strconv.FormatUint(uint64(env.ws), 10), strconv.FormatUint(uint64(globalID), 10), "global"} {
		_, ok := l.resolveWorkspace(name)
		assert.False(t, ok, "%q", name)
	}
}

// mcpSentinel is the secret value the MCP tests plant: no log line, error or
// notice of the layer may hold it.
const mcpSentinel = "s3cret-value"

// mcpMap is a valid mcp_servers body holding the sentinel as an env value.
func mcpMap() map[string]any {
	return map[string]any{"files": map[string]any{
		"command": "npx", "args": []string{"-y", "files-mcp"}, "env": map[string]string{"TOKEN": mcpSentinel},
	}}
}

func TestAPI_CreateWithMCPServersReachesTheModelAndWritesItsFile(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	cfgDir := config.WorkspaceConfigDir(&env.def)

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "mcpone", "mcp_servers": mcpMap()})
	require.Equal(t, http.StatusCreated, status, string(out))
	var got createdJSON
	require.NoError(t, json.Unmarshal(out, &got))

	assert.Equal(t, 1, strings.Count(env.view(got.ID).Program, "--mcp-config"))
	path := session.MCPConfigPath(cfgDir, "mcpone")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"mcpServers": {"files": {"type": "stdio", "command": "npx", "args": ["-y", "files-mcp"], "env": {"TOKEN": "s3cret-value"}}}}`, string(data))

	assert.Equal(t, []loggedAction{{device: "phone", name: "create", session: got.ID, result: "201 created"}}, env.logged())
	assert.NotContains(t, fmt.Sprint(env.logged()), mcpSentinel)
}

func TestAPI_CreateRefusesAnMCPMapThatBreaksALimit(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	mcpDir := filepath.Join(config.WorkspaceConfigDir(&env.def), "mcp")
	server := func(command string, args []string, envs map[string]string) map[string]any {
		return map[string]any{"command": command, "args": args, "env": envs}
	}
	nine := map[string]any{}
	for i := range 9 {
		nine[fmt.Sprintf("s%d", i)] = server("npx", []string{mcpSentinel}, nil)
	}
	manyArgs := make([]string, 65)
	for i := range manyArgs {
		manyArgs[i] = mcpSentinel
	}
	manyEnv := map[string]string{}
	for i := range 65 {
		manyEnv[fmt.Sprintf("K%d", i)] = mcpSentinel
	}
	for name, servers := range map[string]map[string]any{
		"nine servers":   nine,
		"a bad name":     {"a b": server("npx", []string{mcpSentinel}, nil)},
		"an empty cmd":   {"files": server("", []string{mcpSentinel}, nil)},
		"a long command": {"files": server(strings.Repeat("x", 4097), nil, map[string]string{"A": mcpSentinel})},
		"65 args":        {"files": server("npx", manyArgs, nil)},
		"65 env entries": {"files": server("npx", nil, manyEnv)},
		"a bad env key":  {"files": server("npx", nil, map[string]string{"1A": mcpSentinel})},
	} {
		before := len(env.layer.client.Views(env.ws))
		status, out := env.created(map[string]any{"workspace": env.ws, "title": "limit", "mcp_servers": servers})
		assert.Equal(t, http.StatusBadRequest, status, name)
		msg := apiErrorOf(t, out)
		assert.True(t, strings.HasPrefix(msg, "mcp_servers:"), "%s: %q", name, msg)
		assert.NotContains(t, string(out), mcpSentinel, name)
		assert.Len(t, env.layer.client.Views(env.ws), before, name)
		assert.NoDirExists(t, mcpDir, name)
	}
}

func TestAPI_CreateWithMCPServersOnANonClaudeWorkspaceIs400(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"aider"}`})
	mcpDir := filepath.Join(config.WorkspaceConfigDir(&env.def), "mcp")

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "x", "mcp_servers": mcpMap()})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "mcp_servers: the workspace's program is not Claude", apiErrorOf(t, out))
	assert.Empty(t, env.layer.client.Views(env.ws))
	assert.NoDirExists(t, mcpDir)

	status, out = env.created(map[string]any{"workspace": env.ws, "title": "y", "mcp_servers": map[string]any{}})
	assert.Equal(t, http.StatusCreated, status, string(out))
}

func TestAPI_CreateWithAnEmptyMCPMapWritesNoFile(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	mcpDir := filepath.Join(config.WorkspaceConfigDir(&env.def), "mcp")

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "empty", "mcp_servers": map[string]any{}})
	require.Equal(t, http.StatusCreated, status, string(out))
	var got createdJSON
	require.NoError(t, json.Unmarshal(out, &got))
	assert.NotContains(t, env.view(got.ID).Program, "--mcp-config")
	assert.NoDirExists(t, mcpDir)
}

func TestAPI_CreateRefusesABodyThatNamesItsOwner(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	status, out := env.created(map[string]any{"workspace": env.ws, "title": "x", "created_by": "weaver"})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, apiErrorOf(t, out), "unknown field")
	assert.Empty(t, env.layer.client.Views(env.ws))
}

func TestAPI_ACreateFromThePhoneRecordsNoOwner(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	status, out := env.created(map[string]any{"workspace": env.ws, "title": "mine"})
	require.Equal(t, http.StatusCreated, status, string(out))
	var got createdJSON
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Equal(t, "", env.view(got.ID).CreatedBy)
}

func TestIntegration_ACreateRecordsItsTokenAndTheTokenReachesTheSession(t *testing.T) {
	env, addr, tokens := integrationEnv(t, nil, "weaver", "other")
	env.layer.reqs.timeout = 10 * time.Second
	do := func(token, method, path string, body any) (int, []byte) {
		t.Helper()
		var raw string
		if body != nil {
			enc, err := json.Marshal(body)
			require.NoError(t, err)
			raw = string(enc)
		}
		return answerOf(t, integrationDo(t, addr, token, method, path, raw))
	}

	status, out := do(tokens["weaver"], http.MethodPost, "/api/v1/sessions", map[string]any{"workspace": "toy", "title": "w1", "mcp_servers": mcpMap()})
	require.Equal(t, http.StatusCreated, status, string(out))
	var got createdJSON
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Equal(t, "weaver", env.view(got.ID).CreatedBy)

	path := fmt.Sprintf("/api/v1/sessions/%d", got.ID)
	status, out = do(tokens["weaver"], http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, status, string(out))
	var sess sessionJSON
	require.NoError(t, json.Unmarshal(out, &sess))
	assert.Equal(t, got.ID, sess.ID)
	assert.Equal(t, "w1", sess.Title)

	status, out = do(tokens["other"], http.MethodGet, path, nil)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "no such session", apiErrorOf(t, out))

	status, out = do(tokens["weaver"], http.MethodGet, "/api/v1/workspaces", nil)
	require.Equal(t, http.StatusOK, status, string(out))
	assert.JSONEq(t, `[{"name":"toy","label":"toy"}]`, string(out))
}

// apiOnBranch is a Running session whose worktree, a separate directory, is on
// the new branch b-<title> with one commit of its own, branched from main of
// repo at its init commit. It returns the instance, the repo and the branch's
// tip.
func apiOnBranch(t *testing.T, title string) (inst *session.Instance, repo, tip string) {
	t.Helper()
	repo = t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	git(repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "notes.md"), []byte("one\n"), 0o644))
	git(repo, "add", ".")
	git(repo, "commit", "-qm", "init")
	base := git(repo, "rev-parse", "HEAD")
	tree := filepath.Join(t.TempDir(), title)
	git(repo, "worktree", "add", "-q", "-b", "b-"+title, tree)
	require.NoError(t, os.WriteFile(filepath.Join(tree, "landed.txt"), []byte("landed\n"), 0o644))
	git(tree, "add", "landed.txt")
	git(tree, "commit", "-qm", "land me")
	tip = git(tree, "rev-parse", "HEAD")
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: tree, SessionName: title, BranchName: "b-" + title, BaseCommitSHA: base},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	return inst, repo, tip
}

func TestAPI_LandFastForwardsTheBaseAndAnswersItsTip(t *testing.T) {
	inst, repo, tip := apiOnBranch(t, "live")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	id := env.ids["live"]
	path := fmt.Sprintf("/api/v1/sessions/%d/land", id)

	ch := env.async(http.MethodPost, path, nil)
	job := env.heldJob()
	env.finish(job())
	got := env.answer(ch)

	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var landed landedJSON
	require.NoError(t, json.Unmarshal(got.body, &landed))
	assert.Equal(t, landedJSON{Base: "main", Head: tip, Already: false, Notices: []noticeJSON{}}, landed)
	out, err := exec.Command("git", "-C", repo, "rev-parse", "refs/heads/main").Output()
	require.NoError(t, err)
	assert.Equal(t, tip, strings.TrimSpace(string(out)), "main moved to the branch's tip")
	assert.Equal(t, []loggedAction{{device: "phone", name: "land", session: id, result: "200 ok"}}, env.logged())

	ch = env.async(http.MethodPost, path, nil)
	job = env.heldJob()
	env.finish(job())
	got = env.answer(ch)
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.Contains(t, string(got.body), `"already":true`, "a repeat finds the branch already on the base")
}

// TestAPI_PushPushesTheTipAndAnswersIt: push now pushes the branch's
// committed tip to origin and answers what it pushed; with no origin to push
// to it is 409 with the model's words.
func TestAPI_PushPushesTheTipAndAnswersIt(t *testing.T) {
	inst, repo, tip := apiOnBranch(t, "live")
	origin := t.TempDir()
	for _, args := range [][]string{{"-C", origin, "init", "-q", "--bare"}, {"-C", repo, "remote", "add", "origin", origin}} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	id := env.ids["live"]
	path := fmt.Sprintf("/api/v1/sessions/%d/push", id)

	ch := env.async(http.MethodPost, path, nil)
	job := env.heldJob()
	env.finish(job())
	got := env.answer(ch)

	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var pushed pushedJSON
	require.NoError(t, json.Unmarshal(got.body, &pushed))
	assert.Equal(t, pushedJSON{Branch: "b-live", Head: tip, Notices: []noticeJSON{}}, pushed)
	out, err := exec.Command("git", "-C", origin, "rev-parse", "refs/heads/b-live").Output()
	require.NoError(t, err)
	assert.Equal(t, tip, strings.TrimSpace(string(out)), "origin has the branch's tip")

	out, err = exec.Command("git", "-C", repo, "remote", "remove", "origin").CombinedOutput()
	require.NoError(t, err, "%s", out)
	ch = env.async(http.MethodPost, path, nil)
	job = env.heldJob()
	env.finish(job())
	got = env.answer(ch)
	require.Equal(t, http.StatusConflict, got.status, "body: %s", got.body)
	assert.True(t, strings.HasPrefix(apiErrorOf(t, got.body), "push b-live: "), "the model's words: %s", got.body)
}

// TestAPI_ALandWithTheReviewedHeadLandsAsOneWithoutIt: the head the diff
// answered, while it is still the branch's tip, lands as a land with no body
// does; an empty body or head is no head at all.
func TestAPI_ALandWithTheReviewedHeadLandsAsOneWithoutIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		body func(tip string) any
	}{
		{"the tip's head", func(tip string) any { return landBody{Head: tip} }},
		{"an empty head", func(string) any { return `{"head":""}` }},
		{"an empty object", func(string) any { return `{}` }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, repo, tip := apiOnBranch(t, "live")
			env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

			ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/land", env.ids["live"]), tc.body(tip))
			job := env.heldJob()
			env.finish(job())
			got := env.answer(ch)

			require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
			var landed landedJSON
			require.NoError(t, json.Unmarshal(got.body, &landed))
			assert.Equal(t, landedJSON{Base: "main", Head: tip, Notices: []noticeJSON{}}, landed)
			out, err := exec.Command("git", "-C", repo, "rev-parse", "refs/heads/main").Output()
			require.NoError(t, err)
			assert.Equal(t, tip, strings.TrimSpace(string(out)))
		})
	}
}

// TestAPI_ALandWhoseHeadIsNotTheTipIs409AndMovesNothing: the agent committed
// after the owner read the diff, so the reviewed head is no longer the tip.
func TestAPI_ALandWhoseHeadIsNotTheTipIs409AndMovesNothing(t *testing.T) {
	inst, repo, reviewed := apiOnBranch(t, "live")
	tree := inst.GetWorktreePath()
	require.NoError(t, os.WriteFile(filepath.Join(tree, "later.txt"), []byte("later\n"), 0o644))
	for _, args := range [][]string{{"add", "later.txt"}, {"commit", "-qm", "later"}} {
		c := exec.Command("git", append([]string{"-C", tree}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	out, err := exec.Command("git", "-C", tree, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	tip := strings.TrimSpace(string(out))
	out, err = exec.Command("git", "-C", repo, "rev-parse", "refs/heads/main").Output()
	require.NoError(t, err)
	before := strings.TrimSpace(string(out))
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/land", env.ids["live"]), landBody{Head: reviewed})
	job := env.heldJob()
	env.finish(job())
	got := env.answer(ch)

	require.Equal(t, http.StatusConflict, got.status, "body: %s", got.body)
	assert.Equal(t, "land live: the branch moved since it was reviewed: its tip is "+tip[:12]+", not "+reviewed[:12], apiErrorOf(t, got.body))
	out, err = exec.Command("git", "-C", repo, "rev-parse", "refs/heads/main").Output()
	require.NoError(t, err)
	assert.Equal(t, before, strings.TrimSpace(string(out)), "main did not move")
}

// TestAPI_ALandWithAHeadThatIsNoFullSHAIs400: Weaver sends the head the diff
// answered, 40 or 64 lowercase hex characters; anything else never reaches
// the model.
func TestAPI_ALandWithAHeadThatIsNoFullSHAIs400(t *testing.T) {
	sha1 := strings.Repeat("a", 40)
	for _, tc := range []struct{ name, body, text string }{
		{"abbreviated", `{"head":"abc1234"}`, "head: want the full SHA the diff answered, 40 or 64 lowercase hex characters"},
		{"upper case", `{"head":"` + strings.ToUpper(sha1) + `"}`, "head: want the full SHA the diff answered, 40 or 64 lowercase hex characters"},
		{"a 41st character", `{"head":"` + sha1 + `a"}`, "head: want the full SHA the diff answered, 40 or 64 lowercase hex characters"},
		{"not hex", `{"head":"` + strings.Repeat("g", 40) + `"}`, "head: want the full SHA the diff answered, 40 or 64 lowercase hex characters"},
		{"a ref", `{"head":"main"}`, "head: want the full SHA the diff answered, 40 or 64 lowercase hex characters"},
		{"not a string", `{"head":5}`, "bad request: the body is not the JSON this route takes"},
		{"a field land does not take", `{"head":"` + sha1 + `","force":true}`, "bad request: the body is not the JSON this route takes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, _, _ := apiOnBranch(t, "live")
			env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

			status, out := env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/land", env.ids["live"]), tc.body)

			assert.Equal(t, http.StatusBadRequest, status, "body: %s", out)
			assert.Contains(t, apiErrorOf(t, out), tc.text)
			assert.Empty(t, env.loop.JobsForTest(), "a refused body reaches no model")
		})
	}
}

func TestAPI_InterruptAsksTheModelAndAnswersItsRefusal(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "idle", session.Running)}})
	id := env.ids["idle"]

	status, out := env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/interrupt", id), nil)

	require.Equal(t, http.StatusConflict, status, "body: %s", out)
	assert.Equal(t, "interrupt idle: the session has not started", apiErrorOf(t, out))
	env.rb.mu.Lock()
	assert.Equal(t, []core.InstanceID{id}, env.rb.interrupted)
	env.rb.mu.Unlock()
	assert.Equal(t, []loggedAction{{device: "phone", name: "interrupt", session: id, result: "409 interrupt idle: the session has not started"}}, env.logged())
}

func TestAPI_InterruptAnswersWhetherATurnWasCutWithItsNotices(t *testing.T) {
	for _, tc := range []struct {
		name        string
		interrupted bool
		info        string
	}{
		{"a turn was cut", true, "cut a turn"},
		{"no turn ran", false, "had no turn running; its subagents are still working"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "busy", session.Running)}})
			id := env.ids["busy"]
			env.rb.mu.Lock()
			env.rb.interruptWith = func(core.ReqID) {
				// The server renumbers a request per connection; the layer's
				// own ID is the one it waits on.
				req := env.lastReq()
				env.layer.reqs.apply([]core.Event{
					core.Notice{Req: req, Info: tc.info},
					core.Reply{Req: req, ID: id, Interrupted: tc.interrupted},
				})
			}
			env.rb.mu.Unlock()

			status, out := env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/interrupt", id), nil)

			require.Equal(t, http.StatusOK, status, "body: %s", out)
			var got interruptedJSON
			require.NoError(t, json.Unmarshal(out, &got))
			assert.Equal(t, tc.interrupted, got.Interrupted)
			require.Len(t, got.Notices, 1, "body: %s", out)
			assert.Equal(t, tc.info, got.Notices[0].Text)
			assert.False(t, got.Notices[0].Error)
			assert.Contains(t, string(out), fmt.Sprintf(`"interrupted":%t`, tc.interrupted))
		})
	}
}

func TestAPI_ALandTheModelRefusesIs409WithItsText(t *testing.T) {
	inst, _, _ := apiOnBranch(t, "live")
	require.NoError(t, os.WriteFile(filepath.Join(inst.GetWorktreePath(), "stray.txt"), []byte("x\n"), 0o644))
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/land", env.ids["live"]), nil)
	job := env.heldJob()
	env.finish(job())
	got := env.answer(ch)

	require.Equal(t, http.StatusConflict, got.status, "body: %s", got.body)
	assert.Equal(t, "land live: the worktree has 1 uncommitted file: commit them first", apiErrorOf(t, got.body))
}

// TestAPI_ALandKeepsAnIgnoredFileOfTheOwners: a file the owner's checkout
// ignores is in no status, and a merge overwrites it unless told not to. One
// the branch tracks refuses the land and is named; one it doesn't is no matter.
func TestAPI_ALandKeepsAnIgnoredFileOfTheOwners(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tracked bool
		status  int
	}{
		{"the branch tracks it", true, http.StatusConflict},
		{"the branch does not track it", false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, repo, _ := apiOnBranch(t, "live")
			tree := inst.GetWorktreePath()
			git := func(dir string, args ...string) string {
				t.Helper()
				c := exec.Command("git", append([]string{"-C", dir}, args...)...)
				c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
				out, err := c.CombinedOutput()
				require.NoError(t, err, "git %v: %s", args, out)
				return strings.TrimSpace(string(out))
			}
			exclude := filepath.Join(repo, ".git", "info", "exclude")
			require.NoError(t, os.MkdirAll(filepath.Dir(exclude), 0o755))
			require.NoError(t, os.WriteFile(exclude, []byte("secret.env\n"), 0o644))
			mine := filepath.Join(repo, "secret.env")
			require.NoError(t, os.WriteFile(mine, []byte("the owner's"), 0o600))
			if tc.tracked {
				require.NoError(t, os.WriteFile(filepath.Join(tree, "secret.env"), []byte("the branch's"), 0o644))
				git(tree, "add", "-f", "secret.env")
				git(tree, "commit", "-qm", "track secret.env")
			}
			want := git(tree, "rev-parse", "HEAD")
			if tc.tracked {
				want = git(repo, "rev-parse", "refs/heads/main")
			}
			env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

			ch := env.async(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/land", env.ids["live"]), nil)
			job := env.heldJob()
			env.finish(job())
			got := env.answer(ch)

			require.Equal(t, tc.status, got.status, "body: %s", got.body)
			if tc.tracked {
				assert.Contains(t, apiErrorOf(t, got.body), "secret.env")
			}
			assert.Equal(t, want, git(repo, "rev-parse", "refs/heads/main"))
			kept, err := os.ReadFile(mine)
			require.NoError(t, err)
			assert.Equal(t, "the owner's", string(kept))
		})
	}
}

// instructionsSentinel is part of every instructions text the tests send:
// no log, error or notice of the layer may hold it.
const instructionsSentinel = "s3cret-rule"

func TestAPI_CreatePassesInstructionsThrough(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	cfgDir := config.WorkspaceConfigDir(&env.def)

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "ruled", "instructions": "never merge " + instructionsSentinel + "\n\n \t"})
	require.Equal(t, http.StatusCreated, status, string(out))
	var got createdJSON
	require.NoError(t, json.Unmarshal(out, &got))

	data, err := os.ReadFile(session.InstructionsPath(cfgDir, "ruled"))
	require.NoError(t, err)
	assert.Equal(t, "never merge "+instructionsSentinel, string(data), "trailing whitespace is trimmed, as the prompt's is")
	assert.Equal(t, []loggedAction{{device: "phone", name: "create", session: got.ID, result: "201 created"}}, env.logged())
	assert.NotContains(t, string(out), instructionsSentinel)
}

func TestAPI_CreateRefusesBadInstructions(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	dir := filepath.Join(config.WorkspaceConfigDir(&env.def), "instructions")
	for name, tc := range map[string]struct{ text, want string }{
		"over the limit": {instructionsSentinel + strings.Repeat("a", maxPromptBytes), "instructions: want at most 65536 bytes"},
		"a NUL":          {instructionsSentinel + "\x00b", "instructions: want valid UTF-8 text with no NUL"},
	} {
		status, out := env.created(map[string]any{"workspace": env.ws, "title": "bad", "instructions": tc.text})
		assert.Equal(t, http.StatusBadRequest, status, name)
		assert.Equal(t, tc.want, apiErrorOf(t, out), name)
		assert.NotContains(t, string(out), instructionsSentinel, name)
		assert.Empty(t, env.layer.client.Views(env.ws), name)
		assert.NoDirExists(t, dir, name)
	}
	assert.NotContains(t, fmt.Sprint(env.logged()), instructionsSentinel)

	// The limit is counted after the trim, and exactly the limit is taken.
	status, out := env.created(map[string]any{"workspace": env.ws, "title": "full", "instructions": strings.Repeat("a", maxPromptBytes) + "\n\n"})
	assert.Equal(t, http.StatusCreated, status, string(out))
}

func TestAPI_CreateWithInstructionsOnANonClaudeWorkspaceIs400(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"aider"}`})

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "x", "instructions": "never merge"})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "instructions: the workspace's program is not Claude", apiErrorOf(t, out))
	assert.Empty(t, env.layer.client.Views(env.ws))

	status, out = env.created(map[string]any{"workspace": env.ws, "title": "y", "instructions": " \n"})
	assert.Equal(t, http.StatusCreated, status, string(out))
}

func TestAPI_CreateWithWhitespaceInstructionsIsACreateWithout(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	for i, body := range []map[string]any{
		{"workspace": env.ws, "title": "blank", "instructions": " \n\t\r\n"},
		{"workspace": env.ws, "title": "absent"},
	} {
		status, out := env.created(body)
		require.Equal(t, http.StatusCreated, status, "%d: %s", i, out)
	}
	assert.NoDirExists(t, filepath.Join(config.WorkspaceConfigDir(&env.def), "instructions"))
}

func TestAPI_LaunchDefaultsSaysInstructionsForClaudeOnly(t *testing.T) {
	field := func(t *testing.T, env *apiEnv) string {
		status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/launch-defaults?workspace=%d", env.ws), nil)
		require.Equal(t, http.StatusOK, status, string(out))
		var raw map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(out, &raw))
		return string(raw["instructions"])
	}
	assert.Equal(t, "true", field(t, newAPIEnv(t, apiFixture{})))
	assert.Equal(t, "false", field(t, newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"aider"}`})), "sent, and false: a create there would be refused")
}

func TestAPI_AProgramWithItsOwnPromptFileTakesNoInstructions(t *testing.T) {
	env := newAPIEnv(t, apiFixture{workspaceConfig: `{"default_program":"claude --append-system-prompt-file /team.md"}`})

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "x", "instructions": "never merge"})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "instructions: the workspace's program names its own system-prompt file", apiErrorOf(t, out))
	assert.Empty(t, env.layer.client.Views(env.ws))

	status, out = env.do(http.MethodGet, fmt.Sprintf("/api/v1/launch-defaults?workspace=%d", env.ws), nil)
	require.Equal(t, http.StatusOK, status, string(out))
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &raw))
	assert.Equal(t, "false", string(raw["instructions"]), "Claude reads one prompt file, and the program's own would displace the session's")
}
