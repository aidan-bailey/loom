// Package worker is `loom worker`: a process on another Linux machine that
// dials out to the daemon, takes the queue's remote-eligible build jobs one
// at a time, runs each as an unprivileged user in a checkout of the
// submitter's tree, and reports its output and exit back. The job side is
// Linux-only, in the _linux.go files; this file holds what every platform
// builds.
package worker

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// The worker's limits. Tests lower them through the variables job_linux.go
// seeds from them.
const (
	// prepareCap bounds preparing a job (the downloads, the checkout and
	// direnv allow); past it the job is refused.
	prepareCap = 15 * time.Minute
	// spoolCap is the most output a job may spool; past it the job is
	// killed.
	spoolCap = 1 << 30
	// cancelEscalation is how long a cancelled job has between SIGTERM and
	// SIGKILL.
	cancelEscalation = 10 * time.Second
	// lowDisk is the free space, on the work directory's filesystem, under
	// which an idle worker drains and leaves.
	lowDisk = 5 << 30
)

// reconnectGrace is the daemon's own grace (core.WorkerGrace): a worker gone
// that long is retired, and its job requeued. The worker kills its job sooner
// (graceLimit in run_linux.go: this less what the worker needs to notice a
// lost connection), so the two runs of one job never overlap.
const reconnectGrace = 3 * time.Minute

// Options are what `loom worker` gives Run.
type Options struct {
	// Daemon is the daemon's web origin, http(s)://host[:port], as
	// `loom worker enroll` prints it.
	Daemon string
	// Token is the single-use enrollment token. It is needed only when
	// StateDir holds no credential for Daemon.
	Token string
	// NoBootstrap runs jobs as the invoking user and installs nothing.
	NoBootstrap bool
	// StateDir keeps the credential and the output spools. Empty is
	// /var/lib/loom-worker as root and $XDG_STATE_HOME/loom-worker
	// (~/.local/state/loom-worker without it) otherwise.
	StateDir string
	// WorkDir holds the repos' checkouts. Empty is ~/loom-work of the job
	// user.
	WorkDir string
	// Build names this binary. The worker sends it in its join and its
	// hello, and the daemon drains a worker whose build is not its own.
	Build string
}

// ErrUnsupported is what Run returns off Linux, where a worker has no job
// runner: process groups, credentials and the Nix toolchain are Linux's.
var ErrUnsupported = errors.New("workers run only on Linux")

// daemonURL parses the daemon's address: an http or https URL, kept without
// its query, fragment and trailing slash. A path stays, for a daemon served
// behind a prefix.
func daemonURL(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("the daemon address %q is not a URL: %w", s, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("the daemon address %q is not an http or https URL", s)
	}
	u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/"), ""
	return u, nil
}

// connectURL is the worker's WebSocket: the daemon's address with the
// connect route, dialled at ws for an http daemon and wss for an https one.
func connectURL(base *url.URL) string {
	u := base.JoinPath("api", "v1", "worker", "connect")
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	return u.String()
}

// stateDirFor is the state directory for an explicit one, else by who runs
// the worker: /var/lib/loom-worker as root, then $XDG_STATE_HOME's, then the
// home's. It is "" when there is none to name.
func stateDirFor(explicit string, euid int, xdgState, home string) string {
	switch {
	case explicit != "":
		return explicit
	case euid == 0:
		return "/var/lib/loom-worker"
	case xdgState != "":
		return filepath.Join(xdgState, "loom-worker")
	case home != "":
		return filepath.Join(home, ".local", "state", "loom-worker")
	}
	return ""
}
