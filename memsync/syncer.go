package memsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/log"
)

const (
	// LaunchWait bounds how long a launch that opts in waits for its load.
	LaunchWait = 5 * time.Second

	// AgentClaude attributes a write Claude's main thread made.
	AgentClaude = "claude"
	// AgentWatcher attributes a change the poll found (and a load's
	// pending push): in a shared dir it can't tell which session wrote it.
	AgentWatcher = "loom-watcher"
	// AgentImport attributes the one-time import's pushes.
	AgentImport = "loom-import"

	defaultPollEvery = time.Second
	defaultSettle    = 2 * time.Second
	loadReuse        = 10 * time.Second
	listTTL          = 60 * time.Second
	// The backoff starts at one poll interval and doubles up to this many
	// (1 s to 60 s at the default interval).
	backoffCapPolls = 60
	queueLen        = 256
)

// ErrNotManaged is Report's answer for a dir that is not a managed memory
// directory.
var ErrNotManaged = errors.New("memory sync: not a managed memory directory")

var errNotMemoryFile = errors.New("memory sync: not a memory file path")

// Options configures a Syncer.
type Options struct {
	// GlobalDir is loom's global config dir; the syncer keeps
	// <GlobalDir>/memory.
	GlobalDir string
	// Notify shows the owner a warning. It is called on a goroutine of its
	// own and may block.
	Notify func(text string)
	// WorkspaceName names the workspace whose config dir is configDir, as
	// Weaver's loom_workspace holds it ("" for none).
	WorkspaceName func(configDir string) string
	// Remotes lists a repository's fetch URLs; nil reads `git remote -v`.
	Remotes func(ctx context.Context, repoPath string) ([]string, error)
	// HTTP is the client for Weaver; nil is one with a 5 s timeout.
	HTTP *http.Client
	// PollEvery (default 1 s) and Settle (default 2 s): how often the
	// managed dirs are walked, and how old a change must be to push.
	PollEvery, Settle time.Duration
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// LaunchRequest asks for a session's memory dir.
type LaunchRequest struct {
	// RepoPath is the session's repository; ConfigDir its workspace's
	// config dir; ClaudeConfigDir its account's Claude config dir ("" for
	// $CLAUDE_CONFIG_DIR, else ~/.claude); Title the session's title.
	RepoPath, ConfigDir, ClaudeConfigDir, Title string
	// Wait is how long Launch may block for the map and load; 0 never
	// blocks.
	Wait time.Duration
}

// LaunchResult is a launch's memory dir: the managed dir, symlinks
// resolved, or "" when the repository is not synced.
type LaunchResult struct{ Dir string }

// Attribution says who wrote a reported file.
type Attribution struct{ Workspace, Session, Agent string }

func (a Attribution) meta() Meta {
	return Meta{Workspace: a.Workspace, Session: a.Session, Agent: a.Agent}
}

// Syncer keeps every mapped repository's managed dir in step with Weaver.
// One worker goroutine owns all sync state; the methods only talk to it
// over channels and read a mutex-guarded copy of the mapping.
type Syncer struct {
	o       Options
	memDir  string // <GlobalDir>/memory as given
	memReal string // the same, symlinks resolved

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	noConn sync.Once // the "no connection" log line, once per daemon run

	jobs    chan any // *launchJob, hooklessJob
	reports chan reportJob
	connSig chan struct{}

	mu      sync.Mutex
	conn    *Connection
	connGen uint64
	index   pathIndex       // the worker's mapping, copied
	managed map[string]bool // repository IDs the worker syncs
}

type launchJob struct {
	req LaunchRequest
	// mapped gets the repository ID once mapping finishes ("" unmapped);
	// done gets it again once the load finishes ("" if the load dropped
	// it). Both are nil for a launch that doesn't wait.
	mapped, done chan string
}

type hooklessJob struct {
	req    LaunchRequest
	reason string
}

type reportJob struct {
	id, rel string
	a       Attribution
}

func logger() *slog.Logger { return log.For("memsync") }

// New creates <GlobalDir>/memory (0700), reads the mapping (an unreadable
// paths.json is an error), and starts the worker, which polls every
// repository that has a state file.
func New(o Options) (*Syncer, error) {
	if o.GlobalDir == "" {
		return nil, errors.New("memory sync: no global dir")
	}
	if o.PollEvery <= 0 {
		o.PollEvery = defaultPollEvery
	}
	if o.Settle <= 0 {
		o.Settle = defaultSettle
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Remotes == nil {
		o.Remotes = gitRemotes
	}
	memDir := stateDir(o.GlobalDir)
	if err := os.MkdirAll(memDir, stateDirMode); err != nil {
		return nil, fmt.Errorf("memory sync: create %s: %w", memDir, err)
	}
	memReal, err := filepath.EvalSymlinks(memDir)
	if err != nil {
		return nil, fmt.Errorf("memory sync: resolve %s: %w", memDir, err)
	}
	index, err := loadPathIndex(o.GlobalDir)
	if err != nil {
		return nil, fmt.Errorf("memory sync: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Syncer{
		o: o, memDir: memDir, memReal: memReal,
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
		jobs: make(chan any, queueLen), reports: make(chan reportJob, queueLen), connSig: make(chan struct{}, 1),
	}
	w := newWorker(s, index)
	w.boot()
	go w.run()
	return s, nil
}

// Close stops the worker, abandoning any request in flight. It is safe to
// call twice.
func (s *Syncer) Close() {
	s.once.Do(func() {
		s.cancel()
		<-s.done
	})
}

// SetConnection stores Weaver's URL and key; nil disconnects. A new
// connection, even with the same values, ends a pause a refused key began.
func (s *Syncer) SetConnection(conn *Connection) {
	s.mu.Lock()
	if conn != nil {
		c := *conn
		conn = &c
	}
	s.conn = conn
	s.connGen++
	s.mu.Unlock()
	select {
	case s.connSig <- struct{}{}:
	default:
	}
}

func (s *Syncer) connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn != nil
}

// Launch maps the session's repository and loads its managed dir. With
// Wait > 0 it returns once both finish or Wait runs out, with the dir
// when the repository mapped (the persisted mapping when mapping ran out
// of time). With Wait == 0 it returns the persisted mapping's dir at once
// and queues the map and load. With no connection it changes nothing.
func (s *Syncer) Launch(req LaunchRequest) LaunchResult {
	if !s.connected() {
		s.noConn.Do(func() {
			logger().Info("memory_sync.no_connection", "detail", "no Weaver connection: memory sync is off until Weaver connects")
		})
		return LaunchResult{}
	}
	if req.Wait <= 0 {
		s.enqueue(&launchJob{req: req})
		return s.persisted(req.RepoPath)
	}
	job := &launchJob{req: req, mapped: make(chan string, 1), done: make(chan string, 1)}
	timer := time.NewTimer(req.Wait)
	defer timer.Stop()
	select {
	case s.jobs <- job:
	case <-timer.C:
		return s.persisted(req.RepoPath)
	case <-s.done:
		return s.persisted(req.RepoPath)
	}
	var id string
	select {
	case id = <-job.mapped:
	case <-timer.C:
		return s.persisted(req.RepoPath)
	case <-s.done:
		return s.persisted(req.RepoPath)
	}
	if id == "" {
		return LaunchResult{}
	}
	select {
	case id = <-job.done:
	case <-timer.C:
	case <-s.done:
	}
	return s.result(id)
}

// Hookless warns, when the session's repository maps, that a launch with
// no Loom hooks runs unsynced. It never blocks.
func (s *Syncer) Hookless(req LaunchRequest, reason string) {
	if !s.connected() {
		return
	}
	s.enqueue(hooklessJob{req: req, reason: reason})
}

// Report hands the worker a write in a managed dir (rel is "/"-separated);
// it pushes at once if the content is not what Weaver holds. It never
// blocks: a full queue drops the report, and the poll finds the change.
func (s *Syncer) Report(dir, rel string, a Attribution) error {
	id, ok := s.managedID(dir)
	if !ok {
		return ErrNotManaged
	}
	if !ValidPath(rel) {
		return errNotMemoryFile
	}
	select {
	case s.reports <- reportJob{id: id, rel: rel, a: a}:
	default:
		logger().Warn("memory_sync.report_dropped", "reason", "queue full")
	}
	return nil
}

func (s *Syncer) enqueue(job any) {
	select {
	case s.jobs <- job:
	default:
		logger().Warn("memory_sync.job_dropped", "reason", "queue full")
	}
}

// persisted is the result for a repository's persisted mapping.
func (s *Syncer) persisted(repoPath string) LaunchResult {
	root := physicalRoot(repoPath)
	s.mu.Lock()
	id := s.index[root]
	ok := id != "" && s.managed[id]
	s.mu.Unlock()
	if !ok {
		return LaunchResult{}
	}
	return s.result(id)
}

func (s *Syncer) result(id string) LaunchResult {
	if id == "" {
		return LaunchResult{}
	}
	if !validRepoID(id) {
		return LaunchResult{}
	}
	// The path, not the dir: only the worker creates a managed dir, after
	// it has seen whether the old one went (checkDir). memReal is already
	// resolved, and the worker makes the dir itself, never a link.
	return LaunchResult{Dir: filepath.Join(s.memReal, id)}
}

// repoDir is a repository's managed dir. Every path built from a
// repository ID goes through here, so an ID that is not a safe path
// element never becomes one.
func (s *Syncer) repoDir(id string) (string, error) {
	if !validRepoID(id) {
		return "", errors.New("memory sync: repository ID is not a safe path element")
	}
	return RepoDir(s.o.GlobalDir, id), nil
}

// ensureDir creates a repository's managed dir (0700) and returns it.
func (s *Syncer) ensureDir(id string) (string, error) {
	dir, err := s.repoDir(id)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, stateDirMode); err != nil {
		return "", fmt.Errorf("create managed dir: %w", err)
	}
	return dir, nil
}

// managedID finds the repository whose managed dir dir is, in either
// spelling (as given or symlinks resolved).
func (s *Syncer) managedID(dir string) (string, bool) {
	clean := filepath.Clean(dir)
	parent, id := filepath.Dir(clean), filepath.Base(clean)
	if parent != s.memDir && parent != s.memReal {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return id, s.managed[id]
}

// publish copies the worker's mapping for the methods to read.
func (s *Syncer) publish(index pathIndex, managed map[string]bool) {
	ix := make(pathIndex, len(index))
	for k, v := range index {
		ix[k] = v
	}
	m := make(map[string]bool, len(managed))
	for k := range managed {
		m[k] = true
	}
	s.mu.Lock()
	s.index, s.managed = ix, m
	s.mu.Unlock()
}

// physicalRoot is a repository path with symlinks resolved, the key of
// paths.json; a path that can't be resolved is used cleaned.
func physicalRoot(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

// worker is the one goroutine that owns all sync state: the connection,
// the repository list cache, the mapping, each repository's record,
// refused shas and backoff, and which notices were shown.
type worker struct {
	s       *Syncer
	client  *Client // nil with no connection
	connGen uint64
	// paused is set when Weaver refuses the key (401); a new connection
	// clears it.
	paused  bool
	list    []Repository
	listAt  time.Time // zero: not fetched on this connection
	index   pathIndex
	repos   map[string]*repo // every repository with a readable record
	noticed map[string]bool
}

// repo is one synced repository's state.
type repo struct {
	id string
	st repoState
	// seen caches each file's size, mtime and sha from the last walk, so
	// the poll hashes only what moved.
	seen map[string]seenFile
	// refused holds the sha Weaver refused per path (refusedDelete for a
	// delete), not tried again until the content changes.
	refused  map[string]string
	backoff  time.Duration
	retryAt  time.Time
	loadedAt time.Time
	// dirInfo is the managed dir as the last look found it (checkDir).
	dirInfo os.FileInfo
}

type seenFile struct {
	size int64
	mod  time.Time
	sum  string
}

func newRepo(st repoState) *repo {
	if st.Agreed == nil {
		st.Agreed = map[string]string{}
	}
	return &repo{id: st.RepoID, st: st, seen: map[string]seenFile{}, refused: map[string]string{}}
}

// name is how notices name the repository: its remote, else its ID.
func (r *repo) name() string {
	if r.st.Remote != "" {
		return r.st.Remote
	}
	return "repository " + r.id
}

func newWorker(s *Syncer, index pathIndex) *worker {
	return &worker{s: s, index: index, repos: map[string]*repo{}, noticed: map[string]bool{}}
}

// boot reads every repository record under <GlobalDir>/memory, so the
// poll resumes for sessions restored after a daemon restart. It runs
// before the worker starts.
func (w *worker) boot() {
	entries, err := os.ReadDir(w.s.memDir)
	if err != nil {
		logger().Warn("memory_sync.boot_read_failed", "err", err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == pathIndexName || filepath.Ext(name) != ".json" {
			continue
		}
		id := name[:len(name)-len(".json")]
		if !validRepoID(id) {
			continue
		}
		st, found, err := loadRepoState(w.s.o.GlobalDir, id)
		if err != nil {
			w.unreadable(id, "repository "+id, err)
			continue
		}
		if found {
			w.repos[id] = newRepo(st)
		}
	}
	w.publish()
}

func (w *worker) run() {
	defer close(w.s.done)
	t := time.NewTicker(w.s.o.PollEvery)
	defer t.Stop()
	for {
		select {
		case <-w.s.ctx.Done():
			return
		case <-w.s.connSig:
			w.takeConn()
		case j := <-w.s.jobs:
			w.takeConn()
			switch j := j.(type) {
			case *launchJob:
				w.launch(j)
			case hooklessJob:
				w.hookless(j)
			}
		case rj := <-w.s.reports:
			w.takeConn()
			w.report(rj)
		case <-t.C:
			w.takeConn()
			w.poll()
		}
	}
}

// takeConn adopts the latest SetConnection.
func (w *worker) takeConn() {
	w.s.mu.Lock()
	gen, conn := w.s.connGen, w.s.conn
	w.s.mu.Unlock()
	if gen == w.connGen {
		return
	}
	w.connGen, w.paused, w.list, w.listAt = gen, false, nil, time.Time{}
	for _, r := range w.repos {
		r.backoff, r.retryAt = 0, time.Time{}
	}
	if conn == nil {
		w.client = nil
		return
	}
	w.client = NewClient(*conn, w.s.o.HTTP)
}

// online reports whether Weaver may be called.
func (w *worker) online() bool { return w.client != nil && !w.paused }

func (w *worker) now() time.Time { return w.s.o.Now() }

// call is the context of one Weaver request: Close cancels it.
func (w *worker) call() (context.Context, context.CancelFunc) {
	return context.WithTimeout(w.s.ctx, requestTimeout)
}

func (w *worker) launch(j *launchJob) {
	id := w.mapRepo(j.req, true)
	if j.mapped != nil {
		j.mapped <- id
	}
	if r := w.repos[id]; r != nil {
		w.load(r, j.req)
	}
	if w.repos[id] == nil {
		id = "" // never mapped, or the load found it gone
	}
	if j.done != nil {
		j.done <- id
	}
}

func (w *worker) hookless(j hooklessJob) {
	if w.mapRepo(j.req, false) != "" {
		w.notify(fmt.Sprintf("%s: memory not synced with Weaver: %s", j.req.Title, j.reason))
	}
}

func (w *worker) report(rj reportJob) {
	r := w.repos[rj.id]
	if r == nil || !w.online() || w.now().Before(r.retryAt) {
		return // the poll finds the change once Weaver can take it
	}
	dir, err := w.s.repoDir(r.id)
	if err != nil || !w.checkDir(r, dir) {
		return
	}
	w.syncPath(r, dir, rj.rel, rj.a.meta())
}

// repoFor returns a repository's state, reading or creating its record.
// An unreadable record is warned about and left alone: the repository is
// not synced until it can be read.
func (w *worker) repoFor(id, remote string) (*repo, bool) {
	if r := w.repos[id]; r != nil {
		return r, true
	}
	st, found, err := loadRepoState(w.s.o.GlobalDir, id)
	if err != nil {
		w.unreadable(id, remote, err)
		return nil, false
	}
	if !found {
		st = repoState{RepoID: id, Remote: remote, Agreed: map[string]string{}}
		if err := saveRepoState(w.s.o.GlobalDir, st); err != nil {
			logger().Warn("memory_sync.state_write_failed", "repo", id, "err", err)
			return nil, false
		}
	}
	r := newRepo(st)
	w.repos[id] = r
	w.publish()
	return r, true
}

func (w *worker) save(r *repo) {
	if err := saveRepoState(w.s.o.GlobalDir, r.st); err != nil {
		logger().Warn("memory_sync.state_write_failed", "repo", r.id, "err", err)
	}
}

func (w *worker) saveIndex() {
	if err := savePathIndex(w.s.o.GlobalDir, w.index); err != nil {
		logger().Warn("memory_sync.index_write_failed", "err", err)
	}
	w.publish()
}

func (w *worker) publish() {
	managed := make(map[string]bool, len(w.repos))
	for id := range w.repos {
		managed[id] = true
	}
	w.s.publish(w.index, managed)
}

// notify logs a warning and shows it, on a goroutine of its own: the
// daemon's Notify waits on its event loop, which may be waiting on us.
func (w *worker) notify(text string) {
	logger().Info("memory_sync.notice", "text", text)
	if n := w.s.o.Notify; n != nil {
		go n(text)
	}
}

// notifyOnce shows a warning once per daemon run for its key.
func (w *worker) notifyOnce(key, text string) {
	if w.noticed[key] {
		return
	}
	w.noticed[key] = true
	w.notify(text)
}

func (w *worker) unreadable(id, name string, err error) {
	logger().Warn("memory_sync.state_unreadable", "repo", id, "err", err)
	file := filepath.Join(w.s.memDir, id+".json")
	w.notifyOnce("unreadable\x00"+id, fmt.Sprintf("memory sync: %s can't be read; %s is not synced until it can", file, name))
}
