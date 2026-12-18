package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/spf13/cobra"
)

// landQueueReq is the ID of the one request each land-queue command makes,
// which its Reply names.
const landQueueReq core.ReqID = 1

// LandQueueCmd is `loom land-queue`: the land queue's switch, its entries and
// the checks file's validator (the land queue spec, "Requests and CLI"). Each
// command but `check` is a request to the daemon for one workspace. main
// attaches it.
var LandQueueCmd = newLandQueueCmd()

func newLandQueueCmd() *cobra.Command {
	var workspace string
	cmd := &cobra.Command{
		Use:   "land-queue",
		Short: "Queue commits to land on the base branch, and see the queue",
	}
	cmd.PersistentFlags().StringVarP(&workspace, "workspace", "w", "",
		"Registered workspace (default: the one whose repository holds the current directory)")
	cmd.AddCommand(newLandQueueSwitchCmd(&workspace, true), newLandQueueSwitchCmd(&workspace, false),
		newLandQueueAddCmd(&workspace), newLandQueueListCmd(&workspace), newLandQueueShowCmd(&workspace),
		newLandQueueEntryCmd(&workspace, true), newLandQueueEntryCmd(&workspace, false),
		newLandQueueStatusCmd(&workspace), newLandQueueCheckCmd())
	return cmd
}

// landQueueDo resolves the workspace, sends the request send makes and
// returns the Reply's view: a refusal is the command's error, and a notice
// riding a success goes to stderr.
func landQueueDo(c *cobra.Command, workspace string, send func(d *client, id core.WorkspaceID, req core.ReqID)) (core.WorkspaceView, core.LandQueueView, error) {
	var (
		ws   core.WorkspaceView
		view core.LandQueueView
	)
	err := withDaemon(c, func(d *client) error {
		_, v, err := d.resolveWorkspace(workspace)
		if err != nil {
			return err
		}
		ws = v
		send(d, v.ID, landQueueReq)
		r, err := d.awaitReply(landQueueReq)
		switch {
		case err != nil:
			return err
		case r.Err != nil:
			return r.Err
		}
		if r.Notice != nil {
			fmt.Fprintf(c.ErrOrStderr(), "loom: %v\n", r.Notice)
		}
		view = r.LandQueue
		return nil
	})
	return ws, view, err
}

// newLandQueueSwitchCmd is `on` (on true) or `off`: SetLandQueue for the
// workspace, which the daemon stores in the workspace's local config.
func newLandQueueSwitchCmd(workspace *string, on bool) *cobra.Command {
	use, short := "off", "Switch the workspace's land queue off; entries stay queued"
	if on {
		use, short = "on", "Switch the workspace's land queue on"
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			ws, _, err := landQueueDo(c, *workspace, func(d *client, id core.WorkspaceID, req core.ReqID) {
				d.SetLandQueue(id, on, req)
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "land-queue %s: %s\n", use, ws.Label)
			return nil
		},
	}
}

// newLandQueueAddCmd is `add <commit>`: AddLandQueue. The packet file is read
// as it is, without trimming, and must hold JSON; every other check is the
// daemon's.
func newLandQueueAddCmd(workspace *string) *cobra.Command {
	var branch, key, pr, packetFile string
	cmd := &cobra.Command{
		Use:   "add <commit>",
		Short: "Queue a commit (its full SHA) to land, or get its entry back when it is already queued",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			add := landq.Add{Commit: args[0], Branch: branch, Key: key, PullRequest: pr}
			if packetFile != "" {
				b, err := os.ReadFile(packetFile)
				if err != nil {
					return fmt.Errorf("--packet: %w", err)
				}
				if !json.Valid(b) {
					return fmt.Errorf("--packet: %s is not valid JSON", packetFile)
				}
				add.Packet = b
			}
			loomErrors(c)
			_, v, err := landQueueDo(c, *workspace, func(d *client, id core.WorkspaceID, req core.ReqID) {
				d.AddLandQueue(id, add, req)
			})
			if err != nil {
				return err
			}
			if v.Existed {
				fmt.Fprintf(c.OutOrStdout(), "entry %d already holds that commit\n", v.Entry)
				return nil
			}
			fmt.Fprintf(c.OutOrStdout(), "queued entry %d\n", v.Entry)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&branch, "branch", "", "The branch the commit is on (not the base branch)")
	fl.StringVar(&key, "key", "", "The issue key, KEY-N")
	fl.StringVar(&pr, "pr", "", "An opaque reference to the pull request")
	fl.StringVar(&packetFile, "packet", "", "A file of JSON the queue stores with the entry")
	_ = cmd.MarkFlagRequired("branch")
	return cmd
}

// newLandQueueListCmd is `list`: ReadLandQueue, one line an entry.
func newLandQueueListCmd(workspace *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the queue's entries",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			_, v, err := landQueueDo(c, *workspace, func(d *client, id core.WorkspaceID, req core.ReqID) { d.ReadLandQueue(id, req) })
			if err != nil {
				return err
			}
			if asJSON {
				return writeLandQueueJSON(c.OutOrStdout(), v)
			}
			return writeLandQueueList(c.OutOrStdout(), v)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the queue's view as JSON")
	return cmd
}

// newLandQueueShowCmd is `show <id>`: ReadLandQueue, one entry in full.
func newLandQueueShowCmd(workspace *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show one entry: its commit, checks and notes",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := parseEntryID(args[0])
			if err != nil {
				return err
			}
			loomErrors(c)
			_, v, err := landQueueDo(c, *workspace, func(d *client, wid core.WorkspaceID, req core.ReqID) { d.ReadLandQueue(wid, req) })
			if err != nil {
				return err
			}
			var entry *landq.Entry
			for i := range v.Entries {
				if v.Entries[i].ID == id {
					entry = &v.Entries[i]
				}
			}
			if entry == nil {
				return fmt.Errorf("entry %d: no such entry", id)
			}
			if asJSON {
				return writeJSON(c.OutOrStdout(), entry)
			}
			return writeLandQueueEntry(c.OutOrStdout(), *entry)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the entry as JSON")
	return cmd
}

// newLandQueueEntryCmd is `retry <id>` (retry true) or `cancel <id>`.
func newLandQueueEntryCmd(workspace *string, retry bool) *cobra.Command {
	use, short := "cancel <id>", "Cancel a queued, conflict or failed entry at once; ask the active one to stop"
	if retry {
		use, short = "retry <id>", "Put a conflict or failed entry back at the front of the queue"
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := parseEntryID(args[0])
			if err != nil {
				return err
			}
			loomErrors(c)
			_, v, err := landQueueDo(c, *workspace, func(d *client, wid core.WorkspaceID, req core.ReqID) {
				if retry {
					d.RetryLandQueue(wid, id, req)
				} else {
					d.CancelLandQueue(wid, id, req)
				}
			})
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			if retry {
				fmt.Fprintf(out, "retried entry %d\n", id)
				return nil
			}
			for _, e := range v.Entries {
				if e.ID == id && e.State != landq.Cancelled {
					fmt.Fprintf(out, "asked entry %d to stop (it is %s)\n", id, e.State)
					return nil
				}
			}
			fmt.Fprintf(out, "cancelled entry %d\n", id)
			return nil
		},
	}
}

// newLandQueueStatusCmd is `status`: ReadLandQueue, the switch, the faults,
// the active entry and why the queue waits.
func newLandQueueStatusCmd(workspace *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the switch, the active entry and why the queue waits",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			ws, v, err := landQueueDo(c, *workspace, func(d *client, id core.WorkspaceID, req core.ReqID) { d.ReadLandQueue(id, req) })
			if err != nil {
				return err
			}
			if asJSON {
				return writeLandQueueJSON(c.OutOrStdout(), v)
			}
			return writeLandQueueStatus(c.OutOrStdout(), ws.Label, v)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the queue's view as JSON")
	return cmd
}

// newLandQueueCheckCmd is `check [file]`: it validates a loom-land.json with
// loom's own parser, with no daemon. With no file it reads the one at the root
// of the repository holding the working directory.
func newLandQueueCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check [file]",
		Short: "Validate a " + landq.ConfigFile + " (default: the repository's own)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			loomErrors(c)
			var path string
			if len(args) == 1 {
				path = args[0]
			} else {
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("failed to get working directory: %w", err)
				}
				root, err := git.RepoRoot(cwd, nil)
				if err != nil {
					return fmt.Errorf("no file given and %s is in no git repository", cwd)
				}
				path = filepath.Join(root, landq.ConfigFile)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			cfg, err := landq.ParseConfig(data)
			if err != nil {
				fmt.Fprintf(c.ErrOrStderr(), "%s: %v\n", path, err)
				return &ExitError{Code: 1}
			}
			noun := "checks"
			if len(cfg.Checks) == 1 {
				noun = "check"
			}
			fmt.Fprintf(c.OutOrStdout(), "%s: ok, %d %s\n", path, len(cfg.Checks), noun)
			return nil
		},
	}
}

// parseEntryID reads an entry ID argument.
func parseEntryID(s string) (int64, error) {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id < 1 {
		return 0, fmt.Errorf("entry %q: not an entry ID", s)
	}
	return id, nil
}

// writeJSON prints v indented.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// writeLandQueueJSON prints the view as the wire has it (LandQueueView's own
// keys).
func writeLandQueueJSON(w io.Writer, v core.LandQueueView) error { return writeJSON(w, v) }

// landQueueLabel is what names an entry in a list: its key, else its branch.
func landQueueLabel(e landq.Entry) string {
	if e.Key != "" {
		return e.Key
	}
	return e.Branch
}

// shortCommit is a commit's first 12 characters.
func shortCommit(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// writeLandQueueList prints one line an entry: its ID, state, key or branch
// and the first 12 characters of its commit.
func writeLandQueueList(w io.Writer, v core.LandQueueView) error {
	if len(v.Entries) == 0 {
		fmt.Fprintln(w, "The land queue is empty.")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATE\tENTRY\tCOMMIT")
	for _, e := range v.Entries {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", e.ID, e.State, landQueueLabel(e), shortCommit(e.Commit))
	}
	return tw.Flush()
}

// writeLandQueueStatus prints the switch, the queue file's fault, the base,
// the active entry, why the queue waits and the entry counts by state.
func writeLandQueueStatus(w io.Writer, label string, v core.LandQueueView) error {
	state := "off"
	if v.On {
		state = "on"
	}
	fmt.Fprintf(w, "Land queue %s for %s\n", state, label)
	if v.Err != "" {
		fmt.Fprintf(w, "Queue file: %s\n", v.Err)
	}
	if v.Base != "" {
		fmt.Fprintf(w, "Base: %s\n", v.Base)
	}
	if v.Active != 0 {
		for _, e := range v.Entries {
			if e.ID == v.Active {
				fmt.Fprintf(w, "Active: entry %d, %s (%s, %s)\n", e.ID, e.State, landQueueLabel(e), shortCommit(e.Commit))
			}
		}
	} else {
		fmt.Fprintln(w, "Active: none")
	}
	if v.Waiting != "" {
		fmt.Fprintf(w, "Waiting: %s\n", v.Waiting)
	}
	counts := map[landq.State]int{}
	for _, e := range v.Entries {
		counts[e.State]++
	}
	var parts []string
	for _, s := range []landq.State{landq.Queued, landq.Merging, landq.Checking, landq.Pushing, landq.Landed, landq.Conflict, landq.Failed, landq.Cancelled} {
		if counts[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[s], s))
		}
	}
	if len(parts) == 0 {
		parts = []string{"none"}
	}
	fmt.Fprintf(w, "Entries: %s\n", strings.Join(parts, ", "))
	return nil
}

// writeLandQueueEntry prints one entry: what was added, where it is, its
// checks with their runs, and its notes.
func writeLandQueueEntry(w io.Writer, e landq.Entry) error {
	fmt.Fprintf(w, "Entry %d: %s\n", e.ID, e.State)
	fmt.Fprintf(w, "Commit: %s\nBranch: %s\n", e.Commit, e.Branch)
	for _, f := range []struct{ name, val string }{
		{"Key", e.Key}, {"Pull request", e.PullRequest}, {"Owner", e.Owner}, {"Base", e.Base}, {"Merge", e.Merge},
	} {
		if f.val != "" {
			fmt.Fprintf(w, "%s: %s\n", f.name, f.val)
		}
	}
	if e.PacketSize > 0 {
		fmt.Fprintf(w, "Packet: %d bytes\n", e.PacketSize)
	}
	fmt.Fprintf(w, "Added: %s\n", e.AddedAt.UTC().Format(time.RFC3339))
	if e.StopReason != "" {
		fmt.Fprintf(w, "Stopped: %s", e.StopReason)
		if e.StopDetail != "" {
			fmt.Fprintf(w, ": %s", e.StopDetail)
		}
		fmt.Fprintln(w)
	}
	if e.LastError != "" {
		fmt.Fprintf(w, "Last error (%d): %s\n", e.Errors, e.LastError)
	}
	if e.CancelAsked {
		fmt.Fprintln(w, "Cancel asked.")
	}
	if len(e.Checks) > 0 {
		fmt.Fprintln(w, "Checks:")
		for _, ch := range e.Checks {
			fmt.Fprintf(w, "  %s: %s\n", ch.Name, landQueueRuns(ch))
			if len(ch.FailedTests) > 0 {
				fmt.Fprintf(w, "    failed tests: %s\n", strings.Join(ch.FailedTests, ", "))
			}
		}
	}
	if len(e.Skipped) > 0 {
		fmt.Fprintf(w, "Skipped: %s\n", strings.Join(e.Skipped, ", "))
	}
	if r := e.OwnerCheckout; r != nil {
		fmt.Fprintf(w, "Owner checkout: %s\n", landQueueCheckout(*r))
	}
	if r := e.BranchResult; r != nil {
		fmt.Fprintf(w, "Branch deleted: %t %s\n", r.Deleted, r.Why)
	}
	if len(e.Notes) > 0 {
		fmt.Fprintln(w, "Notes:")
		for _, n := range e.Notes {
			fmt.Fprintf(w, "  %s  %s\n", n.At.UTC().Format(time.RFC3339), n.Text)
		}
	}
	return nil
}

// landQueueCheckout is the owner-checkout outcome as show prints it, with its
// count where it has one ("behind 2 lands", "diverged by 1 commit").
func landQueueCheckout(r landq.CheckoutResult) string {
	out := r.Outcome
	switch r.Outcome {
	case "behind":
		out = "behind " + plural(r.N, "land")
	case "diverged":
		out = "diverged by " + plural(r.N, "commit")
	}
	if r.Detail != "" {
		out += ": " + r.Detail
	}
	return out
}

// landQueueRuns is a check's runs on one line: each attempt's state and job.
func landQueueRuns(ch landq.CheckRun) string {
	if len(ch.Runs) == 0 {
		return "not run"
	}
	runs := make([]string, len(ch.Runs))
	for i, r := range ch.Runs {
		runs[i] = fmt.Sprintf("%s (job %d)", r.State, r.Job)
		if r.Why != "" {
			runs[i] += ": " + r.Why
		}
	}
	return strings.Join(runs, "; then ")
}
