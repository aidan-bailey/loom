package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
)

// lockFile and spoolsDir are what the state directory holds besides the
// credentials (credentialPathFor): the file the running worker holds a lock
// on, and a directory per job holding its output.
const (
	lockFile  = "worker.lock"
	spoolsDir = "spool"
)

// httpLimit bounds a join request; fetchLimit bounds one download of a
// snapshot's part; headsLimit bounds reading every checkout's commit for a
// hello, which the daemon waits ten seconds for (workerHelloWait) before it
// closes the connection, so the scan gets half of that at most: a scan that
// runs out of time is left out of the hello. Tests do not change them.
var (
	httpLimit  = 30 * time.Second
	fetchLimit = 10 * time.Minute
	headsLimit = 5 * time.Second
)

// resolve, lookupUser and diskFree are the seams tests replace: the job user
// the worker runs as, the loomjob account of an earlier run, and the free
// bytes of the filesystem holding a directory.
var (
	resolve    = resolveUser
	lookupUser = lookupJobUser
	diskFree   = freeBytes
)

// resolveUser is the user the worker runs its jobs as: the invoking user
// under --no-bootstrap, and otherwise loomjob, which bootstrap creates with
// Nix and direnv. A bootstrap failure's text, `bootstrap failed: <reason>`,
// is returned as it is: Run sends it as its leaving reason.
func resolveUser(ctx context.Context, o Options, progress func(string)) (jobUser, error) {
	if o.NoBootstrap {
		return currentUser()
	}
	return bootstrapNow(ctx, progress)
}

// lookupJobUser is the account loomjob when it exists, which says where the
// checkouts of an earlier run are before this one has bootstrapped.
func lookupJobUser() (jobUser, bool) {
	found, err := user.Lookup("loomjob")
	if err != nil {
		return jobUser{}, false
	}
	uid, uerr := strconv.ParseUint(found.Uid, 10, 32)
	gid, gerr := strconv.ParseUint(found.Gid, 10, 32)
	if uerr != nil || gerr != nil {
		return jobUser{}, false
	}
	return jobUser{Name: found.Username, UID: uint32(uid), GID: uint32(gid), Home: found.HomeDir}, true
}

// freeBytes is the space available to this process on the filesystem that
// holds dir.
func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("read the free space of %s: %w", dir, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// memBytes is the machine's memory, or 0 when it can't be read.
func memBytes() int64 {
	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err != nil {
		return 0
	}
	return int64(si.Totalram) * int64(si.Unit)
}

// arch is the worker's GOOS/GOARCH, the form the daemon checks a join's
// arch in.
func arch() string { return runtime.GOOS + "/" + runtime.GOARCH }

// credentialPathFor is the file the credential for daemon is kept in: one
// per daemon address, so a join with one daemon never replaces what another's
// credential file holds.
func credentialPathFor(stateDir, daemon string) string {
	sum := sha256.Sum256([]byte(daemon))
	return filepath.Join(stateDir, "credential-"+hex.EncodeToString(sum[:8])+".json")
}

// storedCredential is what the state directory keeps between runs: the
// worker's ID and its credential for one daemon.
type storedCredential struct {
	Daemon     string    `json:"daemon"`
	Worker     string    `json:"worker"`
	Credential string    `json:"credential"`
	Joined     time.Time `json:"joined"`
}

// loadCredential reads the credential kept at path for daemon. It says false
// for no file, and an error for a file it can't read or parse, or one that
// names another daemon: that one is left alone, since the daemon may still
// honour what it holds.
func loadCredential(path, daemon string) (storedCredential, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return storedCredential{}, false, nil
	}
	if err != nil {
		return storedCredential{}, false, fmt.Errorf("read the stored credential: %w", err)
	}
	var c storedCredential
	if err := json.Unmarshal(raw, &c); err != nil || c.Credential == "" {
		return storedCredential{}, false, fmt.Errorf("the stored credential %s is not valid: remove it, then join again", path)
	}
	if c.Daemon != daemon {
		return storedCredential{}, false, fmt.Errorf("the stored credential %s is for %s, not %s: remove it, then join again", path, c.Daemon, daemon)
	}
	return c, true, nil
}

// saveCredential writes c to path at mode 0600, atomically.
func saveCredential(path string, c storedCredential) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the credential: %w", err)
	}
	if err := config.AtomicWriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("store the credential: %w", err)
	}
	return nil
}

// runner is one worker's life: Run's state across connections. Only the
// goroutine that runs Run touches the loop's state; the goroutines it starts
// answer on the channels.
type runner struct {
	o        Options
	ctx      context.Context
	base     *url.URL
	stateDir string
	cred     storedCredential
	api      *http.Client
	files    *http.Client
	lock     *os.File

	// What the loop knows.
	welcome   wire.Welcome
	ageAt     time.Time
	idleAt    time.Time
	diskAt    time.Time
	draining  string
	user      jobUser
	haveUser  bool
	resolving bool
	userErr   error

	// resolveCtx is the context the goroutine that resolves the job user runs
	// under: Run cancels it, and then waits on resolved, on every way out, so
	// a bootstrap step does not outlive Run.
	resolveCtx    context.Context
	resolveCancel context.CancelFunc
	resolved      chan struct{}
	held          *heldJob

	// What the goroutines the loop starts answer on.
	starts   chan startResult
	users    chan userResult
	progress chan string
	quit     chan struct{}
}

// heldJob is the job the worker runs, or has output or an exit the daemon has
// not settled for. The worker keeps it, and its spool, until the daemon does.
type heldJob struct {
	ref wire.JobRef
	// spoolDir holds the job's output.
	spoolDir string
	// cancel ends preparing; it is nil once the job runs.
	cancel context.CancelFunc
	// run is nil while the job is preparing.
	run *jobRun
	// cancelled says a cancel arrived while the job was preparing.
	cancelled bool
	// acked is how much of the output the daemon has acknowledged.
	acked int64
	// spoolErr is why the spool could not be read, once it failed: the job
	// was stopped for it, and its exit says so.
	spoolErr string
}

// startResult is what the goroutine that prepares a job answers: the job, or
// why it was refused.
type startResult struct {
	h   *heldJob
	run *jobRun
	err error
}

// userResult is what the goroutine that resolves the job user answers.
type userResult struct {
	user jobUser
	err  error
}

// finished reports whether run's process has ended and its output is
// spooled.
func finished(run *jobRun) bool {
	select {
	case <-run.Done():
		return true
	default:
		return false
	}
}

// running reports whether the job's process has started and not ended, and
// ended that it has ended and its output is spooled. A job still preparing is
// neither.
func (j *heldJob) running() bool { return j.run != nil && !finished(j.run) }

func (j *heldJob) ended() bool { return j.run != nil && finished(j.run) }

// held is the job as a hello reports it.
func (j *heldJob) held() *wire.Held {
	h := &wire.Held{Job: j.ref.Job, Attempt: j.ref.Attempt}
	if j.run == nil {
		return h
	}
	h.Offset = j.run.Size()
	if finished(j.run) {
		exit := j.run.Exit()
		h.Done = &exit
	}
	return h
}

// newRunner is a runner for o: the daemon's address and the state directory
// are settled here, and nothing is touched on disk.
func newRunner(ctx context.Context, o Options) (*runner, error) {
	base, err := daemonURL(o.Daemon)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	dir := stateDirFor(o.StateDir, os.Geteuid(), os.Getenv("XDG_STATE_HOME"), home)
	if dir == "" {
		return nil, errors.New("can't tell where to keep the worker's state: pass --state-dir")
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve the state directory: %w", err)
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	rctx, rcancel := context.WithCancel(ctx)
	return &runner{
		o:             o,
		ctx:           ctx,
		resolveCtx:    rctx,
		resolveCancel: rcancel,
		resolved:      make(chan struct{}),
		base:          base,
		stateDir:      dir,
		api:           &http.Client{Timeout: httpLimit, CheckRedirect: noRedirect},
		files:         &http.Client{Timeout: fetchLimit, CheckRedirect: noRedirect},
		starts:        make(chan startResult, 1),
		users:         make(chan userResult, 1),
		progress:      make(chan string, 16),
		quit:          make(chan struct{}),
	}, nil
}

func (r *runner) credentialPath() string { return credentialPathFor(r.stateDir, r.base.String()) }

// forgetCredential removes the stored credential: the worker has left the
// pool, or the daemon no longer honours it.
func (r *runner) forgetCredential() {
	if err := os.Remove(r.credentialPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.For("worker").Warn("worker.credential_remove_failed", "err", err)
	}
}

// lockState takes an exclusive lock on a file in the state directory, which
// the worker holds until it releases it or its process ends, and refuses
// while another worker holds it. The file is never removed: a lock is on the
// file's inode, so a recreated file would let two workers hold one.
func lockState(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the state directory's lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another loom worker is using the state directory %s: stop it, or pass another --state-dir", dir)
		}
		return nil, fmt.Errorf("lock the state directory: %w", err)
	}
	return f, nil
}

// release gives up the state directory's lock. It does nothing when the
// runner holds none, so Run and tests may call it again.
func (r *runner) release() {
	if r.lock != nil {
		_ = r.lock.Close()
		r.lock = nil
	}
}

// start makes the state directory, takes its lock (so no spool of a live
// worker is cleared), clears the spools an earlier worker left, and finds
// the credential: the stored one for this daemon, or a join with the token,
// whose answer is stored. A start that fails holds no lock.
func (r *runner) start(ctx context.Context) (err error) {
	if err := os.MkdirAll(r.stateDir, 0o700); err != nil {
		return fmt.Errorf("make the state directory: %w", err)
	}
	if r.lock, err = lockState(r.stateDir); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			r.release()
		}
	}()
	clearSpools(filepath.Join(r.stateDir, spoolsDir))
	cred, ok, err := loadCredential(r.credentialPath(), r.base.String())
	if err != nil {
		return err
	}
	if !ok {
		if r.o.Token == "" {
			return errors.New("no stored credential for this daemon: pass --join <token> (loom worker enroll makes one)")
		}
		if cred, err = r.join(ctx); err != nil {
			return err
		}
		if err := saveCredential(r.credentialPath(), cred); err != nil {
			return err
		}
	}
	r.cred = cred
	return nil
}

// join trades the enrollment token for a worker ID and a credential.
func (r *runner) join(ctx context.Context) (storedCredential, error) {
	body, err := json.Marshal(wire.JoinRequest{Token: r.o.Token, Build: r.o.Build, Arch: arch()})
	if err != nil {
		return storedCredential{}, fmt.Errorf("encode the join request: %w", err)
	}
	u := r.base.JoinPath("api", "v1", "worker", "join")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return storedCredential{}, fmt.Errorf("join the daemon: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.api.Do(req)
	if err != nil {
		return storedCredential{}, fmt.Errorf("join the daemon: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return storedCredential{}, fmt.Errorf("join the daemon: %w", daemonError(resp))
	}
	var jr wire.JoinResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, wire.MaxFrame)).Decode(&jr); err != nil {
		return storedCredential{}, fmt.Errorf("join the daemon: read its answer: %w", err)
	}
	if jr.Worker == "" || jr.Credential == "" {
		return storedCredential{}, errors.New("join the daemon: its answer names no worker or credential")
	}
	return storedCredential{Daemon: r.base.String(), Worker: jr.Worker, Credential: jr.Credential, Joined: time.Now().UTC()}, nil
}

// daemonError is a refusal from the daemon: its status and the text of its
// {"error": …} body.
func daemonError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := strings.TrimSpace(string(raw))
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && body.Error != "" {
		msg = body.Error
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return fmt.Errorf("the daemon answered %d: %s", resp.StatusCode, msg)
}

// fetcher is the callback startJob downloads a snapshot's parts with: it
// fetches part ("bundle" or "patch") of o's job and attempt into dst, as the
// worker, with its credential. ctx ends the download. The worker is root when
// it bootstraps, and dst lies in the directory startJob made for it, which
// the job user can't write, so each part is created there anew
// (O_CREATE|O_EXCL|O_NOFOLLOW: one already there, or a link, is refused and
// never written through). A part stays owned by the worker, mode 0600:
// startJob makes it readable to the job user (shareFile) before it applies it.
func (r *runner) fetcher(ctx context.Context, o wire.Offer) func(part string, dst string) error {
	return func(part string, dst string) error {
		u := r.base.JoinPath("api", "v1", "worker", "jobs", strconv.FormatInt(o.Job, 10), "source")
		u.RawQuery = url.Values{"attempt": {strconv.Itoa(o.Attempt)}, "part": {part}}.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+r.cred.Credential)
		resp, err := r.files.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return daemonError(resp)
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, resp.Body); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	}
}

// removeSpool removes a job's spool: each file in dir, by name, and then dir.
// It never removes a tree, so a directory the worker did not make stays, and
// an absent dir is not an error.
func removeSpool(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
	_ = os.Remove(dir)
}

// clearSpools removes every job's spool under root, which a restarted worker
// holds no job for. Files that are not spool directories are left.
func clearSpools(root string) {
	jobs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, j := range jobs {
		if j.IsDir() {
			removeSpool(filepath.Join(root, j.Name()))
		}
	}
}

// knownUser is the job user when the worker can tell before it has resolved
// one: the one it resolved, the current user under --no-bootstrap, or loomjob
// when that account already exists.
func (r *runner) knownUser() (jobUser, bool) {
	switch {
	case r.haveUser:
		return r.user, true
	case r.o.NoBootstrap:
		u, err := currentUser()
		return u, err == nil
	}
	return lookupUser()
}

// workDir is the directory of the checkouts, "" when it isn't known yet: the
// Options' one, else the job user's ~/loom-work.
func (r *runner) workDir() string {
	if r.o.WorkDir != "" {
		return r.o.WorkDir
	}
	if u, ok := r.knownUser(); ok {
		return filepath.Join(u.Home, "loom-work")
	}
	return ""
}

// diskDir is the nearest existing directory of the work directory (or of the
// state directory, when that isn't known), whose filesystem the disk check
// reads.
func (r *runner) diskDir() string {
	dir := r.workDir()
	if dir == "" {
		dir = r.stateDir
	}
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

// heads is the commit the worker holds for each checkout in its work
// directory, read as the job user, and none while no job user is known: a git
// run as root over a tree the job user owns would run that user's repository
// config as root. A directory that isn't a checkout or one git can't read is
// left out (a hidden name is no reason: a repo key can be one), and so is whatever headsLimit cuts off.
func (r *runner) heads(ctx context.Context) []wire.RepoHead {
	dir := r.workDir()
	if dir == "" {
		return nil
	}
	u, ok := r.knownUser()
	if !ok {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	prep := asJobUser(u, dir)
	ctx, cancel := context.WithTimeout(ctx, headsLimit)
	defer cancel()
	var heads []wire.RepoHead
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		commit, err := remote.HeldCommit(ctx, filepath.Join(dir, e.Name()), prep)
		if err != nil || commit == "" {
			continue
		}
		heads = append(heads, wire.RepoHead{Repo: e.Name(), Commit: commit})
	}
	return heads
}

// hello is the worker's first frame on every connection: what it is, what it
// holds, and the job it still has.
func (r *runner) hello(ctx context.Context) wire.Hello {
	h := wire.Hello{
		Build:    r.o.Build,
		Arch:     arch(),
		CPUs:     runtime.NumCPU(),
		MemBytes: memBytes(),
		Heads:    r.heads(ctx),
	}
	if free, err := diskFree(r.diskDir()); err == nil {
		h.DiskFreeBytes = free
	}
	if j := r.held; j != nil {
		h.Held = j.held()
	}
	return h
}

// The connection's timings. Tests lower them.
var (
	dialWait   = 15 * time.Second
	writeWait  = 10 * time.Second
	pingEvery  = 20 * time.Second
	pongWait   = 10 * time.Second
	pollEvery  = 200 * time.Millisecond
	resumeWait = 2 * time.Second
	killWait   = 15 * time.Second
)

// welcomeUnit is what the seconds of a welcome count in; a test shrinks it.
var welcomeUnit = time.Second

// The reconnecting worker's timings: its backoff between attempts, how long
// the daemon may stay away before the worker gives up, and how often it reads
// the disk. The daemon retires a worker after reconnectGrace from when it
// noticed the loss, and the worker's own clock starts later: a ping that goes
// unanswered takes pingEvery plus pongWait to notice, and a dial dialWait to
// fail. So graceLimit is shorter by those, and the worker has killed its job
// by the time the daemon requeues it. Tests lower them.
var (
	backoffStart = time.Second
	backoffMax   = 30 * time.Second
	graceLimit   = reconnectGrace - (pingEvery + pongWait + dialWait)
	diskEvery    = 5 * time.Second
)

// frameBuffer is how many decoded frames wait for the loop.
const frameBuffer = 64

// The close codes the daemon ends a worker's connection with.
const (
	closeReplaced websocket.StatusCode = 4102
	closeBadFrame websocket.StatusCode = 4103
	closeRevoked  websocket.StatusCode = 4104
)

var (
	// errRefused is the daemon answering the connect request with 401 or 403.
	errRefused = errors.New("the daemon refused the credential")

	// errRevoked is what Run returns when the daemon stops honouring the
	// credential.
	errRevoked = errors.New("the daemon no longer accepts this worker's credential (it was revoked or has expired): its stored copy is removed; run loom worker enroll for a new token")

	// errReplaced is what Run returns for a connection the daemon replaced.
	errReplaced = errors.New("another worker process joined with this credential, so this one left")

	// errBadFrame is what Run returns when the daemon closes the connection
	// for a frame it did not understand.
	errBadFrame = errors.New("the daemon did not understand a frame this worker sent")
)

// stopRun is the error that ends Run: err is what Run returns, nil for a
// worker that left on purpose. Any other error from a session is a lost
// connection.
type stopRun struct{ err error }

func (s *stopRun) Error() string {
	if s.err == nil {
		return "the worker left"
	}
	return s.err.Error()
}

func (s *stopRun) Unwrap() error { return s.err }

// Run is the worker's life. It joins the daemon with o.Token unless the state
// directory holds a credential for it, connects, sends its hello and its
// state, gets its job user, and serves the daemon's orders until it leaves:
// it returns nil for a worker that left on purpose (the idle timeout, its
// maximum age, low disk, a drain), the error that ended it otherwise, and
// ctx's error once ctx is cancelled, having sent nothing. Whatever ends it, a
// job it holds is killed first: the job leads its own session, so nothing else
// would end it.
func Run(ctx context.Context, o Options) error {
	r, err := newRunner(ctx, o)
	if err != nil {
		return err
	}
	defer r.release()
	defer close(r.quit)
	defer r.stopResolve()
	defer r.killJob()
	if err := r.start(ctx); err != nil {
		return err
	}
	return r.loop(ctx)
}

// loop connects and serves, and connects again when the connection is lost,
// after a backoff that doubles from backoffStart to backoffMax. It ends for
// a worker that left, a credential the daemon refuses, a cancelled ctx (which
// wins), and a daemon that has been away for graceLimit: past that the daemon
// has retired the worker. The clock and the backoff restart only when a
// connection got its welcome, so a daemon that closes every connection at
// once, or a tunnel that drops each one, does not keep the worker redialling
// for ever. Run kills the job on its way out, whatever ended it.
func (r *runner) loop(ctx context.Context) error {
	lostAt := time.Now()
	delay := backoffStart
	for {
		conn, err := r.dial(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errRefused):
			r.forgetCredential()
			return errRevoked
		case err == nil:
			stop, welcomed, serr := r.serve(ctx, conn)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if stop {
				return serr
			}
			if welcomed {
				lostAt, delay = time.Now(), backoffStart
			}
		default:
			log.For("worker").Warn("worker.dial_failed", "err", err)
		}
		wait := min(delay, graceLimit-time.Since(lostAt))
		if wait <= 0 {
			return r.lost()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		delay = min(delay*2, backoffMax)
	}
}

// lost is the end of Run for a daemon that stayed away for graceLimit. The
// credential is kept, since a daemon that comes back may still honour it.
func (r *runner) lost() error {
	return fmt.Errorf("the daemon has been unreachable for %s: the worker left", graceLimit)
}

// dial opens the worker's WebSocket with the credential as its bearer. A 401
// or 403 is errRefused.
func (r *runner) dial(ctx context.Context) (*websocket.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, dialWait)
	defer cancel()
	conn, resp, err := websocket.Dial(dctx, connectURL(r.base), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + r.cred.Credential}},
	})
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return nil, errRefused
		}
		return nil, err
	}
	return conn, nil
}

// killJob kills the job the worker holds, and waits (up to killWait) for it to
// end. A job still preparing is cancelled, and one it had just started is
// killed too. Run defers it, so every way out of Run goes through it.
func (r *runner) killJob() {
	j := r.held
	if j == nil {
		return
	}
	if j.cancel != nil {
		j.cancel()
	}
	if j.run == nil {
		select {
		case res := <-r.starts:
			j.run = res.run
		case <-time.After(killWait):
		}
	}
	if j.run != nil {
		j.run.kill()
		select {
		case <-j.run.Done():
		case <-time.After(killWait):
		}
	}
}

// stopResolve ends the goroutine that resolves the job user, if one runs, and
// waits for it: its bootstrap step leads its own process group, so nothing
// else would end it, and it would run on as the job user after Run returned.
// The cancel kills the step's group; the wait is bounded by the step's
// WaitDelay. Run defers it, so every way out of Run goes through it.
func (r *runner) stopResolve() {
	r.resolveCancel()
	if r.resolving {
		<-r.resolved
	}
}

// startResolve gets the job user on a goroutine, so the connection goes on
// answering pings through a bootstrap. Its progress and its answer reach the
// loop on r.progress and r.users.
func (r *runner) startResolve() {
	if r.resolving {
		return
	}
	r.resolving = true
	go func() {
		defer close(r.resolved)
		u, err := resolve(r.resolveCtx, r.o, func(msg string) {
			select {
			case r.progress <- msg:
			default:
			}
		})
		select {
		case r.users <- userResult{user: u, err: err}:
		case <-r.quit:
		}
	}()
}

// session is one connection: the loop that serves it and the goroutines that
// read and ping it.
type session struct {
	r    *runner
	conn *websocket.Conn
	ctx  context.Context

	// frames carries what the daemon sent, decoded, until the read loop ends
	// and closes it; readErr says why.
	frames  chan wire.Frame
	readErr error

	// inflight says a chunk waits for its ack, exitSent that the exit has
	// gone, synced that the daemon has said what it holds of the held job,
	// and doneSeen that the loop has seen the job end. resumeBy is when a
	// reconnected worker stops waiting for that.
	inflight bool
	exitSent bool
	synced   bool
	doneSeen bool
	resumeBy time.Time
	// welcomed says the daemon has sent its welcome on this connection.
	welcomed bool
}

// serve runs one connection until it ends. It reports whether Run is over,
// whether the daemon said welcome on the connection, and what Run then returns
// (a connection that was only lost has a nil error).
func (r *runner) serve(ctx context.Context, conn *websocket.Conn) (bool, bool, error) {
	cctx, cancel := context.WithCancel(ctx)
	s := &session{
		r:        r,
		conn:     conn,
		ctx:      cctx,
		frames:   make(chan wire.Frame, frameBuffer),
		synced:   r.held == nil,
		resumeBy: time.Now().Add(resumeWait),
	}
	conn.SetReadLimit(wire.MaxFrame)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.read()
	}()
	go func() {
		defer wg.Done()
		s.ping()
	}()
	err := s.run()
	cancel()
	_ = conn.CloseNow()
	wg.Wait()
	var st *stopRun
	if errors.As(err, &st) {
		return true, s.welcomed, st.err
	}
	return false, s.welcomed, nil
}

// read decodes the daemon's frames into s.frames, and closes it when the
// connection ends. A frame it can't decode (one of a newer build) is skipped:
// the connection goes on.
func (s *session) read() {
	defer close(s.frames)
	for {
		typ, data, err := s.conn.Read(s.ctx)
		if err != nil {
			s.readErr = err
			return
		}
		if typ != websocket.MessageText {
			log.For("worker").Warn("worker.frame_skipped", "why", "not a text message")
			continue
		}
		f, err := wire.Decode(data)
		if err != nil {
			log.For("worker").Warn("worker.frame_skipped", "err", err)
			continue
		}
		select {
		case s.frames <- f:
		case <-s.ctx.Done():
			s.readErr = s.ctx.Err()
			return
		}
	}
}

// ping pings the daemon every pingEvery and ends the connection when it
// doesn't answer in pongWait: a connection the network dropped silently.
func (s *session) ping() {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(s.ctx, pongWait)
		err := s.conn.Ping(pctx)
		cancel()
		if err != nil {
			_ = s.conn.CloseNow()
			return
		}
	}
}

// run is the loop: it sends the opening frames, then handles one event at a
// time. It returns a *stopRun to end Run, ctx's error for a cancelled ctx,
// and any other error for a connection that failed.
func (s *session) run() error {
	r := s.r
	if err := s.open(); err != nil {
		return err
	}
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		var err error
		var runDone <-chan struct{}
		if j := r.held; j != nil && j.run != nil && !s.doneSeen {
			runDone = j.run.Done()
		}
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case f, ok := <-s.frames:
			if !ok {
				return s.closed()
			}
			err = s.handle(f)
		case res := <-r.users:
			err = s.userReady(res)
		case msg := <-r.progress:
			err = s.sendState(wire.StateBootstrapping, msg)
		case res := <-r.starts:
			err = s.started(res)
		case <-runDone:
			s.doneSeen = true
			err = s.pump()
		case <-tick.C:
			err = s.tick()
		}
		if err != nil {
			return err
		}
	}
}

// closed is the error for a connection whose read loop has ended: a daemon's
// close that Run must not retry through, or a lost connection.
func (s *session) closed() error {
	switch websocket.CloseStatus(s.readErr) {
	case closeRevoked:
		s.r.forgetCredential()
		return &stopRun{err: errRevoked}
	case closeReplaced:
		return &stopRun{err: errReplaced}
	case closeBadFrame:
		return &stopRun{err: errBadFrame}
	}
	return s.readErr
}

// send writes one frame under writeWait.
func (s *session) send(f wire.Frame) error {
	b, err := wire.Encode(f)
	if err != nil {
		return &stopRun{err: fmt.Errorf("the worker built a frame it can't send: %w", err)}
	}
	ctx, cancel := context.WithTimeout(s.ctx, writeWait)
	defer cancel()
	return s.conn.Write(ctx, websocket.MessageText, b)
}

// clip cuts a reason to a size a frame can carry.
func clip(s string) string {
	if len(s) > 1024 {
		s = strings.ToValidUTF8(s[:1024], "")
	}
	return s
}

func (s *session) sendState(state, reason string) error {
	return s.send(wire.Frame{Type: wire.TypeState, State: &wire.State{State: state, Reason: clip(reason)}})
}

// announce says what the worker is now: bootstrapping, draining, or idle.
// A worker with a job says nothing: the daemon knows its assignment.
func (s *session) announce() error {
	r := s.r
	switch {
	case !r.haveUser:
		return s.sendState(wire.StateBootstrapping, "")
	case r.draining != "":
		return s.sendState(wire.StateDraining, r.draining)
	case r.held == nil:
		return s.sendState(wire.StateIdle, "")
	}
	return nil
}

// open sends the hello and the state a connection opens with, and starts
// getting the job user when the worker doesn't have one.
func (s *session) open() error {
	r := s.r
	hello := r.hello(s.ctx)
	if err := s.send(wire.Frame{Type: wire.TypeHello, Hello: &hello}); err != nil {
		return err
	}
	if r.userErr != nil {
		return s.leave(r.userErr.Error(), r.userErr)
	}
	r.startResolve()
	if err := s.announce(); err != nil {
		return err
	}
	if j := r.held; j != nil && j.running() {
		return s.send(startedFrame(j.ref))
	}
	return nil
}

// leave tells the daemon the worker is leaving, closes the connection and
// forgets the credential. It returns the *stopRun that ends Run with cause.
// When Run's context is cancelled it says nothing and returns the context's
// error: that is not a worker leaving on purpose.
func (s *session) leave(reason string, cause error) error {
	if err := s.r.ctx.Err(); err != nil {
		return err
	}
	_ = s.send(wire.Frame{Type: wire.TypeLeaving, Leaving: &wire.Reason{Reason: clip(reason)}})
	_ = s.conn.Close(websocket.StatusNormalClosure, "leaving")
	s.r.forgetCredential()
	return &stopRun{err: cause}
}

// leaveIfDrained leaves when the worker is draining and holds no job.
func (s *session) leaveIfDrained() error {
	r := s.r
	if r.draining != "" && r.held == nil {
		return s.leave(r.draining, nil)
	}
	return nil
}

// drain makes the worker stop taking jobs, for reason. It tells the daemon
// when the worker decided so itself (announce), and leaves at once when it
// holds no job.
func (s *session) drain(reason string, announce bool) error {
	r := s.r
	if r.draining == "" {
		r.draining = reason
		if announce {
			if err := s.sendState(wire.StateDraining, reason); err != nil {
				return err
			}
		}
	}
	return s.leaveIfDrained()
}

// userReady is the job user arriving: the worker is idle, or leaves with why
// it can't be.
func (s *session) userReady(res userResult) error {
	r := s.r
	if res.err != nil {
		r.userErr = res.err
		return s.leave(res.err.Error(), res.err)
	}
	for {
		select {
		case <-r.progress:
			continue
		default:
		}
		break
	}
	r.user, r.haveUser = res.user, true
	r.idleAt = time.Now()
	if r.draining != "" {
		return s.leaveIfDrained()
	}
	return s.sendState(wire.StateIdle, "")
}

// handle is one frame of the daemon's.
func (s *session) handle(f wire.Frame) error {
	r := s.r
	switch f.Type {
	case wire.TypeWelcome:
		s.welcomed = true
		r.welcome = *f.Welcome
		r.ageAt = time.Time{}
		if secs := r.welcome.MaxAgeSecs; secs > 0 {
			r.ageAt = time.Now().Add(time.Duration(secs) * welcomeUnit)
		}
		return nil
	case wire.TypeDrain:
		reason := "the daemon asked the worker to leave"
		if f.Drain.Reason != "" {
			reason = f.Drain.Reason
		}
		return s.drain(reason, false)
	case wire.TypeOffer:
		return s.offered(*f.Offer)
	case wire.TypeAck:
		return s.acked(*f.Ack)
	case wire.TypeCancel:
		if j := r.held; j != nil && j.ref == *f.Cancel {
			return s.cancelJob()
		}
		return nil
	default:
		return nil
	}
}

// tick is the loop's clock: it sends what output the job has made, and takes
// the worker out of the pool when it is time: at its maximum age or on low
// disk it drains (a job it holds is finished first), and on the idle timeout
// it leaves.
func (s *session) tick() error {
	if err := s.pump(); err != nil {
		return err
	}
	r := s.r
	if r.haveUser && r.draining == "" {
		now := time.Now()
		switch {
		case !r.ageAt.IsZero() && !now.Before(r.ageAt):
			return s.drain("the worker reached its maximum age", true)
		case r.diskLow(now):
			return s.drain("the work directory is low on disk", true)
		case r.held == nil && r.idleLimit() > 0 && !r.idleAt.IsZero() && now.Sub(r.idleAt) >= r.idleLimit():
			return s.leave("the worker was idle for too long", nil)
		}
	}
	return s.leaveIfDrained()
}

// idleLimit is how long the worker may go without a job, from the welcome;
// zero is no limit.
func (r *runner) idleLimit() time.Duration {
	return time.Duration(r.welcome.IdleTimeoutSecs) * welcomeUnit
}

// diskLow reads the free space of the work directory's filesystem, at most
// once in diskEvery, and says whether it is under lowDisk.
func (r *runner) diskLow(now time.Time) bool {
	if now.Sub(r.diskAt) < diskEvery {
		return false
	}
	r.diskAt = now
	free, err := diskFree(r.diskDir())
	return err == nil && free < lowDisk
}

func acceptedFrame(ref wire.JobRef) wire.Frame {
	return wire.Frame{Type: wire.TypeAccepted, Accepted: &ref}
}

func startedFrame(ref wire.JobRef) wire.Frame {
	return wire.Frame{Type: wire.TypeStarted, Started: &ref}
}

func refusedFrame(ref wire.JobRef, reason string) wire.Frame {
	return wire.Frame{Type: wire.TypeRefused, Refused: &wire.Refused{Job: ref.Job, Attempt: ref.Attempt, Reason: clip(reason)}}
}

// refuse declines an offer when the worker holds no job for it, and says what
// the worker is, so the daemon knows whether to offer again.
func (s *session) refuse(ref wire.JobRef, reason string) error {
	if err := s.send(refusedFrame(ref, reason)); err != nil {
		return err
	}
	return s.announce()
}

// offered is an offer from the daemon. The worker runs one job at a time. An
// offer it already holds is the daemon repeating itself: it is answered again
// and starts nothing. An offer for another job while the held one is still
// running or preparing is refused. While the held one has finished, the offer
// means the daemon has settled that job's exit (it offers only to a worker it
// has freed, and its ack may still be on the way): the worker drops the
// finished job and its spool, and takes the offer. A draining worker takes no
// new job: it refuses the offer with the drain's reason, and leaves once it
// holds nothing.
func (s *session) offered(o wire.Offer) error {
	r := s.r
	ref := wire.JobRef{Job: o.Job, Attempt: o.Attempt}
	if j := r.held; j != nil {
		if j.ref == ref {
			if err := s.send(acceptedFrame(ref)); err != nil {
				return err
			}
			if j.running() {
				return s.send(startedFrame(ref))
			}
			return nil
		}
		if !j.ended() {
			reason := fmt.Sprintf("the worker still holds job %d", j.ref.Job)
			if r.draining != "" {
				reason = r.draining
			}
			return s.send(refusedFrame(ref, reason))
		}
		s.forget()
	}
	if r.draining != "" {
		if err := s.send(refusedFrame(ref, r.draining)); err != nil {
			return err
		}
		return s.leaveIfDrained()
	}
	if !r.haveUser {
		return s.refuse(ref, "the worker is still bootstrapping")
	}
	return s.accept(o)
}

// accept takes an offer: the job is held from now on, and prepared and
// started on a goroutine, whose answer reaches the loop on r.starts.
func (s *session) accept(o wire.Offer) error {
	r := s.r
	ref := wire.JobRef{Job: o.Job, Attempt: o.Attempt}
	ctx, cancel := context.WithCancel(r.ctx)
	h := &heldJob{
		ref:      ref,
		spoolDir: filepath.Join(r.stateDir, spoolsDir, fmt.Sprintf("%d-%d", o.Job, o.Attempt)),
		cancel:   cancel,
	}
	r.held, r.idleAt = h, time.Time{}
	s.inflight, s.exitSent, s.synced, s.doneSeen = false, false, true, false
	u, workDir := r.user, r.workDir()
	jobCap := time.Duration(r.welcome.JobCapSecs) * welcomeUnit
	fetch := r.fetcher(ctx, o)
	go func() {
		run, err := startJob(ctx, u, r.stateDir, workDir, h.spoolDir, o, jobCap, fetch)
		select {
		case r.starts <- startResult{h: h, run: run, err: err}:
		case <-r.quit:
			if run != nil {
				run.kill()
			}
		}
	}()
	return s.send(acceptedFrame(ref))
}

// started is the answer of the goroutine that prepared a job: the job runs, or
// it was refused (and a job cancelled while it prepared is dropped without a
// word).
func (s *session) started(res startResult) error {
	j := s.r.held
	if j != res.h {
		if res.run != nil {
			res.run.kill()
		}
		return nil
	}
	j.cancel()
	j.cancel = nil
	if res.err != nil {
		ref, cancelled := j.ref, j.cancelled
		s.forget()
		if !cancelled {
			if err := s.send(refusedFrame(ref, res.err.Error())); err != nil {
				return err
			}
		}
		return s.afterDrop()
	}
	j.run = res.run
	if j.cancelled {
		j.run.Cancel()
	}
	return s.send(startedFrame(j.ref))
}

// acked is an ack from the daemon: the output it holds up to an offset, which
// is where the next chunk starts, or with Exit the job's exit as well, which
// ends the job here. An ack for a job the worker doesn't hold is ignored.
func (s *session) acked(a wire.Ack) error {
	j := s.r.held
	if j == nil || j.ref != (wire.JobRef{Job: a.Job, Attempt: a.Attempt}) {
		return nil
	}
	if a.Exit {
		return s.cancelJob()
	}
	j.acked, s.inflight, s.synced = a.Offset, false, true
	return s.pump()
}

// cancelJob is the daemon saying the job is over: a finished job is dropped,
// a running one is stopped (its exit is reported as usual), and one still
// preparing has its preparation cancelled.
func (s *session) cancelJob() error {
	j := s.r.held
	switch {
	case j.run == nil:
		j.cancelled = true
		j.cancel()
	case finished(j.run):
		s.forget()
		return s.afterDrop()
	default:
		j.run.Cancel()
	}
	return nil
}

// forget drops the held job and its spool, and the worker's idle clock starts.
func (s *session) forget() {
	r := s.r
	removeSpool(r.held.spoolDir)
	r.held, r.idleAt = nil, time.Now()
	s.inflight, s.exitSent, s.doneSeen = false, false, false
}

// afterDrop says what the worker is once a job is gone: idle, or gone
// itself when it was draining.
func (s *session) afterDrop() error {
	if s.r.draining != "" {
		return s.leaveIfDrained()
	}
	return s.announce()
}

// pump sends the job's next chunk, or its exit. It sends one chunk at a time,
// each waiting for its ack, so the daemon's last ack is always where to resume
// from; the exit goes only once no output is left to acknowledge. A worker
// that has just reconnected sends nothing until the daemon has said what it
// holds, or resumeWait has passed.
func (s *session) pump() error {
	j := s.r.held
	if j == nil || j.run == nil || s.inflight {
		return nil
	}
	if !s.synced && time.Now().Before(s.resumeBy) {
		return nil
	}
	ended := finished(j.run)
	out, err := j.run.Output(j.acked, wire.MaxChunk)
	if err != nil {
		// The output can't be read, so it can't be reported: log it once, stop
		// the job, and send its exit (whose error says why) once it has ended,
		// so the daemon settles the job rather than waiting on it for ever.
		if j.spoolErr == "" {
			j.spoolErr = "reading the job's output failed: " + err.Error()
			log.For("worker").Warn("worker.spool_unreadable", "job", j.ref.Job, "attempt", j.ref.Attempt, "err", err)
			j.run.stop(j.spoolErr)
		}
		if !ended || s.exitSent {
			return nil
		}
		out = nil
	}
	switch {
	case len(out) > 0:
		s.inflight = true
		return s.send(wire.Frame{Type: wire.TypeChunk, Chunk: &wire.Chunk{Job: j.ref.Job, Attempt: j.ref.Attempt, Offset: j.acked, Data: out}})
	case ended && !s.exitSent:
		s.exitSent = true
		exit := j.run.Exit()
		if j.spoolErr != "" && exit.Error == "" {
			exit.Error = j.spoolErr
		}
		return s.send(wire.Frame{Type: wire.TypeExit, Exit: &exit})
	}
	return nil
}
