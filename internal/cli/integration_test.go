package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runIntegration runs `loom integration args…` on a fresh command tree, so no
// flag carries over from another test.
func runIntegration(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := newIntegrationCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

// integrationView is the integration state the daemon serves now, as the
// test's client has it.
func integrationView(t *testing.T, d *testDaemon) core.IntegrationView {
	t.Helper()
	return webView(t, d).Integration
}

// integrationLayer plays the daemon's web layer for the integration listener:
// whenever Integration.Rev differs from the last one it acted on (the Rev it
// finds at start counts as acted on), it reports addr and serveErr for that
// Rev through IntegrationServing, as the layer does after it binds (or fails
// to). The test's cleanup waits for it.
func integrationLayer(t *testing.T, d *testDaemon, addr string, serveErr error) {
	t.Helper()
	c, err := Join()
	require.NoError(t, err)
	c.Sync()
	acted := c.Web().Integration.Rev
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer c.Close()
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			c.Sync()
			if rev := c.Web().Integration.Rev; rev != acted {
				acted = rev
				d.loop.IntegrationServing(rev, addr, serveErr)
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
}

func TestIntegrationEnable_ReportsServing(t *testing.T) {
	d := webDaemon(t)
	integrationLayer(t, d, "127.0.0.1:7421", nil)

	out, errOut, err := runIntegration(t, "enable", "--listen", "127.0.0.1:7421")

	require.NoError(t, err)
	assert.Contains(t, out, "serving on 127.0.0.1:7421")
	assert.Contains(t, out, "loom integration token add")
	assert.Empty(t, errOut, "a loopback address warns of nothing")
	w := webView(t, d)
	assert.Equal(t, "127.0.0.1:7421", w.Integration.Listen)
	assert.Empty(t, w.Listen, "the phone web stays off")
}

func TestIntegrationEnable_ReportsWhyItIsNotServing(t *testing.T) {
	d := webDaemon(t)
	integrationLayer(t, d, "", errors.New("listen tcp 127.0.0.1:7421: bind: address already in use"))

	_, _, err := runIntegration(t, "enable", "--listen", "127.0.0.1:7421")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "not serving")
	assert.Contains(t, err.Error(), "address already in use")
	assert.Contains(t, err.Error(), "30 s")
	assert.Equal(t, "127.0.0.1:7421", integrationView(t, d).Listen, "the settings are kept")
}

func TestIntegrationEnable_SaysWhenTheDaemonDoesNotAnswer(t *testing.T) {
	old := integrationWait
	integrationWait = 150 * time.Millisecond
	t.Cleanup(func() { integrationWait = old })
	webDaemon(t) // no layer reports

	_, _, err := runIntegration(t, "enable", "--listen", "127.0.0.1:7421")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not say")
	assert.Contains(t, err.Error(), "loom integration status")
}

func TestIntegrationSettled(t *testing.T) {
	const listen = "127.0.0.1:7421"
	for _, tc := range []struct {
		name string
		v    core.IntegrationView
		want bool
	}{
		{"the Rev read before the request, serving", core.IntegrationView{Rev: 3, Listen: listen, Serving: true, Addr: listen}, false},
		{"past, another listen, serving it", core.IntegrationView{Rev: 4, Listen: "127.0.0.1:7422", Serving: true, Addr: listen}, false},
		{"past, another listen, an error", core.IntegrationView{Rev: 4, Listen: "127.0.0.1:7422", Error: "address already in use"}, false},
		{"past, serving the spelling a real listener reports", core.IntegrationView{Rev: 4, Listen: listen, Serving: true, Addr: "[::]:7421"}, true},
		{"past, an error", core.IntegrationView{Rev: 4, Listen: listen, Error: "address already in use"}, true},
		{"past, serving it", core.IntegrationView{Rev: 4, Listen: listen, Serving: true, Addr: listen}, true},
		{"past, nothing reported yet", core.IntegrationView{Rev: 4, Listen: listen}, false},
	} {
		assert.Equal(t, tc.want, integrationSettled(tc.v, listen, 3), tc.name)
	}
}

func TestIntegrationEnable_SameValuesWhileServingChangeNothing(t *testing.T) {
	d := webDaemon(t)
	integrationLayer(t, d, "127.0.0.1:7421", nil)
	_, _, err := runIntegration(t, "enable", "--listen", "127.0.0.1:7421")
	require.NoError(t, err)
	before := integrationView(t, d)

	out, _, err := runIntegration(t, "enable", "--listen", "127.0.0.1:7421")

	require.NoError(t, err)
	assert.Contains(t, out, "nothing changed")
	assert.Equal(t, before.Rev, integrationView(t, d).Rev)
}

func TestIntegrationEnable_AFailedBindIsSentAgain(t *testing.T) {
	d := webDaemon(t)
	integrationLayer(t, d, "", errors.New("address already in use"))

	_, _, err := runIntegration(t, "enable", "--listen", "127.0.0.1:7421")
	require.Error(t, err)
	_, _, err = runIntegration(t, "enable", "--listen", "127.0.0.1:7421")
	require.Error(t, err)

	assert.Equal(t, uint64(2), integrationView(t, d).Rev, "each enable of a failed bind is sent")
}

func TestIntegrationEnable_WarnsForANonLoopbackAddress(t *testing.T) {
	for _, tc := range []struct {
		listen       string
		bound        string // what a real listener reports for listen
		weak, strong bool
	}{
		{"127.0.0.1:7421", "127.0.0.1:7421", false, false},
		{"[::1]:7421", "[::1]:7421", false, false},
		{"172.17.0.1:7421", "172.17.0.1:7421", true, false},
		{"0.0.0.0:7421", "[::]:7421", false, true},
		{"[::]:7421", "[::]:7421", false, true},
	} {
		t.Run(tc.listen, func(t *testing.T) {
			d := webDaemon(t)
			integrationLayer(t, d, tc.bound, nil)

			out, errOut, err := runIntegration(t, "enable", "--listen", tc.listen)

			require.NoError(t, err)
			assert.Contains(t, out, "serving on "+tc.bound)
			assert.Equal(t, tc.weak, bytes.Contains([]byte(errOut), []byte("not a loopback address")), errOut)
			assert.Equal(t, tc.strong, bytes.Contains([]byte(errOut), []byte("every interface")), errOut)
			if !tc.weak && !tc.strong {
				assert.Empty(t, errOut)
			}
		})
	}
}

func TestIntegrationEnable_PassesTheModelsRefusalOn(t *testing.T) {
	d := webDaemon(t)
	want := core.ValidateIntegrationListen("localhost:7421")
	require.Error(t, want)

	_, errOut, err := runIntegration(t, "enable", "--listen", "localhost:7421")

	require.Error(t, err)
	assert.Contains(t, err.Error(), want.Error())
	assert.Empty(t, errOut, "a refused address warns of nothing")
	assert.Empty(t, integrationView(t, d).Listen)
}

func TestIntegrationEnable_ARefusedNonLoopbackAddressWarnsOfNothing(t *testing.T) {
	d := webDaemon(t)

	// 0.0.0.0:0 parses as an address and is not loopback, so a warning
	// printed before the daemon's answer would reach stderr.
	_, errOut, err := runIntegration(t, "enable", "--listen", "0.0.0.0:0")

	require.Error(t, err)
	assert.Empty(t, errOut, "a refused address warns of nothing")
	assert.Empty(t, integrationView(t, d).Listen)
}

func TestIntegrationDisable_TurnsItOffAndKeepsTheTokens(t *testing.T) {
	d := webDaemon(t)
	_, err := d.loop.AddIntegrationToken("weaver")
	require.NoError(t, err)
	integrationLayer(t, d, "127.0.0.1:7421", nil)
	_, _, err = runIntegration(t, "enable", "--listen", "127.0.0.1:7421")
	require.NoError(t, err)

	out, _, err := runIntegration(t, "disable")

	require.NoError(t, err)
	assert.Contains(t, out, "is off")
	v := integrationView(t, d)
	assert.Empty(t, v.Listen)
	require.Len(t, v.Tokens, 1)
	assert.Equal(t, "weaver", v.Tokens[0].Name)

	out, _, err = runIntegration(t, "disable")
	require.NoError(t, err)
	assert.Contains(t, out, "already off")
	assert.Equal(t, v.Rev, integrationView(t, d).Rev, "nothing was sent")
}

func TestIntegrationStatus_ShowsTheSettingsAndTheTokens(t *testing.T) {
	d := webDaemon(t)

	out, _, err := runIntegration(t, "status")
	require.NoError(t, err)
	assert.Regexp(t, `Integration:\s+off`, out)
	assert.Regexp(t, `Tokens:\s+0`, out)

	_, err = d.loop.AddIntegrationToken("weaver")
	require.NoError(t, err)
	integrationLayer(t, d, "127.0.0.1:7421", nil)
	_, _, err = runIntegration(t, "enable", "--listen", "127.0.0.1:7421")
	require.NoError(t, err)
	out, _, err = runIntegration(t, "status")
	require.NoError(t, err)
	assert.Regexp(t, `Integration:\s+on`, out)
	assert.Regexp(t, `Listen:\s+127\.0\.0\.1:7421`, out)
	assert.Contains(t, out, "yes, on 127.0.0.1:7421")
	assert.Regexp(t, `Tokens:\s+1`, out)
	assert.Contains(t, out, "weaver")

	var buf bytes.Buffer
	require.NoError(t, writeIntegrationStatus(&buf, core.IntegrationView{Listen: "127.0.0.1:7421", Error: "address already in use"}))
	assert.Contains(t, buf.String(), "no: address already in use")

	buf.Reset()
	require.NoError(t, writeIntegrationStatus(&buf, core.IntegrationView{Error: "web.json is left alone: x"}))
	assert.Regexp(t, `Error:\s+web\.json is left alone: x`, buf.String())
}

func TestIntegrationStatus_ShowsWeaver(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		view core.IntegrationView
		want string
		not  string
	}{
		{"connected", core.IntegrationView{WeaverURL: "https://weaver.example.com", WeaverConnectedAt: at},
			`Weaver:\s+connected to https://weaver\.example\.com since ` + regexp.QuoteMeta(at.Local().Format(webTimeFormat)), "not connected"},
		{"not connected", core.IntegrationView{}, `Weaver:\s+not connected`, "connected to"},
		{"an error", core.IntegrationView{WeaverError: "parse weaver.json: bad"}, `Weaver:\s+parse weaver\.json: bad`, "not connected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			require.NoError(t, writeIntegrationStatus(&buf, tc.view))
			assert.Regexp(t, tc.want, buf.String())
			assert.NotContains(t, buf.String(), tc.not)
		})
	}
}

// addTokens makes tokens through the daemon's loop, for tests not about add.
func addTokens(t *testing.T, d *testDaemon, names ...string) {
	t.Helper()
	for _, n := range names {
		_, err := d.loop.AddIntegrationToken(n)
		require.NoError(t, err)
	}
}

func TestIntegrationTokenAdd_PrintsTheTokenOnceOnStdout(t *testing.T) {
	d := webDaemon(t)

	out, errOut, err := runIntegration(t, "token", "add", "weaver")

	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	require.Len(t, lines, 1, "stdout holds the token and nothing else: %q", out)
	raw, err := base64.RawURLEncoding.DecodeString(lines[0])
	require.NoError(t, err)
	assert.Len(t, raw, 32)
	assert.Contains(t, errOut, "not shown again")
	assert.Contains(t, errOut, "loom integration token revoke weaver")

	list, _, err := runIntegration(t, "token", "list")
	require.NoError(t, err)
	assert.Contains(t, list, "weaver")
	assert.NotContains(t, list, lines[0])
	asJSON, _, err := runIntegration(t, "token", "list", "--json")
	require.NoError(t, err)
	assert.Contains(t, asJSON, "weaver")
	assert.NotContains(t, asJSON, lines[0])
	assert.Len(t, integrationView(t, d).Tokens, 1)
}

func TestIntegrationTokenAdd_NamesTheOffListenerOnlyWhileItIsOff(t *testing.T) {
	d := webDaemon(t)
	_, errOut, err := runIntegration(t, "token", "add", "one")
	require.NoError(t, err)
	assert.Contains(t, errOut, "is off")

	integrationLayer(t, d, "127.0.0.1:7421", nil)
	_, _, err = runIntegration(t, "enable", "--listen", "127.0.0.1:7421")
	require.NoError(t, err)
	_, errOut, err = runIntegration(t, "token", "add", "two")
	require.NoError(t, err)
	assert.NotContains(t, errOut, "is off")
}

func TestIntegrationTokenAdd_PassesTheModelsRefusalsOn(t *testing.T) {
	d := webDaemon(t)
	_, _, err := runIntegration(t, "token", "add", "weaver")
	require.NoError(t, err)

	out, _, err := runIntegration(t, "token", "add", "weaver")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already")
	assert.Empty(t, out)

	out, _, err = runIntegration(t, "token", "add", "  ")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "token name:")
	assert.Empty(t, out)
	assert.Len(t, integrationView(t, d).Tokens, 1)

	for i := 1; i < core.MaxIntegrationTokens; i++ {
		addTokens(t, d, fmt.Sprintf("t%02d", i))
	}
	out, _, err = runIntegration(t, "token", "add", "extra")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "16 tokens")
	assert.Empty(t, out)
	assert.Len(t, integrationView(t, d).Tokens, core.MaxIntegrationTokens)
}

func TestIntegrationTokenList_ShowsNamesCreatedAndLastUsed(t *testing.T) {
	d := webDaemon(t)
	out, _, err := runIntegration(t, "token", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "No integration tokens.")

	addTokens(t, d, "beta", "alpha")
	out, _, err = runIntegration(t, "token", "list")
	require.NoError(t, err)
	assert.Less(t, strings.Index(out, "alpha"), strings.Index(out, "beta"), "sorted by name")
	assert.Equal(t, 2, strings.Count(out, "never"))

	d.loop.TouchIntegrationToken("alpha")
	out, _, err = runIntegration(t, "token", "list")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(out, "never"), "only beta is unused")
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "alpha") {
			assert.NotContains(t, line, "never")
		}
	}
}

func TestIntegrationTokenList_JSON(t *testing.T) {
	d := webDaemon(t)
	out, _, err := runIntegration(t, "token", "list", "--json")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(out))

	token, err := d.loop.AddIntegrationToken("alpha")
	require.NoError(t, err)
	addTokens(t, d, "beta")
	d.loop.TouchIntegrationToken("alpha")

	out, _, err = runIntegration(t, "token", "list", "--json")
	require.NoError(t, err)
	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.Len(t, rows, 2)
	keys := func(m map[string]any) []string {
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return ks
	}
	assert.Equal(t, []string{"created", "last_used", "name"}, keys(rows[0]))
	assert.Equal(t, []string{"created", "name"}, keys(rows[1]))
	assert.NotContains(t, out, "sha256")
	assert.NotContains(t, out, token)
}

func TestIntegrationTokenRevoke_RemovesItAndRefusesAnUnknownName(t *testing.T) {
	d := webDaemon(t)
	first, err := d.loop.AddIntegrationToken("alpha")
	require.NoError(t, err)
	addTokens(t, d, "beta")

	out, _, err := runIntegration(t, "token", "revoke", "alpha")
	require.NoError(t, err)
	assert.Contains(t, out, "Revoked alpha")
	v := integrationView(t, d)
	require.Len(t, v.Tokens, 1)
	assert.Equal(t, "beta", v.Tokens[0].Name)

	_, _, err = runIntegration(t, "token", "revoke", "ghost")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no token has that name")
	assert.Contains(t, err.Error(), `"ghost"`)

	out, _, err = runIntegration(t, "token", "add", "alpha")
	require.NoError(t, err)
	assert.NotEqual(t, first, strings.TrimSpace(out))
}

func TestIntegrationCmd_HoldsTheSixCommands(t *testing.T) {
	root := newIntegrationCmd()
	for _, path := range [][]string{{"enable"}, {"disable"}, {"status"}, {"token", "add"}, {"token", "list"}, {"token", "revoke"}} {
		found, _, err := root.Find(path)
		require.NoError(t, err, "%v", path)
		assert.Equal(t, path[len(path)-1], found.Name(), "%v", path)
	}
	enable, _, err := root.Find([]string{"enable"})
	require.NoError(t, err)
	require.NotNil(t, enable.Flags().Lookup("listen"))
	_, required := enable.Flags().Lookup("listen").Annotations[cobra.BashCompOneRequiredFlag]
	assert.True(t, required, "--listen is required")
}
