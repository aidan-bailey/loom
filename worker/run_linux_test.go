package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	d := newFakeDaemon(t)
	r, _ := newTestRunner(t, d, func(o *Options) { o.WorkDir = f.workDir })
	r.user, r.haveUser = f.user, true

	h := r.hello(context.Background())

	assert.Equal(t, "test-build", h.Build)
	assert.Equal(t, runtime.GOOS+"/"+runtime.GOARCH, h.Arch)
	assert.Equal(t, runtime.NumCPU(), h.CPUs)
	assert.Positive(t, h.MemBytes)
	assert.Equal(t, int64(123456), h.DiskFreeBytes)
	assert.Equal(t, []wire.RepoHead{{Repo: "repo-1234abcd", Commit: f.snap.Commit}}, h.Heads, "a checkout and its commit, not the other directories")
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
