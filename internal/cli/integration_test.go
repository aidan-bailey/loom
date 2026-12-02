package cli

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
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
		{"past, another listen", core.IntegrationView{Rev: 4, Listen: "127.0.0.1:7422", Serving: true, Addr: "127.0.0.1:7422"}, false},
		{"past, serving another address", core.IntegrationView{Rev: 4, Listen: listen, Serving: true, Addr: "127.0.0.1:7499"}, false},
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
		weak, strong bool
	}{
		{"127.0.0.1:7421", false, false},
		{"[::1]:7421", false, false},
		{"172.17.0.1:7421", true, false},
		{"0.0.0.0:7421", false, true},
		{"[::]:7421", false, true},
	} {
		t.Run(tc.listen, func(t *testing.T) {
			d := webDaemon(t)
			integrationLayer(t, d, tc.listen, nil)

			out, errOut, err := runIntegration(t, "enable", "--listen", tc.listen)

			require.NoError(t, err)
			assert.Contains(t, out, "serving on "+tc.listen)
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
