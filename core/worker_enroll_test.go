package core

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	assert.ErrorIs(t, err, ErrRemoteLeftAlone)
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

// thisArch is the platform the test daemon serves workers for.
var thisArch = runtime.GOOS + "/" + runtime.GOARCH

// redeem trades token for a worker as the join route does, for a worker
// reporting build v1.2.3 on this platform.
func redeem(m *Model, token string) (worker, credential string, err error) {
	return m.RedeemEnrollment(token, "v1.2.3", thisArch)
}

// secretHash is the hash the web layer takes for a token's or a credential's
// text: the SHA-256 of its 32 decoded bytes.
func secretHash(t *testing.T, text string) [32]byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(text)
	require.NoError(t, err)
	require.Len(t, raw, 32)
	return sha256.Sum256(raw)
}

// wrongToken is a well-formed token no enrollment holds.
func wrongToken(t *testing.T) string {
	t.Helper()
	text, _, err := newRemoteSecret()
	require.NoError(t, err)
	return text
}

// joinWorker enrolls a worker through the model, as the join route does, and
// returns its ID and its credential.
func joinWorker(t *testing.T, m *Model, req ReqID) (worker, credential string) {
	t.Helper()
	worker, credential, err := redeem(m, mint(t, m, req).Token)
	require.NoError(t, err)
	return worker, credential
}

func TestRedeemEnrollment_TradesTheTokenForAWorkerAndACredential(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)

	worker, credential, err := redeem(m, e.Token)

	require.NoError(t, err)
	assert.Regexp(t, `^w-[0-9a-f]{8}$`, worker)
	raw, err := base64.RawURLEncoding.DecodeString(credential)
	require.NoError(t, err)
	assert.Len(t, raw, 32, "32 random bytes, as unpadded base64url")
	require.Len(t, m.remote.workers, 1)
	w := m.remote.workers[0]
	assert.Equal(t, worker, w.id)
	assert.Equal(t, sha256.Sum256(raw), w.credHash)
	assert.Equal(t, webT0, w.enrolled)
	assert.Equal(t, webT0.Add(WorkerMaxAge), w.expires)
	assert.Equal(t, "v1.2.3", w.build)
	assert.Equal(t, thisArch, w.arch)
	assert.Empty(t, m.remote.enrollments, "the token is spent")
	data := string(remoteFileBytes(t, m))
	assert.Contains(t, data, worker)
	assert.NotContains(t, data, credential, "the file never holds the credential")
	assert.NotContains(t, data, e.Token)

	_, _, err = redeem(m, e.Token)
	assert.ErrorIs(t, err, ErrEnrollmentInvalid, "a token works once")
	assert.Len(t, m.remote.workers, 1)
}

func TestRedeemEnrollment_AnArchOtherThanTheDaemonsIsRefusedAndSpendsNothing(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)

	_, _, err := m.RedeemEnrollment(e.Token, "v1.2.3", "plan9/arm")

	assert.ErrorIs(t, err, ErrWorkerArch)
	assert.EqualError(t, err, "this daemon serves "+runtime.GOOS+"/"+runtime.GOARCH+" workers")
	assert.Empty(t, m.remote.workers)
	assert.True(t, m.EnrollmentPending(secretHash(t, e.Token)), "the owner can start a worker of the right platform")

	_, _, err = redeem(m, e.Token)
	assert.NoError(t, err)
}

func TestRedeemEnrollment_ATokenIsGoodUntilItsExpiryNotAtIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   time.Duration
		ok   bool
	}{
		{"a nanosecond before it expires", EnrollmentTTL - time.Nanosecond, true},
		{"at its expiry", EnrollmentTTL, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := enrollModel(t)
			e := mint(t, m, 1)
			m.remote.now = func() time.Time { return webT0.Add(tc.at) }

			_, _, err := redeem(m, e.Token)

			if tc.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrEnrollmentInvalid)
			}
		})
	}
}

func TestRedeemEnrollment_WrongTokensAreRefusedAndVoidNothing(t *testing.T) {
	m := enrollModel(t)
	first := mint(t, m, 1)
	second := mint(t, m, 2)
	for i := 1; i <= 5; i++ {
		_, _, err := redeem(m, wrongToken(t))
		require.ErrorIs(t, err, ErrEnrollmentInvalid, "wrong token %d", i)
	}

	assert.Len(t, m.remote.enrollments, 2, "no wrong token spends or voids an enrollment")
	assert.True(t, m.EnrollmentPending(secretHash(t, first.Token)))
	assert.True(t, m.EnrollmentPending(secretHash(t, second.Token)))

	_, _, err := redeem(m, first.Token)
	assert.NoError(t, err, "the right token still opens it after five wrong ones")
	_, _, err = redeem(m, wrongToken(t))
	assert.ErrorIs(t, err, ErrEnrollmentInvalid, "a sixth wrong token is the same refusal")
	_, _, err = redeem(m, second.Token)
	assert.NoError(t, err, "and the other enrollment is still good")
}

func TestRedeemEnrollment_AMalformedTokenIsRefused(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)
	short := base64.RawURLEncoding.EncodeToString(make([]byte, 16))

	for _, bad := range []string{"%%%", "", short} {
		_, _, err := redeem(m, bad)
		assert.ErrorIs(t, err, ErrEnrollmentInvalid, "%q", bad)
	}

	assert.Empty(t, m.remote.workers)
	assert.True(t, m.EnrollmentPending(secretHash(t, e.Token)), "and none of them touches the pending token")
}

func TestRedeemEnrollment_AtMaxWorkersLeavesTheTokenUnspent(t *testing.T) {
	m := enrollModel(t)
	seedWorkers(m, MaxWorkers-1)
	e := mint(t, m, 1)
	seedWorkers(m, 1)

	_, _, err := redeem(m, e.Token)

	assert.ErrorIs(t, err, ErrTooManyWorkers)
	assert.Len(t, m.remote.workers, MaxWorkers)
	assert.True(t, m.EnrollmentPending(secretHash(t, e.Token)), "the token is not spent")

	require.NoError(t, m.revokeWorker("w-00000001"))
	_, _, err = redeem(m, e.Token)
	assert.NoError(t, err, "a free slot takes it")
}

func TestRedeemEnrollment_AFailedWriteChangesNothing(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)
	good := m.remote.path
	blockRemotePath(t, m)

	_, _, err := redeem(m, e.Token)

	assert.ErrorContains(t, err, "enrollment:")
	assert.Empty(t, m.remote.workers)
	assert.True(t, m.EnrollmentPending(secretHash(t, e.Token)), "the token is still good")

	m.remote.path = good
	_, _, err = redeem(m, e.Token)
	assert.NoError(t, err)
}

func TestRedeemEnrollment_RefusesWhileTheFileIsLeftAlone(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)
	m.remote.loadErr = "a value this build would never write"

	_, _, err := redeem(m, e.Token)

	assert.Regexp(t, "^remote.json is left alone: ", err.Error(), "refused before anything is spent, not by the failed save")
	assert.ErrorIs(t, err, ErrRemoteLeftAlone, "the web layer matches it by sentinel")
	assert.Empty(t, m.remote.workers)
}

func TestRedeemEnrollment_KeepsAtMost128BytesOfTheWorkersBuild(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)

	_, _, err := m.RedeemEnrollment(e.Token, strings.Repeat("b", 200), thisArch)

	require.NoError(t, err)
	assert.Len(t, m.remote.workers[0].build, 128)
}

func TestWorkerByCredential_FindsALiveWorkerOnly(t *testing.T) {
	m := enrollModel(t)
	worker, credential := joinWorker(t, m, 1)
	hash := secretHash(t, credential)

	got, ok, _ := m.WorkerByCredential(hash)
	assert.True(t, ok)
	assert.Equal(t, worker, got)
	_, ok, _ = m.WorkerByCredential(sha256.Sum256([]byte("not a credential")))
	assert.False(t, ok, "an unknown hash")

	seedWorkers(m, 1)
	m.remote.workers[1].credHash = [32]byte{}
	_, ok, _ = m.WorkerByCredential([32]byte{})
	assert.False(t, ok, "the zero hash is no credential, even for a record that holds it")

	m.remote.now = func() time.Time { return webT0.Add(WorkerMaxAge - time.Nanosecond) }
	_, ok, _ = m.WorkerByCredential(hash)
	assert.True(t, ok, "good until its expiry")
	m.remote.now = func() time.Time { return webT0.Add(WorkerMaxAge) }
	_, ok, _ = m.WorkerByCredential(hash)
	assert.False(t, ok, "and not at it")

	m.remote.now = func() time.Time { return webT0 }
	require.NoError(t, m.revokeWorker(worker))
	_, ok, _ = m.WorkerByCredential(hash)
	assert.False(t, ok, "a revoked credential stops at once")
}

func TestWorkerByCredential_AStoreLeftAloneIsNoRevocation(t *testing.T) {
	m := enrollModel(t)
	_, credential := joinWorker(t, m, 1)
	hash := secretHash(t, credential)
	m.remote.loadErr, m.remote.newer = "remote.json is from a newer loom: version 2", true

	worker, ok, err := m.WorkerByCredential(hash)

	assert.False(t, ok)
	assert.Empty(t, worker)
	assert.ErrorIs(t, err, ErrRemoteLeftAlone, "the store could not be read: the caller must not take that for a revoked credential")
}

func TestEnrollmentPending_SpendsNothing(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)
	hash := secretHash(t, e.Token)

	assert.True(t, m.EnrollmentPending(hash))
	assert.False(t, m.EnrollmentPending(secretHash(t, wrongToken(t))))
	assert.Len(t, m.remote.enrollments, 1, "asking spends nothing")

	m.remote.enrollments = append(m.remote.enrollments, &enrollment{id: "e-zero", expires: webT0.Add(time.Hour)})
	assert.False(t, m.EnrollmentPending([32]byte{}), "the zero hash is no token, even for a record that holds it")

	m.remote.now = func() time.Time { return webT0.Add(EnrollmentTTL - time.Nanosecond) }
	assert.True(t, m.EnrollmentPending(hash), "good until its expiry")
	m.remote.now = func() time.Time { return webT0.Add(EnrollmentTTL) }
	assert.False(t, m.EnrollmentPending(hash), "and not at it")
}

func TestRevokeWorker_DropsTheRecordAndSavesIt(t *testing.T) {
	m := enrollModel(t)
	a, credA := joinWorker(t, m, 1)
	b, credB := joinWorker(t, m, 2)

	require.NoError(t, m.revokeWorker(a))

	assert.Nil(t, m.remote.worker(a))
	assert.NotNil(t, m.remote.worker(b), "the other worker is untouched")
	_, ok, _ := m.WorkerByCredential(secretHash(t, credA))
	assert.False(t, ok)
	_, ok, _ = m.WorkerByCredential(secretHash(t, credB))
	assert.True(t, ok)
	data := string(remoteFileBytes(t, m))
	assert.NotContains(t, data, a)
	assert.Contains(t, data, b)
}

func TestRevokeWorker_AFailedWriteKeepsTheWorker(t *testing.T) {
	m := enrollModel(t)
	worker, credential := joinWorker(t, m, 1)
	blockRemotePath(t, m)

	err := m.revokeWorker(worker)

	require.Error(t, err)
	assert.NotNil(t, m.remote.worker(worker), "put back, so the caller can try again")
	_, ok, _ := m.WorkerByCredential(secretHash(t, credential))
	assert.True(t, ok)
}

func TestRevokeWorker_AnUnknownWorkerIsNothingToDo(t *testing.T) {
	m := enrollModel(t)

	assert.NoError(t, m.revokeWorker("w-deadbeef"))

	assert.NoFileExists(t, m.remote.path, "nothing changed, so nothing is written")
}

func TestLoopWebHost_EnrollmentCallsRunOnTheModel(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)
	l := StartForTest(m)
	t.Cleanup(l.Stop)
	hash := secretHash(t, e.Token)
	assert.True(t, l.EnrollmentPending(hash))

	worker, credential, err := l.RedeemEnrollment(e.Token, "v1.2.3", thisArch)

	require.NoError(t, err)
	assert.False(t, l.EnrollmentPending(hash))
	got, ok, _ := l.WorkerByCredential(secretHash(t, credential))
	assert.True(t, ok)
	assert.Equal(t, worker, got)
	_, _, err = l.RedeemEnrollment(e.Token, "v1.2.3", thisArch)
	assert.ErrorIs(t, err, ErrEnrollmentInvalid)
}

func TestLoopWebHost_AStoppedLoopEnrollsNobody(t *testing.T) {
	m := enrollModel(t)
	e := mint(t, m, 1)
	l := StartForTest(m)
	l.Stop()

	_, _, err := l.RedeemEnrollment(e.Token, "v1.2.3", thisArch)

	assert.ErrorIs(t, err, ErrUnavailable, "a nil error would read as a worker")
	assert.False(t, l.EnrollmentPending(secretHash(t, e.Token)))
	_, ok, _ := l.WorkerByCredential(secretHash(t, e.Token))
	assert.False(t, ok)
	assert.Len(t, m.remote.enrollments, 1, "the stopped loop ran nothing")
}
