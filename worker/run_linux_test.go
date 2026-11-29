package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
)

// What the fake daemon accepts.
const (
	goodToken  = "good-token"
	goodWorker = "w-test"
	goodCred   = "cred-test"
	peerWait   = 5 * time.Second
)

// swap sets *p to v until the test ends: the seams the worker's timings and
// system calls hang on.
func swap[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// peer is the daemon's end of one worker connection. A goroutine reads it, so
// the connection answers pings and closes whatever the test is doing, and the
// frames wait for the test.
type peer struct {
	t    *testing.T
	conn *websocket.Conn
	in   chan wire.Frame
	done chan struct{}
	err  error
}

func newPeer(t *testing.T, conn *websocket.Conn) *peer {
	p := &peer{t: t, conn: conn, in: make(chan wire.Frame, 256), done: make(chan struct{})}
	go p.read()
	return p
}

// read feeds p.in until the connection ends; p.err says why once p.done is
// closed.
func (p *peer) read() {
	defer close(p.done)
	for {
		_, data, err := p.conn.Read(context.Background())
		if err != nil {
			p.err = err
			return
		}
		f, err := wire.Decode(data)
		if err != nil {
			p.err = fmt.Errorf("the worker sent %q: %w", data, err)
			return
		}
		p.in <- f
	}
}

// recv is the worker's next frame.
func (p *peer) recv() wire.Frame {
	p.t.Helper()
	select {
	case f := <-p.in:
		return f
	default:
	}
	select {
	case f := <-p.in:
		return f
	case <-p.done:
		select {
		case f := <-p.in:
			return f
		default:
		}
		p.t.Fatalf("the worker's connection ended: %v", p.err)
	case <-time.After(peerWait):
		p.t.Fatalf("the worker sent no frame within %s", peerWait)
	}
	return wire.Frame{}
}

// expect is the worker's next frame, which must be of type typ.
func (p *peer) expect(typ string) wire.Frame {
	p.t.Helper()
	f := p.recv()
	require.Equal(p.t, typ, f.Type, "the frame was %+v", f)
	return f
}

// expectNone fails when the worker sends anything within d.
func (p *peer) expectNone(d time.Duration) {
	p.t.Helper()
	select {
	case f := <-p.in:
		p.t.Fatalf("an unexpected %q frame: %+v", f.Type, f)
	case <-time.After(d):
	}
}

// pending is what the worker sent that nobody has read.
func (p *peer) pending() []wire.Frame {
	var out []wire.Frame
	for {
		select {
		case f := <-p.in:
			out = append(out, f)
		default:
			return out
		}
	}
}

// send sends f to the worker.
func (p *peer) send(f wire.Frame) {
	p.t.Helper()
	b, err := wire.Encode(f)
	require.NoError(p.t, err)
	p.sendRaw(b)
}

// sendRaw sends b to the worker as one text message.
func (p *peer) sendRaw(b []byte) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), peerWait)
	defer cancel()
	require.NoError(p.t, p.conn.Write(ctx, websocket.MessageText, b))
}

// closed waits for the connection to end and says why.
func (p *peer) closed() error {
	p.t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(peerWait):
		p.t.Fatalf("the worker's connection stayed open for %s", peerWait)
	}
	return nil
}

// fakeDaemon is the daemon's side of the worker's protocol: the join and
// source routes, and a connect route that hands each WebSocket to the test.
type fakeDaemon struct {
	t     *testing.T
	srv   *httptest.Server
	conns chan *peer
	asked chan struct{}

	mu       sync.Mutex
	joins    []wire.JoinRequest
	connects []string
	sources  []string
	snap     remote.Snapshot
	hold     chan struct{}
	peers    []*peer
	revoked  bool
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{t: t, conns: make(chan *peer, 8), asked: make(chan struct{}, 8)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/worker/join", d.join)
	mux.HandleFunc("GET /api/v1/worker/connect", d.connect)
	mux.HandleFunc("GET /api/v1/worker/jobs/{job}/source", d.source)
	d.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		d.mu.Lock()
		peers := d.peers
		d.mu.Unlock()
		for _, p := range peers {
			_ = p.conn.CloseNow()
		}
		d.srv.Close()
	})
	return d
}

func (d *fakeDaemon) join(w http.ResponseWriter, r *http.Request) {
	var req wire.JoinRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	d.joins = append(d.joins, req)
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if req.Token != goodToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"the enrollment token is not valid"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(wire.JoinResponse{Worker: goodWorker, Credential: goodCred})
}

func (d *fakeDaemon) connect(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	d.mu.Lock()
	d.connects = append(d.connects, auth)
	revoked := d.revoked
	d.mu.Unlock()
	if revoked || auth != "Bearer "+goodCred {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(wire.MaxFrame)
	p := newPeer(d.t, conn)
	d.mu.Lock()
	d.peers = append(d.peers, p)
	d.mu.Unlock()
	d.conns <- p
}

func (d *fakeDaemon) source(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+goodCred {
		http.Error(w, `{"error":"this worker is not enrolled"}`, http.StatusUnauthorized)
		return
	}
	part := r.URL.Query().Get("part")
	d.mu.Lock()
	hold, snap := d.hold, d.snap
	d.sources = append(d.sources, r.PathValue("job")+"/"+r.URL.Query().Get("attempt")+"/"+part)
	d.mu.Unlock()
	select {
	case d.asked <- struct{}{}:
	default:
	}
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	path := ""
	switch part {
	case "bundle":
		path = snap.Bundle
	case "patch":
		path = snap.Patch
	}
	if path == "" {
		http.Error(w, `{"error":"no such source for this worker"}`, http.StatusNotFound)
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(b)
}

// accept is the next connection the worker makes.
func (d *fakeDaemon) accept() *peer {
	d.t.Helper()
	select {
	case p := <-d.conns:
		return p
	case <-time.After(peerWait):
		d.t.Fatalf("the worker did not connect within %s", peerWait)
	}
	return nil
}

func (d *fakeDaemon) setSnapshot(s remote.Snapshot) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.snap = s
}

// revoke makes the connect route answer 401 from now on, as for a credential
// the daemon no longer honours.
func (d *fakeDaemon) revoke() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.revoked = true
}

// holdSources makes the source route wait until the returned function is
// called, or its request ends.
func (d *fakeDaemon) holdSources() (release func()) {
	hold := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(hold) }) }
	d.mu.Lock()
	d.hold = hold
	d.mu.Unlock()
	d.t.Cleanup(release)
	return release
}

func (d *fakeDaemon) joinRequests() []wire.JoinRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]wire.JoinRequest(nil), d.joins...)
}

func (d *fakeDaemon) connectAuths() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.connects...)
}

// sourceRequests are the source requests that carried the bearer, as
// "<job>/<attempt>/<part>".
func (d *fakeDaemon) sourceRequests() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.sources...)
}

// newTestRunner is a runner for a fresh state directory and work directory,
// with the options mod may change.
func newTestRunner(t *testing.T, d *fakeDaemon, mod func(*Options)) (*runner, Options) {
	t.Helper()
	o := Options{
		Daemon:      d.srv.URL,
		Token:       goodToken,
		NoBootstrap: true,
		StateDir:    t.TempDir(),
		WorkDir:     filepath.Join(t.TempDir(), "work"),
		Build:       "test-build",
	}
	if mod != nil {
		mod(&o)
	}
	r, err := newRunner(context.Background(), o)
	require.NoError(t, err)
	t.Cleanup(r.release)
	return r, o
}

func TestStart_JoinsAndKeepsTheCredentialPrivately(t *testing.T) {
	d := newFakeDaemon(t)
	r, o := newTestRunner(t, d, nil)

	require.NoError(t, r.start(context.Background()))

	assert.Equal(t, goodWorker, r.cred.Worker)
	assert.Equal(t, goodCred, r.cred.Credential)
	assert.Equal(t, []wire.JoinRequest{{Token: goodToken, Build: "test-build", Arch: runtime.GOOS + "/" + runtime.GOARCH}}, d.joinRequests())
	path := credentialPathFor(o.StateDir, d.srv.URL)
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), goodCred)
	r.release()

	again, err := newRunner(context.Background(), Options{Daemon: o.Daemon, StateDir: o.StateDir, Build: "test-build"})
	require.NoError(t, err)
	t.Cleanup(again.release)
	require.NoError(t, again.start(context.Background()))
	assert.Equal(t, goodCred, again.cred.Credential, "a worker restarted with no token finds its credential")
	assert.Len(t, d.joinRequests(), 1, "and joins nothing again")
}

func TestStart_ACredentialOfAnotherDaemonIsKeptAndNotUsed(t *testing.T) {
	d := newFakeDaemon(t)
	dir := t.TempDir()
	elsewhere := "https://elsewhere.example"
	other := credentialPathFor(dir, elsewhere)
	require.NoError(t, saveCredential(other, storedCredential{Daemon: elsewhere, Worker: "w-old", Credential: "old"}))
	r, err := newRunner(context.Background(), Options{Daemon: d.srv.URL, StateDir: dir, Build: "b"})
	require.NoError(t, err)
	t.Cleanup(r.release)

	err = r.start(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--join", "without a token there is nothing to join with")
	assert.Empty(t, d.joinRequests())
	r.release()

	r, err = newRunner(context.Background(), Options{Daemon: d.srv.URL, Token: goodToken, StateDir: dir, Build: "b"})
	require.NoError(t, err)
	t.Cleanup(r.release)
	require.NoError(t, r.start(context.Background()))
	assert.Equal(t, goodCred, r.cred.Credential, "with one it joins this daemon")
	stored, ok, err := loadCredential(credentialPathFor(dir, r.base.String()), r.base.String())
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, goodWorker, stored.Worker, "into a file of its own")
	kept, ok, err := loadCredential(other, elsewhere)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "old", kept.Credential, "and the other daemon's credential is as it was")
	r.release()

	planted := credentialPathFor(dir, d.srv.URL)
	require.NoError(t, saveCredential(planted, storedCredential{Daemon: elsewhere, Worker: "w-old", Credential: "old"}))
	r, err = newRunner(context.Background(), Options{Daemon: d.srv.URL, Token: goodToken, StateDir: dir, Build: "b"})
	require.NoError(t, err)
	t.Cleanup(r.release)

	err = r.start(context.Background())

	require.Error(t, err, "a file under this daemon's name that is another daemon's is refused, not replaced")
	assert.Contains(t, err.Error(), "remove it")
	assert.Len(t, d.joinRequests(), 1)
}

func TestStart_ARefusedJoinIsReportedAndStoresNothing(t *testing.T) {
	d := newFakeDaemon(t)
	r, o := newTestRunner(t, d, func(o *Options) { o.Token = "wrong" })

	err := r.start(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.Contains(t, err.Error(), "the enrollment token is not valid")
	assert.NoFileExists(t, credentialPathFor(o.StateDir, d.srv.URL))
}

func TestStart_AnUnreadableCredentialIsKeptAndRefused(t *testing.T) {
	d := newFakeDaemon(t)
	r, o := newTestRunner(t, d, nil)
	path := credentialPathFor(o.StateDir, d.srv.URL)
	require.NoError(t, os.WriteFile(path, []byte("not json"), 0o600))

	err := r.start(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "remove it")
	raw, rerr := os.ReadFile(path)
	require.NoError(t, rerr)
	assert.Equal(t, "not json", string(raw), "the file is left as it was, not overwritten by a join")
	assert.Empty(t, d.joinRequests())
}

func TestStart_ClearsTheSpoolsAnEarlierWorkerLeft(t *testing.T) {
	d := newFakeDaemon(t)
	r, o := newTestRunner(t, d, nil)
	stale := filepath.Join(o.StateDir, spoolsDir, "12-3")
	require.NoError(t, os.MkdirAll(stale, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "output.log"), []byte("old"), 0o600))
	keep := filepath.Join(o.StateDir, spoolsDir, "keep.txt")
	require.NoError(t, os.WriteFile(keep, []byte("x"), 0o600))

	require.NoError(t, r.start(context.Background()))

	assert.NoDirExists(t, stale, "a restarted worker holds no job, so an old spool is nobody's")
	assert.FileExists(t, keep, "only job directories go")
}

func TestStart_ASecondWorkerOnTheSameStateDirIsRefusedAndClearsNothing(t *testing.T) {
	d := newFakeDaemon(t)
	first, o := newTestRunner(t, d, nil)
	require.NoError(t, first.start(context.Background()))
	live := filepath.Join(o.StateDir, spoolsDir, "12-3")
	require.NoError(t, os.MkdirAll(live, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(live, "output.log"), []byte("unacknowledged"), 0o600))
	second, err := newRunner(context.Background(), o)
	require.NoError(t, err)
	t.Cleanup(second.release)

	err = second.start(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "another loom worker")
	assert.FileExists(t, filepath.Join(live, "output.log"), "the live worker's spool is not cleared")

	first.release()

	require.NoError(t, second.start(context.Background()), "the lock goes with the worker that held it")
	assert.NoDirExists(t, live, "and a worker that holds it again clears what nobody holds")
}

func TestFetcher_DownloadsAPartWithTheBearerAndReportsARefusal(t *testing.T) {
	d := newFakeDaemon(t)
	src := filepath.Join(t.TempDir(), "changes.patch")
	require.NoError(t, os.WriteFile(src, []byte("diff --git\n"), 0o600))
	d.setSnapshot(remote.Snapshot{Patch: src})
	r, _ := newTestRunner(t, d, nil)
	require.NoError(t, r.start(context.Background()))
	fetch := r.fetcher(context.Background(), wire.Offer{Job: 12, Attempt: 3})
	dst := filepath.Join(t.TempDir(), "got.patch")

	require.NoError(t, fetch("patch", dst))

	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "diff --git\n", string(got))
	assert.Equal(t, []string{"12/3/patch"}, d.sourceRequests(), "the job and the attempt are in the request")

	err = fetch("bundle", filepath.Join(t.TempDir(), "x"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
	assert.Contains(t, err.Error(), "no such source for this worker")

	r.cred.Credential = "wrong"
	err = r.fetcher(context.Background(), wire.Offer{Job: 12, Attempt: 3})("patch", filepath.Join(t.TempDir(), "y"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401", "a download without the worker's credential is refused")
}

func TestFetcher_CreatesEachPartAnewAndNeverThroughAnExistingPath(t *testing.T) {
	d := newFakeDaemon(t)
	src := filepath.Join(t.TempDir(), "changes.patch")
	require.NoError(t, os.WriteFile(src, []byte("diff --git\n"), 0o600))
	d.setSnapshot(remote.Snapshot{Patch: src})
	r, _ := newTestRunner(t, d, nil)
	require.NoError(t, r.start(context.Background()))
	fetch := r.fetcher(context.Background(), wire.Offer{Job: 12, Attempt: 3})
	dir := t.TempDir()

	fresh := filepath.Join(dir, "fresh.patch")
	require.NoError(t, fetch("patch", fresh))
	fi, err := os.Stat(fresh)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "a part is private to the worker's own user")

	existing := filepath.Join(dir, "existing.patch")
	require.NoError(t, os.WriteFile(existing, []byte("planted"), 0o600))
	require.Error(t, fetch("patch", existing), "a part that is already there is refused, not overwritten")
	got, err := os.ReadFile(existing)
	require.NoError(t, err)
	assert.Equal(t, "planted", string(got))

	victim := filepath.Join(dir, "victim")
	require.NoError(t, os.WriteFile(victim, []byte("precious"), 0o600))
	link := filepath.Join(dir, "link.patch")
	require.NoError(t, os.Symlink(victim, link))
	require.Error(t, fetch("patch", link), "a link at a part's path is refused")
	got, err = os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "precious", string(got), "and what it points at is untouched")
	dangling := filepath.Join(dir, "dangling.patch")
	never := filepath.Join(dir, "never-made")
	require.NoError(t, os.Symlink(never, dangling))
	require.Error(t, fetch("patch", dangling))
	assert.NoFileExists(t, never, "a link to nothing is not followed into creating its target")
}

func TestHello_SaysWhatTheWorkerIsWhatItHoldsAndWhatItStillRuns(t *testing.T) {
	swap(t, &diskFree, func(string) (int64, error) { return 123456, nil })
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	checkout := filepath.Join(f.workDir, "repo-1234abcd")
	require.NoError(t, remote.ApplySnapshot(context.Background(), checkout, f.snap, nil))
	require.NoError(t, os.MkdirAll(filepath.Join(f.workDir, "not-a-repo"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(f.workDir, ".source"), 0o755))
	require.NoError(t, remote.ApplySnapshot(context.Background(), filepath.Join(f.workDir, ".hidden-1234abcd"), f.snap, nil))
	d := newFakeDaemon(t)
	r, _ := newTestRunner(t, d, func(o *Options) { o.WorkDir = f.workDir })
	r.user, r.haveUser = f.user, true

	h := r.hello(context.Background())

	assert.Equal(t, "test-build", h.Build)
	assert.Equal(t, runtime.GOOS+"/"+runtime.GOARCH, h.Arch)
	assert.Equal(t, runtime.NumCPU(), h.CPUs)
	assert.Positive(t, h.MemBytes)
	assert.Equal(t, int64(123456), h.DiskFreeBytes)
	assert.ElementsMatch(t, []wire.RepoHead{
		{Repo: ".hidden-1234abcd", Commit: f.snap.Commit},
		{Repo: "repo-1234abcd", Commit: f.snap.Commit},
	}, h.Heads, "each checkout and its commit, a hidden name too, not the other directories")
	assert.Nil(t, h.Held)

	ref := wire.JobRef{Job: 12, Attempt: 3}
	ended := launchIn(t, f.user, t.TempDir(), helperOffer(t, "echo", "hi"))
	waitDone(t, ended)
	r.held = &heldJob{ref: ref, run: ended}
	held := r.hello(context.Background()).Held
	require.NotNil(t, held)
	assert.Equal(t, int64(12), held.Job)
	assert.Equal(t, 3, held.Attempt)
	assert.Equal(t, ended.Size(), held.Offset, "the bytes spooled")
	require.NotNil(t, held.Done, "a job that has ended says how")
	assert.Equal(t, 0, held.Done.Code)

	running := launchIn(t, f.user, t.TempDir(), helperOffer(t, "sleep", ""))
	t.Cleanup(running.kill)
	r.held = &heldJob{ref: ref, run: running}
	held = r.hello(context.Background()).Held
	require.NotNil(t, held)
	assert.Nil(t, held.Done, "a job still running has no exit")

	r.held = &heldJob{ref: ref}
	held = r.hello(context.Background()).Held
	require.NotNil(t, held)
	assert.Equal(t, int64(0), held.Offset, "a job still preparing has no output")
	assert.Nil(t, held.Done)
}

func TestHeads_AreReadAsTheJobUserWithinALimitAndNotAtAllWithoutOne(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.snapshot("")
	checkout := filepath.Join(f.workDir, "repo-1234abcd")
	require.NoError(t, remote.ApplySnapshot(context.Background(), checkout, f.snap, nil))
	d := newFakeDaemon(t)
	r, _ := newTestRunner(t, d, func(o *Options) { o.WorkDir, o.NoBootstrap = f.workDir, false })

	swap(t, &lookupUser, func() (jobUser, bool) { return jobUser{}, false })
	assert.Empty(t, r.heads(context.Background()), "with no job user known, root's git reads none of the job user's checkouts")

	swap(t, &lookupUser, func() (jobUser, bool) { return f.user, true })
	assert.Equal(t, []wire.RepoHead{{Repo: "repo-1234abcd", Commit: f.snap.Commit}}, r.heads(context.Background()), "with one, the commit is read as that user")

	swap(t, &headsLimit, time.Nanosecond)
	assert.Empty(t, r.heads(context.Background()), "a scan that runs out of time is left out of the hello, not waited for")
}

func TestHeadsLimit_IsWellUnderTheDaemonsWaitForTheHello(t *testing.T) {
	assert.LessOrEqual(t, headsLimit, 5*time.Second, "the daemon closes a connection whose hello has not come in 10 seconds")
}

func TestRemoveSpool_RemovesTheFilesAndTheDirectoryOnly(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "12-3")
	other := filepath.Join(root, "13-1")
	for _, d := range []string{dir, other} {
		require.NoError(t, os.MkdirAll(d, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(d, "output.log"), []byte("x"), 0o600))
	}

	removeSpool(dir)

	assert.NoDirExists(t, dir)
	assert.FileExists(t, filepath.Join(other, "output.log"), "another job's spool stays")

	nested := filepath.Join(other, "nested")
	require.NoError(t, os.MkdirAll(nested, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(nested, "inner"), []byte("y"), 0o600))
	removeSpool(other)
	assert.FileExists(t, filepath.Join(nested, "inner"), "a tree the worker did not make is never removed")
	assert.NotPanics(t, func() { removeSpool(filepath.Join(root, "absent")) })
}

// plentyOfDisk is the free space the tests give a worker unless they test the
// disk.
const plentyOfDisk int64 = 1 << 40

// fastTimings shrinks the worker's timings for a test (escalateAfter too, so a
// stopped job's exit is held for 200 ms, well inside peerWait, not for its 10 s),
// gives it a job user and a roomy disk. A test may swap any of them again afterwards.
func fastTimings(t *testing.T) {
	t.Helper()
	u := testUser(t)
	swap(t, &pollEvery, 10*time.Millisecond)
	swap(t, &welcomeUnit, 10*time.Millisecond)
	swap(t, &resumeWait, 500*time.Millisecond)
	swap(t, &killWait, 5*time.Second)
	swap(t, &backoffStart, 10*time.Millisecond)
	swap(t, &backoffMax, 40*time.Millisecond)
	swap(t, &graceLimit, 10*time.Second)
	swap(t, &diskEvery, time.Duration(0))
	swap(t, &escalateAfter, 200*time.Millisecond)
	swap(t, &diskFree, func(string) (int64, error) { return plentyOfDisk, nil })
	swap(t, &resolve, func(context.Context, Options, func(string)) (jobUser, error) { return u, nil })
}

// testOptions are the options of a worker that joins d.
func testOptions(t *testing.T, d *fakeDaemon) Options {
	t.Helper()
	return Options{
		Daemon:      d.srv.URL,
		Token:       goodToken,
		NoBootstrap: true,
		StateDir:    t.TempDir(),
		WorkDir:     filepath.Join(t.TempDir(), "work"),
		Build:       "test-build",
	}
}

// runHandle is a Run in the background.
type runHandle struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// startRun runs Run in the background and stops it when the test ends.
func startRun(t *testing.T, o Options) *runHandle {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := &runHandle{cancel: cancel, done: make(chan struct{})}
	go func() {
		h.err = Run(ctx, o)
		close(h.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(30 * time.Second):
			t.Error("Run did not return after its context was cancelled")
		}
	})
	return h
}

// wait is what Run returned.
func (h *runHandle) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-h.done:
		return h.err
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return within 15s")
	}
	return nil
}

// bringUp starts a worker against d, reads its hello and its two states, and
// sends it a welcome with no limits.
func bringUp(t *testing.T, d *fakeDaemon, o Options) (*runHandle, *peer) {
	t.Helper()
	h := startRun(t, o)
	p := d.accept()
	p.expect(wire.TypeHello)
	assert.Equal(t, wire.StateBootstrapping, p.expect(wire.TypeState).State.State)
	assert.Equal(t, wire.StateIdle, p.expect(wire.TypeState).State.State)
	p.send(welcomeFrame(wire.Welcome{Worker: goodWorker}))
	return h, p
}

func welcomeFrame(w wire.Welcome) wire.Frame {
	return wire.Frame{Type: wire.TypeWelcome, Welcome: &w}
}

func drainFrame(reason string) wire.Frame {
	return wire.Frame{Type: wire.TypeDrain, Drain: &wire.Reason{Reason: reason}}
}

func TestRun_SaysHelloThenBootstrappingThenIdle(t *testing.T) {
	fastTimings(t)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	u := testUser(t)
	swap(t, &resolve, func(context.Context, Options, func(string)) (jobUser, error) {
		<-release
		return u, nil
	})
	d := newFakeDaemon(t)
	startRun(t, testOptions(t, d))
	p := d.accept()

	hello := p.expect(wire.TypeHello).Hello

	assert.Equal(t, "test-build", hello.Build)
	assert.Equal(t, runtime.GOOS+"/"+runtime.GOARCH, hello.Arch)
	assert.Equal(t, runtime.NumCPU(), hello.CPUs)
	assert.Positive(t, hello.MemBytes)
	assert.Equal(t, plentyOfDisk, hello.DiskFreeBytes)
	assert.Empty(t, hello.Heads)
	assert.Nil(t, hello.Held)
	assert.Equal(t, wire.StateBootstrapping, p.expect(wire.TypeState).State.State)
	p.expectNone(100 * time.Millisecond)
	unblock()
	assert.Equal(t, wire.StateIdle, p.expect(wire.TypeState).State.State, "idle once the job user is known")
	assert.Equal(t, []string{"Bearer " + goodCred}, d.connectAuths(), "the credential is the bearer")
	assert.Len(t, d.joinRequests(), 1)
}

func TestRun_ProgressOfTheBootstrapIsSentAsTheBootstrappingState(t *testing.T) {
	fastTimings(t)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	u := testUser(t)
	swap(t, &resolve, func(_ context.Context, _ Options, progress func(string)) (jobUser, error) {
		progress("installing nix")
		<-release
		return u, nil
	})
	d := newFakeDaemon(t)
	startRun(t, testOptions(t, d))
	p := d.accept()
	p.expect(wire.TypeHello)
	assert.Equal(t, wire.State{State: wire.StateBootstrapping}, *p.expect(wire.TypeState).State)

	step := p.expect(wire.TypeState).State

	assert.Equal(t, wire.State{State: wire.StateBootstrapping, Reason: "installing nix"}, *step)
	unblock()
	assert.Equal(t, wire.StateIdle, p.expect(wire.TypeState).State.State)
}

func TestRun_AUserItCannotGetEndsItAndTheDaemonHearsWhy(t *testing.T) {
	fastTimings(t)
	swap(t, &resolve, func(context.Context, Options, func(string)) (jobUser, error) {
		return jobUser{}, errors.New("bootstrap failed: no network")
	})
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	h := startRun(t, o)
	p := d.accept()
	p.expect(wire.TypeHello)
	p.expect(wire.TypeState)

	left := p.expect(wire.TypeLeaving).Leaving

	assert.Equal(t, "bootstrap failed: no network", left.Reason)
	assert.EqualError(t, h.wait(t), "bootstrap failed: no network")
	assert.NoFileExists(t, credentialPathFor(o.StateDir, d.srv.URL), "a worker that leaves forgets its credential")
}

func TestRun_ACancelledContextSendsNothingAndKeepsTheCredential(t *testing.T) {
	fastTimings(t)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	h, p := bringUp(t, d, o)

	h.cancel()

	assert.ErrorIs(t, h.wait(t), context.Canceled)
	require.Error(t, p.closed(), "the connection was closed")
	assert.Empty(t, p.pending(), "and nothing was said: the daemon sees a lost worker")
	assert.FileExists(t, credentialPathFor(o.StateDir, d.srv.URL))
}

func TestRun_ACancelledContextWinsOverAnErrorThatLandsWithIt(t *testing.T) {
	fastTimings(t)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, err := newRunner(ctx, o)
	require.NoError(t, err)
	t.Cleanup(r.release)
	require.NoError(t, r.start(ctx))
	conn, err := r.dial(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.CloseNow() })
	p := d.accept()
	s := &session{r: r, conn: conn, ctx: ctx}
	cancel()

	err = s.userReady(userResult{err: errors.New("bootstrap failed: no network")})

	assert.ErrorIs(t, err, context.Canceled, "the cancelled context is what ends Run, not the error that landed with it")
	var st *stopRun
	assert.False(t, errors.As(err, &st))
	p.expectNone(100 * time.Millisecond)
	assert.FileExists(t, credentialPathFor(o.StateDir, d.srv.URL), "nothing was said, so the daemon sees a lost worker and the credential stays")
}

func TestRun_ACredentialTheDaemonRefusesEndsItAndIsForgotten(t *testing.T) {
	fastTimings(t)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	path := credentialPathFor(o.StateDir, d.srv.URL)
	require.NoError(t, saveCredential(path, storedCredential{Daemon: d.srv.URL, Worker: goodWorker, Credential: "stale"}))
	h := startRun(t, o)

	err := h.wait(t)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer accepts")
	assert.NoFileExists(t, path, "a credential the daemon refuses is no use again")
	assert.Empty(t, d.joinRequests(), "and the token of this run is not tried in its place")
}

func TestRun_ARevokedConnectionEndsItAndIsForgotten(t *testing.T) {
	fastTimings(t)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	h, p := bringUp(t, d, o)

	_ = p.conn.Close(4104, "the worker's credential was revoked")

	err := h.wait(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer accepts")
	assert.NoFileExists(t, credentialPathFor(o.StateDir, d.srv.URL))
}

func TestRun_AReplacedWorkerLeavesTheCredentialToItsReplacement(t *testing.T) {
	fastTimings(t)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	h, p := bringUp(t, d, o)

	_ = p.conn.Close(4102, "replaced by a newer connection")

	err := h.wait(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "another worker process")
	assert.FileExists(t, credentialPathFor(o.StateDir, d.srv.URL), "the process that replaced it uses the same one")
}

func TestRun_AFrameItDoesNotKnowDoesNotEndTheConnection(t *testing.T) {
	fastTimings(t)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	h, p := bringUp(t, d, o)

	p.sendRaw([]byte(`{"type":"hologram","hologram":{}}`))
	p.send(drainFrame("the daemon was upgraded"))

	left := p.expect(wire.TypeLeaving).Leaving
	assert.Equal(t, "the daemon was upgraded", left.Reason, "an idle worker told to drain leaves at once, with the daemon's reason")
	assert.NoError(t, h.wait(t))
	assert.NoFileExists(t, credentialPathFor(o.StateDir, d.srv.URL))
}

func offerFrame(o wire.Offer) wire.Frame {
	return wire.Frame{Type: wire.TypeOffer, Offer: &o}
}

func ackFrame(job int64, attempt int, offset int64, exit bool) wire.Frame {
	return wire.Frame{Type: wire.TypeAck, Ack: &wire.Ack{Job: job, Attempt: attempt, Offset: offset, Exit: exit}}
}

func cancelFrame(job int64, attempt int) wire.Frame {
	return wire.Frame{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: job, Attempt: attempt}}
}

// rig is a worker running against the fake daemon, with a real repo to ship
// and the daemon's snapshot of it.
type rig struct {
	t *testing.T
	f *jobFixture
	d *fakeDaemon
	o Options
	h *runHandle
	p *peer
}

// newRig brings a worker up against a repo holding files. before runs after
// the fast timings and before the worker starts.
func newRig(t *testing.T, files map[string]string, before ...func()) *rig {
	t.Helper()
	fastTimings(t)
	f := newFixture(t, files)
	f.snapshot("")
	swap(t, &resolve, func(context.Context, Options, func(string)) (jobUser, error) { return f.user, nil })
	for _, b := range before {
		b()
	}
	d := newFakeDaemon(t)
	d.setSnapshot(f.snap)
	o := testOptions(t, d)
	o.WorkDir = f.workDir
	h, p := bringUp(t, d, o)
	return &rig{t: t, f: f, d: d, o: o, h: h, p: p}
}

// offer is an offer of job 12, attempt 3, for a helper job in the repo.
func (g *rig) offer(mode, arg string) wire.Offer { return g.f.offer(mode, arg, "") }

func (g *rig) spoolDir(job int64, attempt int) string {
	return filepath.Join(g.o.StateDir, spoolsDir, fmt.Sprintf("%d-%d", job, attempt))
}

// expectStarted reads the accepted and started frames of job 12, attempt 3.
func (g *rig) expectStarted() {
	g.t.Helper()
	ref := wire.JobRef{Job: 12, Attempt: 3}
	assert.Equal(g.t, ref, *g.p.expect(wire.TypeAccepted).Accepted)
	assert.Equal(g.t, ref, *g.p.expect(wire.TypeStarted).Started)
}

// startPidJob offers job 12, attempt 3 as the helper that prints its pid and
// sleeps, waits for it to run, and returns the pid.
func (g *rig) startPidJob() int {
	g.t.Helper()
	g.p.send(offerFrame(g.offer("pid", "")))
	g.expectStarted()
	chunk := g.p.expect(wire.TypeChunk).Chunk
	pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(string(chunk.Data), "pid=")))
	require.NoError(g.t, err, string(chunk.Data))
	require.False(g.t, processGone(pid), "the job is running")
	return pid
}

func TestOffer_RunsAndReportsItsOutputThenItsExit(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})

	g.p.send(offerFrame(g.offer("emit", "built ok\n")))

	g.expectStarted()
	chunk := g.p.expect(wire.TypeChunk).Chunk
	assert.Equal(t, wire.Chunk{Job: 12, Attempt: 3, Offset: 0, Data: []byte("built ok\n")}, *chunk)
	g.p.expectNone(150 * time.Millisecond)
	g.p.send(ackFrame(12, 3, 9, false))
	exit := g.p.expect(wire.TypeExit).Exit
	assert.Equal(t, int64(12), exit.Job)
	assert.Equal(t, 3, exit.Attempt)
	assert.Equal(t, 0, exit.Code)
	assert.Equal(t, []string{"12/3/bundle", "12/3/patch"}, g.d.sourceRequests(), "the snapshot came from the daemon, with the worker's credential")
	assert.DirExists(t, g.spoolDir(12, 3), "the spool stays until the exit is acknowledged")

	g.p.send(ackFrame(12, 3, 9, true))

	assert.Equal(t, wire.StateIdle, g.p.expect(wire.TypeState).State.State, "idle again once the job is settled")
	assert.NoDirExists(t, g.spoolDir(12, 3))
}

func TestOffer_TheExitCarriesTheJobsCodeAndNeedsNoAckWhenThereIsNoOutput(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})

	g.p.send(offerFrame(g.offer("exit", "3")))

	g.expectStarted()
	exit := g.p.expect(wire.TypeExit).Exit
	assert.Equal(t, 3, exit.Code)
}

func TestOffer_ARefusedOfferIsReportedAndTheWorkerGoesOnIdle(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	bad := g.offer("echo", "x")
	bad.Argv = nil

	g.p.send(offerFrame(bad))

	assert.Equal(t, wire.JobRef{Job: 12, Attempt: 3}, *g.p.expect(wire.TypeAccepted).Accepted)
	refused := g.p.expect(wire.TypeRefused).Refused
	assert.Equal(t, int64(12), refused.Job)
	assert.Equal(t, 3, refused.Attempt)
	assert.Contains(t, refused.Reason, "no command")
	assert.Equal(t, wire.StateIdle, g.p.expect(wire.TypeState).State.State)
	assert.Empty(t, g.d.sourceRequests(), "nothing was downloaded for an offer that can't run")

	next := g.offer("exit", "0")
	next.Attempt = 4
	g.p.send(offerFrame(next))

	assert.Equal(t, wire.JobRef{Job: 12, Attempt: 4}, *g.p.expect(wire.TypeAccepted).Accepted, "the refused job's slot is free")
	g.p.expect(wire.TypeStarted)
	assert.Equal(t, 4, g.p.expect(wire.TypeExit).Exit.Attempt)
}

func TestOffer_AWorkerRunningAJobRefusesAnotherAndAnswersTheSameOfferAgain(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()

	other := g.offer("sleep", "")
	other.Job, other.Attempt = 13, 1
	g.p.send(offerFrame(other))

	refused := g.p.expect(wire.TypeRefused).Refused
	assert.Equal(t, int64(13), refused.Job)
	assert.Contains(t, refused.Reason, "still holds job 12")
	g.p.expectNone(100 * time.Millisecond)

	g.p.send(offerFrame(g.offer("sleep", "")))

	g.expectStarted()
	assert.Len(t, g.d.sourceRequests(), 2, "the same offer again is not a second job: one download of each part")

	g.p.send(cancelFrame(12, 3))
	assert.Equal(t, "SIGTERM", g.p.expect(wire.TypeExit).Exit.Signal)
}

func TestOffer_ADrainingWorkerRefusesANewJobWithTheDrainReasonAndAnswersTheHeldOfferAgain(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()
	g.p.send(drainFrame("the daemon was upgraded"))

	other := g.offer("sleep", "")
	other.Job, other.Attempt = 13, 1
	g.p.send(offerFrame(other))

	refused := g.p.expect(wire.TypeRefused).Refused
	assert.Equal(t, int64(13), refused.Job)
	assert.Equal(t, "the daemon was upgraded", refused.Reason, "a draining worker takes no new job, and says why")

	g.p.send(offerFrame(g.offer("sleep", "")))

	g.expectStarted()
	assert.Len(t, g.d.sourceRequests(), 2, "a repeat of the held offer is answered, and starts nothing")
	g.p.send(cancelFrame(12, 3))
	g.p.expect(wire.TypeExit)
	g.p.send(ackFrame(12, 3, 0, true))
	assert.Equal(t, "the daemon was upgraded", g.p.expect(wire.TypeLeaving).Leaving.Reason)
}

func TestOffer_ADrainingWorkerThatHoldsNothingRefusesAndLeaves(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("exit", "0")))
	g.expectStarted()
	g.p.expect(wire.TypeExit)
	g.p.send(drainFrame("the daemon was upgraded"))
	g.p.expectNone(100 * time.Millisecond)

	next := g.offer("exit", "0")
	next.Job, next.Attempt = 13, 1
	g.p.send(offerFrame(next))

	assert.Equal(t, "the daemon was upgraded", g.p.expect(wire.TypeRefused).Refused.Reason)
	assert.Equal(t, "the daemon was upgraded", g.p.expect(wire.TypeLeaving).Leaving.Reason)
	assert.Empty(t, g.d.sourceRequests()[2:], "the refused job was not downloaded")
}

func TestOffer_AFinishedJobIsDroppedWithItsSpoolForAnOfferOfAnotherJob(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("exit", "0")))
	g.expectStarted()
	assert.Equal(t, int64(12), g.p.expect(wire.TypeExit).Exit.Job)
	require.DirExists(t, g.spoolDir(12, 3), "the exit is not acknowledged yet, so the worker still holds the job")

	next := g.offer("exit", "0")
	next.Job, next.Attempt = 13, 1
	g.p.send(offerFrame(next))

	ref := wire.JobRef{Job: 13, Attempt: 1}
	assert.Equal(t, ref, *g.p.expect(wire.TypeAccepted).Accepted, "the daemon has settled the finished job, so the offer is taken")
	assert.Equal(t, ref, *g.p.expect(wire.TypeStarted).Started)
	assert.Equal(t, int64(13), g.p.expect(wire.TypeExit).Exit.Job)
	assert.NoDirExists(t, g.spoolDir(12, 3), "and the finished job's spool is gone")

	g.p.send(ackFrame(12, 3, 0, true))
	g.p.expectNone(100 * time.Millisecond)
	assert.DirExists(t, g.spoolDir(13, 1), "a late ack for the dropped job does not touch the new one")
}

func TestOffer_ARefusalWhileBootstrappingSaysSoAndKeepsBootstrapping(t *testing.T) {
	fastTimings(t)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	u := testUser(t)
	swap(t, &resolve, func(context.Context, Options, func(string)) (jobUser, error) {
		<-release
		return u, nil
	})
	d := newFakeDaemon(t)
	startRun(t, testOptions(t, d))
	p := d.accept()
	p.expect(wire.TypeHello)
	p.expect(wire.TypeState)

	p.send(offerFrame(helperOffer(t, "echo", "x")))

	refused := p.expect(wire.TypeRefused).Refused
	assert.Contains(t, refused.Reason, "bootstrapping")
	assert.Equal(t, wire.StateBootstrapping, p.expect(wire.TypeState).State.State)
	unblock()
	assert.Equal(t, wire.StateIdle, p.expect(wire.TypeState).State.State)
}

func TestCancel_StopsARunningJobAndItsExitIsReported(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()

	g.p.send(cancelFrame(12, 3))

	exit := g.p.expect(wire.TypeExit).Exit
	assert.Equal(t, "SIGTERM", exit.Signal)
	assert.Equal(t, int64(12), exit.Job)
	g.p.send(ackFrame(12, 3, 0, true))
	assert.Equal(t, wire.StateIdle, g.p.expect(wire.TypeState).State.State)
}

func TestCancel_ForAnotherAttemptChangesNothing(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()

	g.p.send(cancelFrame(12, 2))
	g.p.expectNone(150 * time.Millisecond)

	g.p.send(cancelFrame(12, 3))
	assert.Equal(t, "SIGTERM", g.p.expect(wire.TypeExit).Exit.Signal)
}

func TestCancel_ADoneJobIsDroppedWithItsSpool(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("exit", "0")))
	g.expectStarted()
	g.p.expect(wire.TypeExit)
	require.DirExists(t, g.spoolDir(12, 3))

	g.p.send(cancelFrame(12, 3))

	assert.Equal(t, wire.StateIdle, g.p.expect(wire.TypeState).State.State)
	assert.NoDirExists(t, g.spoolDir(12, 3))
}

func TestCancel_WhilePreparingEndsQuietlyWithoutARefusal(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.d.holdSources()
	g.p.send(offerFrame(g.offer("sleep", "")))
	assert.Equal(t, wire.JobRef{Job: 12, Attempt: 3}, *g.p.expect(wire.TypeAccepted).Accepted)
	select {
	case <-g.d.asked:
	case <-time.After(peerWait):
		t.Fatal("the worker never asked for the snapshot")
	}

	g.p.send(cancelFrame(12, 3))

	assert.Equal(t, wire.StateIdle, g.p.expect(wire.TypeState).State.State, "no refusal: the daemon cancelled it")
	assert.NoDirExists(t, g.spoolDir(12, 3))
}

func TestRun_ACancelledContextKillsARunningJobAndSendsNothing(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	pid := g.startPidJob()

	g.h.cancel()

	assert.ErrorIs(t, g.h.wait(t), context.Canceled)
	assert.True(t, processGone(pid), "the job's group was killed before Run returned")
	require.Error(t, g.p.closed())
	assert.Empty(t, g.p.pending(), "and nothing was said: no exit, no leaving")
}

func TestRun_ACancelledContextEndsAJobStillPreparingAndSendsNothing(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.d.holdSources()
	g.p.send(offerFrame(g.offer("pid", "")))
	assert.Equal(t, wire.JobRef{Job: 12, Attempt: 3}, *g.p.expect(wire.TypeAccepted).Accepted)
	select {
	case <-g.d.asked:
	case <-time.After(peerWait):
		t.Fatal("the worker never asked for the snapshot")
	}
	cancelled := time.Now()

	g.h.cancel()

	assert.ErrorIs(t, g.h.wait(t), context.Canceled)
	assert.Less(t, time.Since(cancelled), 2*time.Second, "Run did not wait out killWait for the held download")
	require.Error(t, g.p.closed())
	assert.Empty(t, g.p.pending(), "no refusal and no started: the daemon sees a lost worker")
	assert.NoDirExists(t, g.spoolDir(12, 3), "and no job was made of the offer")
}

func TestAck_ForAnotherAttemptOrJobChangesNothing(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("emit", "built ok\n")))
	g.expectStarted()
	g.p.expect(wire.TypeChunk)

	g.p.send(ackFrame(12, 99, 9, false))
	g.p.send(ackFrame(13, 3, 9, false))
	g.p.expectNone(150 * time.Millisecond)

	g.p.send(ackFrame(12, 3, 9, false))
	g.p.expect(wire.TypeExit)
}

func TestPump_AChunkIsAtMostMaxChunkAndTheOutputIsContiguous(t *testing.T) {
	const total = 300000
	g := newRig(t, map[string]string{"a.txt": "one\n"}, func() { swap(t, &pollEvery, time.Hour) })
	g.p.send(offerFrame(g.offer("bytes", fmt.Sprint(total))))
	g.expectStarted()

	first := g.p.expect(wire.TypeChunk).Chunk
	assert.Equal(t, int64(0), first.Offset)
	assert.Len(t, first.Data, wire.MaxChunk, "all the output was there, so the chunk is as big as one may be")
	got := int64(len(first.Data))
	g.p.send(ackFrame(12, 3, got, false))
	second := g.p.expect(wire.TypeChunk).Chunk
	assert.Equal(t, got, second.Offset, "the next chunk starts where the acknowledged output ends")
	got += int64(len(second.Data))
	assert.Equal(t, int64(total), got)
	g.p.send(ackFrame(12, 3, got, false))

	assert.Equal(t, 0, g.p.expect(wire.TypeExit).Exit.Code)
}

// lockedBuf is a log sink the test can read while the worker writes to it.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestPump_ASpoolThatCannotBeReadIsLoggedOnceAndTheJobStoppedWithItsExitSent(t *testing.T) {
	var logs lockedBuf
	swap(t, &log.Structured, slog.New(slog.NewTextHandler(&logs, nil)))
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("pid", "")))
	g.expectStarted()
	g.p.expect(wire.TypeChunk)
	require.NoError(t, os.Remove(filepath.Join(g.spoolDir(12, 3), spoolFile)))

	g.p.send(ackFrame(12, 3, 0, false)) // the next read of the spool fails

	exit := g.p.expect(wire.TypeExit).Exit
	assert.Contains(t, exit.Error, "reading the job's output failed")
	assert.Equal(t, "SIGTERM", exit.Signal, "the job was stopped, as a cancel would")
	g.p.expectNone(200 * time.Millisecond)
	assert.Equal(t, 1, strings.Count(logs.String(), "worker.spool_unreadable"), "once, not every tick: %s", logs.String())
}

func TestReconnect_ResumesFromTheOffsetTheDaemonHolds(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("emit", "built ok\n")))
	g.expectStarted()
	g.p.expect(wire.TypeChunk)
	g.p.send(ackFrame(12, 3, 9, false))
	g.p.expect(wire.TypeExit) // the job has ended, however slowly its process exits
	require.NoError(t, g.p.conn.CloseNow())

	p2 := g.d.accept()

	hello := p2.expect(wire.TypeHello).Hello
	require.NotNil(t, hello.Held)
	assert.Equal(t, int64(12), hello.Held.Job)
	assert.Equal(t, 3, hello.Held.Attempt)
	assert.Equal(t, int64(9), hello.Held.Offset, "the bytes it has spooled")
	require.NotNil(t, hello.Held.Done, "and, the job having ended, how")
	assert.Equal(t, 0, hello.Held.Done.Code)
	assert.Equal(t, []wire.RepoHead{{Repo: "repo-1234abcd", Commit: g.f.snap.Commit}}, hello.Heads, "and the commit it holds, which the first job left")
	p2.send(welcomeFrame(wire.Welcome{Worker: goodWorker}))
	p2.expectNone(150 * time.Millisecond)

	p2.send(ackFrame(12, 3, 4, false))

	chunk := p2.expect(wire.TypeChunk).Chunk
	assert.Equal(t, int64(4), chunk.Offset, "it resumes where the daemon says it is, not where the worker had got to")
	assert.Equal(t, "t ok\n", string(chunk.Data))
	p2.send(ackFrame(12, 3, 9, false))
	assert.Equal(t, 0, p2.expect(wire.TypeExit).Exit.Code, "the exit is sent again on the new connection")
	p2.send(ackFrame(12, 3, 9, true))
	assert.Equal(t, wire.StateIdle, p2.expect(wire.TypeState).State.State)
}

func TestReconnect_ARunningJobKeepsRunningAndSaysItStartedAgain(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()
	require.NoError(t, g.p.conn.CloseNow())

	p2 := g.d.accept()

	hello := p2.expect(wire.TypeHello).Hello
	require.NotNil(t, hello.Held)
	assert.Equal(t, int64(12), hello.Held.Job)
	assert.Nil(t, hello.Held.Done)
	assert.Equal(t, wire.JobRef{Job: 12, Attempt: 3}, *p2.expect(wire.TypeStarted).Started, "a started the daemon may have missed is said again")
	p2.send(cancelFrame(12, 3))
	assert.Equal(t, "SIGTERM", p2.expect(wire.TypeExit).Exit.Signal, "the job survived the lost connection")
}

func TestGrace_TheJobIsKilledAndTheWorkerLeavesWhenTheDaemonStaysAway(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"}, func() { swap(t, &graceLimit, 500*time.Millisecond) })
	pid := g.startPidJob()
	require.NoError(t, g.p.conn.CloseNow())
	g.d.srv.Close()
	started := time.Now()

	err := g.h.wait(t)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unreachable")
	assert.GreaterOrEqual(t, time.Since(started), 400*time.Millisecond, "it waited out the grace rather than giving up at the first failed attempt")
	assert.True(t, processGone(pid), "and killed the job before it left")
	assert.FileExists(t, credentialPathFor(g.o.StateDir, g.d.srv.URL), "a daemon that comes back may still honour the credential")
}

func TestGrace_ADaemonThatNeverAnswersEndsItAfterTheGrace(t *testing.T) {
	fastTimings(t)
	swap(t, &graceLimit, 300*time.Millisecond)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	require.NoError(t, os.MkdirAll(o.StateDir, 0o700))
	require.NoError(t, saveCredential(credentialPathFor(o.StateDir, d.srv.URL), storedCredential{Daemon: d.srv.URL, Worker: goodWorker, Credential: goodCred}))
	d.srv.Close()
	started := time.Now()

	err := startRun(t, o).wait(t)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unreachable")
	assert.GreaterOrEqual(t, time.Since(started), 250*time.Millisecond)
}

func TestGrace_ADaemonThatClosesBeforeItsWelcomeDoesNotRestartTheClock(t *testing.T) {
	fastTimings(t)
	swap(t, &graceLimit, 400*time.Millisecond)
	d := newFakeDaemon(t)
	o := testOptions(t, d)
	require.NoError(t, os.MkdirAll(o.StateDir, 0o700))
	require.NoError(t, saveCredential(credentialPathFor(o.StateDir, d.srv.URL), storedCredential{Daemon: d.srv.URL, Worker: goodWorker, Credential: goodCred}))
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case p := <-d.conns:
				_ = p.conn.Close(websocket.StatusCode(4101), "no hello")
			case <-stop:
				return
			}
		}
	}()
	started := time.Now()

	err := startRun(t, o).wait(t)

	require.Error(t, err, "a daemon that closes every connection at once is one the worker gives up on, not one it redials for ever")
	assert.Contains(t, err.Error(), "unreachable")
	assert.GreaterOrEqual(t, time.Since(started), 350*time.Millisecond)
}

func TestGrace_IsCountedFromTheLossOfAConnectionThatWasWelcomed(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"}, func() { swap(t, &graceLimit, 500*time.Millisecond) })
	time.Sleep(700 * time.Millisecond)
	require.NoError(t, g.p.conn.CloseNow())

	p2 := g.d.accept()

	p2.expect(wire.TypeHello)
	select {
	case <-g.h.done:
		t.Fatalf("Run returned after a connection that outlasted the grace was lost: %v", g.h.err)
	default:
	}
}

func TestGraceLimit_EndsBeforeTheDaemonRetiresTheWorker(t *testing.T) {
	assert.Equal(t, core.WorkerGrace, reconnectGrace, "the worker's copy of the daemon's grace must not drift from it")
	assert.Equal(t, reconnectGrace-(pingEvery+pongWait+dialWait), graceLimit, "the daemon's clock starts first: the worker needs up to a ping and a pong to notice a loss, and a dial to fail")
	assert.Less(t, graceLimit, reconnectGrace)
}

func TestRun_EveryWayOutKillsTheJobItHolds(t *testing.T) {
	files := map[string]string{"a.txt": "one\n"}
	for _, tc := range []struct {
		name string
		code websocket.StatusCode
		err  string
	}{
		{"the credential was revoked", 4104, "no longer accepts"},
		{"the connection was replaced", 4102, "another worker process"},
		{"the daemon did not understand a frame", 4103, "did not understand"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, files)
			pid := g.startPidJob()

			_ = g.p.conn.Close(tc.code, tc.name)

			err := g.h.wait(t)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
			assert.True(t, processGone(pid), "the job leads its own session, so only Run's own kill ends it")
		})
	}

	t.Run("the redial is refused", func(t *testing.T) {
		g := newRig(t, files)
		pid := g.startPidJob()
		g.d.revoke()

		require.NoError(t, g.p.conn.CloseNow())

		err := g.h.wait(t)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no longer accepts")
		assert.True(t, processGone(pid))
	})

	t.Run("the credential was revoked while the job was preparing", func(t *testing.T) {
		g := newRig(t, files)
		g.d.holdSources()
		g.p.send(offerFrame(g.offer("pid", "")))
		g.p.expect(wire.TypeAccepted)
		select {
		case <-g.d.asked:
		case <-time.After(peerWait):
			t.Fatal("the worker never asked for the snapshot")
		}
		revoked := time.Now()

		_ = g.p.conn.Close(4104, "the worker's credential was revoked")

		err := g.h.wait(t)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no longer accepts")
		assert.Less(t, time.Since(revoked), 2*time.Second, "Run cancelled the preparation rather than waiting out killWait")
		assert.NoDirExists(t, g.spoolDir(12, 3), "and no job was made of the offer")
	})
}

func TestRun_EveryWayOutEndsABootstrapStepAndWaitsForIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		code websocket.StatusCode
		err  string
	}{
		{"the credential was revoked", 4104, "no longer accepts"},
		{"the connection was replaced", 4102, "another worker process"},
		{"the daemon did not understand a frame", 4103, "did not understand"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastTimings(t)
			f := doneBoot(t)
			f.set("direnv", false)
			var out syncBuffer
			f.hook["direnv"] = hangInGroup(&out, nil)
			var returned atomic.Bool
			swap(t, &resolve, func(ctx context.Context, _ Options, progress func(string)) (jobUser, error) {
				defer returned.Store(true)
				return bootstrapOn(ctx, f.host(), progress)
			})
			d := newFakeDaemon(t)
			h := startRun(t, testOptions(t, d))
			p := d.accept()
			p.expect(wire.TypeHello)
			p.expect(wire.TypeState)
			require.Eventually(t, func() bool { _, ok := childPID(out.String()); return ok },
				10*time.Second, 10*time.Millisecond, "the bootstrap step never started its child")
			pid, _ := childPID(out.String())
			require.False(t, processGone(pid), "the step is running")

			_ = p.conn.Close(tc.code, tc.name)

			err := h.wait(t)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
			assert.True(t, returned.Load(), "Run waited for the goroutine that bootstraps")
			assert.Eventually(t, func() bool { return processGone(pid) }, 10*time.Second, 50*time.Millisecond,
				"the step's group outlived Run")
		})
	}
}

func TestLeave_AnIdleWorkerLeavesAtTheIdleTimeout(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})

	g.p.send(welcomeFrame(wire.Welcome{Worker: goodWorker, IdleTimeoutSecs: 5}))

	left := g.p.expect(wire.TypeLeaving).Leaving
	assert.Contains(t, left.Reason, "idle")
	assert.NoError(t, g.h.wait(t))
	assert.NoFileExists(t, credentialPathFor(g.o.StateDir, g.d.srv.URL))
}

func TestLeave_AWorkerWithAJobIsNotIdle(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()

	g.p.send(welcomeFrame(wire.Welcome{Worker: goodWorker, IdleTimeoutSecs: 5}))

	g.p.expectNone(300 * time.Millisecond)
	g.p.send(cancelFrame(12, 3))
	g.p.expect(wire.TypeExit)
	g.p.send(ackFrame(12, 3, 0, true))
	assert.Equal(t, wire.StateIdle, g.p.expect(wire.TypeState).State.State)
	assert.Contains(t, g.p.expect(wire.TypeLeaving).Leaving.Reason, "idle", "the clock starts when the job is settled")
}

func TestLeave_AtItsMaximumAgeItDrainsThenLeavesOnceTheJobIsSettled(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()

	g.p.send(welcomeFrame(wire.Welcome{Worker: goodWorker, MaxAgeSecs: 5}))

	state := g.p.expect(wire.TypeState).State
	assert.Equal(t, wire.StateDraining, state.State)
	assert.Contains(t, state.Reason, "maximum age")
	g.p.expectNone(150 * time.Millisecond)
	g.p.send(cancelFrame(12, 3))
	g.p.expect(wire.TypeExit)
	g.p.send(ackFrame(12, 3, 0, true))
	assert.Contains(t, g.p.expect(wire.TypeLeaving).Leaving.Reason, "maximum age")
	assert.NoError(t, g.h.wait(t))
}

func TestLeave_OnLowDiskItDrainsAndLeaves(t *testing.T) {
	// The disk is roomy until the worker is up, so that it cannot drain and
	// leave before newRig has read its opening frames; the swap itself is
	// before the worker starts, since it reads diskFree on its own goroutine.
	var free atomic.Int64
	free.Store(plentyOfDisk)
	g := newRig(t, map[string]string{"a.txt": "one\n"}, func() {
		swap(t, &diskFree, func(string) (int64, error) { return free.Load(), nil })
	})
	free.Store(lowDisk - 1)

	state := g.p.expect(wire.TypeState).State

	assert.Equal(t, wire.StateDraining, state.State)
	assert.Contains(t, state.Reason, "low on disk")
	assert.Contains(t, g.p.expect(wire.TypeLeaving).Leaving.Reason, "low on disk")
	assert.NoError(t, g.h.wait(t))
}

func TestLeave_WithEnoughDiskItStays(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"}, func() {
		swap(t, &diskFree, func(string) (int64, error) { return lowDisk, nil })
	})

	g.p.expectNone(200 * time.Millisecond)
}

func TestDrain_FromTheDaemonWaitsForTheJobToBeSettled(t *testing.T) {
	g := newRig(t, map[string]string{"a.txt": "one\n"})
	g.p.send(offerFrame(g.offer("sleep", "")))
	g.expectStarted()

	g.p.send(drainFrame("the daemon was upgraded"))

	g.p.expectNone(150 * time.Millisecond)
	g.p.send(cancelFrame(12, 3))
	g.p.expect(wire.TypeExit)
	g.p.send(ackFrame(12, 3, 0, true))
	assert.Equal(t, "the daemon was upgraded", g.p.expect(wire.TypeLeaving).Leaving.Reason)
	assert.NoError(t, g.h.wait(t))
}
