package worker

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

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
		WallSeconds: time.Since(j.started).Seconds(),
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
