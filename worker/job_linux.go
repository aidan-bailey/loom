package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

// jobUser is the account a job runs as: loomjob once the worker has
// bootstrapped, or the current user under --no-bootstrap. A job's environment
// and credential are built from it.
type jobUser struct {
	Name string
	UID  uint32
	GID  uint32
	Home string
}

// currentUser is the user this process runs as, the job user of
// --no-bootstrap. A user the passwd database lacks (a build sandbox) is named
// by its ID, and its home is $HOME's.
func currentUser() (jobUser, error) {
	uid, gid := os.Geteuid(), os.Getegid()
	u := jobUser{Name: strconv.Itoa(uid), UID: uint32(uid), GID: uint32(gid)}
	if found, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		u.Name, u.Home = found.Username, found.HomeDir
	}
	if u.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return jobUser{}, fmt.Errorf("find the home directory of user %d: %w", uid, err)
		}
		u.Home = home
	}
	return u, nil
}

// spoolFile is the name of a job's spooled output in its spool directory.
const spoolFile = "output.log"

// spool is a job's output on disk: the job's pipe is copied into it, and the
// daemon's chunks are read back out of it at any offset, so a dropped
// connection loses nothing. It stops taking bytes at its limit.
type spool struct {
	path  string
	limit int64
	// onStop, when set, is called once, with the reason, when the spool
	// can take no more: the job is then killed. It is set before the job
	// starts and never changed.
	onStop func(reason string)

	mu      sync.Mutex
	f       *os.File
	size    int64
	stopped bool
}

// newSpool creates dir (0700) and an empty spool in it. It refuses a spool
// that already exists: appending to or truncating another run's output would
// hand the daemon bytes that are not this job's.
func newSpool(dir string, limit int64) (*spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the spool directory: %w", err)
	}
	path := filepath.Join(dir, spoolFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create the spool: %w", err)
	}
	return &spool{path: path, limit: limit, f: f}, nil
}

// Write appends p, up to the limit. It never fails the copier that feeds it:
// past the limit, or after a write has failed, it takes the bytes and drops
// them, so the job's pipe keeps draining while the job is being stopped.
func (s *spool) Write(p []byte) (int, error) {
	s.mu.Lock()
	reason := ""
	if !s.stopped {
		keep := p
		if room := s.limit - s.size; int64(len(keep)) > room {
			keep = keep[:room]
			reason = "the log spool is full"
		}
		n, err := s.f.Write(keep)
		s.size += int64(n)
		if err != nil {
			reason = "the log spool failed: " + err.Error()
		}
		s.stopped = reason != ""
	}
	s.mu.Unlock()
	if reason != "" && s.onStop != nil {
		s.onStop(reason)
	}
	return len(p), nil
}

// Size is the number of bytes spooled so far.
func (s *spool) Size() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.size
}

// Output returns at most maxLen bytes of the spool from offset: an empty
// slice, and no error, at or past the end. It works while the spool is
// written and after it is closed.
func (s *spool) Output(offset int64, maxLen int) ([]byte, error) {
	if offset < 0 {
		return nil, fmt.Errorf("the output offset %d is negative", offset)
	}
	size := s.Size()
	if maxLen <= 0 || offset >= size {
		return []byte{}, nil
	}
	buf := make([]byte, min(int64(maxLen), size-offset))
	f, err := os.Open(s.path)
	if err != nil {
		return nil, fmt.Errorf("read the spool: %w", err)
	}
	defer f.Close()
	if _, err := f.ReadAt(buf, offset); err != nil {
		return nil, fmt.Errorf("read the spool: %w", err)
	}
	return buf, nil
}

// close closes the file the job's output was written to.
func (s *spool) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f.Close()
}

// isCurrent reports whether u is the user and the group this process runs
// as, the case that needs no credential and no chown.
func (u jobUser) isCurrent() bool {
	return int(u.UID) == os.Geteuid() && int(u.GID) == os.Getegid()
}

// credential is what a child needs to run as u: nil for this process's own
// user, since a non-root process that sets a credential fails at setgroups,
// and otherwise u's IDs with no supplementary groups.
func (u jobUser) credential() *syscall.Credential {
	if u.isCurrent() {
		return nil
	}
	return &syscall.Credential{Uid: u.UID, Gid: u.GID}
}

// baseEnv is the part of a job's environment that comes from the job user:
// its home, name and shell (the passwd database's shell is not read; sh is
// what the repo's scripts get), a PATH with the Nix profile first, a UTF-8
// locale and a temp directory.
func baseEnv(u jobUser) []string {
	return []string{
		"HOME=" + u.Home,
		"USER=" + u.Name,
		"LOGNAME=" + u.Name,
		"SHELL=/bin/sh",
		"PATH=" + jobPath(u),
		"LANG=C.UTF-8",
		"TMPDIR=/tmp",
	}
}

// jobPath is the PATH of a job: the job user's Nix profile and the default
// profile first, then the system's.
func jobPath(u jobUser) string {
	return strings.Join([]string{
		filepath.Join(u.Home, ".nix-profile", "bin"),
		"/nix/var/nix/profiles/default/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	}, ":")
}

// jobEnv is a job's whole environment: the job user's base, then the offer's
// entries, then loom's parallelism hints for cpus, which sched.Hints adds only
// where the environment lacks them, as for a local job: a RUST_TEST_THREADS=1
// the submitter exported for a serial suite stays, and LOOM_JOB is the job's
// own. Nothing comes from this process's own environment: the worker runs as
// root, with a credential and tunnel settings the repo's build scripts must
// never see.
func jobEnv(u jobUser, o wire.Offer, cpus int) []string {
	env := append(baseEnv(u), o.Env...)
	return sched.Hints(env, cpus, sched.JobID(o.Job))
}

// outputDrain is how long after a job's process ends its output pipe may
// stay open, held by a daemon the job started (sccache's), before the worker
// stops reading it.
const outputDrain = 2 * time.Second

// jobRun is one job on the worker: its process, its spooled output and, once
// it has ended, its exit. Its methods are safe to call from any goroutine;
// Exit is valid once Done is closed.
type jobRun struct {
	offer wire.Offer
	spool *spool
	cmd   *exec.Cmd
	done  chan struct{}
	exit  wire.Exit // set before done is closed

	mu         sync.Mutex
	pid        int
	started    time.Time
	reaped     bool          // settle has run: the leader is about to be reaped, and no signal goes to its group any more
	stopping   bool          // a stop has begun; the first one decides the reason
	reason     string        // why the worker stopped the job, for Exit's Error
	killed     bool          // SIGKILL has been sent to the group
	killedc    chan struct{} // closed with the first SIGKILL: a stopped job's leader stays unreaped until then
	escalation *time.Timer
	capTimer   *time.Timer
}

// launch starts argv in dir as u, with env as its whole environment and its
// output going to sp, and returns the running job. A command that cannot
// start is a job that has already ended, with the shim's code 127 and the
// reason in Exit's Error. The job leads its own session and process group.
func launch(u jobUser, dir string, argv, env []string, sp *spool, o wire.Offer) *jobRun {
	j := &jobRun{offer: o, spool: sp, done: make(chan struct{}), killedc: make(chan struct{})}
	path, err := sched.ResolveCommand(argv[0], env, dir)
	if err != nil {
		return j.failed(err)
	}
	j.cmd = &exec.Cmd{
		Path:        path,
		Args:        argv,
		Dir:         dir,
		Env:         env,
		Stdout:      sp,
		Stderr:      sp,
		WaitDelay:   outputDrain,
		SysProcAttr: &syscall.SysProcAttr{Setsid: true, Credential: u.credential()},
	}
	// The lock is held from before the start until the pid is known, so a
	// stop that the output copiers call at once never sees a zero pid.
	j.mu.Lock()
	sp.onStop = j.stop
	err = j.cmd.Start()
	if err == nil {
		j.pid = j.cmd.Process.Pid
		j.started = time.Now()
	}
	j.mu.Unlock()
	if err != nil {
		return j.failed(err)
	}
	go j.wait()
	return j
}

// failed ends a job that could not start.
func (j *jobRun) failed(err error) *jobRun {
	_ = j.spool.close()
	j.mu.Lock()
	j.reaped = true // nothing is left to signal
	j.mu.Unlock()
	j.exit = wire.Exit{Job: j.offer.Job, Attempt: j.offer.Attempt, Code: 127, Error: err.Error()}
	close(j.done)
	return j
}

// wait is the job's life after its start: it waits for the leader to end
// without reaping it, settles the group, reaps the leader and lets the output
// finish spooling, and then publishes the exit.
func (j *jobRun) wait() {
	waitUntilExited(j.pid)
	ended := time.Now() // the job's runtime ends with its leader, not with the settling below
	reason := j.settle()

	waitErr := j.cmd.Wait()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		// A process the job started kept the output pipe open; the job
		// itself ended cleanly.
		waitErr = nil
	}
	_ = j.spool.close()
	ex := sched.ExitOf(j.cmd.ProcessState, waitErr)
	j.exit = wire.Exit{
		Job:         j.offer.Job,
		Attempt:     j.offer.Attempt,
		Code:        ex.Code,
		Signal:      ex.Signal,
		MaxRSSKB:    ex.MaxRSSKB,
		CPUSeconds:  ex.CPUSeconds,
		WallSeconds: ended.Sub(j.started).Seconds(),
		Error:       ex.Error,
	}
	if reason != "" {
		j.exit.Error = reason
	}
	close(j.done)
}

// Output returns at most maxLen bytes of the job's output from offset: an
// empty slice, and no error, at or past the end. It works after the job is
// done.
func (j *jobRun) Output(offset int64, maxLen int) ([]byte, error) {
	return j.spool.Output(offset, maxLen)
}

// Size is the number of bytes of output spooled so far.
func (j *jobRun) Size() int64 { return j.spool.Size() }

// Done is closed once the job's process has ended and its output is spooled.
func (j *jobRun) Done() <-chan struct{} { return j.done }

// Exit is how the job ended: valid once Done is closed.
func (j *jobRun) Exit() wire.Exit { return j.exit }

// signalGroup and escalateAfter are seams: a test records the signals sent,
// and lowers the escalation from its 10 s.
var (
	signalGroup   = sched.SignalGroup
	escalateAfter = cancelEscalation
)

// waitUntilExited blocks until the process pid has ended, without reaping it.
// Until it is reaped its ID cannot name another process, which is what makes
// a signal to its group the job's: sched.SignalGroup leaves that proof to its
// caller. A wait that fails any other way is as good as an end: nothing is
// signalled after it.
func waitUntilExited(pid int) {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}

// Cancel sends SIGTERM to the job's process group, and SIGKILL to the whole
// group escalateAfter later, whether or not the leader has died of the
// SIGTERM. A job that has been reaped, or is already being stopped, is left
// alone.
func (j *jobRun) Cancel() { j.stop("") }

// stop ends the job. Only the first stop acts, and its reason, when it has
// one, is what Exit's Error says. The group is signalled only while the
// leader is unreaped: afterwards its ID may belong to another process.
func (j *jobRun) stop(reason string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.reaped || j.stopping {
		return
	}
	j.stopping, j.reason = true, reason
	_ = signalGroup(j.pid, syscall.SIGTERM) // an error here is a group already gone
	j.escalation = time.AfterFunc(escalateAfter, j.kill)
}

// kill sends SIGKILL to the job's whole group, the leader's zombie included,
// unless the leader has been reaped.
func (j *jobRun) kill() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.reaped {
		return
	}
	j.killLocked()
}

// killLocked sends SIGKILL to the group and records it; j.mu is held.
func (j *jobRun) killLocked() {
	_ = signalGroup(j.pid, syscall.SIGKILL)
	if !j.killed {
		j.killed = true
		close(j.killedc)
	}
}

// settle is what the group is owed once its leader has ended and before the
// leader is reaped, which is what keeps the group's ID from naming another
// process. After a stop it waits for the SIGKILL the escalation sends, so a
// member that traps or ignores SIGTERM does not outlive the job into the next
// one; after a normal end it sends that SIGKILL itself, to whatever the job
// left running in its group. From here on nothing is signalled. It returns
// the stop's reason, "" for a job that ended by itself.
func (j *jobRun) settle() string {
	j.mu.Lock()
	if j.stopping {
		j.mu.Unlock()
		<-j.killedc
		j.mu.Lock()
	}
	defer j.mu.Unlock()
	if !j.killed {
		j.killLocked()
	}
	j.reaped = true
	for _, t := range []*time.Timer{j.escalation, j.capTimer} {
		if t != nil {
			t.Stop()
		}
	}
	return j.reason
}

// armCap ends the job when jobCap has passed since begin, with the reason
// the cap gives. A jobCap of zero or less is no cap, and a job that has
// ended is not capped.
func (j *jobRun) armCap(jobCap time.Duration, begin time.Time) {
	if jobCap <= 0 {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.reaped {
		return
	}
	reason := "the job passed the " + capText(jobCap) + " cap"
	j.capTimer = time.AfterFunc(time.Until(begin.Add(jobCap)), func() { j.stop(reason) })
}

// capText writes a cap as the daemon's notes do: 90m, not 1h30m0s.
func capText(d time.Duration) string {
	switch {
	case d%time.Minute == 0:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d%time.Second == 0:
		return strconv.Itoa(int(d/time.Second)) + "s"
	}
	return d.String()
}

// chown hands path to u, unless u is this process's own user.
func (u jobUser) chown(path string) error {
	if u.isCurrent() {
		return nil
	}
	return os.Lchown(path, int(u.UID), int(u.GID))
}

// ensureWorkDir makes workDir, with any parents, when it is absent and hands
// it to u. A directory that exists is left as it is.
func (u jobUser) ensureWorkDir(workDir string) error {
	if _, err := os.Stat(workDir); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	return u.chown(workDir)
}

// The worker's limits as variables, which tests lower.
var (
	prepareLimit       = prepareCap
	spoolLimit   int64 = spoolCap
)

// The names the daemon gives a snapshot's parts; the worker keeps them under
// the same ones.
const (
	bundleName = "head.bundle"
	patchName  = "changes.patch"
)

// validateOffer refuses an offer whose paths would leave the work directory
// or the checkout, or that names nothing to run.
func validateOffer(o wire.Offer) error {
	switch {
	case len(o.Argv) == 0:
		return errors.New("the offer has no command")
	case o.Repo == "" || o.Repo == "." || o.Repo == ".." || strings.ContainsAny(o.Repo, "/\x00"):
		return fmt.Errorf("the repo key %q is not one path element", o.Repo)
	case o.Folder != "" && !filepath.IsLocal(filepath.FromSlash(o.Folder)):
		return fmt.Errorf("the folder %q is not inside the checkout", o.Folder)
	}
	return nil
}

// startJob prepares o and starts it (stateDir is the worker's state directory,
// where allowTraverse stops changing modes): under prepareLimit it makes workDir,
// fetches the snapshot's parts through fetch into a fresh directory beside
// the spool (sourceDir) that the job user can enter but not write, applies
// them to the checkout <workDir>/<o.Repo> as the job user and runs direnv
// allow there. It then runs o's argv as u in the offer's folder,
// in its own process group, with the environment jobEnv builds. startJob
// blocks until the process has started; an error means the job is refused and
// its text is the reason. ctx bounds preparing only: a running job ends by
// Cancel, by jobCap, whose clock starts at this call, or by the spool's limit.
//
// fetch is given no context, so it must bound its own time: when the cap or
// ctx ends preparing, startJob stops waiting for it, and removes the download
// directory once it has returned.
func startJob(ctx context.Context, u jobUser, stateDir string, workDir string, spoolDir string, o wire.Offer, jobCap time.Duration, fetch func(part string, dst string) error) (*jobRun, error) {
	begin := time.Now()
	if err := validateOffer(o); err != nil {
		return nil, err
	}
	workDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("resolve the work directory: %w", err)
	}
	checkout := filepath.Join(workDir, o.Repo)
	dir := filepath.Join(checkout, filepath.FromSlash(o.Folder))

	pctx, cancel := context.WithTimeout(ctx, prepareLimit)
	defer cancel()
	if err := prepareCheckout(pctx, u, stateDir, workDir, sourceDir(spoolDir), checkout, dir, o, fetch); err != nil {
		return nil, preparingErr(ctx, pctx, err)
	}
	env := jobEnv(u, o, runtime.NumCPU())
	direnv, note := direnvFor(pctx, u, env, checkout, dir)
	if err := pctx.Err(); err != nil {
		return nil, preparingErr(ctx, pctx, err)
	}

	sp, err := newSpool(spoolDir, spoolLimit)
	if err != nil {
		return nil, err
	}
	if note != "" {
		_, _ = sp.Write([]byte(note + "\n"))
	}
	argv := o.Argv
	if direnv != "" {
		argv = append([]string{direnv, "exec", dir}, argv...)
	}
	run := launch(u, dir, argv, env, sp, o)
	run.armCap(jobCap, begin)
	return run, nil
}

// preparingErr is the refusal for a failed step of preparing: the cap's, the
// caller's cancellation, or the step's own error.
func preparingErr(parent, pctx context.Context, err error) error {
	if perr := pctx.Err(); perr != nil {
		if parent.Err() != nil {
			return fmt.Errorf("preparing was cancelled: %w", parent.Err())
		}
		return fmt.Errorf("preparing took longer than %s: %w", prepareLimit, perr)
	}
	return err
}

// prepareCheckout makes the work directory, brings the checkout to o's
// snapshot and checks that the offer's folder is in it.
func prepareCheckout(ctx context.Context, u jobUser, stateDir, workDir, srcDir, checkout, dir string, o wire.Offer, fetch func(part string, dst string) error) error {
	if err := u.ensureWorkDir(workDir); err != nil {
		return fmt.Errorf("make the work directory: %w", err)
	}
	if err := fetchAndApply(ctx, u, stateDir, workDir, srcDir, checkout, o, fetch); err != nil {
		return err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("the folder %q is not in the checkout", o.Folder)
	}
	return nil
}

// sourceDir is where a job's snapshot parts are downloaded: a directory beside
// its spool, under the worker's state directory and never under the work
// directory, which the job user writes and the worker (root) must not trust.
func sourceDir(spoolDir string) string { return spoolDir + ".src" }

// fetchAndApply downloads the snapshot's parts into srcDir, applies them to
// the checkout as the job user, and removes what it downloaded. srcDir is made
// fresh with Mkdir, so a path that already exists (a link the job user planted
// there included) is refused rather than written through; the worker makes
// every part itself, and the job user can enter the directory and read a part
// by name but not list or write it. It removes only the files and the
// directory it made, by name, and never a tree.
func fetchAndApply(ctx context.Context, u jobUser, stateDir, workDir, srcDir, checkout string, o wire.Offer, fetch func(part string, dst string) error) error {
	if err := os.MkdirAll(filepath.Dir(srcDir), 0o700); err != nil {
		return fmt.Errorf("make the download directory: %w", err)
	}
	if err := os.Mkdir(srcDir, 0o700); err != nil {
		return fmt.Errorf("make the download directory: %w", err)
	}
	type part struct{ name, dst string }
	snap := remote.Snapshot{Commit: o.Commit, Patch: filepath.Join(srcDir, patchName)}
	var parts []part
	if o.Bundle {
		snap.Bundle = filepath.Join(srcDir, bundleName)
		parts = append(parts, part{"bundle", snap.Bundle})
	}
	parts = append(parts, part{"patch", snap.Patch})
	// A fetch that preparing stopped waiting for may still be writing its part:
	// the removal waits for it, on a goroutine, so startJob still returns at
	// the cap and the part is not left behind, or recreated into a directory
	// that is gone.
	var abandoned <-chan struct{}
	defer func() {
		remove := func() {
			for _, p := range parts {
				_ = os.Remove(p.dst)
			}
			_ = os.Remove(srcDir)
		}
		if abandoned == nil {
			remove()
			return
		}
		go func() {
			<-abandoned
			remove()
		}()
	}()
	if !u.isCurrent() {
		// The job user's git reads the parts by path: it needs to pass
		// through every directory above them, and no more.
		if err := allowTraverse(u, srcDir, stateDir); err != nil {
			return fmt.Errorf("let the job user reach the downloads: %w", err)
		}
	}
	for _, p := range parts {
		returned, err := fetchWithin(ctx, fetch, p.name, p.dst)
		if err != nil {
			abandoned = returned
			return fmt.Errorf("fetch the %s: %w", p.name, err)
		}
		if err := shareFile(p.dst); err != nil {
			return fmt.Errorf("share the %s with the job user: %w", p.name, err)
		}
	}
	return remote.ApplySnapshot(ctx, checkout, snap, asJobUser(u, workDir))
}

// shareFile makes a part the worker downloaded readable by everyone, through
// the open file: it opens path without following a link, checks that it is a
// regular file of this process's own user, and changes the mode on the
// descriptor. The job user can then read the part, and cannot replace or edit
// it: the file is not theirs and the directory is not theirs to write.
func shareFile(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is not a regular file the worker wrote", path)
	}
	return unix.Fchmod(fd, 0o644)
}

// allowTraverse lets the job user u reach a part by path: it walks up from dir
// to the root, and each directory must be one u can pass through (the execute
// bit for its owner when u owns it, else for its group when u's group does,
// else for others). The bit lets a user pass through a directory, not list or
// write it. A directory at or below stop that lacks the bit for others and is
// this process's own gets it; nothing above stop is ever changed, and a
// directory u cannot pass through, there or below stop, refuses the job with
// its name. When u is this process's own user (--no-bootstrap) no mode is
// changed and nothing is refused. dir and stop are resolved first, and each
// directory is opened without following a link and changed through the open
// descriptor.
func allowTraverse(u jobUser, dir, stop string) error {
	if int(u.UID) == os.Geteuid() {
		return nil
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	stop, err = filepath.EvalSymlinks(stop)
	if err != nil {
		return err
	}
	for {
		if err := openToTraverse(u, dir, within(dir, stop)); err != nil {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// within reports whether dir is stop or below it.
func within(dir, stop string) bool {
	rel, err := filepath.Rel(stop, dir)
	return err == nil && filepath.IsLocal(rel)
}

// openToTraverse checks that u can pass through the directory dir, and when it
// cannot and mayChange is set and the directory is this process's own, adds the
// execute bit for others.
func openToTraverse(u jobUser, dir string, mayChange bool) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if mayChange && st.Mode&0o001 == 0 && int(st.Uid) == os.Geteuid() {
		return unix.Fchmod(fd, st.Mode&0o7777|0o001)
	}
	bit := uint32(0o001)
	switch {
	case st.Uid == u.UID:
		bit = 0o100
	case st.Gid == u.GID:
		bit = 0o010
	}
	if st.Mode&bit != 0 {
		return nil
	}
	if mayChange {
		return fmt.Errorf("%s is not the worker's and others cannot enter it", dir)
	}
	return fmt.Errorf("%s is above the worker's state directory and the job user cannot enter it", dir)
}

// fetchWithin runs fetch and stops waiting for it when ctx ends. The fetch
// itself is not interrupted: when ctx ends first, the channel it returns is
// closed once the fetch has returned, and is nil when the fetch has.
func fetchWithin(ctx context.Context, fetch func(part string, dst string) error, part, dst string) (<-chan struct{}, error) {
	res := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		res <- fetch(part, dst)
	}()
	select {
	case err := <-res:
		return nil, err
	case <-ctx.Done():
		return returned, ctx.Err()
	}
}

// asJobUser is the prep that runs a git command as u: the command's
// environment becomes u's base, with the locale pins GitCommand put on it and
// what the caller appended after them (GIT_OPTIONAL_LOCKS, GIT_INDEX_FILE)
// kept, and its credential u's. The worker's own HOME and XDG_* variables
// would send git to config the job user cannot read, and a root git in a
// checkout the job user can write would run that user's .git/config as root.
// A command with no working directory gets workDir, since the worker's own
// may be unreadable to u. For another user git is the one the job's own PATH
// finds, not the one GitCommand found on the worker's: a git that lives only
// in the job user's Nix profile, or somewhere the job user cannot enter,
// would fail every prepare.
func asJobUser(u jobUser, workDir string) func(*exec.Cmd) {
	return func(c *exec.Cmd) {
		// GitCommand's environment ends with LC_MESSAGES=C; whatever follows
		// it was appended by the caller.
		split := len(c.Env)
		for i := len(c.Env) - 1; i >= 0; i-- {
			if c.Env[i] == "LC_MESSAGES=C" {
				split = i + 1
				break
			}
		}
		var pins []string
		for _, e := range c.Env[:split] {
			if strings.HasPrefix(e, "LC_") {
				pins = append(pins, e)
			}
		}
		c.Env = append(append(baseEnv(u), pins...), c.Env[split:]...)
		if cred := u.credential(); cred != nil {
			c.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
			if path, err := sched.ResolveCommand("git", baseEnv(u), workDir); err == nil {
				c.Path, c.Err = path, nil
			}
		}
		if c.Dir == "" {
			c.Dir = workDir
		}
	}
}

// direnvFor decides whether the job runs under direnv exec. It does when
// direnv is on the job's PATH and the folder, or a parent up to the checkout,
// holds an .envrc, and direnv allow, run as the job user, succeeds. It
// returns direnv's path then. A machine with no direnv, or a folder with no
// .envrc, gets "" and no note: the job may never use either. A failing
// direnv allow gets "" and the note for the job's output, since direnv exec on
// a blocked .envrc would only fail the job.
func direnvFor(ctx context.Context, u jobUser, env []string, checkout, dir string) (path, note string) {
	if !hasEnvrc(checkout, dir) {
		return "", ""
	}
	path, err := sched.ResolveCommand("direnv", env, dir)
	if err != nil {
		return "", ""
	}
	cmd := exec.CommandContext(ctx, path, "allow")
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: u.credential()}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.Join(strings.Fields(string(out)), " ")
		if msg == "" {
			msg = err.Error()
		}
		return "", "loom worker: direnv allow: " + msg
	}
	return path, ""
}

// hasEnvrc reports whether dir, or a parent of it up to the checkout, holds
// an .envrc.
func hasEnvrc(checkout, dir string) bool {
	for d := dir; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(filepath.Join(d, ".envrc")); err == nil && fi.Mode().IsRegular() {
			return true
		}
		if d == checkout || d == filepath.Dir(d) {
			return false
		}
	}
}
