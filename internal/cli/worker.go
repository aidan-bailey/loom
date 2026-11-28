package cli

import (
	"fmt"

	"github.com/aidan-bailey/loom/core"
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
	cmd := &cobra.Command{
		Use:   "worker",
		Short: "Remote job workers: enroll one with this daemon",
	}
	cmd.AddCommand(newWorkerEnrollCmd())
	return cmd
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
