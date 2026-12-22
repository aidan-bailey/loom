package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/spf13/cobra"
)

// enclosingSession names the tmux session this process runs in; tests
// replace it.
var enclosingSession = tmux.EnclosingSessionName

// newSessionLandCmd is `land`: it asks the daemon to fast-forward the
// workspace's local base branch to the session's branch (Core.Land), and
// prints where the base is. What needs no daemon is refused before the join
// (checkLanding).
func newSessionLandCmd(workspace *string) *cobra.Command {
	var (
		id   uint64
		head string
	)
	cmd := &cobra.Command{
		Use:   "land <title>",
		Short: "Fast-forward the workspace's local base branch to a session's branch; nothing is pushed",
		Long: "Fast-forward this machine's copy of the workspace's base branch to the session's branch. Nothing is pushed.\n\n" +
			"The session must be running, its worktree clean and its branch ahead of the base: merge the base into it first when it is behind. " +
			"Where the base is checked out, that checkout must have no uncommitted changes, and an untracked or ignored file of yours " +
			"that the branch tracks is never overwritten. A refusal changes nothing.\n\n" +
			"--head names the commit you mean, by its full SHA: a branch whose tip is another commit is refused. " +
			"Inside loom it is required. Note the SHA when you test and pass it as it is: a \"$(git rev-parse HEAD)\" here names whatever is newest.\n\n" +
			"Where the base is checked out its post-merge hook runs, so an error from the fast-forward itself " +
			"(\"fast-forward <base> at ...\", after a slow hook) may come after the base moved: look before you repeat. " +
			"An interrupt ends the wait, not the landing.\n\n" +
			"To land a commit on origin's base branch once its checks pass, use loom land-queue add.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			loomErrors(c)
			if err := checkLanding(head, c.Flags().Changed("head")); err != nil {
				return err
			}
			// An interrupt ends the wait (await), not the landing.
			ctx, stop := signal.NotifyContext(c.Context(), os.Interrupt)
			defer stop()
			c.SetContext(ctx)
			return withDaemon(c, func(d *client) error {
				_, v, err := d.resolveWorkspace(*workspace)
				if err != nil {
					return err
				}
				s, err := findSession(d.Views(v.ID), args[0], core.InstanceID(id))
				if err != nil {
					return fmt.Errorf("%s: %w", v.Label, err)
				}
				if err := d.checkHeadIsRead(s, head); err != nil {
					return err
				}
				// A landing can't be called back, so an interrupt from before
				// it was asked for (while the daemon starts) asks for none.
				if d.ctx.Err() != nil {
					return errors.New("interrupted: nothing was sent, so nothing landed")
				}
				reply, err := d.requestReply(func(req core.ReqID) { d.Land(s.ID, head, req) })
				switch {
				case errors.Is(err, context.Canceled):
					return errors.New("stopped waiting: the landing was sent and may still move the workspace's base branch")
				case err != nil:
					return err
				}
				landed := reply.Landing
				if landed.Already {
					fmt.Fprintf(c.OutOrStdout(), "%q is already on %s in %s; nothing changed\n", s.Title, landed.Base, v.Label)
					return nil
				}
				fmt.Fprintf(c.OutOrStdout(), "Landed %q on %s at %s in %s (nothing was pushed)\n", s.Title, landed.Base, landed.Head, v.Label)
				if v.Settings.LandQueueEnabled() {
					fmt.Fprintf(d.errOut, "note: this workspace has a land queue, so %s here now holds commits origin lacks, until they reach it\n", landed.Base)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&head, "head", "", "The full SHA of the commit to land; refused when the branch's tip is another (required inside loom)")
	cmd.Flags().Uint64Var(&id, "id", 0, "The session's ID (loom session list --json), when several share the title")
	return cmd
}

// checkLanding refuses, with exit 2 and before anything is sent, a landing
// nobody asked for, a --head (given) that is no full SHA, the empty one
// included, and a missing one inside loom.
func checkLanding(head string, given bool) error {
	for _, name := range []string{envAgentRole, envFlowRun, config.EnvDaemonChild} {
		if os.Getenv(name) != "" {
			return &ExitError{Code: exitUsage, Msg: "nobody asked for this landing: loom session land doesn't run in a flow agent, a flow run or a command the daemon runs"}
		}
	}
	switch {
	case given && !git.IsFullSHA(head):
		return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("--head takes a full commit SHA, not %q", head)}
	case !given && insideLoom():
		return &ExitError{Code: exitUsage, Msg: `inside loom, land names the commit to land: pass --head with the full SHA you tested (note it when you test; "$(git rev-parse HEAD)" names whatever is newest)`}
	}
	return nil
}

// insideLoom reports whether loom launched this process (launchedByLoom) or
// one of loom's tmux sessions holds it: Aider, Codex and a Claude without
// loom's mod get none of the variables. A tmux that can't name the session
// counts as inside.
func insideLoom() bool {
	if _, set := launchedByLoom(); set {
		return true
	}
	if os.Getenv("TMUX") == "" {
		return false
	}
	name, err := enclosingSession()
	return err != nil || name == "" || strings.HasPrefix(name, tmux.TmuxPrefix) || strings.HasPrefix(name, tmux.LegacyTmuxPrefix)
}

// checkHeadIsRead refuses to send head to a daemon that may ignore it and
// land unchecked: an older one whose view of the session has no head. Views
// gained theirs after Land learned to compare it, so one with a head comes
// from a daemon that checks.
func (d *client) checkHeadIsRead(s core.InstanceView, head string) error {
	if head == "" || s.Head != "" || OlderDaemon == nil {
		return nil
	}
	if older := OlderDaemon(d.Client); older != "" {
		return fmt.Errorf("the daemon is older than this loom and may ignore --head, so nothing was sent: %s", older)
	}
	return nil
}
