package web

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session"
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
		{http.MethodGet, "/api/v1/sessions/1/diff"},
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
		path := strings.NewReplacer("{id}", "1", "{ask}", "x").Replace(rt.spec.path)
		w := serve(rt.spec.method, path, "")
		assert.Equal(t, http.StatusUnauthorized, w.Code, rt.spec.method+" "+path)
		assert.Equal(t, msgIntegrationToken, apiErrorOf(t, w.Body.Bytes()), "not the phone's refusal")
	}
	assert.NotZero(t, flagged)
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
