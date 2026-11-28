package core

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// enrollModel is a model loaded from an enabled web.json (so it has an
// origin) and no remote.json, as Boot loads both, its remote clock fixed at
// webT0 (web_test.go).
func enrollModel(t *testing.T) *Model {
	t.Helper()
	m := webModel(t, webWith())
	m.initRemote()
	m.remote.now = func() time.Time { return webT0 }
	m.Drain()
	return m
}

// mint asks m for an enrollment as request req and returns it, failing the
// test when the request was refused.
func mint(t *testing.T, m *Model, req ReqID) WorkerEnrollment {
	t.Helper()
	m.EnrollWorker(req)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, req, rs[0].Req)
	return rs[0].Enrollment
}

// enrollRefusal asks m for an enrollment as request req and returns the
// refusal, failing the test when it was granted. A refusal carries no token
// and matches ErrRefused.
func enrollRefusal(t *testing.T, m *Model, req ReqID) error {
	t.Helper()
	m.EnrollWorker(req)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	require.Error(t, rs[0].Err)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.Empty(t, rs[0].Enrollment.Token, "a refusal carries no token")
	return rs[0].Err
}

// seedWorkers adds n enrolled workers to m, each with an ID and a credential
// hash of its own.
func seedWorkers(m *Model, n int) {
	for i := 0; i < n; i++ {
		k := len(m.remote.workers) + 1
		m.remote.workers = append(m.remote.workers, &enrolledWorker{
			id:       fmt.Sprintf("w-%08x", k),
			credHash: sha256.Sum256([]byte{byte(k)}),
			enrolled: webT0,
			expires:  webT0.Add(WorkerMaxAge),
		})
	}
}

func TestEnrollWorker_MintsATokenAndKeepsOnlyItsHash(t *testing.T) {
	m := enrollModel(t)

	e := mint(t, m, 7)

	raw, err := base64.RawURLEncoding.DecodeString(e.Token)
	require.NoError(t, err)
	assert.Len(t, raw, 32, "32 random bytes, as unpadded base64url")
	assert.Equal(t, webT0.Add(EnrollmentTTL), e.Expires)
	assert.Equal(t, "https://loom.example.com", e.Origin, "the configured origin, verbatim")
	require.Len(t, m.remote.enrollments, 1)
	stored := m.remote.enrollments[0]
	assert.Equal(t, sha256.Sum256(raw), stored.tokenHash)
	assert.Equal(t, webT0, stored.created)
	assert.Equal(t, e.Expires, stored.expires)
	hash := sha256.Sum256(raw)
	data := string(remoteFileBytes(t, m))
	assert.Contains(t, data, hex.EncodeToString(hash[:]), "the file holds the hash")
	assert.NotContains(t, data, e.Token, "and never the token")
	info, err := os.Stat(m.remote.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	second := mint(t, m, 8)
	assert.NotEqual(t, e.Token, second.Token, "every token is its own")
	require.Len(t, m.remote.enrollments, 2)
	assert.NotEqual(t, m.remote.enrollments[0].id, m.remote.enrollments[1].id)
}

func TestEnrollWorker_RefusesWithoutAnOrigin(t *testing.T) {
	m := NewForTest(Options{})
	loadWebInto(t, m, "") // no web.json: no origin
	m.initRemote()
	m.Drain()

	err := enrollRefusal(t, m, 1)

	assert.EqualError(t, err, "set the web origin first: loom web enable --listen <addr> --origin <url>")
	assert.Empty(t, m.remote.enrollments)
	assert.NoFileExists(t, m.remote.path, "nothing was written")
}

func TestEnrollWorker_RefusesAFifthPendingEnrollmentAndCountsOnlyLiveOnes(t *testing.T) {
	m := enrollModel(t)
	for i := 1; i <= MaxPendingEnrollments; i++ {
		mint(t, m, ReqID(i))
	}

	err := enrollRefusal(t, m, 9)

	assert.EqualError(t, err, "4 enrollments are already pending")
	assert.Len(t, m.remote.enrollments, MaxPendingEnrollments)

	m.remote.now = func() time.Time { return webT0.Add(EnrollmentTTL - time.Nanosecond) }
	assert.Error(t, enrollRefusal(t, m, 10), "a token is good until its expiry")

	m.remote.now = func() time.Time { return webT0.Add(EnrollmentTTL) }
	mint(t, m, 11)
	assert.Len(t, m.remote.enrollments, 1, "at its expiry the four are gone and the new one waits alone")
}

func TestEnrollWorker_RefusesWhenEightWorkersAreEnrolled(t *testing.T) {
	m := enrollModel(t)
	seedWorkers(m, MaxWorkers-1)
	mint(t, m, 1)
	seedWorkers(m, 1)

	err := enrollRefusal(t, m, 2)

	assert.ErrorIs(t, err, ErrTooManyWorkers)
	assert.EqualError(t, err, "8 workers are already enrolled")
	assert.Len(t, m.remote.enrollments, 1, "the refusal minted nothing")
}

func TestEnrollWorker_AFailedWriteRefusesAndKeepsNothing(t *testing.T) {
	m := enrollModel(t)
	blockRemotePath(t, m)

	err := enrollRefusal(t, m, 1)

	assert.ErrorContains(t, err, "enroll a worker:")
	assert.Empty(t, m.remote.enrollments, "a token nobody was told of waits for nobody")
}

func TestEnrollWorker_RefusesWhileTheFileIsLeftAlone(t *testing.T) {
	m := webModel(t, webWith())
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(m.web.path), RemoteFile), []byte(`{"version":2}`), 0o600))
	m.initRemote()
	m.Drain()

	err := enrollRefusal(t, m, 1)

	assert.Regexp(t, "^remote.json is left alone: ", err.Error(), "refused before anything is made, not by the failed save")
	assert.Empty(t, m.remote.enrollments)
}

func TestEnrollWorker_NeedsARequestIDToAnswer(t *testing.T) {
	m := enrollModel(t)

	m.EnrollWorker(0)

	assert.Empty(t, m.remote.enrollments, "a token nobody could receive is not made")
	assert.Empty(t, replies(m.Drain()))
	assert.NoFileExists(t, m.remote.path)
}

func TestReply_TheEnrollmentCrossesTheWire(t *testing.T) {
	expires := time.Date(2026, 11, 28, 9, 10, 0, 0, time.UTC)
	in := Reply{Req: 4, Enrollment: WorkerEnrollment{Token: "tok", Expires: expires, Origin: "https://loom.example.com"}}

	data, err := json.Marshal(in)
	require.NoError(t, err)
	for _, key := range []string{`"token":"tok"`, `"expires":"2026-11-28T09:10:00Z"`, `"origin":"https://loom.example.com"`} {
		assert.Contains(t, string(data), key)
	}

	var out Reply
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in.Enrollment, out.Enrollment, "a Reply has a wire form of its own (replyJSON): a field it does not list reads as zero")
}
