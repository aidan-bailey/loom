// Package worker is `loom worker`: a process on another Linux machine that
// dials out to the daemon, takes the queue's remote-eligible build jobs one
// at a time, runs each as an unprivileged user in a checkout of the
// submitter's tree, and reports its output and exit back. The job side is
// Linux-only, in the _linux.go files; this file holds what every platform
// builds.
package worker

import "time"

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
