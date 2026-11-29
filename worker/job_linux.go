package worker

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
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
