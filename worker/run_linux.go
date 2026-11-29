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
	"syscall"
	"time"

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

// resolveUser is the user the worker runs its jobs as. Only --no-bootstrap
// has one until the bootstrap that makes loomjob is built (Story 13 replaces
// the second return with a call to it).
func resolveUser(_ context.Context, o Options, _ func(string)) (jobUser, error) {
	if o.NoBootstrap {
		return currentUser()
	}
	return jobUser{}, errors.New("bootstrap failed: not built yet")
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
	held      *heldJob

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
	return &runner{
		o:        o,
		ctx:      ctx,
		base:     base,
		stateDir: dir,
		api:      &http.Client{Timeout: httpLimit, CheckRedirect: noRedirect},
		files:    &http.Client{Timeout: fetchLimit, CheckRedirect: noRedirect},
		starts:   make(chan startResult, 1),
		users:    make(chan userResult, 1),
		progress: make(chan string, 16),
		quit:     make(chan struct{}),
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
// config as root. A directory that isn't a checkout, a hidden one or one git
// can't read is left out, and so is whatever headsLimit cuts off.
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
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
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
