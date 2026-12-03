package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
)

// The owner's gate commands (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md T7): `loom flow
// approve`, `send-back`, `start` and `cancel` ask the daemon for a gate word
// of the pipeline whose design session holds the current worktree. The
// daemon admits and acts; these commands find the session and the record,
// send the word with the key of the state they read, and print the answer.
// They run from a shell outside loom and refuse inside any process loom
// launched: no agent passes a gate.

// launchedByLoom is the name of the first of the variables that mark a process
// loom launched (a session's pane, a flow agent, a flow engine, a job, a
// command the daemon runs) that holds a value, and true; "" and false when
// none does.
func launchedByLoom() (string, bool) {
	for _, name := range []string{claudemod.EnvLaunch, envAgentRole, envFlowRun, sched.EnvJob, config.EnvDaemonChild} {
		if os.Getenv(name) != "" {
			return name, true
		}
	}
	return "", false
}

// gateTarget is the session whose worktree is the current one and its flow
// summary that holds the plan's pipeline.
type gateTarget struct {
	ID    core.InstanceID
	Title string
	Sum   core.FlowSummary
}

// findGateTarget finds the session of the worktree top and the live flow of
// plan with a pipeline; tests replace it.
var findGateTarget = func(d *client, top, plan string) (gateTarget, error) {
	var views []core.InstanceView
	for _, w := range d.Workspaces() {
		views = append(views, d.Views(w.ID)...)
	}
	sess, err := pickGateSession(views, top)
	if err != nil {
		return gateTarget{}, err
	}
	d.ReadFlows(sessionReq)
	reply, err := d.awaitReply(sessionReq)
	switch {
	case err != nil:
		return gateTarget{}, err
	case reply.Err != nil:
		return gateTarget{}, reply.Err
	}
	sum, err := pickGateFlow(reply.Flows.Live, sess.ID, plan)
	if err != nil {
		return gateTarget{}, err
	}
	return gateTarget{ID: sess.ID, Title: sess.Title, Sum: sum}, nil
}

// pickGateSession is the one session view, a workspace terminal not counted,
// whose worktree is top once both are canonical (a symlinked path names the
// same tree); none, or several, is an error.
func pickGateSession(views []core.InstanceView, top string) (core.InstanceView, error) {
	want := config.CanonicalPath(top)
	var found []core.InstanceView
	for _, v := range views {
		if v.IsWorkspaceTerminal || want == "" || config.CanonicalPath(v.WorktreePath) != want {
			continue
		}
		found = append(found, v)
	}
	switch len(found) {
	case 0:
		return core.InstanceView{}, fmt.Errorf("no session of the daemon has %s as its worktree", top)
	case 1:
		return found[0], nil
	}
	return core.InstanceView{}, fmt.Errorf("several sessions hold %s: name one by pausing the others", top)
}

// pickGateFlow is the live flow of session id whose plan is plan and that
// shows a pipeline.
func pickGateFlow(live []core.LiveFlow, id core.InstanceID, plan string) (core.FlowSummary, error) {
	for _, l := range live {
		if l.Instance == id && l.Flow.Plan == plan && l.Flow.Pipeline != nil {
			return l.Flow, nil
		}
	}
	return core.FlowSummary{}, fmt.Errorf("%s has no pipeline in this worktree: loom flow submit %s starts one", plan, plan)
}

// gateKeyOf is the key of rec's gate as the daemon holds it: the ended card's
// for an ended record, else the gate key of its state.
func gateKeyOf(rec *flowpipe.Record) string {
	if rec.State == flowpipe.StateEnded {
		return flowpipe.EndedKey(rec.ID)
	}
	return flowpipe.GateKey(rec.ID, rec.State)
}

// sendGateWord asks the daemon for answer at target's gate under key, the
// gate key of the record's state as the summary shows it (gateKeyOf), and
// waits for the Reply; tests replace it.
var sendGateWord = func(d *client, t gateTarget, key, answer string) error {
	return d.request(func(req core.ReqID) { d.AnswerFlow(t.ID, t.Sum.Pipeline.ID, key, answer, req) })
}

// gateUsage is a gate command's refusal of its arguments or of where it runs
// (exit 2).
func gateUsage(cmd, format string, args ...any) error {
	return &ExitError{Code: exitUsage, Msg: "loom flow " + cmd + ": " + fmt.Sprintf(format, args...)}
}

// checkNote refuses a send-back note that is empty, over the bound, or, trimmed
// and case-folded, a gate word.
func checkNote(note string) error {
	switch {
	case strings.TrimSpace(note) == "":
		return gateUsage("send-back", "the note is empty")
	case len(note) > flowpipe.MaxNote:
		return gateUsage("send-back", "the note is longer than %d KiB", flowpipe.MaxNote>>10)
	}
	if w := strings.ToLower(strings.TrimSpace(note)); w == flowpipe.WordApprove || w == flowpipe.WordStart || w == flowpipe.WordCancel || w == flowpipe.WordDone {
		return gateUsage("send-back", "the note %q is a gate word, which the daemon would take as the word, not a note", strings.TrimSpace(note))
	}
	return nil
}

// gateCmd builds one gate command: name is its subcommand, word what it
// sends (the note itself, for send-back), done its success line (plan, the
// session's title).
func gateCmd(name, use, short, long string, withNote bool, done func(plan, title string) string) *cobra.Command {
	var note string
	cmd := &cobra.Command{
		Use: use, Short: short, Long: long, Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			loomErrors(c)
			if v, set := launchedByLoom(); set {
				return gateUsage(name, "refused inside a process loom launched ($%s is set); pass the gate from the board, the TUI, or a shell outside loom", v)
			}
			top, from, err := atRepoTop()
			if err != nil {
				return gateUsage(name, "%v", err)
			}
			plan, err := repoRelative(top, from, args[0])
			if err != nil {
				return gateUsage(name, "the plan %v", err)
			}
			answer := name
			if withNote {
				if err := checkNote(note); err != nil {
					return err
				}
				answer = note
			}
			return flowDaemon(c, func(d *client) error {
				t, err := findGateTarget(d, top, plan)
				if err != nil {
					return fmt.Errorf("loom flow %s: %w", name, err)
				}
				rec := t.Sum.Pipeline
				if name == flowpipe.WordCancel && !rec.Live() {
					fmt.Fprintf(c.OutOrStdout(), "nothing to cancel: %s is %s\n", rec.ID, rec.State)
					return nil
				}
				if err := sendGateWord(d, t, gateKeyOf(rec), answer); err != nil {
					return fmt.Errorf("loom flow %s: %w", name, err)
				}
				fmt.Fprintln(c.OutOrStdout(), done(plan, t.Title))
				return nil
			})
		},
	}
	if withNote {
		cmd.Flags().StringVar(&note, "note", "", "What to change in the skeleton (required)")
		_ = cmd.MarkFlagRequired("note")
	}
	return cmd
}

const gateLongTail = " The owner's gate: refused (exit 2) inside any process loom launched (a session's pane, a flow agent, " +
	"an engine, a job), so no agent passes a gate; run it from a shell outside loom, or answer from the board or the TUI. " +
	"The daemon refuses a gate that moved since this command read it."

func newFlowApproveCmd() *cobra.Command {
	return gateCmd("approve", "approve PLAN", "Approve the skeleton: pause the design session and start the draft",
		"Approves the skeleton at the pipeline's first gate: the daemon writes the pipeline's flow copy, pauses the design "+
			"session and starts the draft engine."+gateLongTail, false,
		func(plan, _ string) string {
			return "approved " + plan + ": the session is paused and the draft engine started"
		})
}

func newFlowSendBackCmd() *cobra.Command {
	return gateCmd("send-back", "send-back PLAN --note TEXT", "Send the skeleton back to the design session with a note",
		"Sends the skeleton back at the pipeline's first gate: the daemon removes the pipeline's record and gives the "+
			"design session the note as a message. The note may not be empty, longer than 48 KiB or equal to a gate word "+
			"(approve, start, cancel, done)."+gateLongTail, true,
		func(plan, title string) string {
			return "sent " + plan + " back to " + title + ": the record is removed"
		})
}

func newFlowStartCmd() *cobra.Command {
	return gateCmd("start", "start PLAN", "Start the run of a drafted plan",
		"Starts the run at the pipeline's second gate, once the draft has ended."+gateLongTail, false,
		func(plan, _ string) string { return "started the run of " + plan })
}

func newFlowCancelCmd() *cobra.Command {
	return gateCmd("cancel", "cancel PLAN", "Cancel the plan's pipeline",
		"Cancels the pipeline in any state before it has ended: the live engine is stopped and the record marked "+
			"cancelled. A pipeline that has ended prints `nothing to cancel` and exits 0."+gateLongTail, false,
		func(plan, _ string) string { return "cancelled " + plan })
}
