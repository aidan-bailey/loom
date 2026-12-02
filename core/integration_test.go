package core

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// integrationFile is the integration block of m's web.json, as the file
// holds it.
type integrationFile struct {
	Listen string `json:"listen"`
	Rev    uint64 `json:"rev"`
	Tokens []struct {
		Name     string `json:"name"`
		SHA256   string `json:"sha256"`
		LastUsed string `json:"last_used"`
	} `json:"tokens"`
}

func readIntegrationFile(t *testing.T, m *Model) integrationFile {
	t.Helper()
	var f struct {
		Integration integrationFile `json:"integration"`
	}
	require.NoError(t, json.Unmarshal(webFileBytes(t, m), &f))
	return f.Integration
}

// addTokens adds a token under each name and fails the test on an error.
func addTokens(t *testing.T, m *Model, names ...string) []string {
	t.Helper()
	var out []string
	for _, n := range names {
		tok, err := m.AddIntegrationToken(n)
		require.NoError(t, err, n)
		out = append(out, tok)
	}
	return out
}

func tokenNames(v IntegrationView) []string {
	var out []string
	for _, tk := range v.Tokens {
		out = append(out, tk.Name)
	}
	return out
}

func TestConfigureIntegration_StoresAndBumpsTheRevision(t *testing.T) {
	m := webModel(t, "")

	require.NoError(t, m.ConfigureIntegration("172.17.0.1:7421"))

	in := m.Web().Integration
	assert.Equal(t, "172.17.0.1:7421", in.Listen)
	assert.EqualValues(t, 1, in.Rev)
	assert.Empty(t, m.Web().Listen, "the phone web is still off")
	assert.Equal(t, "172.17.0.1:7421", readIntegrationFile(t, m).Listen)

	before := webFileBytes(t, m)
	require.NoError(t, m.ConfigureIntegration("172.17.0.1:7421"))
	assert.EqualValues(t, 2, m.Web().Integration.Rev, "the same address still bumps")
	assert.Equal(t, before, webFileBytes(t, m), "and writes nothing")
	assert.EqualValues(t, 1, readIntegrationFile(t, m).Rev)
}

func TestConfigureIntegration_OffKeepsTheTokensAndClearsWhatTheLayerReported(t *testing.T) {
	m := webModel(t, "")
	require.NoError(t, m.ConfigureIntegration("172.17.0.1:7421"))
	addTokens(t, m, "weaver")
	m.web.integration.serving, m.web.integration.addr, m.web.integration.servingErr = true, "172.17.0.1:7421", "x"
	rev := m.Web().Integration.Rev

	require.NoError(t, m.ConfigureIntegration(""))

	in := m.Web().Integration
	assert.Empty(t, in.Listen)
	assert.Equal(t, []string{"weaver"}, tokenNames(in), "the tokens stay")
	assert.False(t, in.Serving)
	assert.Empty(t, in.Addr)
	assert.Empty(t, in.Error)
	assert.Equal(t, rev+1, in.Rev)
}

func TestConfigureIntegration_RefusesWhatItValidates(t *testing.T) {
	m := webModel(t, "")
	for _, bad := range []string{"localhost:7421", "127.0.0.1:0", "unix:/x"} {
		err := m.ConfigureIntegration(bad)
		require.Error(t, err, bad)
		assert.Equal(t, ValidateIntegrationListen(bad).Error(), err.Error())
		assert.Zero(t, m.Web().Integration.Rev)
		assert.NoFileExists(t, m.web.path, "nothing written")
	}
}

func TestConfigureIntegration_LoopbackIsAcceptedHereAndTheWebListenRuleHolds(t *testing.T) {
	m := webModel(t, "")

	assert.NoError(t, m.ConfigureIntegration("172.17.0.1:7421"))
	assert.Error(t, m.ConfigureWeb("172.17.0.1:7421", "https://loom.example.com"))
}

func TestAddIntegrationToken_MintsAHashedTokenOnce(t *testing.T) {
	m := webModel(t, "")
	m.web.now = func() time.Time { return webT0 }

	tok, err := m.AddIntegrationToken("weaver")
	require.NoError(t, err)
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	require.NoError(t, err)
	assert.Len(t, raw, 32)
	assert.NotContains(t, tok, "=")

	tokens := m.Web().Integration.Tokens
	require.Len(t, tokens, 1)
	assert.Equal(t, "weaver", tokens[0].Name)
	assert.True(t, webT0.Equal(tokens[0].Created))
	assert.True(t, tokens[0].LastUsed.IsZero())
	sum := sha256.Sum256(raw)
	f := readIntegrationFile(t, m)
	require.Len(t, f.Tokens, 1)
	assert.Equal(t, hex.EncodeToString(sum[:]), f.Tokens[0].SHA256, "the hash of the raw bytes")
	assert.NotContains(t, string(webFileBytes(t, m)), tok)
	assert.NotContains(t, fmt.Sprintf("%+v", m.Web()), tok)

	tok2, err := m.AddIntegrationToken("other")
	require.NoError(t, err)
	assert.NotEqual(t, tok, tok2)
}

func TestAddIntegrationToken_Refusals(t *testing.T) {
	m := webModel(t, "")
	addTokens(t, m, "weaver")
	before := webFileBytes(t, m)

	_, err := m.AddIntegrationToken("weaver")
	assert.ErrorIs(t, err, ErrIntegrationTokenExists)
	assert.Contains(t, err.Error(), `"weaver"`)
	for _, bad := range []string{" ", strings.Repeat("x", 33), "a\tb"} {
		_, err := m.AddIntegrationToken(bad)
		require.Error(t, err, "%q", bad)
		assert.Contains(t, err.Error(), "token name:")
	}
	assert.Equal(t, before, webFileBytes(t, m), "none wrote the file")

	for i := 1; i < MaxIntegrationTokens; i++ {
		_, err := m.AddIntegrationToken(fmt.Sprintf("t%02d", i))
		require.NoError(t, err, "token %d is accepted", i+1)
	}
	require.Len(t, m.Web().Integration.Tokens, MaxIntegrationTokens)
	tok, err := m.AddIntegrationToken("one-more")
	assert.ErrorIs(t, err, ErrTooManyIntegrationTokens)
	assert.Empty(t, tok)
	assert.Len(t, m.Web().Integration.Tokens, MaxIntegrationTokens)
}

func TestAddIntegrationToken_TrimsTheName(t *testing.T) {
	m := webModel(t, "")

	addTokens(t, m, "  weaver ")

	assert.Equal(t, []string{"weaver"}, tokenNames(m.Web().Integration))
	_, err := m.AddIntegrationToken("weaver")
	assert.ErrorIs(t, err, ErrIntegrationTokenExists)
}

func TestIntegrationTokens_ListSortedByName(t *testing.T) {
	m := webModel(t, "")

	addTokens(t, m, "b", "a", "c")

	assert.Equal(t, []string{"a", "b", "c"}, tokenNames(m.Web().Integration))
	var names []string
	for _, tk := range readIntegrationFile(t, m).Tokens {
		names = append(names, tk.Name)
	}
	assert.Equal(t, []string{"a", "b", "c"}, names)
}

func TestRevokeIntegrationToken(t *testing.T) {
	m := webModel(t, "")
	toks := addTokens(t, m, "a", "b")

	require.NoError(t, m.RevokeIntegrationToken("a"))
	assert.Equal(t, []string{"b"}, tokenNames(m.Web().Integration))
	require.Len(t, readIntegrationFile(t, m).Tokens, 1)
	assert.Equal(t, "b", readIntegrationFile(t, m).Tokens[0].Name)

	before := webFileBytes(t, m)
	err := m.RevokeIntegrationToken("nope")
	assert.ErrorIs(t, err, ErrNoIntegrationToken)
	assert.Contains(t, err.Error(), `"nope"`)
	assert.Equal(t, before, webFileBytes(t, m))
	assert.Equal(t, []string{"b"}, tokenNames(m.Web().Integration))

	require.NoError(t, m.RevokeIntegrationToken("b"))
	again, err := m.AddIntegrationToken("b")
	require.NoError(t, err)
	assert.NotEqual(t, toks[1], again, "a rotation: a different token")
}

func TestIntegration_RequestsRefuseWhileTheFileIsLeftAlone(t *testing.T) {
	body := `{"version":2,"listen":"","origin":"","devices":[]}`
	for name, call := range map[string]func(m *Model) error{
		"configure": func(m *Model) error { return m.ConfigureIntegration("172.17.0.1:7421") },
		"add":       func(m *Model) error { _, err := m.AddIntegrationToken("a"); return err },
		"revoke":    func(m *Model) error { return m.RevokeIntegrationToken("a") },
	} {
		t.Run(name, func(t *testing.T) {
			m := webModel(t, body)
			err := call(m)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "web.json is left alone")
			assert.Equal(t, body, string(webFileBytes(t, m)))
		})
	}
}

func TestIntegration_ARequestWhoseWriteFailsChangesNothing(t *testing.T) {
	m := webModel(t, "")
	require.NoError(t, m.ConfigureIntegration("172.17.0.1:7421"))
	addTokens(t, m, "keep")
	good := m.web.path
	before := m.Web().Integration
	blockWebPath(t, m)

	require.Error(t, m.ConfigureIntegration("172.17.0.2:7421"))
	assert.Equal(t, before, m.Web().Integration, "configure: listen and revision as before")
	tok, err := m.AddIntegrationToken("new")
	require.Error(t, err)
	assert.Empty(t, tok)
	assert.Equal(t, before, m.Web().Integration, "add leaves no token")
	require.Error(t, m.RevokeIntegrationToken("keep"))
	assert.Equal(t, before, m.Web().Integration, "revoke leaves the token")

	m.web.path = good
	require.NoError(t, m.ConfigureIntegration("172.17.0.2:7421"))
	_, err = m.AddIntegrationToken("new")
	require.NoError(t, err)
	require.NoError(t, m.RevokeIntegrationToken("keep"))
	assert.Equal(t, []string{"new"}, tokenNames(m.Web().Integration))
}

func TestIntegration_PublishesWithTheModelView(t *testing.T) {
	m := webModel(t, "")
	for _, call := range []func(){
		func() { require.NoError(t, m.ConfigureIntegration("172.17.0.1:7421")) },
		func() { addTokens(t, m, "a") },
		func() { require.NoError(t, m.RevokeIntegrationToken("a")) },
	} {
		call()
		assert.Equal(t, m.Web().Integration, m.modelView().Web.Integration)
	}
}

// integrationHostModel is a model with one token added, its clock a
// webHostClock the test moves. It returns the token's text and hash.
func integrationHostModel(t *testing.T) (*Model, *webHostClock, string, [32]byte) {
	t.Helper()
	m, clk := webHostModel(t)
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	m.web.path = filepath.Join(dir, WebFile) // webHostModel never ran initWeb
	tok := addTokens(t, m, "weaver")[0]
	return m, clk, tok, integrationHashOf(t, tok)
}

// integrationHashOf is the SHA-256 of the 32 raw bytes tok decodes to.
func integrationHashOf(t *testing.T, tok string) [32]byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	require.NoError(t, err)
	return sha256.Sum256(raw)
}

func TestIntegrationTokenByHash_FindsATokenByTheHashOfItsRawBytes(t *testing.T) {
	m, _, tok, hash := integrationHostModel(t)
	other := addTokens(t, m, "other")[0]

	name, ok := m.IntegrationTokenByHash(hash)
	assert.True(t, ok)
	assert.Equal(t, "weaver", name)
	_, ok = m.IntegrationTokenByHash(sha256.Sum256([]byte(tok)))
	assert.False(t, ok, "not the hash of its text")
	name, ok = m.IntegrationTokenByHash(integrationHashOf(t, other))
	assert.True(t, ok)
	assert.Equal(t, "other", name, "a different token finds its own name")
	_, ok = m.IntegrationTokenByHash([32]byte{})
	assert.False(t, ok, "the zero hash finds nothing")

	m.web.integration.tokens[0].hash = [32]byte{} // a hand-edited record with no hash
	_, ok = m.IntegrationTokenByHash([32]byte{})
	assert.False(t, ok)

	require.NoError(t, m.RevokeIntegrationToken("other"))
	_, ok = m.IntegrationTokenByHash(integrationHashOf(t, other))
	assert.False(t, ok, "a revoked token no longer does")
}

func TestIntegrationTokenByHash_ARevokedAndReAddedNameIsANewCredential(t *testing.T) {
	m, _, _, oldHash := integrationHostModel(t)
	require.NoError(t, m.RevokeIntegrationToken("weaver"))
	fresh := addTokens(t, m, "weaver")[0]

	_, ok := m.IntegrationTokenByHash(oldHash)
	assert.False(t, ok)
	name, ok := m.IntegrationTokenByHash(integrationHashOf(t, fresh))
	assert.True(t, ok)
	assert.Equal(t, "weaver", name)
}

func TestIntegrationTokenByHash_AFileLeftAloneLoadsNoToken(t *testing.T) {
	m := webModel(t, `{"version":2}`)

	_, ok := m.IntegrationTokenByHash([32]byte{1})
	assert.False(t, ok)
}

func TestTouchIntegrationToken_WritesAtMostOnceAMinute(t *testing.T) {
	m, clk, _, _ := integrationHostModel(t)
	stamp := func() string { return readIntegrationFile(t, m).Tokens[0].LastUsed }

	assert.True(t, m.TouchIntegrationToken("weaver"), "a zero lastUsed writes at once")
	assert.Equal(t, clk.at.UTC().Format(time.RFC3339Nano), stamp())
	before := webFileBytes(t, m)

	clk.at = clk.at.Add(59 * time.Second)
	assert.False(t, m.TouchIntegrationToken("weaver"))
	assert.Equal(t, before, webFileBytes(t, m))

	clk.at = clk.at.Add(time.Second)
	assert.True(t, m.TouchIntegrationToken("weaver"), "a minute later it writes again")
	assert.Equal(t, clk.at.UTC().Format(time.RFC3339Nano), stamp())
	assert.False(t, m.TouchIntegrationToken("nobody"))
}

func TestTouchIntegrationToken_AFailedWriteKeepsTheTimeInMemory(t *testing.T) {
	m, clk, _, _ := integrationHostModel(t)
	blockWebPath(t, m)

	assert.True(t, m.TouchIntegrationToken("weaver"))

	assert.True(t, clk.at.Equal(m.Web().Integration.Tokens[0].LastUsed))
}

func TestIntegrationServing_ReportsWithoutTouchingTheRevision(t *testing.T) {
	m, _, _, _ := integrationHostModel(t)
	require.NoError(t, m.ConfigureIntegration("127.0.0.1:7421"))
	rev := m.Web().Integration.Rev
	m.Drain()

	assert.True(t, m.IntegrationServing(rev, "127.0.0.1:7421", nil))
	in := m.Web().Integration
	assert.True(t, in.Serving)
	assert.Equal(t, "127.0.0.1:7421", in.Addr)
	assert.Empty(t, in.Error)
	assert.False(t, m.IntegrationServing(rev, "127.0.0.1:7421", nil), "the same report changes nothing")

	assert.True(t, m.IntegrationServing(rev, "", errors.New("bind: refused")))
	in = m.Web().Integration
	assert.False(t, in.Serving)
	assert.Empty(t, in.Addr)
	assert.Equal(t, "bind: refused", in.Error)
	assert.Empty(t, m.Drain().Events, "no Notice")

	assert.True(t, m.IntegrationServing(rev, "", nil))
	in = m.Web().Integration
	assert.False(t, in.Serving)
	assert.Empty(t, in.Addr)
	assert.Empty(t, in.Error)
	assert.Equal(t, rev, in.Rev, "a report never moves the revision")
}

func TestIntegrationServing_AReportForAnOlderRevisionChangesNothing(t *testing.T) {
	m, _, _, _ := integrationHostModel(t)
	require.NoError(t, m.ConfigureIntegration("172.17.0.1:7421"))
	require.NoError(t, m.ConfigureIntegration("172.17.0.1:7421"))
	old := m.Web().Integration.Rev - 1
	before := m.Web().Integration
	require.EqualValues(t, 2, before.Rev, "fixture: two configures")

	assert.False(t, m.IntegrationServing(old, "", errors.New("bind: refused")))
	assert.False(t, m.IntegrationServing(old, "172.17.0.1:7421", nil))
	assert.Equal(t, before, m.Web().Integration)

	assert.True(t, m.IntegrationServing(m.web.integration.rev, "172.17.0.1:7421", nil))
	assert.True(t, m.Web().Integration.Serving)
	assert.Equal(t, "172.17.0.1:7421", m.Web().Integration.Addr)
	assert.False(t, m.IntegrationServing(old, "", nil))
	assert.True(t, m.Web().Integration.Serving, "a stale clear leaves them set")
	assert.Equal(t, "172.17.0.1:7421", m.Web().Integration.Addr)
}

func TestIntegrationServing_TheLoadErrorShowsBeforeTheReport(t *testing.T) {
	m := webModel(t, `{"version":2}`)

	m.IntegrationServing(m.web.integration.rev, "1.2.3.4:5", nil)

	assert.Equal(t, m.web.loadErr, m.Web().Integration.Error)
	assert.NotEmpty(t, m.web.loadErr)
}

func TestLoop_IntegrationHostMethodsRunOnTheLoop(t *testing.T) {
	m := bootModel(t)
	l := StartForTest(m)
	t.Cleanup(l.Stop)
	l.Sync()
	require.NoError(t, l.ConfigureIntegration("127.0.0.1:7421"))
	tok, err := l.AddIntegrationToken("weaver")
	require.NoError(t, err)
	rev := l.Web().Integration.Rev

	l.IntegrationServing(rev, "127.0.0.1:7421", nil)

	var view *ModelView
	for _, ev := range l.Sync() {
		if mc, ok := ev.(ModelChanged); ok {
			v := mc.View
			view = &v
		}
	}
	require.NotNil(t, view)
	assert.True(t, view.Web.Integration.Serving)
	assert.Equal(t, "127.0.0.1:7421", view.Web.Integration.Addr)
	name, ok := l.IntegrationTokenByHash(integrationHashOf(t, tok))
	assert.True(t, ok)
	assert.Equal(t, "weaver", name)

	l.Stop()
	name, ok = l.IntegrationTokenByHash(integrationHashOf(t, tok))
	assert.False(t, ok)
	assert.Empty(t, name)
}
