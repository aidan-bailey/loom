package memsync_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/memsync/weavertest"
)

const (
	repoID     = "0b8f6a52-1c3d-4e5f-8a9b-0123456789ab"
	otherID    = "1c9e7b63-2d4e-5f60-9bac-123456789abc"
	repoURL    = "https://github.com/acme/api"
	otherURL   = "https://github.com/acme/other"
	title      = "sess"
	wsConfig   = "/ws/config"
	wsName     = "beta"
	tick       = 5 * time.Millisecond
	eventually = 3 * time.Second
)

// clock is Options.Now: real time plus an offset a test can advance.
type clock struct {
	mu  sync.Mutex
	off time.Duration
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.off)
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.off += d
}

// notices records Options.Notify.
type notices struct {
	mu   sync.Mutex
	list []string
}

func (n *notices) add(text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, text)
}

func (n *notices) all() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.list)
}

func (n *notices) count(text string) int {
	c := 0
	for _, s := range n.all() {
		if s == text {
			c++
		}
	}
	return c
}

func (n *notices) countPrefix(prefix string) int {
	c := 0
	for _, s := range n.all() {
		if strings.HasPrefix(s, prefix) {
			c++
		}
	}
	return c
}

// tripper wraps the HTTP transport: it records when each file route was
// sent and can fail a request before it reaches the stub.
type tripper struct {
	mu   sync.Mutex
	sent []sentReq
	fail func(r *http.Request) (*http.Response, error)
}

type sentReq struct {
	method, path string
	at           time.Time
}

func (t *tripper) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.sent = append(t.sent, sentReq{r.Method, r.URL.Query().Get("path"), time.Now()})
	fail := t.fail
	t.mu.Unlock()
	if fail != nil {
		if resp, err := fail(r); resp != nil || err != nil {
			return resp, err
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (t *tripper) setFail(f func(r *http.Request) (*http.Response, error)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.fail = f
}

func (t *tripper) times(method, path string) []time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []time.Time
	for _, s := range t.sent {
		if s.method == method && s.path == path {
			out = append(out, s.at)
		}
	}
	return out
}

type fixture struct {
	t        *testing.T
	stub     *weavertest.Stub
	global   string // a symlink to realDir, as Options.GlobalDir
	repo     string
	claude   string // the launch's Claude config dir
	clock    *clock
	notices  *notices
	tripper  *tripper
	opts     memsync.Options
	s        *memsync.Syncer
	remoteMu sync.Mutex
	remotes  map[string][]string
	connect  bool
}

type option func(*fixture)

func withSettle(d time.Duration) option { return func(f *fixture) { f.opts.Settle = d } }
func withPoll(d time.Duration) option   { return func(f *fixture) { f.opts.PollEvery = d } }

// unconnected leaves the syncer with no Weaver connection.
func unconnected() option { return func(f *fixture) { f.connect = false } }

// newFixture starts a syncer against a stub Weaver that lists repoID at
// repoURL, for a repository whose remote is a spelling of repoURL.
func newFixture(t *testing.T, opts ...option) *fixture {
	t.Helper()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "global")
	require.NoError(t, os.Symlink(real, link))
	f := &fixture{
		t:       t,
		stub:    weavertest.New(t),
		global:  link,
		repo:    t.TempDir(),
		claude:  t.TempDir(),
		clock:   &clock{},
		notices: &notices{},
		tripper: &tripper{},
		remotes: map[string][]string{},
		connect: true,
	}
	f.stub.AddRepo(memsync.Repository{ID: repoID, URL: repoURL})
	f.remotes[f.repo] = []string{"git@github.com:acme/api.git"}
	f.opts = memsync.Options{
		GlobalDir:     f.global,
		Notify:        f.notices.add,
		WorkspaceName: func(configDir string) string { return map[string]string{wsConfig: wsName}[configDir] },
		Remotes:       f.remotesFor,
		HTTP:          &http.Client{Transport: f.tripper, Timeout: 5 * time.Second},
		PollEvery:     tick,
		Settle:        20 * time.Millisecond,
		Now:           f.clock.Now,
	}
	for _, o := range opts {
		o(f)
	}
	f.start()
	return f
}

// start (re)starts the syncer on the fixture's global dir, as a daemon boot.
func (f *fixture) start() {
	f.t.Helper()
	s, err := memsync.New(f.opts)
	require.NoError(f.t, err)
	f.t.Cleanup(s.Close)
	f.s = s
	if f.connect {
		f.s.SetConnection(f.conn())
	}
}

func (f *fixture) restart() {
	f.t.Helper()
	f.s.Close()
	f.start()
}

func (f *fixture) conn() *memsync.Connection {
	c, err := memsync.ParseConnection(f.stub.URL(), weavertest.Key)
	require.NoError(f.t, err)
	return &c
}

func (f *fixture) remotesFor(_ context.Context, repoPath string) ([]string, error) {
	f.remoteMu.Lock()
	defer f.remoteMu.Unlock()
	return f.remotes[repoPath], nil
}

func (f *fixture) setRemotes(repoPath string, remotes ...string) {
	f.remoteMu.Lock()
	defer f.remoteMu.Unlock()
	f.remotes[repoPath] = remotes
}

func (f *fixture) req(wait time.Duration) memsync.LaunchRequest {
	return memsync.LaunchRequest{RepoPath: f.repo, ConfigDir: wsConfig, ClaudeConfigDir: f.claude, Title: title, Wait: wait}
}

func (f *fixture) launch() memsync.LaunchResult {
	f.t.Helper()
	return f.s.Launch(f.req(memsync.LaunchWait))
}

// relaunch is a later launch, past the 10 s load reuse.
func (f *fixture) relaunch() memsync.LaunchResult {
	f.t.Helper()
	f.clock.advance(11 * time.Second)
	return f.launch()
}

// dir is repoID's managed dir, symlinks resolved.
func (f *fixture) dir() string { return f.dirOf(repoID) }

func (f *fixture) dirOf(id string) string {
	f.t.Helper()
	d, err := filepath.EvalSymlinks(memsync.RepoDir(f.global, id))
	require.NoError(f.t, err)
	return d
}

func (f *fixture) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.dir(), filepath.FromSlash(rel))
	require.NoError(f.t, os.MkdirAll(filepath.Dir(p), 0o700))
	require.NoError(f.t, os.WriteFile(p, []byte(content), 0o600))
}

func (f *fixture) read(rel string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir(), filepath.FromSlash(rel)))
	require.NoError(f.t, err)
	return string(data)
}

// requests is the stub's requests on one route ("PUT file", …).
func (f *fixture) requests(route string) []weavertest.Request {
	var out []weavertest.Request
	for _, r := range f.stub.Requests() {
		if r.Route == route {
			out = append(out, r)
		}
	}
	return out
}

// puts is the PUTs of one path.
func (f *fixture) puts(path string) []weavertest.Request {
	var out []weavertest.Request
	for _, r := range f.requests("PUT file") {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *fixture) eventually(cond func() bool, msg string) {
	f.t.Helper()
	require.Eventually(f.t, cond, eventually, tick, msg)
}

// deleteInWeaver deletes a file in the stub behind the syncer's back.
func (f *fixture) deleteInWeaver(path string) {
	f.t.Helper()
	require.NoError(f.t, memsync.NewClient(*f.conn(), nil).DeleteFile(context.Background(), repoID, path, memsync.Meta{}))
}

// state is repoID's sync record as written on disk.
func (f *fixture) state() (importDecided bool, agreed map[string]string) {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.global, "memory", repoID+".json"))
	require.NoError(f.t, err)
	var s struct {
		ImportDecided bool              `json:"import_decided"`
		Agreed        map[string]string `json:"agreed"`
	}
	require.NoError(f.t, json.Unmarshal(data, &s))
	return s.ImportDecided, s.Agreed
}

func (f *fixture) pathIndex() map[string]string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.global, "memory", "paths.json"))
	if os.IsNotExist(err) {
		return map[string]string{}
	}
	require.NoError(f.t, err)
	m := map[string]string{}
	require.NoError(f.t, json.Unmarshal(data, &m))
	return m
}

func physical(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	require.NoError(t, err)
	return r
}

func TestNew_CreatesThePrivateMemoryDir(t *testing.T) {
	f := newFixture(t, unconnected())
	fi, err := os.Stat(filepath.Join(f.global, "memory"))
	require.NoError(t, err)
	assert.True(t, fi.IsDir())
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
}

func TestNew_AnUnreadablePathIndexIsAnError(t *testing.T) {
	g := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(g, "memory"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(g, "memory", "paths.json"), []byte("{"), 0o600))
	_, err := memsync.New(memsync.Options{GlobalDir: g})
	assert.Error(t, err, "fail closed: an index that can't be read is never treated as empty")
}

func TestClose_IsSafeTwice(t *testing.T) {
	f := newFixture(t)
	f.s.Close()
	f.s.Close()
}

func TestLaunch_NoConnectionChangesNothing(t *testing.T) {
	f := newFixture(t, unconnected())
	assert.Equal(t, memsync.LaunchResult{}, f.launch())
	assert.NoDirExists(t, memsync.RepoDir(f.global, repoID))
	assert.Empty(t, f.stub.Requests())
	assert.Empty(t, f.notices.all())

	// Disconnecting returns a connected syncer to the same.
	f.s.SetConnection(f.conn())
	require.NotEmpty(t, f.launch().Dir)
	n := len(f.stub.Requests())
	f.s.SetConnection(nil)
	assert.Equal(t, memsync.LaunchResult{}, f.relaunch())
	assert.Len(t, f.stub.Requests(), n)
}

func TestLaunch_MappedReturnsTheResolvedDirWithWeaversFiles(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "sub/b.md", "B")

	res := f.launch()
	want, err := filepath.EvalSymlinks(memsync.RepoDir(f.global, repoID))
	require.NoError(t, err)
	assert.Equal(t, want, res.Dir)
	assert.NotEqual(t, memsync.RepoDir(f.global, repoID), res.Dir, "the global dir is a symlink: the dir is handed over resolved")
	assert.Equal(t, "A", f.read("a.md"))
	assert.Equal(t, "B", f.read("sub/b.md"))
	assert.Equal(t, "- [a](a.md)\n- [sub/b](sub/b.md)\n", f.read(memsync.IndexFile))
	fi, err := os.Stat(res.Dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	assert.Equal(t, map[string]string{physical(t, f.repo): repoID}, f.pathIndex())
	assert.Empty(t, f.notices.all())
}

func TestLaunch_WaitIsBoundedWhenWeaverHangs(t *testing.T) {
	f := newFixture(t)
	f.stub.SetHang(time.Minute)
	start := time.Now()
	res := f.s.Launch(f.req(200 * time.Millisecond))
	assert.Less(t, time.Since(start), time.Second)
	assert.Equal(t, memsync.LaunchResult{}, res, "never mapped: launches as today")
}

func TestLaunch_NoWaitUsesTheCachedMappingWithoutBlocking(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.restart() // the mapping comes from paths.json
	f.stub.SetHang(time.Minute)

	start := time.Now()
	res := f.s.Launch(f.req(0))
	assert.Less(t, time.Since(start), 100*time.Millisecond)
	assert.Equal(t, f.dir(), res.Dir)

	// An unknown repository gets nothing at once.
	other := t.TempDir()
	start = time.Now()
	res = f.s.Launch(memsync.LaunchRequest{RepoPath: other, Title: title})
	assert.Less(t, time.Since(start), 100*time.Millisecond)
	assert.Equal(t, memsync.LaunchResult{}, res)
}

func TestLaunch_NoWaitLoadsInTheBackground(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	assert.Equal(t, memsync.LaunchResult{}, f.s.Launch(f.req(0)), "never mapped yet")
	f.eventually(func() bool {
		data, err := os.ReadFile(filepath.Join(memsync.RepoDir(f.global, repoID), "a.md"))
		return err == nil && string(data) == "A"
	}, "the queued map and load ran")
	assert.Equal(t, f.dir(), f.s.Launch(f.req(0)).Dir)
}

func TestLaunch_UnreachableWarnsAndKeepsTheDisk(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	require.NotEmpty(t, f.launch().Dir)
	f.stub.SetFile(repoID, "a.md", "B")
	f.stub.SetDown(true)

	res := f.relaunch()
	assert.Equal(t, f.dir(), res.Dir, "a repository synced before keeps its dir")
	assert.Equal(t, "A", f.read("a.md"))
	f.eventually(func() bool {
		return f.notices.count(title+": memory not synced with Weaver (unreachable); using the local copy") == 1
	}, "one warning for the launch")
}

func TestLaunch_ReusesALoadFinishedWithin10Seconds(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A") // a store with files: one fetch per load, no import
	require.NotEmpty(t, f.launch().Dir)
	require.NotEmpty(t, f.launch().Dir)
	assert.Len(t, f.requests("GET memories"), 1)

	f.clock.advance(11 * time.Second)
	require.NotEmpty(t, f.launch().Dir)
	assert.Len(t, f.requests("GET memories"), 2, "an older load is run again")
}

func TestReport_PushesAtOnceWithItsAttribution(t *testing.T) {
	f := newFixture(t, withSettle(time.Hour)) // the poll never pushes
	require.NotEmpty(t, f.launch().Dir)
	f.write("a.md", "A")

	a := memsync.Attribution{Workspace: wsName, Session: title, Agent: memsync.AgentClaude}
	require.NoError(t, f.s.Report(f.dir(), "a.md", a))
	f.eventually(func() bool { return len(f.puts("a.md")) == 1 }, "pushed at once")
	assert.Equal(t, memsync.Meta{Workspace: wsName, Session: title, Agent: memsync.AgentClaude}, f.puts("a.md")[0].Meta)
	assert.Equal(t, "A", f.stub.Files(repoID)["a.md"])

	// The same content reported again is not pushed again.
	require.NoError(t, f.s.Report(f.dir(), "a.md", a))
	f.write("b.md", "B")
	require.NoError(t, f.s.Report(f.dir(), "b.md", a))
	f.eventually(func() bool { return len(f.puts("b.md")) == 1 }, "later report handled")
	assert.Len(t, f.puts("a.md"), 1)
}

func TestReport_UnmanagedDirIsRefused(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	assert.ErrorIs(t, f.s.Report(t.TempDir(), "a.md", memsync.Attribution{}), memsync.ErrNotManaged)
	assert.ErrorIs(t, f.s.Report(filepath.Join(f.dir(), "sub"), "a.md", memsync.Attribution{}), memsync.ErrNotManaged)
	assert.NoError(t, f.s.Report(f.dir(), "a.md", memsync.Attribution{}))
	assert.NoError(t, f.s.Report(memsync.RepoDir(f.global, repoID), "a.md", memsync.Attribution{}), "the unresolved spelling names it too")
	assert.Error(t, f.s.Report(f.dir(), memsync.IndexFile, memsync.Attribution{}), "MEMORY.md is never a memory file")
}

func TestReport_NeverBlocks(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.stub.SetHang(time.Minute)
	f.clock.advance(time.Hour)
	f.s.Launch(f.req(20 * time.Millisecond)) // the worker is now stuck on Weaver
	require.Eventually(t, func() bool { return len(f.stub.Requests()) > 0 }, eventually, tick)

	start := time.Now()
	for range 2000 {
		_ = f.s.Report(f.dir(), "a.md", memsync.Attribution{})
		f.s.Hookless(f.req(0), "reason")
		f.s.Launch(f.req(0))
	}
	assert.Less(t, time.Since(start), time.Second)
}

func TestHookless_WarnsOnlyForAMappedRepository(t *testing.T) {
	f := newFixture(t)
	unmapped := t.TempDir()
	f.setRemotes(unmapped, "git@github.com:nobody/nothing.git")

	f.s.Hookless(memsync.LaunchRequest{RepoPath: unmapped, Title: "other"}, "no Loom hooks on Windows")
	f.s.Hookless(f.req(0), "the program passes its own --settings")
	f.eventually(func() bool {
		return f.notices.count(title+": memory not synced with Weaver: the program passes its own --settings") == 1
	}, "a mapped repository warns")
	assert.Len(t, f.notices.all(), 1, "an unmapped one does not")
	assert.Empty(t, f.pathIndex(), "the lookup changes nothing")
	assert.NoDirExists(t, memsync.RepoDir(f.global, repoID))
	assert.Empty(t, f.requests("GET memories"))
}

func TestHookless_NoConnectionNeverWarns(t *testing.T) {
	f := newFixture(t, unconnected())
	f.s.Hookless(f.req(0), "no Loom hooks on Windows")
	assert.Never(t, func() bool { return len(f.notices.all()) > 0 }, 100*time.Millisecond, tick)
}

func TestState_UnreadableStateLeavesTheRepositoryUnsyncedAndWarns(t *testing.T) {
	f := newFixture(t, unconnected())
	f.s.Close()
	statePath := filepath.Join(f.global, "memory", repoID+".json")
	require.NoError(t, os.WriteFile(statePath, []byte("{garbage"), 0o600))
	f.connect = true
	f.start()

	assert.Equal(t, memsync.LaunchResult{}, f.launch(), "not synced until the record can be read")
	f.eventually(func() bool { return f.notices.countPrefix("memory sync: "+statePath+" can't be read; ") == 1 }, "warned")
	f.clock.advance(time.Minute)
	assert.Equal(t, memsync.LaunchResult{}, f.launch())
	assert.Equal(t, 1, f.notices.countPrefix("memory sync: "+statePath+" can't be read; "), "once per daemon run")

	data, err := os.ReadFile(statePath)
	require.NoError(t, err)
	assert.Equal(t, "{garbage", string(data), "left alone")
	assert.Empty(t, f.requests("GET memories"))
	assert.Empty(t, f.pathIndex())
	assert.ErrorIs(t, f.s.Report(memsync.RepoDir(f.global, repoID), "a.md", memsync.Attribution{}), memsync.ErrNotManaged)
}

func TestState_UnreadableAtLaunchNamesTheRemote(t *testing.T) {
	f := newFixture(t)
	statePath := filepath.Join(f.global, "memory", repoID+".json")
	require.NoError(t, os.WriteFile(statePath, []byte("{garbage"), 0o600))
	assert.Equal(t, memsync.LaunchResult{}, f.launch())
	f.eventually(func() bool {
		return f.notices.count("memory sync: "+statePath+" can't be read; "+repoURL+" is not synced until it can") == 1
	}, "warned with the remote")
}

func TestLaunch_NoWaitAfterTheDirWentDeletesNothing(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "b.md", "B")
	require.NotEmpty(t, f.launch().Dir)
	want := f.dir()
	f.s.Close()
	require.NoError(t, os.RemoveAll(memsync.RepoDir(f.global, repoID)))
	f.start()
	f.clock.advance(11 * time.Second)

	assert.Equal(t, want, f.s.Launch(f.req(0)).Dir)
	f.eventually(func() bool {
		data, err := os.ReadFile(filepath.Join(want, "b.md"))
		return err == nil && string(data) == "B"
	}, "the background load refills the dir")
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, f.requests("DELETE file"))
	assert.Equal(t, map[string]string{"a.md": "A", "b.md": "B"}, f.stub.Files(repoID))
}

func TestLaunch_ATimedOutWaitAfterTheDirWentDeletesNothing(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "b.md", "B")
	require.NotEmpty(t, f.launch().Dir)
	want := f.dir()
	require.NoError(t, os.RemoveAll(want))
	f.stub.SetHang(200 * time.Millisecond)
	f.clock.advance(time.Hour)

	assert.Equal(t, want, f.s.Launch(f.req(20*time.Millisecond)).Dir, "the persisted mapping")
	f.eventually(func() bool {
		data, err := os.ReadFile(filepath.Join(want, "b.md"))
		return err == nil && string(data) == "B"
	}, "the load finishes in the background and refills the dir")
	f.stub.SetHang(0)
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, f.requests("DELETE file"))
	assert.Equal(t, map[string]string{"a.md": "A", "b.md": "B"}, f.stub.Files(repoID))
}
