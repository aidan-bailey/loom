package web

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serveWorkerAuthed runs one GET through workerAuthed on a layer whose host
// is host, carrying the given Authorization values (none when nil) and
// cookies, and returns the answer and the workers the handler served.
func serveWorkerAuthed(host *scriptedHost, authorization []string, cookies ...*http.Cookie) (*httptest.ResponseRecorder, []string) {
	l := &Layer{host: host}
	var served []string
	h := l.workerAuthed(func(w http.ResponseWriter, r *http.Request, worker string) {
		served = append(served, worker)
		writeJSON(w, http.StatusOK, map[string]string{"worker": worker})
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/worker/x", nil)
	if authorization != nil {
		req.Header["Authorization"] = authorization
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, served
}

func TestWorkerBearerHash(t *testing.T) {
	good := deviceToken(5)
	for name, header := range map[string][]string{
		"a bearer token":           {"Bearer " + good},
		"the scheme in lower case": {"bearer " + good},
		"extra spaces":             {"Bearer   " + good + " "},
	} {
		hash, ok := workerBearerHash(headerRequest(header))
		require.True(t, ok, name)
		assert.Equal(t, deviceTokenHash(5), hash, "%s: the hash of the 32 bytes the text decodes to, as the model stores it", name)
		assert.NotEqual(t, sha256.Sum256([]byte(good)), hash, "%s: not the hash of the text", name)
	}
	for name, header := range map[string][]string{
		"no header":             nil,
		"another scheme":        {"Basic " + good},
		"a scheme with no text": {"Bearer"},
		"a scheme and a space":  {"Bearer "},
		"no scheme":             {good},
		"two headers":           {"Bearer " + good, "Bearer " + good},
		"text that is no token": {"Bearer !!!!"},
		"a short token":         {"Bearer " + good[:20]},
	} {
		_, ok := workerBearerHash(headerRequest(header))
		assert.False(t, ok, name)
	}
}

// headerRequest is a request carrying the given Authorization values.
func headerRequest(authorization []string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	if authorization != nil {
		req.Header["Authorization"] = authorization
	}
	return req
}

func TestWorkerAuthed_AGoodCredentialNamesItsWorker(t *testing.T) {
	host := &scriptedHost{}
	host.holdWorker("w-1", 5)
	host.holdWorker("w-2", 6)

	rec, served := serveWorkerAuthed(host, []string{"Bearer " + deviceToken(5)})

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"w-1"}, served)
	require.Equal(t, [][32]byte{deviceTokenHash(5)}, host.askedCredentials, "asked once, by the SHA-256 of the credential's 32 bytes")
	assert.Empty(t, host.asked, "a worker is never looked up as a device")
	assert.Empty(t, host.touched, "no device is touched")
}

func TestWorkerAuthed_ARequestWithoutAUsableBearerIsRefusedWithoutAskingTheHost(t *testing.T) {
	good := deviceToken(5)
	for name, header := range map[string][]string{
		"no header":             nil,
		"another scheme":        {"Basic " + good},
		"a scheme with no text": {"Bearer"},
		"two headers":           {"Bearer " + good, "Bearer " + good},
		"text that is no token": {"Bearer !!!!"},
		"a short token":         {"Bearer " + good[:20]},
	} {
		t.Run(name, func(t *testing.T) {
			host := &scriptedHost{}
			host.holdWorker("w-1", 5)

			rec, served := serveWorkerAuthed(host, header)

			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Equal(t, "this worker is not enrolled", apiErrorOf(t, rec.Body.Bytes()))
			assert.Empty(t, served)
			assert.Empty(t, host.askedCredentials, "text that is no credential never reaches the host")
		})
	}
}

func TestWorkerAuthed_ACredentialNoWorkerHoldsIsRefused(t *testing.T) {
	host := &scriptedHost{}
	host.holdWorker("w-1", 5)

	rec, served := serveWorkerAuthed(host, []string{"Bearer " + deviceToken(8)})

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "this worker is not enrolled", apiErrorOf(t, rec.Body.Bytes()))
	assert.Empty(t, served, "the handler never runs for a stranger")
	assert.Equal(t, [][32]byte{deviceTokenHash(8)}, host.askedCredentials, "a well-formed token is asked about, once")
}

func TestWorkerAuthed_TheCookieIsRefusedEvenBesideAGoodCredential(t *testing.T) {
	cookie := &http.Cookie{Name: cookieName, Value: deviceToken(7)}
	bearer := []string{"Bearer " + deviceToken(5)}

	host := &scriptedHost{}
	host.holdWorker("w-1", 5)
	host.hold("iPhone", 7)
	rec, served := serveWorkerAuthed(host, bearer, cookie)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "a worker route takes no cookie", apiErrorOf(t, rec.Body.Bytes()))
	assert.Empty(t, served)
	assert.Empty(t, host.askedCredentials, "refused before the credential is asked about")
	assert.Empty(t, host.asked, "and the cookie is never looked up")

	host = &scriptedHost{}
	host.holdWorker("w-1", 5)
	rec, served = serveWorkerAuthed(host, bearer)
	assert.Equal(t, http.StatusOK, rec.Code, "the same request without the cookie is served")
	assert.Equal(t, []string{"w-1"}, served)

	rec, served = serveWorkerAuthed(&scriptedHost{}, nil, cookie)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "a cookie alone is the browser's route, not a missing credential")
	assert.Empty(t, served)
}

func TestMountRoutes_EachKindIsWrappedInItsOwnAuthentication(t *testing.T) {
	host := &scriptedHost{}
	host.hold("iPhone", 7)
	host.holdWorker("w-1", 5)
	l := &Layer{host: host}
	var served []string
	serve := func(w http.ResponseWriter, r *http.Request, who string) {
		served = append(served, who)
		writeJSON(w, http.StatusOK, map[string]string{"who": who})
	}
	m := http.NewServeMux()
	l.mountRoutes(m, []route{
		{spec: spec{method: http.MethodGet, path: "/browser"}, serve: serve},
		{spec: spec{method: http.MethodGet, path: "/worker", worker: true}, serve: serve},
		{spec: spec{method: http.MethodGet, path: "/open", open: true}, serve: serve},
	})
	do := func(path string, authorization string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, req)
		return rec
	}
	device := &http.Cookie{Name: cookieName, Value: deviceToken(7)}
	credential := "Bearer " + deviceToken(5)

	assert.Equal(t, http.StatusOK, do("/browser", "", device).Code, "a paired device's cookie opens a browser route")
	assert.Equal(t, http.StatusBadRequest, do("/browser", credential, nil).Code, "a worker's credential does not")
	assert.Equal(t, http.StatusOK, do("/worker", credential, nil).Code, "a credential opens a worker route")
	assert.Equal(t, http.StatusBadRequest, do("/worker", "", device).Code, "a device's cookie does not")
	assert.Equal(t, http.StatusOK, do("/open", "", nil).Code, "an open route needs nothing")
	assert.Equal(t, []string{"iPhone", "w-1", ""}, served, "each handler ran as the caller its kind names")
}
