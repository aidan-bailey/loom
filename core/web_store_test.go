package core

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	tokenA = strings.Repeat("ab", 32)
	tokenB = strings.Repeat("cd", 32)
)

// webJSONSub is the push subscription webJSON stores for iPhone: one
// ValidatePushSubscription accepts, from a fixed key so the fixture is a
// constant.
var webJSONSub = func() PushSubscription {
	scalar := make([]byte, 32)
	scalar[31] = 7
	key, err := ecdh.P256().NewPrivateKey(scalar)
	if err != nil {
		panic(err)
	}
	return PushSubscription{
		Endpoint: "https://web.push.apple.com/abc",
		P256DH:   base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
	}
}()

// webJSON is an enabled web.json without a VAPID key, holding two devices
// listed out of name order: iPhone, which takes waiting pushes only, until
// a time, and iPad, whose push subscription expired.
var webJSON = `{"version":1,"listen":"127.0.0.1:7420","origin":"https://loom.example.com","devices":[` +
	`{"name":"iPhone","token_sha256":"` + tokenA + `","paired":"2026-10-01T09:00:00Z","last_seen":"2026-10-02T10:30:00Z",` +
	`"notify":{"waiting":true,"finished":false,"paused_until":"2026-10-03T08:00:00Z"},` +
	`"push":{"endpoint":"` + webJSONSub.Endpoint + `","p256dh":"` + webJSONSub.P256DH + `","auth":"` + webJSONSub.Auth + `"},"push_state":"ok"},` +
	`{"name":"iPad","token_sha256":"` + tokenB + `","paired":"2026-10-04T09:00:00Z","last_seen":"0001-01-01T00:00:00Z",` +
	`"notify":{"waiting":false,"finished":true,"paused_until":""},"push_state":"expired"}]}`

// webDeviceJSON is one device of a web.json, with no push subscription.
func webDeviceJSON(name, token string) string {
	return `{"name":"` + name + `","token_sha256":"` + token + `","paired":"2026-10-01T09:00:00Z","last_seen":"2026-10-01T09:00:00Z",` +
		`"notify":{"waiting":true,"finished":true,"paused_until":""}}`
}

// webWith is an enabled web.json holding devices (webDeviceJSON).
func webWith(devices ...string) string {
	return `{"version":1,"listen":"127.0.0.1:7420","origin":"https://loom.example.com","devices":[` + strings.Join(devices, ",") + `]}`
}

// webDevices is n devices with distinct names and tokens, d0 to d<n-1>.
func webDevices(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, webDeviceJSON(fmt.Sprintf("d%d", i), fmt.Sprintf("%064x", i)))
	}
	return out
}

// loadWebInto points the global config dir at a fresh temp dir holding a
// web.json with body (none when body is empty) and loads it into m with
// initWeb, as Boot does.
func loadWebInto(t *testing.T, m *Model, body string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	if body != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, WebFile), []byte(body), 0o600))
	}
	m.initWeb()
}

// webModel is a model whose global dir holds a web.json with body (none
// when body is empty), loaded by initWeb.
func webModel(t *testing.T, body string) *Model {
	t.Helper()
	m := NewForTest(Options{})
	loadWebInto(t, m, body)
	return m
}

// webFileBytes is web.json's content in m's global dir.
func webFileBytes(t *testing.T, m *Model) []byte {
	t.Helper()
	data, err := os.ReadFile(m.web.path)
	require.NoError(t, err)
	return data
}

func TestInitWeb_NoFileIsOffAndEmpty(t *testing.T) {
	m := webModel(t, "")

	assert.Equal(t, WebView{}, m.Web())
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, WebFile), m.web.path)
	assert.Empty(t, m.web.loadErr)
	assert.Empty(t, m.Drain().Events, "nothing to tell anyone")
	assert.NoFileExists(t, m.web.path, "loading writes nothing")
}

func TestInitWeb_LoadsTheFile(t *testing.T) {
	m := webModel(t, webJSON)

	v := m.Web()
	assert.Equal(t, "127.0.0.1:7420", v.Listen)
	assert.Equal(t, "https://loom.example.com", v.Origin)
	assert.False(t, v.Serving, "nothing listens until the layer says so")
	assert.Empty(t, v.Error)
	require.Len(t, v.Devices, 2)
	ipad, iphone := v.Devices[0], v.Devices[1]
	assert.Equal(t, "iPad", ipad.Name, "sorted by name")
	assert.Equal(t, PushExpired, ipad.Push)
	assert.True(t, ipad.LastSeen.IsZero(), "never seen")
	assert.True(t, ipad.Notify.Finished)
	assert.False(t, ipad.Notify.Waiting)
	assert.True(t, ipad.Notify.PausedUntil.IsZero(), "an empty paused_until is no pause")
	assert.Equal(t, "iPhone", iphone.Name)
	assert.Equal(t, PushOK, iphone.Push)
	assert.True(t, time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC).Equal(iphone.Paired))
	assert.True(t, time.Date(2026, 10, 2, 10, 30, 0, 0, time.UTC).Equal(iphone.LastSeen))
	assert.True(t, iphone.Notify.Waiting)
	assert.False(t, iphone.Notify.Finished)
	assert.True(t, time.Date(2026, 10, 3, 8, 0, 0, 0, time.UTC).Equal(iphone.Notify.PausedUntil))

	d := m.web.find("iPhone")
	require.NotNil(t, d)
	assert.Equal(t, tokenA, hex.EncodeToString(d.tokenHash[:]))
	assert.Equal(t, webJSONSub, d.sub)
	assert.Nil(t, m.web.find("iphone"), "names match exactly")
	assert.Zero(t, m.web.vapid, "no key until the first enable")
	assert.Empty(t, m.Drain().Events)

	data, err := json.Marshal(v)
	require.NoError(t, err)
	assert.NotContains(t, string(data), tokenA, "the view carries no token hash")
	assert.NotContains(t, string(data), "web.push.apple.com", "and no push subscription")
}

func TestInitWeb_LeavesAFileItCannotUseAlone(t *testing.T) {
	for _, tc := range []struct{ name, body, why string }{
		{"not JSON", `{not json`, "parse"},
		{"a newer version", `{"version":2,"listen":"127.0.0.1:7420","origin":"https://loom.example.com","devices":[]}`, "newer"},
		{"no version", `{"listen":"127.0.0.1:7420","origin":"https://loom.example.com"}`, "version 0"},
		{"a listen address that is not loopback", `{"version":1,"listen":"0.0.0.0:7420","origin":"https://loom.example.com"}`, "listen"},
		{"a listen address without an origin", `{"version":1,"listen":"127.0.0.1:7420"}`, "origin is empty"},
		{"an unusable origin", `{"version":1,"listen":"127.0.0.1:7420","origin":"http://example.com"}`, "origin"},
		{"a device without a name", webWith(webDeviceJSON("", tokenA)), "device"},
		{"a name with spaces around it", webWith(webDeviceJSON(" a", tokenA)), "spaces"},
		{"a name listed twice", webWith(webDeviceJSON("a", tokenA), webDeviceJSON("a", tokenB)), "twice"},
		{"a short token hash", webWith(webDeviceJSON("a", "abcd")), "token_sha256"},
		{"a token hash that is not hex", webWith(webDeviceJSON("a", strings.Repeat("zz", 32))), "token_sha256"},
		{"a token shared by two devices", webWith(webDeviceJSON("a", tokenA), webDeviceJSON("b", tokenA)), "shares a token"},
		{"too many devices", webWith(webDevices(MaxWebDevices + 1)...), "devices"},
		{"an unknown push state", strings.Replace(webJSON, `"push_state":"expired"`, `"push_state":"bogus"`, 1), "push_state"},
		{"a pause that is no time", strings.Replace(webJSON, `"paused_until":"2026-10-03T08:00:00Z"`, `"paused_until":"tomorrow"`, 1), "paused_until"},
		{"a key that is not P-256", `{"version":1,"vapid":{"private":"AAAA","public":"AAAA"}}`, "vapid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := webModel(t, tc.body)

			assert.Contains(t, m.web.loadErr, tc.why)
			assert.Equal(t, WebView{Error: m.web.loadErr, Integration: IntegrationView{Error: m.web.loadErr}}, m.Web(), "off, with the reason shown and nothing of the file held")
			var notices []string
			for _, ev := range m.Drain().Events {
				if n, ok := ev.(Notice); ok && n.Err != nil {
					notices = append(notices, n.Err.Error())
				}
			}
			require.Len(t, notices, 1, "a notice for the next TUI")
			assert.Contains(t, notices[0], "web:")
			assert.Contains(t, notices[0], tc.why)
			assert.Error(t, m.saveWeb(), "and nothing writes over it")
			assert.Equal(t, tc.body, string(webFileBytes(t, m)), "the file is as it was")
		})
	}
}

func TestInitWeb_AnUnreadableFileIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	require.NoError(t, os.Mkdir(filepath.Join(dir, WebFile), 0o755), "a directory where the file should be")
	m := NewForTest(Options{})

	m.initWeb()

	assert.Contains(t, m.web.loadErr, "read")
	assert.Error(t, m.saveWeb())
	info, err := os.Stat(filepath.Join(dir, WebFile))
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "untouched")
}

func TestInitWeb_AKeyWhosePublicHalfIsNotItsOwnIsLeftAlone(t *testing.T) {
	a, err := newVAPIDKey()
	require.NoError(t, err)
	b, err := newVAPIDKey()
	require.NoError(t, err)
	enc := base64.RawURLEncoding.EncodeToString
	body := fmt.Sprintf(`{"version":1,"vapid":{"private":%q,"public":%q}}`, enc(a.Private), enc(b.Public))

	m := webModel(t, body)

	assert.Contains(t, m.web.loadErr, "vapid")
	assert.Equal(t, body, string(webFileBytes(t, m)))
}

func TestInitWeb_PushStates(t *testing.T) {
	device := func(state string) string {
		return strings.Replace(webDeviceJSON("a", tokenA), `"paused_until":""}}`, `"paused_until":""},"push_state":"`+state+`"}`, 1)
	}
	for state, want := range map[string]PushState{
		"": PushNone, "ok": PushOK, "expired": PushExpired, "failing: 503": PushFailing(503), "failing: 0": PushFailing(0),
	} {
		m := webModel(t, webWith(device(state)))
		require.Empty(t, m.web.loadErr, "%q", state)
		assert.Equal(t, want, m.Web().Devices[0].Push, "%q", state)
	}
	for _, state := range []string{"OK", "failing", "failing: ", "failing: -1", "failing: 05", "failing: x", "failed: 503"} {
		m := webModel(t, webWith(device(state)))
		assert.Contains(t, m.web.loadErr, "push_state", "%q", state)
	}
}

// A stored subscription is checked on load as when it was posted: one the
// check refuses marks only its own device failing, keeps the record and the
// pairing, and is no push target; a valid one stays ok and is one.
func TestInitWeb_AStoredSubscriptionThatFailsItsCheckIsMarkedFailingAndNotPushedTo(t *testing.T) {
	withSub := func(name, token string, sub PushSubscription) string {
		return strings.Replace(webDeviceJSON(name, token), `"paused_until":""}}`,
			fmt.Sprintf(`"paused_until":""},"push":{"endpoint":%q,"p256dh":%q,"auth":%q},"push_state":"ok"}`, sub.Endpoint, sub.P256DH, sub.Auth), 1)
	}
	insecure, offList := webJSONSub, webJSONSub
	insecure.Endpoint = "http://web.push.apple.com/abc"
	offList.Endpoint = "https://attacker.example.com/abc"
	badKey := webJSONSub
	badKey.P256DH = "pk"
	m := webModel(t, webWith(
		withSub("a-good", tokenA, webJSONSub),
		withSub("b-http", tokenB, insecure),
		withSub("c-off-list", strings.Repeat("ef", 32), offList),
		withSub("d-bad-key", strings.Repeat("12", 32), badKey),
	))

	require.Empty(t, m.web.loadErr, "a bad subscription does not fail the load")
	devices := m.Web().Devices
	require.Len(t, devices, 4, "every device stays paired")
	assert.Equal(t, PushOK, devices[0].Push)
	for _, d := range devices[1:] {
		assert.Equal(t, PushFailing(0), d.Push, d.Name)
	}
	assert.Equal(t, insecure, m.web.find("b-http").sub, "the record is kept")
	assert.Equal(t, offList, m.web.find("c-off-list").sub, "the record is kept")
	targets := m.PushTargets()
	require.Len(t, targets, 1, "nothing is posted to a subscription that fails its check")
	assert.Equal(t, "a-good", targets[0].Device)

	// The app's Turn on replaces it.
	_, err := m.SetPushSubscription("b-http", webJSONSub)
	require.NoError(t, err)
	assert.Equal(t, PushOK, m.Web().Devices[1].Push)
	assert.Len(t, m.PushTargets(), 2)
}

// PushEndpoint names what a device holds even where PushTargets leaves it
// out, so the layer can drop a subscription the load check refused; a device
// with none, an expired one or no device has no endpoint.
func TestModel_PushEndpointNamesAStoredSubscriptionEvenOneThatFailsItsCheck(t *testing.T) {
	refused := webJSONSub
	refused.Endpoint = "https://attacker.example.com/abc"
	withSub := func(name, token string, sub PushSubscription) string {
		return strings.Replace(webDeviceJSON(name, token), `"paused_until":""}}`,
			fmt.Sprintf(`"paused_until":""},"push":{"endpoint":%q,"p256dh":%q,"auth":%q},"push_state":"ok"}`, sub.Endpoint, sub.P256DH, sub.Auth), 1)
	}
	m := webModel(t, webWith(
		withSub("a-good", tokenA, webJSONSub),
		withSub("b-refused", tokenB, refused),
		webDeviceJSON("c-none", strings.Repeat("ef", 32)),
	))
	require.Len(t, m.PushTargets(), 1, "control: the refused one is no target")

	assert.Equal(t, webJSONSub.Endpoint, m.PushEndpoint("a-good"))
	assert.Equal(t, refused.Endpoint, m.PushEndpoint("b-refused"))
	assert.Empty(t, m.PushEndpoint("c-none"))
	assert.Empty(t, m.PushEndpoint("nobody"))

	require.True(t, m.PushResult("b-refused", refused.Endpoint, PushExpired), "naming it drops it")
	assert.Equal(t, PushExpired, m.Web().Devices[1].Push)
	assert.Empty(t, m.PushEndpoint("b-refused"), "an expired subscription is gone")
}

func TestSaveWeb_RoundTripsWhatWasLoaded(t *testing.T) {
	m := webModel(t, webJSON)
	key, err := newVAPIDKey()
	require.NoError(t, err)
	m.web.vapid = key

	require.NoError(t, m.saveWeb())

	info, err := os.Stat(m.web.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "it holds a token hash and a key")
	m2 := NewForTest(Options{})
	m2.initWeb()
	require.Empty(t, m2.web.loadErr)
	assert.Equal(t, m.Web(), m2.Web())
	assert.Equal(t, m.web.devices, m2.web.devices, "tokens, subscriptions and states too")
	assert.Equal(t, key, m2.web.vapid)

	var f map[string]any
	require.NoError(t, json.Unmarshal(webFileBytes(t, m), &f))
	assert.EqualValues(t, 1, f["version"])
	assert.Equal(t, "127.0.0.1:7420", f["listen"])
	assert.Equal(t, "https://loom.example.com", f["origin"])
	assert.Equal(t, map[string]any{
		"private": base64.RawURLEncoding.EncodeToString(key.Private),
		"public":  base64.RawURLEncoding.EncodeToString(key.Public),
	}, f["vapid"], "unpadded base64url")
	devices := f["devices"].([]any)
	require.Len(t, devices, 2)
	ipad, iphone := devices[0].(map[string]any), devices[1].(map[string]any)
	assert.Equal(t, "iPad", ipad["name"], "sorted by name")
	assert.NotContains(t, ipad, "push", "no subscription, no key")
	assert.Equal(t, "", ipad["notify"].(map[string]any)["paused_until"])
	assert.Equal(t, "iPhone", iphone["name"])
	assert.Equal(t, tokenA, iphone["token_sha256"])
	assert.Equal(t, "2026-10-03T08:00:00Z", iphone["notify"].(map[string]any)["paused_until"])
	assert.Equal(t, map[string]any{"endpoint": webJSONSub.Endpoint, "p256dh": webJSONSub.P256DH, "auth": webJSONSub.Auth}, iphone["push"])
	assert.Equal(t, "ok", iphone["push_state"])
}

func TestSaveWeb_ASubSecondPauseSurvivesARestart(t *testing.T) {
	m := webModel(t, webJSON)
	until := time.Date(2026, 10, 3, 8, 0, 0, 123456789, time.UTC)
	m.web.find("iPhone").notify.PausedUntil = until

	require.NoError(t, m.saveWeb())

	m2 := NewForTest(Options{})
	m2.initWeb()
	require.Empty(t, m2.web.loadErr)
	assert.True(t, until.Equal(m2.web.find("iPhone").notify.PausedUntil), "the fraction is kept")
	assert.Equal(t, m.Web(), m2.Web())
}

func TestSaveWeb_ReportsAWriteThatFails(t *testing.T) {
	m := webModel(t, webJSON)
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	m.web.path = filepath.Join(blocker, WebFile)

	assert.Error(t, m.saveWeb(), "a path below a regular file")
}

func TestSaveWeb_ALoadedModelWritesToItsPath(t *testing.T) {
	m := webModel(t, "")
	loaded := m.web.path
	require.NoFileExists(t, loaded, "fixture: loading wrote nothing")
	elsewhere := t.TempDir()
	t.Setenv(config.EnvGlobalDir, elsewhere)

	require.NoError(t, m.saveWeb())

	assert.FileExists(t, loaded, "the path it loaded from")
	assert.NoFileExists(t, filepath.Join(elsewhere, WebFile), "it does not look the global dir up again")
}

// TestSaveWeb_AModelWithNoPathWritesUnderTheGlobalDir: a NewForTest model
// that never ran initWeb (or Boot) has no path, and the tests of the web
// layer (Story 4) change such a model's web state and expect it kept. It is
// kept under the global dir TestMain isolates, so the test leaves no file
// behind.
func TestSaveWeb_AModelWithNoPathWritesUnderTheGlobalDir(t *testing.T) {
	require.NotEmpty(t, os.Getenv(config.EnvGlobalDir), "TestMain isolates the global dir: never write into the real one")
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	path := filepath.Join(dir, WebFile)
	_ = os.Remove(path)
	t.Cleanup(func() { _ = os.Remove(path) })
	m := NewForTest(Options{})
	require.Empty(t, m.web.path, "fixture: initWeb never ran")
	m.web.listen, m.web.origin = "127.0.0.1:7420", "https://loom.example.com"

	require.NoError(t, m.saveWeb())

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	m2 := NewForTest(Options{})
	m2.initWeb()
	require.Empty(t, m2.web.loadErr)
	assert.Equal(t, "127.0.0.1:7420", m2.Web().Listen, "what it wrote is what a boot reads")
	assert.Empty(t, m.web.path, "it looked the dir up and kept no path")
}

func TestSaveWeb_FailsOnlyWhenNeitherAPathNorAGlobalDirIsKnown(t *testing.T) {
	loaded := webModel(t, "")
	t.Setenv(config.EnvGlobalDir, "not/absolute")
	unbooted := NewForTest(Options{})

	err := unbooted.saveWeb()

	assert.ErrorIs(t, err, errWebNoDir)
	assert.ErrorContains(t, err, "must be an absolute path", "and says why the dir is unknown")
	assert.NoError(t, loaded.saveWeb(), "a model that has a path needs no dir")
}

func TestSaveWeb_StillRefusesWhileTheFileIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	m := NewForTest(Options{})
	m.web.loadErr = "parse web.json: bad"

	err := m.saveWeb()

	assert.ErrorContains(t, err, "left alone")
	assert.NotErrorIs(t, err, errWebNoDir, "the load error comes first, before any dir is looked up")
	assert.NoFileExists(t, filepath.Join(dir, WebFile), "and nothing was written")
}

func TestWebView_ShowsTheLoadErrorBeforeTheServingError(t *testing.T) {
	var w webState
	w.servingErr = "listen tcp 127.0.0.1:7420: address already in use"
	assert.Equal(t, w.servingErr, w.view().Error)
	w.loadErr = "parse web.json: bad"
	assert.Equal(t, "parse web.json: bad", w.view().Error)
}

func TestWebView_CarriesTheRevisionAndKeepsItOutOfTheFile(t *testing.T) {
	m := webModel(t, webJSON)
	assert.Zero(t, m.Web().Rev, "a model that only loaded has seen no ConfigureWeb")
	m.web.rev = 5
	assert.EqualValues(t, 5, m.Web().Rev)

	require.NoError(t, m.saveWeb())

	assert.NotContains(t, strings.ToLower(string(webFileBytes(t, m))), `"rev`, "memory only: web.json does not hold it")
	m2 := NewForTest(Options{})
	m2.initWeb()
	assert.Zero(t, m2.Web().Rev, "a boot starts the count afresh")
}

func TestPrune_DropsTheCodesThatExpired(t *testing.T) {
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	w := webState{now: func() time.Time { return now }}
	w.pending = []pendingPairing{
		{code: "AAAAAAAA", name: "old", expires: now.Add(-time.Second)},
		{code: "BBBBBBBB", name: "due", expires: now},
		{code: "CCCCCCCC", name: "live", expires: now.Add(time.Second)},
	}

	w.prune()

	require.Len(t, w.pending, 1, "a code expires at its time, not after it")
	assert.Equal(t, "live", w.pending[0].name)
}

func TestClock_IsTimeNowUnlessSet(t *testing.T) {
	var w webState
	assert.WithinDuration(t, time.Now(), w.clock(), time.Minute)
	set := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	w.now = func() time.Time { return set }
	assert.True(t, set.Equal(w.clock()))
}

func TestNewPairingCode_IsEightCharactersOfTheAlphabet(t *testing.T) {
	seen := map[string]bool{}
	symbols := map[byte]bool{}
	for i := 0; i < 500; i++ {
		code, err := newPairingCode()
		require.NoError(t, err)
		norm, ok := NormalizePairingCode(code)
		require.True(t, ok, code)
		require.Equal(t, code, norm, "already in the form the model keeps")
		seen[code] = true
		for j := 0; j < len(code); j++ {
			symbols[code[j]] = true
		}
	}
	assert.Greater(t, len(seen), 495, "random: no repeats to speak of")
	assert.Len(t, symbols, len(PairingAlphabet), "every symbol turns up in 4000 draws")
}

func TestNewVAPIDKey_IsAP256PairAndFresh(t *testing.T) {
	a, err := newVAPIDKey()
	require.NoError(t, err)
	assert.Len(t, a.Private, 32)
	assert.Len(t, a.Public, 65)
	assert.EqualValues(t, 4, a.Public[0], "an uncompressed point")
	priv, err := ecdh.P256().NewPrivateKey(a.Private)
	require.NoError(t, err)
	assert.Equal(t, a.Public, priv.PublicKey().Bytes(), "the public half belongs to the private")
	b, err := newVAPIDKey()
	require.NoError(t, err)
	assert.NotEqual(t, a.Private, b.Private)
}

// Boot loads web.json after the account registry, and the web is on from
// the moment it boots.
func TestBoot_LoadsTheWebFile(t *testing.T) {
	m := bootModel(t)
	global, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(global, WebFile), []byte(webJSON), 0o600))

	notices := m.Boot()

	assert.Empty(t, notices)
	assert.Equal(t, "127.0.0.1:7420", m.Web().Listen)
	assert.Len(t, m.Web().Devices, 2)
}

// A web.json Boot cannot use is left as it is, and Boot hands back the
// notice since no client is connected yet to be sent it; it leaves none
// behind for the first Sync.
func TestBoot_ReturnsTheNoticeOfAWebFileItLeavesAlone(t *testing.T) {
	m := bootModel(t)
	global, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	path := filepath.Join(global, WebFile)
	require.NoError(t, os.WriteFile(path, []byte(`{"version":2}`), 0o600))

	notices := m.Boot()

	require.Len(t, notices, 1)
	n, ok := notices[0].(Notice)
	require.True(t, ok)
	assert.Contains(t, n.Err.Error(), "web:")
	assert.Contains(t, n.Err.Error(), "newer")
	assert.Contains(t, m.Web().Error, "newer", "and the view says why the web is off")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, `{"version":2}`, string(data), "the file is untouched")
	for _, ev := range m.Sync().Events {
		assert.NotEqual(t, notices[0], ev, "nothing left for the first Sync")
	}
}

func TestInitWeb_LoadsTheTerminalSwitch(t *testing.T) {
	m := webModel(t, `{"version":1,"devices":[],"terminal":true}`)
	assert.True(t, m.Web().Terminal)

	m = webModel(t, `{"version":1,"devices":[]}`)
	assert.False(t, m.Web().Terminal, "a file without the key leaves it off")

	m = webModel(t, `{"version":1,"devices":[],"terminal":"yes"}`)
	assert.Contains(t, m.web.loadErr, "parse", "a value that is no boolean leaves the file alone")
	assert.False(t, m.Web().Terminal, "and the terminal stays off")
}

func TestSaveWeb_RoundTripsTheTerminalSwitchAndLeavesItOutWhileOff(t *testing.T) {
	m := webModel(t, webJSON)

	require.NoError(t, m.saveWeb())
	assert.NotContains(t, string(webFileBytes(t, m)), `"terminal"`, "off is left out of the file")

	m.web.terminal = true
	require.NoError(t, m.saveWeb())
	assert.Contains(t, string(webFileBytes(t, m)), `"terminal": true`)
	m2 := NewForTest(Options{})
	m2.initWeb()
	require.Empty(t, m2.web.loadErr)
	assert.True(t, m2.Web().Terminal, "the next boot reads it back")
}

// integrationTokenJSON is one token of web.json's integration block.
func integrationTokenJSON(name, sha string, lastUsed string) string {
	return `{"name":` + strconv.Quote(name) + `,"sha256":"` + sha + `","created":"2026-10-01T09:00:00Z","last_used":"` + lastUsed + `"}`
}

// integrationWith is an enabled web.json with no devices and an integration
// block: its listen, rev and tokens (integrationTokenJSON).
func integrationWith(listen string, rev int, tokens ...string) string {
	return `{"version":1,"listen":"127.0.0.1:7420","origin":"https://loom.example.com","devices":[],` +
		`"integration":{"listen":"` + listen + `","rev":` + strconv.Itoa(rev) + `,"tokens":[` + strings.Join(tokens, ",") + `]}}`
}

// validIntegrationTokens is n tokens with distinct valid names and the
// hashes %064x of i+1.
func validIntegrationTokens(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, integrationTokenJSON(fmt.Sprintf("t%02d", i), fmt.Sprintf("%064x", i+1), "0001-01-01T00:00:00Z"))
	}
	return out
}

func TestInitWeb_LoadsTheIntegrationBlock(t *testing.T) {
	m := webModel(t, integrationWith("172.17.0.1:7421", 4,
		integrationTokenJSON("zed", tokenA, "2026-10-02T10:30:00Z"),
		integrationTokenJSON("alpha", tokenB, "0001-01-01T00:00:00Z")))
	require.Empty(t, m.web.loadErr)

	in := m.Web().Integration
	assert.Equal(t, "172.17.0.1:7421", in.Listen)
	assert.EqualValues(t, 4, in.Rev)
	assert.False(t, in.Serving)
	assert.Empty(t, in.Error)
	require.Len(t, in.Tokens, 2)
	assert.Equal(t, "alpha", in.Tokens[0].Name, "sorted by name")
	assert.Equal(t, "zed", in.Tokens[1].Name)
	assert.True(t, time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC).Equal(in.Tokens[0].Created))
	assert.True(t, in.Tokens[0].LastUsed.IsZero())
	assert.True(t, time.Date(2026, 10, 2, 10, 30, 0, 0, time.UTC).Equal(in.Tokens[1].LastUsed))
	shown := fmt.Sprintf("%+v", m.Web())
	assert.NotContains(t, shown, tokenA)
	assert.NotContains(t, shown, tokenB)
	assert.NotContains(t, shown, "[171 171", "no byte form of a hash either")
}

func TestInitWeb_LeavesAnIntegrationBlockItCannotUseAlone(t *testing.T) {
	base := func(n int) []string { return validIntegrationTokens(n) }
	tok := func(name, sha string) string { return integrationTokenJSON(name, sha, "0001-01-01T00:00:00Z") }
	h := func(i int) string { return fmt.Sprintf("%064x", i) }
	for _, tc := range []struct{ name, body, wantErr string }{
		{"a host-name listen", integrationWith("localhost:7421", 1, base(2)...), "listen"},
		{"a port of zero", integrationWith("127.0.0.1:0", 1, base(2)...), "port"},
		{"seventeen tokens", integrationWith("172.17.0.1:7421", 1, base(MaxIntegrationTokens+1)...), "at most 16"},
		{"a control character in a name", integrationWith("172.17.0.1:7421", 1, tok("a\tb", h(1))), "control"},
		{"spaces around a name", integrationWith("172.17.0.1:7421", 1, tok(" a", h(1))), "spaces"},
		{"a name twice", integrationWith("172.17.0.1:7421", 1, tok("a", h(1)), tok("a", h(2))), "twice"},
		{"a hash twice", integrationWith("172.17.0.1:7421", 1, tok("a", h(1)), tok("b", h(1))), "shares a hash"},
		{"a 63-digit hash", integrationWith("172.17.0.1:7421", 1, tok("a", h(1)[1:])), "64 hex digits"},
		{"a hash that is not hex", integrationWith("172.17.0.1:7421", 1, tok("a", strings.Repeat("zz", 32))), "64 hex digits"},
		{"the zero hash", integrationWith("172.17.0.1:7421", 1, tok("a", h(0))), "zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := webModel(t, tc.body)

			require.NotEmpty(t, m.web.loadErr)
			assert.Contains(t, m.web.loadErr, tc.wantErr)
			assert.Equal(t, m.web.loadErr, m.Web().Integration.Error)
			assert.Empty(t, m.Web().Listen, "the phone web is off too")
			assert.False(t, m.Web().Serving)
			assert.Error(t, m.saveWeb())
			assert.Equal(t, tc.body, string(webFileBytes(t, m)), "the file is as it was")
		})
	}
	t.Run("the control row, made valid", func(t *testing.T) {
		m := webModel(t, integrationWith("172.17.0.1:7421", 1, base(3)...))
		assert.Empty(t, m.web.loadErr)
		assert.Equal(t, "127.0.0.1:7420", m.Web().Listen)
		assert.Len(t, m.Web().Integration.Tokens, 3)
	})
}

func TestSaveWeb_RoundTripsTheIntegrationBlock(t *testing.T) {
	m := webModel(t, "")
	created := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	m.web.integration.listen = "172.17.0.1:7421"
	m.web.integration.rev = 2
	m.web.integration.tokens = []*integrationToken{
		{name: "a", hash: [32]byte{1}, created: created, lastUsed: created.Add(time.Hour)},
		{name: "b", hash: [32]byte{2}, created: created},
	}
	require.NoError(t, m.saveWeb())

	m2 := NewForTest(Options{})
	m2.initWeb()
	require.Empty(t, m2.web.loadErr)
	assert.Equal(t, m.Web(), m2.Web())
	assert.Equal(t, m.web.integration.tokens[0].hash, m2.web.integration.tokens[0].hash)
	assert.Equal(t, m.web.integration.tokens[1].hash, m2.web.integration.tokens[1].hash)

	var f struct {
		Integration struct {
			Listen string `json:"listen"`
			Rev    uint64 `json:"rev"`
			Tokens []struct {
				Name     string    `json:"name"`
				SHA256   string    `json:"sha256"`
				Created  time.Time `json:"created"`
				LastUsed time.Time `json:"last_used"`
			} `json:"tokens"`
		} `json:"integration"`
	}
	require.NoError(t, json.Unmarshal(webFileBytes(t, m), &f))
	tk := f.Integration.Tokens[0]
	assert.Equal(t, "a", tk.Name)
	assert.Len(t, tk.SHA256, 64)
	assert.True(t, created.Equal(tk.Created))
	assert.True(t, created.Add(time.Hour).Equal(tk.LastUsed))
	assert.EqualValues(t, 2, f.Integration.Rev)
	info, err := os.Stat(m.web.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSaveWeb_AFileThatNeverUsedTheFeatureHasNoIntegrationBlock(t *testing.T) {
	m := webModel(t, webWith())
	require.NoError(t, m.saveWeb())

	var f map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(webFileBytes(t, m), &f))
	assert.NotContains(t, f, "integration")
}

func TestSaveWeb_AnEmptyBlockWithTokensOnlyIsKept(t *testing.T) {
	m := webModel(t, "")
	m.web.integration.tokens = []*integrationToken{{name: "a", hash: [32]byte{1}, created: webT0}}
	require.NoError(t, m.saveWeb())

	var f map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(webFileBytes(t, m), &f))
	assert.Contains(t, f, "integration")
	m2 := NewForTest(Options{})
	m2.initWeb()
	require.Empty(t, m2.web.loadErr)
	require.Len(t, m2.Web().Integration.Tokens, 1)
	assert.Equal(t, "a", m2.Web().Integration.Tokens[0].Name)
}
