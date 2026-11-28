package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runWorker runs `loom worker args…` on a fresh command tree (newWorkerCmd),
// so no flag carries over from another test.
func runWorker(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := newWorkerCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

// enrollTokenLine is the line `enroll` prints the token on: the expiry as
// HH:MM, then the token.
var enrollTokenLine = regexp.MustCompile(`(?m)^Enrollment token \(single use, expires (\d\d:\d\d)\): (\S+)$`)

// withWebOrigin gives the test daemon the origin enrolling needs: the web
// settings are kept while the web is off, and no layer need serve.
func withWebOrigin(t *testing.T, d *testDaemon) {
	t.Helper()
	require.NoError(t, d.loop.ConfigureWeb("127.0.0.1:7420", "https://loom.example.com"))
}

func TestWorkerEnroll_PrintsTheTokenAndTheWorkersCommand(t *testing.T) {
	d := webDaemon(t)
	withWebOrigin(t, d)

	out, _, err := runWorker(t, "enroll")

	require.NoError(t, err)
	m := enrollTokenLine.FindStringSubmatch(out)
	require.NotNil(t, m, "no token line in %q", out)
	expires, token := m[1], m[2]
	assert.Contains(t, out, "On the worker, as root: loom worker --daemon https://loom.example.com --join "+token+"\n")

	at, err := time.ParseInLocation("15:04", expires, time.Local)
	require.NoError(t, err)
	want := time.Now().Add(core.EnrollmentTTL)
	diff := (at.Hour()*60 + at.Minute()) - (want.Hour()*60 + want.Minute())
	diff = (diff+1440+720)%1440 - 720 // the shortest way round the clock
	assert.LessOrEqual(t, diff, 2, "it expires ten minutes from now")
	assert.GreaterOrEqual(t, diff, -2)

	raw, err := base64.RawURLEncoding.DecodeString(token)
	require.NoError(t, err)
	require.Len(t, raw, 32)
	assert.True(t, d.loop.EnrollmentPending(sha256.Sum256(raw)), "the daemon holds the token the command printed")
}

func TestWorkerEnroll_PassesTheDaemonsRefusalOnWhenTheWebHasNoOrigin(t *testing.T) {
	webDaemon(t) // the web is never configured

	out, _, err := runWorker(t, "enroll")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "set the web origin first: loom web enable --listen <addr> --origin <url>")
	assert.Empty(t, out, "no token, no command line")
}

func TestWorkerEnroll_PassesTheDaemonsRefusalOnWhenFourWait(t *testing.T) {
	d := webDaemon(t)
	withWebOrigin(t, d)
	for i := 0; i < core.MaxPendingEnrollments; i++ {
		_, _, err := runWorker(t, "enroll")
		require.NoError(t, err)
	}

	out, _, err := runWorker(t, "enroll")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "4 enrollments are already pending")
	assert.Empty(t, out)
}

func TestWorkerEnroll_TakesNoArguments(t *testing.T) {
	d := webDaemon(t)
	withWebOrigin(t, d)

	_, _, err := runWorker(t, "enroll", "extra")

	assert.Error(t, err)
}
