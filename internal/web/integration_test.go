package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/costs"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bearerRequest is a GET of path carrying token as its bearer, or none for "".
func bearerRequest(path, token string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

// recordingHandler is a deviceHandler that remembers the device it ran for.
type recordingHandler struct {
	ran    bool
	device string
}

func (h *recordingHandler) handle(w http.ResponseWriter, _ *http.Request, device string) {
	h.ran, h.device = true, device
	w.WriteHeader(http.StatusNoContent)
}

func TestIntegrationCaller_RoundTripsAndNoDeviceNameIsOne(t *testing.T) {
	name, ok := callerToken(integrationCaller("weaver"))
	assert.True(t, ok)
	assert.Equal(t, "weaver", name)
	assert.Equal(t, byte(0), integrationCaller("weaver")[0], "the key starts with a NUL byte")

	_, ok = callerToken("phone")
	assert.False(t, ok, "a device name is no caller")
	_, ok = callerToken("")
	assert.False(t, ok, `"" is no caller`)
}

func TestIntegrationAuthed_AGoodTokenNamesItsCallerAndIsTouched(t *testing.T) {
	h := &scriptedHost{}
	h.holdIntegration("weaver", 7)
	l := &Layer{host: h}
	rec := &recordingHandler{}

	w := httptest.NewRecorder()
	l.integrationAuthed(rec.handle).ServeHTTP(w, bearerRequest("/api/v1/y", deviceToken(7)))

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.True(t, rec.ran)
	assert.Equal(t, integrationCaller("weaver"), rec.device)
	asked, touched, _ := h.integrationState()
	assert.Equal(t, [][32]byte{deviceTokenHash(7)}, asked, "asked by the hash of the 32 bytes, not of the text")
	assert.Equal(t, []string{"weaver"}, touched)
}

func TestIntegrationAuthed_RefusesWhatIsNoValidBearer(t *testing.T) {
	good := deviceToken(7)
	enc := base64.RawURLEncoding.EncodeToString
	for name, mutate := range map[string]func(*http.Request){
		"no header": func(*http.Request) {},
		"two headers": func(r *http.Request) {
			r.Header.Add("Authorization", "Bearer "+good)
			r.Header.Add("Authorization", "Bearer "+good)
		},
		"basic": func(r *http.Request) { r.Header.Set("Authorization", "Basic "+good) },
		"abc":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer abc") },
		"31 bytes": func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+enc(bytes.Repeat([]byte{7}, tokenBytes-1)))
		},
		"not base64":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer !!!!") },
		"padded":       func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+good+"=") },
		"empty bearer": func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") },
	} {
		t.Run(name, func(t *testing.T) {
			h := &scriptedHost{}
			h.holdIntegration("weaver", 7)
			l := &Layer{host: h}
			rec := &recordingHandler{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/y", nil)
			mutate(req)
			w := httptest.NewRecorder()
			l.integrationAuthed(rec.handle).ServeHTTP(w, req)

			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Equal(t, msgIntegrationToken, apiErrorOf(t, w.Body.Bytes()))
			asked, touched, _ := h.integrationState()
			assert.Empty(t, asked, "a malformed bearer is never asked of the host")
			assert.Empty(t, touched)
			assert.False(t, rec.ran)
		})
	}

	t.Run("a token nobody holds", func(t *testing.T) {
		h := &scriptedHost{}
		l := &Layer{host: h}
		rec := &recordingHandler{}
		w := httptest.NewRecorder()
		l.integrationAuthed(rec.handle).ServeHTTP(w, bearerRequest("/api/v1/y", good))

		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Equal(t, msgIntegrationToken, apiErrorOf(t, w.Body.Bytes()))
		asked, touched, _ := h.integrationState()
		assert.Equal(t, [][32]byte{deviceTokenHash(7)}, asked)
		assert.Empty(t, touched)
		assert.False(t, rec.ran)
	})
}

func TestIntegrationAuthed_ADeviceCookieIs400EvenWithAGoodBearer(t *testing.T) {
	for name, withBearer := range map[string]bool{"with a good bearer": true, "cookie alone": false} {
		t.Run(name, func(t *testing.T) {
			h := &scriptedHost{}
			h.holdIntegration("weaver", 7)
			l := &Layer{host: h}
			rec := &recordingHandler{}
			req := bearerRequest("/api/v1/y", "")
			if withBearer {
				req.Header.Set("Authorization", "Bearer "+deviceToken(7))
			}
			req.AddCookie(&http.Cookie{Name: cookieName, Value: deviceToken(1)})
			w := httptest.NewRecorder()
			l.integrationAuthed(rec.handle).ServeHTTP(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Equal(t, "an integration route takes no cookie", apiErrorOf(t, w.Body.Bytes()))
			asked, _, _ := h.integrationState()
			assert.Empty(t, asked)
			assert.False(t, rec.ran)
		})
	}
}

func TestIntegrationAuthed_OnlyTheCreatorReachesAnIDRoute(t *testing.T) {
	owned := func(title, by string) *session.Instance {
		inst := apiInstance(t, title, session.Running)
		inst.SetCreatedBy(by)
		return inst
	}
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{
		owned("mine", "weaver"), owned("theirs", "other"), owned("phones", ""),
	}})
	token, err := env.connect(t).AddIntegrationToken("weaver")
	require.NoError(t, err)

	rec := &recordingHandler{}
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/sessions/{id}/x", env.layer.integrationAuthed(rec.handle))
	mux.Handle("GET /api/v1/y", env.layer.integrationAuthed(rec.handle))
	get := func(path string) (int, []byte) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, bearerRequest(path, token))
		return w.Code, w.Body.Bytes()
	}

	status, _ := get(fmt.Sprintf("/api/v1/sessions/%d/x", env.ids["mine"]))
	assert.Equal(t, http.StatusNoContent, status, "the creator's session")
	assert.Equal(t, integrationCaller("weaver"), rec.device)
	status, _ = get("/api/v1/y")
	assert.Equal(t, http.StatusNoContent, status, "a route with no {id}")

	*rec = recordingHandler{}
	var first []byte
	for _, id := range []string{
		fmt.Sprint(env.ids["theirs"]), fmt.Sprint(env.ids["phones"]), "9999", "0", "abc",
	} {
		status, body := get("/api/v1/sessions/" + id + "/x")
		assert.Equal(t, http.StatusNotFound, status, id)
		assert.Equal(t, "no such session", apiErrorOf(t, body), id)
		if first == nil {
			first = body
		}
		assert.Equal(t, string(first), string(body), "one identical body for %s", id)
	}
	assert.False(t, rec.ran, "the handler never ran for a session that is not the caller's")
	assert.Empty(t, env.loop.JobsForTest(), "the model's loop was given no job")
}

func TestIntegrationMux_MountsOnlyTheFlaggedRoutesBehindTheBearer(t *testing.T) {
	h := &scriptedHost{}
	h.holdIntegration("weaver", 7)
	l := &Layer{host: h}
	mux := l.integrationMux()
	serve := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/sessions/1/merge"},
		{http.MethodPost, "/api/v1/sessions/1/flow/resume"},
		{http.MethodGet, "/api/v1/flows"},
		{http.MethodPost, "/api/v1/pair"},
		{http.MethodGet, "/api/v1/stream"},
		{http.MethodGet, "/api/v1/sessions/1/terminal"},
		{http.MethodGet, "/"},
	} {
		assert.Equal(t, http.StatusNotFound, serve(c.method, c.path, deviceToken(7)).Code, c.method+" "+c.path)
	}

	flagged := 0
	for _, rt := range l.routes() {
		if !rt.spec.integration {
			continue
		}
		flagged++
		path := strings.NewReplacer("{id}", "1", "{ask}", "x", "{job}", "1", "{msg}", "0123456789abcdef", "{action}", "cancel").Replace(rt.spec.path)
		w := serve(rt.spec.method, path, "")
		assert.Equal(t, http.StatusUnauthorized, w.Code, rt.spec.method+" "+path)
		assert.Equal(t, msgIntegrationToken, apiErrorOf(t, w.Body.Bytes()), "not the phone's refusal")
	}
	assert.NotZero(t, flagged)
}

func TestReqs_ALateNoticeForAnIntegrationCallerIsLoggedWithItsTokenAndText(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	buf := &logBuf{}
	env.layer.reqs.logger = plainLog(buf)

	env.layer.reqs.toHub(integrationCaller("weaver"), noticeJSON{Text: "stashed work as abc123"})

	out := buf.String()
	assert.Contains(t, out, "web.integration_notice_dropped")
	assert.Contains(t, out, "token=weaver")
	assert.Contains(t, out, `text="stashed work as abc123"`)

	buf2 := &logBuf{}
	env.layer.reqs.logger = plainLog(buf2)
	env.layer.reqs.toHub("phone", noticeJSON{Text: "phone-note"})
	assert.Empty(t, buf2.String(), "a phone's notice goes to its stream and is not logged here")
}

func TestReqs_ALateNoticeForAnIntegrationCallerReachesNoStreamAndIsNotKept(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	phone, _ := env.openStream()

	// A stream for the integration caller, as the hub would hold one: the hub
	// subscribes only a device it has read, so borrow the phone's record.
	key := integrationCaller("weaver")
	hub := env.layer.hub
	hub.mu.Lock()
	hub.devices[key] = hub.devices["phone"]
	hub.mu.Unlock()
	sub, err := hub.subscribe(key)
	require.NoError(t, err)
	t.Cleanup(func() { hub.release(sub) })
	<-sub.out // its snapshot

	env.layer.reqs.toHub(key, noticeJSON{Text: "secret-note"})
	select {
	case f := <-sub.out:
		t.Fatalf("the integration caller's stream was sent %s", f.event)
	case <-time.After(200 * time.Millisecond):
	}
	hub.mu.Lock()
	for _, n := range hub.notices {
		assert.NotContains(t, n.Text, "secret-note", "kept among the recent notices")
	}
	hub.mu.Unlock()

	env.layer.reqs.toHub("phone", noticeJSON{Text: "phone-note"})
	// The phone's stream may carry other events; the first notice on it is the
	// phone's own, so the other never reached it.
	var f streamFrame
	for f = phone.next(); f.Event != "notice"; f = phone.next() {
	}
	assert.Contains(t, string(f.Data), "phone-note")
	_, snap := env.openStream()
	var texts []string
	for _, n := range snap.Notices {
		texts = append(texts, n.Text)
	}
	assert.Equal(t, []string{"phone-note"}, texts, "a later snapshot carries the phone's notice and not the other")
}

// waitIntegration waits until the published IntegrationView satisfies ok, and
// returns it.
func (s *webStack) waitIntegration(t *testing.T, ok func(core.IntegrationView) bool) core.IntegrationView {
	t.Helper()
	var view core.IntegrationView
	require.Eventually(t, func() bool {
		view = s.connect(t).Web().Integration
		return ok(view)
	}, 10*time.Second, 10*time.Millisecond, "the published integration settings never became what the test waits for")
	return view
}

// integrationDo sends method path to the integration listener at addr as a
// server-to-server caller does: a bearer token (none for ""), no Origin and no
// cookie. mutate edits the request first. It returns the response, whose body
// the test reads.
func integrationDo(t *testing.T, addr, token, method, path, body string, mutate ...func(*http.Request)) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for _, m := range mutate {
		m(req)
	}
	resp, err := httpClient().Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// integServer is the http.Server the integration listener serves with now.
func integServer(l *Layer) *http.Server {
	l.integ.mu.Lock()
	defer l.integ.mu.Unlock()
	return l.integ.srv
}

// holdAddr listens on a free loopback address and returns it with a release.
func holdAddr(t *testing.T) (addr string, release func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var once sync.Once
	release = func() { once.Do(func() { _ = ln.Close() }) }
	t.Cleanup(release)
	return ln.Addr().String(), release
}

// fastRetry makes the layer's bind retry quick, before the first configure.
func fastRetry(s *webStack) { s.layer.integ.retryEvery.Store(int64(50 * time.Millisecond)) }

// bareIntegrationLayer is a layer with a scripted host and no drain: the test
// goroutine acts as the drain.
func bareIntegrationLayer(t *testing.T) (*Layer, *scriptedHost) {
	t.Helper()
	h := &scriptedHost{}
	l := &Layer{host: h, done: make(chan struct{})}
	l.integ.down = make(chan integrationDown, 1)
	t.Cleanup(func() {
		l.stopIntegrationRetry()
		l.closeIntegration()
	})
	return l, h
}

func TestApplyIntegration_ServesTheFlaggedRoutesWithThePhoneWebOff(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	tui := s.connect(t)
	token, err := tui.AddIntegrationToken("weaver")
	require.NoError(t, err)
	addr := freeLoopbackAddr(t)
	require.NoError(t, tui.ConfigureIntegration(addr))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == addr })
	assert.False(t, s.connect(t).Web().Serving, "the phone web is off")

	resp := integrationDo(t, addr, token, http.MethodPost, "/api/v1/sessions", `{}`, func(r *http.Request) { r.Host = "evil.example" })
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "the handler's own answer, with no Host or Origin check: %s", bodyText(t, resp))
	assert.NotEmpty(t, resp.Header.Get("Content-Security-Policy"))
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))

	resp = integrationDo(t, addr, "", http.MethodPost, "/api/v1/sessions", `{}`)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestApplyIntegration_ANonLoopbackAddressIsServed(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	port := portOf(t, freeLoopbackAddr(t))
	any := "0.0.0.0:" + port
	require.Error(t, core.ValidateWebListen(any), "the phone listener refuses it")
	require.NoError(t, s.connect(t).ConfigureIntegration(any))

	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving })
	resp := integrationDo(t, "127.0.0.1:"+port, "", http.MethodPost, "/api/v1/sessions", `{}`)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestApplyIntegration_ChangingTheAddressMovesItAndDisablingStopsIt(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	tui := s.connect(t)
	a, b := freeLoopbackAddr(t), freeLoopbackAddr(t)
	require.NoError(t, tui.ConfigureIntegration(a))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == a })

	require.NoError(t, tui.ConfigureIntegration(b))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == b })
	requireNoListener(t, a)

	require.NoError(t, tui.ConfigureIntegration(""))
	v := s.waitIntegration(t, func(v core.IntegrationView) bool { return !v.Serving && v.Listen == "" })
	requireNoListener(t, b)
	assert.Empty(t, v.Error)
}

func TestApplyIntegration_TheTwoListenersRebindApart(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	tui := s.connect(t)
	phone, _ := s.enable(t)
	a := freeLoopbackAddr(t)
	require.NoError(t, tui.ConfigureIntegration(a))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == a })
	integ := integServer(s.layer)
	require.NotNil(t, integ)

	moved := freeLoopbackAddr(t)
	require.NoError(t, tui.ConfigureWeb(moved, "http://"+moved))
	s.waitWeb(t, func(v core.WebView) bool { return v.Serving && v.Addr == moved })
	requireNoListener(t, phone)
	assert.Same(t, integ, integServer(s.layer), "the web rebinding leaves the integration listener alone")
	assert.Equal(t, http.StatusUnauthorized, integrationDo(t, a, "", http.MethodPost, "/api/v1/sessions", `{}`).StatusCode)

	phoneSrv := boundServer(s.layer)
	b := freeLoopbackAddr(t)
	require.NoError(t, tui.ConfigureIntegration(b))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == b })
	assert.Same(t, phoneSrv, boundServer(s.layer), "the integration listener moving leaves the phone's alone")
}

func TestApplyIntegration_AFailingBindIsReportedRetriedAndThenServed(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	fastRetry(s)
	addr, release := holdAddr(t)
	require.NoError(t, s.connect(t).ConfigureIntegration(addr))

	failed := s.waitIntegration(t, func(v core.IntegrationView) bool { return !v.Serving && strings.Contains(v.Error, addr) })
	time.Sleep(150 * time.Millisecond) // a few retries, each reported again
	failed2 := s.connect(t).Web().Integration
	assert.Equal(t, failed.Rev, failed2.Rev, "a report never bumps Rev")

	release()
	served := s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == addr })
	assert.Empty(t, served.Error)
	assert.Equal(t, failed.Rev, served.Rev, "served by the retry, with no new configure")
}

func TestApplyIntegration_ANewRevDropsAPendingRetry(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	fastRetry(s)
	tui := s.connect(t)
	a, release := holdAddr(t)
	require.NoError(t, tui.ConfigureIntegration(a))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return strings.Contains(v.Error, a) })

	b := freeLoopbackAddr(t)
	require.NoError(t, tui.ConfigureIntegration(b))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == b })
	srv := integServer(s.layer)
	require.NotNil(t, srv)

	release()
	time.Sleep(3 * 50 * time.Millisecond)
	c, err := net.DialTimeout("tcp", a, time.Second)
	if err == nil {
		_ = c.Close()
	}
	assert.Error(t, err, "the old address accepts nothing: its retry was dropped")
	assert.Same(t, srv, integServer(s.layer), "a stale retry would have rebuilt the server")
	v := s.connect(t).Web().Integration
	assert.True(t, v.Serving)
	assert.Equal(t, b, v.Addr)
	assert.Empty(t, v.Error)
}

func TestApplyIntegration_ARetryIsDroppedByANewRevAndADisable(t *testing.T) {
	l, h := bareIntegrationLayer(t)
	a, _ := holdAddr(t)
	b := freeLoopbackAddr(t)

	l.applyIntegration(core.IntegrationView{Listen: a, Rev: 1})
	assert.NotNil(t, l.integ.retryC, "a failed bind arms a retry")
	l.applyIntegration(core.IntegrationView{Listen: b, Rev: 2})
	assert.Nil(t, l.integ.retryC, "a new Rev drops it")
	l.applyIntegration(core.IntegrationView{Listen: a, Rev: 3})
	assert.NotNil(t, l.integ.retryC)
	l.applyIntegration(core.IntegrationView{Listen: "", Rev: 4})
	assert.Nil(t, l.integ.retryC, "a disable clears it")

	_, _, got := h.integrationState()
	require.Len(t, got, 4)
	assert.Equal(t, uint64(1), got[0].rev)
	assert.Error(t, got[0].err)
	assert.Equal(t, integrationServingCall{rev: 2, addr: b}, got[1])
	assert.Equal(t, uint64(3), got[2].rev)
	assert.Error(t, got[2].err)
	assert.Equal(t, integrationServingCall{rev: 4}, got[3])
}

func TestApplyIntegration_ACloseDropsAPendingRetryAndBindsNothingAfter(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	fastRetry(s)
	a, release := holdAddr(t)
	require.NoError(t, s.connect(t).ConfigureIntegration(a))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return strings.Contains(v.Error, a) })

	s.layer.Close()
	release()
	time.Sleep(3 * 50 * time.Millisecond)
	requireNoListener(t, a)

	before := s.connect(t).Web().Integration
	_, err := s.layer.bindIntegration(a)
	assert.ErrorIs(t, err, errLayerClosed)
	requireNoListener(t, a)
	after := s.connect(t).Web().Integration
	assert.Equal(t, before.Serving, after.Serving)
	assert.Equal(t, before.Error, after.Error, "no report after the close")
	assert.Equal(t, before.Addr, after.Addr)
}

func TestApplyIntegration_AnAddressTheValidatorRefusesIsReportedOnceAndNotRetried(t *testing.T) {
	l, h := bareIntegrationLayer(t)
	l.applyIntegration(core.IntegrationView{Listen: "nonsense", Rev: 1})

	_, _, got := h.integrationState()
	require.Len(t, got, 1)
	assert.Equal(t, uint64(1), got[0].rev)
	assert.Empty(t, got[0].addr)
	assert.ErrorIs(t, got[0].err, errIntegrationRefused)
	assert.Nil(t, l.integ.retryC)
	assert.Nil(t, l.integ.srv)

	l.integ.retryEvery.Store(int64(20 * time.Millisecond))
	time.Sleep(100 * time.Millisecond)
	_, _, got = h.integrationState()
	assert.Len(t, got, 1, "never retried: a refused address can never bind")
}

func TestApplyIntegration_ReportsOnlyWhatTheLayerDid(t *testing.T) {
	l, h := bareIntegrationLayer(t)
	addr := freeLoopbackAddr(t)
	reports := func() []integrationServingCall {
		_, _, got := h.integrationState()
		return got
	}

	l.applyIntegration(core.IntegrationView{Rev: 1})
	assert.Empty(t, reports(), "off over nothing reports nothing")
	l.applyIntegration(core.IntegrationView{Listen: addr, Rev: 2})
	assert.Equal(t, []integrationServingCall{{rev: 2, addr: addr}}, reports())
	l.applyIntegration(core.IntegrationView{Rev: 3})
	assert.Equal(t, integrationServingCall{rev: 3}, reports()[1])
	require.Len(t, reports(), 2)
	l.applyIntegration(core.IntegrationView{Rev: 4})
	assert.Len(t, reports(), 2, "off again reports nothing")
	l.applyIntegration(core.IntegrationView{Rev: 4})
	assert.Len(t, reports(), 2, "the same Rev twice reports nothing")
}

// closePhoneListener closes the net.Listener the phone listener's server
// serves, which stops its serve by itself.
func closePhoneListener(t *testing.T, l *Layer) {
	t.Helper()
	l.bindMu.Lock()
	ln := l.ln
	l.bindMu.Unlock()
	require.NotNil(t, ln)
	require.NoError(t, ln.Close())
}

func TestIntegrationListener_StoppingByItselfIsReportedAndLeavesThePhoneListenerServing(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	fastRetry(s)
	phone, _ := s.enable(t)
	a := freeLoopbackAddr(t)
	require.NoError(t, s.connect(t).ConfigureIntegration(a))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == a })

	s.layer.integ.mu.Lock()
	ln := s.layer.integ.ln
	s.layer.integ.mu.Unlock()
	require.NotNil(t, ln)
	require.NoError(t, ln.Close())

	stopped := s.waitIntegration(t, func(v core.IntegrationView) bool {
		return !v.Serving && strings.Contains(v.Error, "the integration listener stopped")
	})
	assert.NotContains(t, stopped.Error, "cannot listen on", "a stop is not a bind failure")
	assert.Equal(t, http.StatusNotFound, httpProbe(phone, "/nowhere", ""), "the phone listener still answers")
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == a && v.Error == "" })
}

func TestServe_ThePhoneListenerStoppingByItselfLeavesTheIntegrationListenerServing(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	s.enable(t)
	a := freeLoopbackAddr(t)
	require.NoError(t, s.connect(t).ConfigureIntegration(a))
	s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == a })

	closePhoneListener(t, s.layer)

	s.waitWeb(t, func(v core.WebView) bool { return !v.Serving && strings.Contains(v.Error, "the listener stopped") })
	assert.Equal(t, http.StatusUnauthorized, integrationDo(t, a, "", http.MethodPost, "/api/v1/sessions", `{}`).StatusCode)
	assert.True(t, s.connect(t).Web().Integration.Serving)
}

func TestServe_ThePhonesOwnStopCannotOverwriteALaterBind(t *testing.T) {
	h := &scriptedHost{}
	l := &Layer{host: h, done: make(chan struct{}), phoneDown: make(chan phoneDown, 1)}
	t.Cleanup(l.shutListener)
	stopped := func() phoneDown {
		select {
		case d := <-l.phoneDown:
			return d
		case <-time.After(5 * time.Second):
			t.Fatal("the serve never told the drain it stopped")
			return phoneDown{}
		}
	}
	bind := func() (string, *http.Server) {
		addr := freeLoopbackAddr(t)
		got, err := l.bind(webKey{listen: addr, origin: "http://" + addr})
		require.NoError(t, err)
		l.bindMu.Lock()
		defer l.bindMu.Unlock()
		return got, l.srv
	}
	phoneListener := func() net.Listener {
		l.bindMu.Lock()
		defer l.bindMu.Unlock()
		return l.ln
	}

	_, srvA := bind()
	require.NoError(t, phoneListener().Close())
	downA := stopped()
	assert.Same(t, srvA, downA.srv)
	assert.Empty(t, h.serving, "the serve reported nothing itself")

	addrB, srvB := bind()
	l.applyPhoneDown(downA)
	assert.Empty(t, h.serving, "a stale stop reports nothing")
	assert.Same(t, srvB, boundServer(l), "and unbinds nothing")
	assert.False(t, l.reported)
	assert.Equal(t, http.StatusUnauthorized, httpProbe(addrB, "/api/v1/launch-defaults", ""), "B still serves")

	// The control: the current listener's own stop is reported, once.
	require.NoError(t, phoneListener().Close())
	l.applyPhoneDown(stopped())
	require.Len(t, h.serving, 1)
	assert.Empty(t, h.serving[0].addr)
	assert.ErrorContains(t, h.serving[0].err, "the listener stopped")
	assert.Nil(t, boundServer(l))
	assert.True(t, l.reported)
}

func TestStop_AFailedLayerReportsBothListenersOff(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	s.enable(t)
	a := freeLoopbackAddr(t)
	require.NoError(t, s.connect(t).ConfigureIntegration(a))
	serving := s.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == a })

	s.layer.fail(errors.New("boom"))

	w := s.waitWeb(t, func(v core.WebView) bool { return !v.Serving && strings.Contains(v.Error, "boom") })
	i := s.waitIntegration(t, func(v core.IntegrationView) bool { return !v.Serving && strings.Contains(v.Error, "boom") })
	assert.False(t, w.Serving)
	assert.Equal(t, serving.Rev, i.Rev, "the report carries the Rev last applied")
	s.layer.Close() // a second stop returns
}

// ownedInstance is a running fixture session created by the integration token
// by ("" for a phone's).
func ownedInstance(t *testing.T, title, by string) *session.Instance {
	t.Helper()
	inst := apiInstance(t, title, session.Running)
	inst.SetCreatedBy(by)
	return inst
}

// integrationEnv is a newAPIEnv model with the integration listener serving at
// addr and a token for each name; the layer waits 100 ms for a request's reply.
func integrationEnv(t *testing.T, insts []*session.Instance, names ...string) (env *apiEnv, addr string, tokens map[string]string) {
	t.Helper()
	env = newAPIEnv(t, apiFixture{insts: insts})
	env.layer.reqs.timeout = 100 * time.Millisecond
	tui := env.connect(t)
	tokens = map[string]string{}
	for _, name := range names {
		token, err := tui.AddIntegrationToken(name)
		require.NoError(t, err)
		tokens[name] = token
	}
	addr = freeLoopbackAddr(t)
	require.NoError(t, tui.ConfigureIntegration(addr))
	env.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == addr })
	return env, addr, tokens
}

// answerOf is a response's status and body.
func answerOf(t *testing.T, resp *http.Response) (int, []byte) {
	t.Helper()
	return resp.StatusCode, []byte(bodyText(t, resp))
}

// TestIntegrationListener_LandsTheTokensOwnSession: the token that created a
// session lands it through the integration listener, and is answered the
// landing as the phone is.
func TestIntegrationListener_LandsTheTokensOwnSession(t *testing.T) {
	inst, repo, tip := apiOnBranch(t, "mine")
	inst.SetCreatedBy("weaver")
	env, addr, tokens := integrationEnv(t, []*session.Instance{inst}, "weaver")
	env.layer.reqs.timeout = replyWait // the land's job is held until the test runs it
	id := env.ids["mine"]

	type answer struct {
		status int
		body   []byte
		err    error
	}
	ch := make(chan answer, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/api/v1/sessions/%d/land", addr, id), nil)
		if err != nil {
			ch <- answer{err: err}
			return
		}
		req.Header.Set("Authorization", "Bearer "+tokens["weaver"])
		resp, err := httpClient().Do(req)
		if err != nil {
			ch <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		ch <- answer{status: resp.StatusCode, body: body, err: err}
	}()
	job := env.heldJob()
	env.finish(job())
	var got answer
	select {
	case got = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("the land was never answered")
	}

	require.NoError(t, got.err)
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var landed landedJSON
	require.NoError(t, json.Unmarshal(got.body, &landed))
	assert.Equal(t, landedJSON{Base: "main", Head: tip, Already: false, Notices: []noticeJSON{}}, landed)
	out, err := exec.Command("git", "-C", repo, "rev-parse", "refs/heads/main").Output()
	require.NoError(t, err)
	assert.Equal(t, tip, strings.TrimSpace(string(out)), "main moved to the branch's tip")
}

func TestIntegrationListener_ASessionAnotherCallerCreatedIs404OnEveryIDRoute(t *testing.T) {
	env, addr, tokens := integrationEnv(t, []*session.Instance{
		ownedInstance(t, "mine", "weaver"), ownedInstance(t, "theirs", "other"), ownedInstance(t, "phones", ""),
	}, "weaver", "other")
	routes := []struct{ method, suffix, body string }{
		{http.MethodGet, "turns", ""},
		{http.MethodPost, "send", `{"text":"hi"}`},
		{http.MethodPost, "asks/x/answer", `{"allow":true}`},
		{http.MethodPost, "pause", ""},
		{http.MethodPost, "resume", ""},
		{http.MethodPost, "kill", ""},
		{http.MethodGet, "diff", ""},
		{http.MethodGet, "commands", ""},
		{http.MethodGet, "flow?plan=p.md", ""},
		{http.MethodGet, "flow/doc?plan=p.md&doc=spec", ""},
		{http.MethodPost, "flow/answer", `{"run":"r","key":"k","answer":"a"}`},
		{http.MethodGet, "jobs/1/log", ""},
		{http.MethodPost, "push", ""},
		{http.MethodPost, "land", ""},
		{http.MethodPost, "messages/0123456789abcdef/cancel", ""},
		{http.MethodGet, "mockup/page", ""},
	}
	do := func(title, suffix, method, body string) (int, []byte) {
		return answerOf(t, integrationDo(t, addr, tokens["weaver"], method, fmt.Sprintf("/api/v1/sessions/%d/%s", env.ids[title], suffix), body))
	}

	for _, r := range routes {
		var first []byte
		for _, title := range []string{"theirs", "phones"} {
			status, body := do(title, r.suffix, r.method, r.body)
			assert.Equal(t, http.StatusNotFound, status, "%s %s of %s", r.method, r.suffix, title)
			assert.Equal(t, "no such session", apiErrorOf(t, body))
			if first == nil {
				first = body
			}
			assert.Equal(t, string(first), string(body), "one identical body")
		}
	}
	assert.Empty(t, env.rb.sent)
	assert.Empty(t, env.rb.answered)
	assert.Empty(t, env.loop.JobsForTest(), "no route reached the model")

	for _, r := range routes {
		status, body := do("mine", r.suffix, r.method, r.body)
		assert.NotEqual(t, http.StatusUnauthorized, status, "%s %s: %s", r.method, r.suffix, body)
		assert.NotEqual(t, http.StatusNotFound, status, "%s %s: %s", r.method, r.suffix, body)
	}
}

func TestIntegrationListener_RevokingAndAddingTheNameAgainRotatesTheCredential(t *testing.T) {
	env, addr, tokens := integrationEnv(t, []*session.Instance{ownedInstance(t, "mine", "weaver")}, "weaver")
	tui := env.connect(t)
	reach := func(token string) int {
		resp := integrationDo(t, addr, token, http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/send", env.ids["mine"]), `{"text":"hi"}`)
		status, _ := answerOf(t, resp)
		return status
	}
	old := tokens["weaver"]
	require.NotEqual(t, http.StatusUnauthorized, reach(old))

	require.NoError(t, tui.RevokeIntegrationToken("weaver"))
	assert.Equal(t, http.StatusUnauthorized, reach(old), "a revoked token is refused")

	fresh, err := tui.AddIntegrationToken("weaver")
	require.NoError(t, err)
	require.NotEqual(t, old, fresh)
	status := reach(fresh)
	assert.NotEqual(t, http.StatusUnauthorized, status, "the new token under the same name reaches the session again")
	assert.NotEqual(t, http.StatusNotFound, status)
	assert.Equal(t, http.StatusUnauthorized, reach(old), "the old one stays refused")
}

func TestIntegrationListener_AnActionStillRunningAfterTheWaitIs503ForATokenAnd202ForAPhone(t *testing.T) {
	env, addr, tokens := integrationEnv(t, []*session.Instance{
		ownedInstance(t, "mine", "weaver"), ownedInstance(t, "phones", ""),
	}, "weaver")

	status, body := answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/pause", env.ids["mine"]), ""))
	assert.Equal(t, http.StatusServiceUnavailable, status, string(body))
	assert.Equal(t, "the request did not finish in time", apiErrorOf(t, body))

	status, body = env.do(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/pause", env.ids["phones"]), nil)
	assert.Equal(t, http.StatusAccepted, status, string(body))
	assert.JSONEq(t, `{"pending":true}`, string(body))
}

// TestIntegrationListener_LaunchDefaultsTakeATokenAndAWorkspaceName: Weaver
// reads the accounts, the defaults and the usage for its Start agent dialog
// by the workspace name it knows, with its token and nothing else.
func TestIntegrationListener_LaunchDefaultsTakeATokenAndAWorkspaceName(t *testing.T) {
	env, addr, tokens := integrationEnv(t, nil, "weaver")

	status, body := answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodGet, "/api/v1/launch-defaults?workspace=toy", ""))
	require.Equal(t, http.StatusOK, status, string(body))
	var got apiDefaults
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, env.defaults(), got, "what the phone reads by ID")
	assert.NotNil(t, got.Usage, "a list, even an empty one")
	assert.Equal(t, int(core.UsageStaleAfter/time.Second), got.UsageStaleAfterS)

	status, body = answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodGet, fmt.Sprintf("/api/v1/launch-defaults?workspace=%d", env.ws), ""))
	assert.Equal(t, http.StatusOK, status, "by ID too: %s", body)

	status, body = answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodGet, "/api/v1/launch-defaults?workspace=nope", ""))
	assert.Equal(t, http.StatusBadRequest, status, string(body))
	assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, body))

	for _, token := range []string{"", deviceToken(9)} {
		status, body = answerOf(t, integrationDo(t, addr, token, http.MethodGet, "/api/v1/launch-defaults?workspace=toy", ""))
		assert.Equal(t, http.StatusUnauthorized, status, "token %q: %s", token, body)
		assert.Equal(t, msgIntegrationToken, apiErrorOf(t, body))
	}
}

func TestIntegrationListener_ThePhoneListenerStillRefusesABearer(t *testing.T) {
	env, addr, tokens := integrationEnv(t, nil, "weaver")

	resp := httpDo(t, env.addr, http.MethodGet, "/api/v1/launch-defaults", "", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+tokens["weaver"])
	})
	status, body := answerOf(t, resp)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "a browser route takes no bearer token", apiErrorOf(t, body))

	resp = integrationDo(t, addr, tokens["weaver"], http.MethodPost, "/api/v1/sessions", `{}`, func(r *http.Request) { r.AddCookie(env.cookie) })
	status, body = answerOf(t, resp)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "an integration route takes no cookie", apiErrorOf(t, body))
}

// TestIntegration_TheChatsRoutesReachOnlyTheCreatorsSession: Weaver copies
// a session's chats through its own token, and another token's session or a
// phone's is the one 404, before the model is asked anything.
func TestIntegration_TheChatsRoutesReachOnlyTheCreatorsSession(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	owned := func(title, by string) *session.Instance {
		inst := apiInstance(t, title, session.Paused)
		inst.SetCreatedBy(by)
		return inst
	}
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{
		owned("mine", "weaver"), owned("theirs", "other"), owned("phones", ""),
	}})
	token, err := env.connect(t).AddIntegrationToken("weaver")
	require.NoError(t, err)
	mux := env.layer.integrationMux()
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, bearerRequest(path, token))
		return w
	}

	for _, route := range []string{"chats", "chats/archive"} {
		for _, title := range []string{"theirs", "phones"} {
			w := get(fmt.Sprintf("/api/v1/sessions/%d/%s", env.ids[title], route))
			assert.Equal(t, http.StatusNotFound, w.Code, "%s of %s", route, title)
			assert.Equal(t, "no such session", apiErrorOf(t, w.Body.Bytes()), "%s of %s", route, title)
		}
	}
	assert.Empty(t, env.loop.JobsForTest(), "the model's loop was given no job")

	for _, route := range []string{"chats", "chats/archive"} {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- get(fmt.Sprintf("/api/v1/sessions/%d/%s", env.ids["mine"], route)) }()
		job := env.heldJob()
		env.finish(job())
		w := <-done
		switch route {
		case "chats":
			assert.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
			assert.JSONEq(t, `{"conversations":[],"agents":[]}`, w.Body.String())
		default:
			assert.Equal(t, http.StatusConflict, w.Code, "the creator's session is reached: it has no chats")
		}
	}
}

// TestIntegration_InterruptReachesOnlyTheCreatorsSession: another token's
// session or a phone's is the one 404 before the model is asked; the
// creator's reaches the model, which refuses a session that never started.
func TestIntegration_InterruptReachesOnlyTheCreatorsSession(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{
		ownedInstance(t, "mine", "weaver"), ownedInstance(t, "theirs", "other"), ownedInstance(t, "phones", ""),
	}})
	token, err := env.connect(t).AddIntegrationToken("weaver")
	require.NoError(t, err)
	mux := env.layer.integrationMux()
	post := func(title string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/interrupt", env.ids[title]), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	interrupted := func() []core.InstanceID {
		env.rb.mu.Lock()
		defer env.rb.mu.Unlock()
		return append([]core.InstanceID(nil), env.rb.interrupted...)
	}

	for _, title := range []string{"theirs", "phones"} {
		w := post(title)
		assert.Equal(t, http.StatusNotFound, w.Code, title)
		assert.Equal(t, "no such session", apiErrorOf(t, w.Body.Bytes()), title)
	}
	assert.Empty(t, interrupted(), "the model was asked nothing")

	w := post("mine")
	assert.Equal(t, http.StatusConflict, w.Code, "body: %s", w.Body)
	assert.Equal(t, "interrupt mine: the session has not started", apiErrorOf(t, w.Body.Bytes()))
	assert.Equal(t, []core.InstanceID{env.ids["mine"]}, interrupted())
}

// TestIntegration_SessionCarriesUsage: Weaver reads a session's usage block
// from GET /api/v1/sessions/{id}, with exactly the contract's keys; a session
// with no figures answers "usage": null.
func TestIntegration_SessionCarriesUsage(t *testing.T) {
	mine := ownedInstance(t, "mine", "weaver")
	bare := ownedInstance(t, "bare", "weaver")
	tokens := costs.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4, Thinking: 5}
	env := newAPIEnv(t, apiFixture{
		insts: []*session.Instance{mine, bare},
		sessionUsage: map[string]costs.SessionUsage{"mine": {
			Account: "default", USD: 3.5, USDThinking: 0.5, Unpriced: []string{},
			Tokens:  tokens,
			ByModel: []costs.ModelUsage{{Model: "claude-opus", USD: ptr(3.5), USDThinking: ptr(0.5), Tokens: tokens}},
			Plan:    &costs.Plan{FiveHour: ptr(12.0), SevenDay: ptr(1.5)},
			At:      time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		}},
	})
	env.layer.reqs.timeout = 100 * time.Millisecond
	token, err := env.connect(t).AddIntegrationToken("weaver")
	require.NoError(t, err)
	addr := freeLoopbackAddr(t)
	require.NoError(t, env.connect(t).ConfigureIntegration(addr))
	env.waitIntegration(t, func(v core.IntegrationView) bool { return v.Serving && v.Addr == addr })

	get := func(title string) map[string]any {
		resp := integrationDo(t, addr, token, http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d", env.ids[title]), "")
		status, body := answerOf(t, resp)
		require.Equal(t, http.StatusOK, status, "%s", body)
		var out map[string]any
		require.NoError(t, json.Unmarshal(body, &out))
		return out
	}
	keys := func(m map[string]any) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}

	usage, ok := get("mine")["usage"].(map[string]any)
	require.True(t, ok, "usage is an object")
	assert.Equal(t, []string{"account", "at", "by_model", "plan", "tokens", "unpriced", "usd", "usd_thinking"}, keys(usage))
	assert.Equal(t, []string{"cache_read", "cache_write", "input", "output", "thinking"}, keys(usage["tokens"].(map[string]any)))
	models := usage["by_model"].([]any)
	require.Len(t, models, 1)
	assert.Equal(t, []string{"cache_read", "cache_write", "input", "model", "output", "thinking", "usd", "usd_thinking"}, keys(models[0].(map[string]any)))
	assert.Equal(t, []string{"five_hour", "seven_day"}, keys(usage["plan"].(map[string]any)))
	assert.Equal(t, "default", usage["account"])
	assert.Equal(t, 3.5, usage["usd"])
	assert.Equal(t, "2026-12-10T12:00:00Z", usage["at"])

	other := get("bare")
	assert.Contains(t, other, "usage", "the key is always there")
	assert.Nil(t, other["usage"], "a session with no figures answers null")
}

// TestIntegration_SessionCarriesItsBranchsHead: Weaver reads the commit a
// session's branch is at from GET /api/v1/sessions/{id}, the same SHA the
// diff answers as its head; a session whose tip is unknown answers "".
func TestIntegration_SessionCarriesItsBranchsHead(t *testing.T) {
	read, _ := apiWithWorktree(t, "read")
	read.SetCreatedBy("weaver")
	read.UpdateHead()
	tip, ok := read.Head()
	require.True(t, ok, "fixture precondition: the tip was read")
	unread := ownedInstance(t, "unread", "weaver")
	env, addr, tokens := integrationEnv(t, []*session.Instance{read, unread}, "weaver")

	head := func(title string) any {
		resp := integrationDo(t, addr, tokens["weaver"], http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d", env.ids[title]), "")
		status, body := answerOf(t, resp)
		require.Equal(t, http.StatusOK, status, "%s", body)
		var out map[string]any
		require.NoError(t, json.Unmarshal(body, &out))
		return out["head"]
	}
	assert.Equal(t, tip, head("read"))
	assert.Equal(t, "", head("unread"))

	diff, err := read.ReadPatch(git.AgainstBase)
	require.NoError(t, err)
	assert.Equal(t, diff.Head, tip, "the session's head is the head a diff answers")
}

// TestIntegration_SessionCarriesItsPushState: Weaver reads a session's push
// state from GET /api/v1/sessions/{id}, always as an object with every key,
// auto false in a workspace that does not push on commit.
func TestIntegration_SessionCarriesItsPushState(t *testing.T) {
	inst := ownedInstance(t, "x", "weaver")
	env, addr, tokens := integrationEnv(t, []*session.Instance{inst}, "weaver")

	resp := integrationDo(t, addr, tokens["weaver"], http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d", env.ids["x"]), "")
	status, body := answerOf(t, resp)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var out map[string]any
	require.NoError(t, json.Unmarshal(body, &out))
	push, ok := out["push"].(map[string]any)
	require.True(t, ok, "push is an object: %s", body)
	assert.Equal(t, map[string]any{"auto": false, "head": "", "at": "", "error": "", "error_at": ""}, push)
}
