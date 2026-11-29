package web

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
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

func TestWorkerAuthed_AStoreLeftAloneIs503NotARevocation(t *testing.T) {
	host := &scriptedHost{workerErr: fmt.Errorf("%w: it is from a newer loom", core.ErrRemoteLeftAlone)}
	host.holdWorker("w-1", 5)

	rec, served := serveWorkerAuthed(host, []string{"Bearer " + deviceToken(5)})

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, "a 401 would make the worker delete its valid credential")
	assert.Equal(t, msgRemoteLeftAlone, apiErrorOf(t, rec.Body.Bytes()))
	assert.Empty(t, served)
}

func TestWorkerBinary_AStoreLeftAloneIs503(t *testing.T) {
	useBinary(t, "ELF-the-running-build", "linux")
	host := &scriptedHost{workerErr: core.ErrRemoteLeftAlone}
	host.holdWorker("w-1", 5)

	rec := serveWorker(&Layer{host: host}, binaryRequest("Bearer "+deviceToken(5), nil))

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.NotContains(t, rec.Body.String(), "ELF")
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

// workerLog is one action the layer recorded, as onAction sees it.
type workerLog struct {
	a      actionLog
	result string
}

// recordActions makes l keep each action it records, in order.
func recordActions(l *Layer) *[]workerLog {
	got := &[]workerLog{}
	l.onAction = func(a actionLog, result string) { *got = append(*got, workerLog{a, result}) }
	return got
}

// serveWorker sends req through the table's routes on l, without guard.
func serveWorker(l *Layer, req *http.Request) *httptest.ResponseRecorder {
	m := http.NewServeMux()
	l.registerRoutes(m)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	return rec
}

// joinRequest is POST /api/v1/worker/join with body.
func joinRequest(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/api/v1/worker/join", strings.NewReader(body))
}

func TestJoin_AnswersWhatTheHostSays(t *testing.T) {
	const token = "enrollment-token-text"
	body := `{"token":"` + token + `","build":"v1.2.3","arch":"linux/amd64"}`
	for _, tc := range []struct {
		name   string
		err    error
		status int
		text   string // the whole error text, "" for a success
		hidden string // text the answer must not carry
		worker string // the worker the log line names
	}{
		{"a token that enrolls", nil, http.StatusOK, "", "", "w-1"},
		{"a wrong token is a 401", core.ErrEnrollmentInvalid, http.StatusUnauthorized, core.ErrEnrollmentInvalid.Error(), "", ""},
		{"the sentinel's text, not what the host wrapped round it", fmt.Errorf("redeem /home/alice/.loom/remote.json: %w", core.ErrEnrollmentInvalid), http.StatusUnauthorized, core.ErrEnrollmentInvalid.Error(), "alice", ""},
		{"the worker cap is a 409", core.ErrTooManyWorkers, http.StatusConflict, core.ErrTooManyWorkers.Error(), "", ""},
		{"a platform the daemon has no binary for is a 400 with the daemon's platform", core.ErrWorkerArch, http.StatusBadRequest, core.ErrWorkerArch.Error(), "", ""},
		{"a store left alone is a 503 with fixed text, not the path its cause names", fmt.Errorf("%w: /home/alice/.loom/remote.json: a value this build would never write", core.ErrRemoteLeftAlone), http.StatusServiceUnavailable, msgRemoteLeftAlone, "alice", ""},
		{"a stopped daemon is a 503", core.ErrUnavailable, http.StatusServiceUnavailable, core.ErrUnavailable.Error(), "", ""},
		{"any other failure is a fixed 500", errors.New("enrollment: read /dev/urandom: boom"), http.StatusInternalServerError, "joining failed; the daemon's log says why", "urandom", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &scriptedHost{redeemWorker: "w-1", redeemCredential: "cred-1", redeemErr: tc.err}
			l := &Layer{host: host}
			logged := recordActions(l)

			rec := serveWorker(l, joinRequest(body))

			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Equal(t, []redeemCall{{token, "v1.2.3", "linux/amd64"}}, host.redeemCalls, "the host is asked once, with the body's three fields")
			if tc.err == nil {
				assert.JSONEq(t, `{"worker":"w-1","credential":"cred-1"}`, rec.Body.String())
			} else {
				assert.Equal(t, tc.text, apiErrorOf(t, rec.Body.Bytes()))
			}
			if tc.hidden != "" {
				assert.NotContains(t, rec.Body.String(), tc.hidden)
			}
			require.Len(t, *logged, 1)
			assert.Equal(t, "worker_join", (*logged)[0].a.name)
			assert.Equal(t, tc.worker, (*logged)[0].a.worker, "only a join that worked names a worker")
			assert.Equal(t, fmt.Sprintf("%d", tc.status), strings.Fields((*logged)[0].result)[0])
			assert.NotContains(t, (*logged)[0].result, token, "a token is never logged")
			assert.NotContains(t, (*logged)[0].result, "cred-1", "nor a credential")
		})
	}
}

func TestJoin_RefusesWhatTheHostIsNeverAsked(t *testing.T) {
	long := strings.Repeat("a", maxJoinField+1)
	exact := strings.Repeat("a", maxJoinField)
	for _, tc := range []struct {
		name   string
		body   string
		status int
		asked  bool
	}{
		{"a token over the bound", `{"token":"` + long + `","build":"b","arch":"a"}`, http.StatusBadRequest, false},
		{"a build over the bound", `{"token":"t","build":"` + long + `","arch":"a"}`, http.StatusBadRequest, false},
		{"an arch over the bound", `{"token":"t","build":"b","arch":"` + long + `"}`, http.StatusBadRequest, false},
		{"a field the route does not take", `{"token":"t","build":"b","arch":"a","extra":1}`, http.StatusBadRequest, false},
		{"an empty body", ``, http.StatusBadRequest, false},
		{"fields of exactly the bound", `{"token":"` + exact + `","build":"` + exact + `","arch":"` + exact + `"}`, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &scriptedHost{redeemWorker: "w-1", redeemCredential: "c"}

			rec := serveWorker(&Layer{host: host}, joinRequest(tc.body))

			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Equal(t, tc.asked, len(host.redeemCalls) == 1, "whether the host was asked")
		})
	}
}

func TestJoin_IsServedWithNoCookieAndNoOriginThroughGuardWhilePairStillNeedsItsOrigin(t *testing.T) {
	host := &scriptedHost{redeemWorker: "w-1", redeemCredential: "cred-1"}
	l := &Layer{host: host}
	rule, err := parseOrigin(guardOrigin)
	require.NoError(t, err)
	origins := originsFor(rule, "")
	l.rule.Store(&origins)
	m := http.NewServeMux()
	l.registerRoutes(m)
	h := l.guard(m)

	rec := sendGuardedAt(h, http.MethodPost, "/api/v1/worker/join", "loom.example.com", nil, strings.NewReader(`{"token":"t","build":"b","arch":"a"}`))
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"worker":"w-1","credential":"cred-1"}`, rec.Body.String())

	rec = sendGuardedAt(h, http.MethodPost, "/api/v1/pair", "loom.example.com", nil, strings.NewReader(`{"code":"x"}`))
	assert.Equal(t, http.StatusForbidden, rec.Code, "the browser's open route keeps its Origin check")
}

func TestActionLog_AttrsNameTheWorkerOnlyWhenOneIsSet(t *testing.T) {
	plain := actionLog{device: "phone", name: "kill", sessionID: 3}.attrs("200 ok")
	assert.Equal(t, []any{"device", "phone", "action", "kill", "session", uint64(3), "result", "200 ok"}, plain, "a browser action's line is what it was")

	worker := actionLog{device: "w-1", worker: "w-1", name: "worker_source"}.attrs("200 ok")
	assert.Equal(t, []any{"device", "w-1", "action", "worker_source", "session", uint64(0), "result", "200 ok", "worker", "w-1"}, worker)
}

// useBinary makes the binary route serve a file holding content, as the
// daemon's own binary, on a platform called goos for the test.
func useBinary(t *testing.T, content, goos string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "loom")
	require.NoError(t, os.WriteFile(exe, []byte(content), 0o755))
	oldExe, oldGOOS := workerExe, workerGOOS
	workerExe, workerGOOS = exe, goos
	t.Cleanup(func() { workerExe, workerGOOS = oldExe, oldGOOS })
	return exe
}

// binaryRequest is GET /api/v1/worker/binary with the given Authorization
// value (none when "") and cookie (none when nil).
func binaryRequest(authorization string, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/worker/binary", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func TestWorkerBinary_ServesTheRunningBuildToACredentialOrAPendingToken(t *testing.T) {
	useBinary(t, "ELF-the-running-build", "linux")

	host := &scriptedHost{}
	host.holdWorker("w-1", 5)
	host.holdEnrollment(6)
	l := &Layer{host: host}
	logged := recordActions(l)

	rec := serveWorker(l, binaryRequest("Bearer "+deviceToken(5), nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "ELF-the-running-build", rec.Body.String())
	assert.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	assert.Equal(t, [][32]byte{deviceTokenHash(5)}, host.askedCredentials)
	assert.Empty(t, host.askedEnrollments, "a credential is asked about first, and the token only when it names no worker")

	rec = serveWorker(l, binaryRequest("Bearer "+deviceToken(6), nil))
	assert.Equal(t, http.StatusOK, rec.Code, "a pending enrollment token fetches the binary before it has joined")
	assert.Equal(t, "ELF-the-running-build", rec.Body.String())
	assert.Equal(t, [][32]byte{deviceTokenHash(6)}, host.askedEnrollments)

	require.Len(t, *logged, 2)
	assert.Equal(t, "worker_binary", (*logged)[0].a.name)
	assert.Equal(t, "w-1", (*logged)[0].a.worker, "a credential's fetch names its worker")
	assert.Empty(t, (*logged)[1].a.worker, "a token's fetch names none")
	assert.Equal(t, "enrolling", (*logged)[1].a.device)
	for _, entry := range *logged {
		assert.NotContains(t, entry.result, deviceToken(5), "a credential is never logged")
		assert.NotContains(t, entry.result, deviceToken(6), "nor a token")
	}
}

func TestWorkerBinary_RefusesWhoIsNeitherAWorkerNorAPendingEnrollment(t *testing.T) {
	useBinary(t, "ELF-the-running-build", "linux")
	cookie := &http.Cookie{Name: cookieName, Value: deviceToken(7)}
	for _, tc := range []struct {
		name          string
		authorization string
		cookie        *http.Cookie
		status        int
		askedHost     bool
	}{
		{"no credential", "", nil, http.StatusUnauthorized, false},
		{"text that is no token", "Bearer !!!!", nil, http.StatusUnauthorized, false},
		{"a token neither a worker nor an enrollment holds", "Bearer " + deviceToken(9), nil, http.StatusUnauthorized, true},
		{"a device token, which is no worker's", "Bearer " + deviceToken(7), nil, http.StatusUnauthorized, true},
		{"the cookie alone", "", cookie, http.StatusBadRequest, false},
		{"the cookie beside a good credential", "Bearer " + deviceToken(5), cookie, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &scriptedHost{}
			host.holdWorker("w-1", 5)
			host.holdEnrollment(6)
			host.hold("iPhone", 7)

			rec := serveWorker(&Layer{host: host}, binaryRequest(tc.authorization, tc.cookie))

			assert.Equal(t, tc.status, rec.Code)
			assert.NotContains(t, rec.Body.String(), "ELF", "the binary goes to no one else")
			assert.Equal(t, tc.askedHost, len(host.askedCredentials) == 1 && len(host.askedEnrollments) == 1, "a well-formed token is asked about as a credential and then as an enrollment")
			assert.Empty(t, host.asked, "a device is never looked up")
		})
	}
}

func TestWorkerBinary_AnotherPlatformIs501AfterAuthentication(t *testing.T) {
	useBinary(t, "not-linux", "darwin")
	host := &scriptedHost{}
	host.holdWorker("w-1", 5)
	l := &Layer{host: host}

	rec := serveWorker(l, binaryRequest("Bearer "+deviceToken(5), nil))
	assert.Equal(t, http.StatusNotImplemented, rec.Code)
	assert.Equal(t, "workers need a Linux daemon", apiErrorOf(t, rec.Body.Bytes()))
	assert.NotContains(t, rec.Body.String(), "not-linux")

	rec = serveWorker(l, binaryRequest("Bearer "+deviceToken(9), nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "a stranger is refused first: it learns nothing of the platform")
}

func TestWorkerBinary_AFileThatCannotBeOpenedIsAFixed500(t *testing.T) {
	exe := useBinary(t, "x", "linux")
	require.NoError(t, os.Remove(exe))
	host := &scriptedHost{}
	host.holdWorker("w-1", 5)

	rec := serveWorker(&Layer{host: host}, binaryRequest("Bearer "+deviceToken(5), nil))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "the daemon's binary could not be read", apiErrorOf(t, rec.Body.Bytes()))
	assert.NotContains(t, rec.Body.String(), exe, "the answer names no path")
}

func TestWorkerBinary_TheLogRecordsTheStatusServeContentWrote(t *testing.T) {
	useBinary(t, "ELF-the-running-build", "linux")
	host := &scriptedHost{}
	host.holdWorker("w-1", 5)
	l := &Layer{host: host}
	logged := recordActions(l)

	req := binaryRequest("Bearer "+deviceToken(5), nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := serveWorker(l, req)
	assert.Equal(t, http.StatusPartialContent, rec.Code)
	assert.Equal(t, "ELF-", rec.Body.String())

	req = binaryRequest("Bearer "+deviceToken(5), nil)
	req.Header.Set("Range", "bytes=100-")
	rec = serveWorker(l, req)
	assert.Equal(t, http.StatusRequestedRangeNotSatisfiable, rec.Code)

	require.Len(t, *logged, 2)
	assert.Equal(t, "206 partial content", (*logged)[0].result)
	assert.Equal(t, "416 requested range not satisfiable", (*logged)[1].result, "the log says what the worker was answered, not 200")
}

// sourceRequest is GET of a job's source on the worker route, with the given
// query and bearer credential (none when "").
func sourceRequest(job, query, authorization string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/worker/jobs/"+job+"/source?"+query, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	return req
}

// sourceHost is a host that knows worker w-1 by deviceToken(5) and serves
// the file holding content as the part it names.
func sourceHost(t *testing.T, content string) (*scriptedHost, string) {
	t.Helper()
	part := filepath.Join(t.TempDir(), "head.bundle")
	require.NoError(t, os.WriteFile(part, []byte(content), 0o600))
	host := &scriptedHost{sourcePath: part}
	host.holdWorker("w-1", 5)
	return host, part
}

func TestWorkerSource_StreamsThePartTheHostNames(t *testing.T) {
	host, _ := sourceHost(t, "the-bundle-bytes")
	l := &Layer{host: host}
	logged := recordActions(l)

	rec := serveWorker(l, sourceRequest("7", "attempt=2&part=bundle", "Bearer "+deviceToken(5)))

	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "the-bundle-bytes", rec.Body.String())
	assert.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	assert.Equal(t, []sourceCall{{"w-1", sched.JobID(7), 2, "bundle"}}, host.sourceCalls, "asked as the authenticated worker, for the path's job and the query's attempt and part")
	require.Len(t, *logged, 1)
	assert.Equal(t, "worker_source", (*logged)[0].a.name)
	assert.Equal(t, "w-1", (*logged)[0].a.worker)
	assert.Equal(t, "200 ok", (*logged)[0].result)

	rec = serveWorker(l, sourceRequest("7", "attempt=0&part=patch", "Bearer "+deviceToken(5)))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, sourceCall{"w-1", sched.JobID(7), 0, "patch"}, host.sourceCalls[1], "attempt 0 and the patch part")
}

func TestWorkerSource_TheLogRecordsTheStatusServeContentWrote(t *testing.T) {
	host, _ := sourceHost(t, "the-bundle-bytes")
	l := &Layer{host: host}
	logged := recordActions(l)

	req := sourceRequest("7", "attempt=0&part=bundle", "Bearer "+deviceToken(5))
	req.Header.Set("Range", "bytes=100-")
	rec := serveWorker(l, req)

	assert.Equal(t, http.StatusRequestedRangeNotSatisfiable, rec.Code)
	require.Len(t, *logged, 1)
	assert.Equal(t, "416 requested range not satisfiable", (*logged)[0].result, "the log says what the worker was answered, not 200")
}

func TestWorkerSource_RefusesAMalformedRequestWithoutAskingTheHost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		job   string
		query string
	}{
		{"a job that is no number", "x", "attempt=0&part=bundle"},
		{"job 0", "0", "attempt=0&part=bundle"},
		{"a negative job", "-3", "attempt=0&part=bundle"},
		{"no attempt", "7", "part=bundle"},
		{"an attempt that is no number", "7", "attempt=x&part=bundle"},
		{"a negative attempt", "7", "attempt=-1&part=bundle"},
		{"no part", "7", "attempt=0"},
		{"a part that is neither", "7", "attempt=0&part=head.bundle"},
		{"a part in upper case", "7", "attempt=0&part=BUNDLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, _ := sourceHost(t, "x")

			rec := serveWorker(&Layer{host: host}, sourceRequest(tc.job, tc.query, "Bearer "+deviceToken(5)))

			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Empty(t, host.sourceCalls, "the model is never asked for a request that can't be one")
		})
	}
}

func TestWorkerSource_AnswersWhatTheHostSays(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		text   string
		hidden string
	}{
		{"a part this worker may not have is a 404", core.ErrWorkerSource, http.StatusNotFound, core.ErrWorkerSource.Error(), ""},
		{"the sentinel's text, not what the host wrapped round it", fmt.Errorf("job dir /home/alice/.loom/jobs/7: %w", core.ErrWorkerSource), http.StatusNotFound, core.ErrWorkerSource.Error(), "alice"},
		{"a stopping daemon is a 503 with its text", core.ErrUnavailable, http.StatusServiceUnavailable, core.ErrUnavailable.Error(), ""},
		{"any other failure is a fixed 500", errors.New("stat /home/alice/x: boom"), http.StatusInternalServerError, "the source could not be read", "alice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, _ := sourceHost(t, "x")
			host.sourceErr = tc.err

			rec := serveWorker(&Layer{host: host}, sourceRequest("7", "attempt=0&part=bundle", "Bearer "+deviceToken(5)))

			assert.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.text, apiErrorOf(t, rec.Body.Bytes()))
			if tc.hidden != "" {
				assert.NotContains(t, rec.Body.String(), tc.hidden)
			}
		})
	}
}

func TestWorkerSource_APartThatVanishedIs404AndAnUnopenableOneA500(t *testing.T) {
	host, part := sourceHost(t, "x")
	require.NoError(t, os.Remove(part))
	rec := serveWorker(&Layer{host: host}, sourceRequest("7", "attempt=0&part=bundle", "Bearer "+deviceToken(5)))
	assert.Equal(t, http.StatusNotFound, rec.Code, "gone between the host's answer and the open")
	assert.Equal(t, core.ErrWorkerSource.Error(), apiErrorOf(t, rec.Body.Bytes()))

	host, part = sourceHost(t, "x")
	host.sourcePath = filepath.Join(part, "below-a-file")
	rec = serveWorker(&Layer{host: host}, sourceRequest("7", "attempt=0&part=bundle", "Bearer "+deviceToken(5)))
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "an open that fails for any other reason (a path below a file)")
	assert.Equal(t, "the source could not be read", apiErrorOf(t, rec.Body.Bytes()))
	assert.NotContains(t, rec.Body.String(), "below-a-file", "the answer names no path")
}

func TestWorkerSource_NeedsAnEnrolledWorkerAndNoCookie(t *testing.T) {
	cookie := &http.Cookie{Name: cookieName, Value: deviceToken(7)}
	for _, tc := range []struct {
		name          string
		authorization string
		cookie        *http.Cookie
		status        int
	}{
		{"no credential", "", nil, http.StatusUnauthorized},
		{"a credential no worker holds", "Bearer " + deviceToken(9), nil, http.StatusUnauthorized},
		{"a paired device's cookie", "", cookie, http.StatusBadRequest},
		{"the cookie beside a good credential", "Bearer " + deviceToken(5), cookie, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, _ := sourceHost(t, "the-bundle-bytes")
			host.hold("iPhone", 7)
			req := sourceRequest("7", "attempt=0&part=bundle", tc.authorization)
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}

			rec := serveWorker(&Layer{host: host}, req)

			assert.Equal(t, tc.status, rec.Code)
			assert.NotContains(t, rec.Body.String(), "the-bundle-bytes")
			assert.Empty(t, host.sourceCalls, "the source of a job is asked of the model only for an enrolled worker")
		})
	}
}
