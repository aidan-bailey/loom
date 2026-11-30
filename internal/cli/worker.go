package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/worker"
	"github.com/spf13/cobra"
)

// WorkerCmd is `loom worker`: enroll a remote job worker with the daemon, as a
// client of it. main attaches it.
var WorkerCmd = newWorkerCmd()

// enrollReq is the ID of the one request `loom worker enroll` makes, which its
// Reply names.
const enrollReq core.ReqID = 1

// newWorkerCmd builds the `loom worker` command tree: each call is
// independent (tests build one per run).
func newWorkerCmd() *cobra.Command {
	var o worker.Options
	cmd := &cobra.Command{
		Use:   "worker",
		Short: "Run a remote job worker, or enroll one with this daemon",
		Long: "Run a worker on another Linux machine: it joins the daemon at --daemon with the " +
			"single-use token `loom worker enroll` printed (--join), then takes the queue's " +
			"remote-eligible build jobs one at a time and reports each one's output and exit. " +
			"As root it creates the unprivileged user loomjob and installs Nix and direnv for it; " +
			"--no-bootstrap runs jobs as the invoking user and installs nothing. It leaves when it " +
			"has been idle, at its maximum age, on low disk, or when the daemon is upgraded, and " +
			"a Ctrl-C kills its job and stops it.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			return serveWorker(c, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.Daemon, "daemon", "", "the daemon's web origin, as loom worker enroll prints it")
	f.StringVar(&o.Token, "join", "", "the single-use enrollment token (not needed when the state directory holds this daemon's credential)")
	f.BoolVar(&o.NoBootstrap, "no-bootstrap", false, "run jobs as the invoking user and install nothing")
	f.StringVar(&o.StateDir, "state-dir", "", "where the worker keeps its credential and output (default /var/lib/loom-worker as root, else under $XDG_STATE_HOME)")
	f.StringVar(&o.WorkDir, "work-dir", "", "where the worker keeps its checkouts (default ~/loom-work of the job user)")
	cmd.AddCommand(newWorkerEnrollCmd())
	return cmd
}

// Build names this binary the way the daemon's model names its own: main sets
// it to what serve.go gives core.Options.Build. `loom worker` sends it, and
// the daemon drains a worker whose build is not exactly its own.
var Build string

// workerRun, workerOS, workerEUID and workerNotify are what `loom worker`
// asks of Run, of the machine and of the signals. Tests replace them.
var (
	workerRun    = worker.Run
	workerOS     = runtime.GOOS
	workerEUID   = os.Geteuid
	workerNotify = signal.NotifyContext
)

// serveWorker runs the worker until Run returns. It refuses off Linux first,
// then without root unless --no-bootstrap, then without --daemon. An
// interrupt, SIGTERM or SIGHUP cancels Run's context, which kills the
// worker's job; the signals are handed back to the default at the first one,
// so that a second Ctrl-C ends the process while the kill waits.
func serveWorker(c *cobra.Command, o worker.Options) error {
	switch {
	case workerOS != "linux":
		return worker.ErrUnsupported
	case !o.NoBootstrap && workerEUID() != 0:
		return errors.New("run as root, or pass --no-bootstrap")
	case o.Daemon == "":
		return errors.New("--daemon is required: the daemon's web origin, as loom worker enroll prints it")
	}
	o.Build = Build
	ctx := c.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := workerNotify(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	go func() {
		<-ctx.Done()
		stop()
	}()
	err := workerRun(ctx, o)
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(c.ErrOrStderr(), "loom worker: stopped; a job it was running, if any, was killed")
		return nil
	}
	return err
}

func newWorkerEnrollCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "enroll",
		Short: "Make a single-use token that lets a worker join this daemon",
		Long: "Make a token for a worker you start by hand on another machine. It works once, " +
			"for ten minutes; at most four wait at once. The web app must have an origin " +
			"(loom web enable), which the worker dials. The daemon keeps only a hash of the token.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			out := c.OutOrStdout()
			return withDaemon(c, func(d *client) error {
				d.EnrollWorker(enrollReq)
				r, err := d.awaitReply(enrollReq)
				switch {
				case err != nil:
					return err
				case r.Err != nil:
					return r.Err
				}
				e := r.Enrollment
				fmt.Fprintf(out, "Enrollment token (single use, expires %s): %s\n", e.Expires.Local().Format("15:04"), e.Token)
				fmt.Fprintf(out, "On the worker, as root: loom worker --daemon %s --join %s\n", e.Origin, e.Token)
				return nil
			})
		},
	}
}
