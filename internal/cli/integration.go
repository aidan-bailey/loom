package cli

import (
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/spf13/cobra"
)

// IntegrationCmd is `loom integration`: turn on the daemon's integration API
// (the bearer-token API for programs on this machine), mint and revoke its
// tokens, and see its state, as a client of the daemon. main attaches it.
var IntegrationCmd = newIntegrationCmd()

// integrationWait bounds how long `enable` waits for the daemon's web layer to
// say whether the integration listener serves.
var integrationWait = 5 * time.Second

// newIntegrationCmd builds the `loom integration` command tree, with flags of
// its own: each call is independent (tests build one per run).
func newIntegrationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "integration",
		Short: "Serve the bearer-token API for programs on this machine: enable, disable, status",
	}
	cmd.AddCommand(
		newIntegrationEnableCmd(),
		newIntegrationDisableCmd(),
		newIntegrationStatusCmd(),
	)
	return cmd
}

func newIntegrationEnableCmd() *cobra.Command {
	var listen string
	cmd := &cobra.Command{
		Use:   "enable --listen <addr>",
		Short: "Turn the integration API on, or change where it listens",
		Long: "Turn the integration API on: the daemon listens on --listen, any IP address and " +
			"port, such as 127.0.0.1:7421, or 172.17.0.1:7421 for a container bridge. The " +
			"daemon applies it at once and retries a failed bind every 30 s; this command " +
			"waits a few seconds to say whether it serves. The phone web need not be on.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			out := c.OutOrStdout()
			return withDaemon(c, func(d *client) error {
				v := d.Web().Integration
				if integrationServesAlready(v, listen) {
					// A ConfigureIntegration would make the layer close the
					// listener and rebind, dropping open requests for nothing.
					fmt.Fprintf(out, "The integration API is already serving on %s (nothing changed)\n", v.Addr)
					warnExposure(c.ErrOrStderr(), listen)
					return nil
				}
				if err := d.ConfigureIntegration(listen); err != nil {
					return err
				}
				warnExposure(c.ErrOrStderr(), listen)
				return d.awaitIntegration(out, listen, v.Rev)
			})
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "Address to listen on, any IP address and port, such as 127.0.0.1:7421")
	_ = cmd.MarkFlagRequired("listen")
	return cmd
}

// integrationServesAlready reports whether enabling listen would change
// nothing: the daemon holds exactly this address and serves it. The comparison
// is exact, as servesAlready's is.
func integrationServesAlready(v core.IntegrationView, listen string) bool {
	return v.Serving && v.Listen == listen
}

// integrationSettled reports whether v answers a request to listen at listen:
// its Rev is past after (the Rev read before the request, which every
// ConfigureIntegration bumps), the daemon holds that address, and it either
// serves it or says why it does not. A view not past after still holds the
// previous attempt's outcome.
func integrationSettled(v core.IntegrationView, listen string, after uint64) bool {
	if v.Rev <= after || !sameAddr(v.Listen, listen) {
		return false
	}
	return v.Error != "" || (v.Serving && sameAddr(v.Addr, listen))
}

// awaitIntegration waits, up to integrationWait, for the daemon to say whether
// the integration listener serves listen, and reports which. after is the Rev
// the caller read before its ConfigureIntegration. The settings are stored
// either way.
func (c *client) awaitIntegration(out io.Writer, listen string, after uint64) error {
	var v core.IntegrationView
	settled, err := c.await(integrationWait, func([]core.Event) bool {
		v = c.Web().Integration
		return integrationSettled(v, listen, after)
	})
	switch {
	case err != nil:
		return err
	case !settled:
		return fmt.Errorf("saved, but the daemon did not say within %s whether it serves %s; "+
			"the web layer may have stopped (a panic, or it failed to start with the daemon, which is only logged), "+
			"and loom integration status then shows no reason: restarting the daemon starts it again "+
			"(sessions keep running)", integrationWait, listen)
	case v.Error != "":
		return fmt.Errorf("saved, but not serving: %s; the daemon tries again every 30 s, so freeing the address "+
			"is enough, or run loom integration enable again to try now", v.Error)
	default:
		fmt.Fprintf(out, "Integration API serving on %s\nAdd a token with: loom integration token add <name>\n", v.Addr)
		return nil
	}
}

// warnExposure says on w what a non-loopback listen address costs. It says
// nothing for a loopback address, or for text that is no address (the model
// will have refused it).
func warnExposure(w io.Writer, listen string) {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return
	}
	addr := ap.Addr().Unmap()
	switch {
	case addr.IsLoopback():
	case addr.IsUnspecified():
		fmt.Fprintf(w, "Warning: %s listens on every interface, so the LAN can reach the integration API. "+
			"It is plain HTTP guarded only by its tokens.\n", listen)
	default:
		fmt.Fprintf(w, "Warning: %s is not a loopback address, so every machine that can reach it can try a token, "+
			"over plain HTTP.\n", listen)
	}
}

func newIntegrationDisableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "disable",
		Short: "Turn the integration API off; its tokens are kept",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			out := c.OutOrStdout()
			return withDaemon(c, func(d *client) error {
				if d.Web().Integration.Listen == "" {
					fmt.Fprintln(out, "The integration API is already off.")
					return nil
				}
				if err := d.ConfigureIntegration(""); err != nil {
					return err
				}
				fmt.Fprintln(out, "The integration API is off. Its tokens are kept; loom integration enable turns it on again.")
				return nil
			})
		},
	}
}

func newIntegrationStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the integration API's settings, whether it serves, and its tokens",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			return withDaemon(c, func(d *client) error {
				return writeIntegrationStatus(c.OutOrStdout(), d.Web().Integration)
			})
		},
	}
}

// writeIntegrationStatus prints v in writeWebStatus's layout: whether the API
// is on, where it listens, whether it serves or why not, and its tokens (shown
// while it is off too).
func writeIntegrationStatus(out io.Writer, v core.IntegrationView) error {
	row := func(label, value string) { fmt.Fprintf(out, "%-12s %s\n", label+":", value) }
	if v.Listen == "" {
		row("Integration", "off")
	} else {
		row("Integration", "on")
		row("Listen", v.Listen)
	}
	switch {
	case v.Listen == "":
		if v.Error != "" {
			row("Error", v.Error)
		}
	case v.Serving:
		row("Serving", "yes, on "+v.Addr)
	case v.Error != "":
		row("Serving", "no: "+v.Error)
	default:
		row("Serving", "no")
	}
	row("Tokens", strconv.Itoa(len(v.Tokens)))
	if len(v.Tokens) == 0 {
		return nil
	}
	return writeTokensTable(out, v.Tokens)
}

// writeTokensTable prints the tokens' names and when each was made and last
// used, or says there are none.
func writeTokensTable(out io.Writer, tokens []core.IntegrationToken) error {
	if len(tokens) == 0 {
		_, err := fmt.Fprintln(out, "No integration tokens.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tCREATED\tLAST USED")
	for _, t := range tokens {
		fmt.Fprintf(w, "%s\t%s\t%s\n", t.Name, t.Created.Local().Format(webTimeFormat), seenText(t.LastUsed))
	}
	return w.Flush()
}
