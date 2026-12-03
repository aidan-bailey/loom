package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
)

// submitReq is the ID of the one request `loom flow submit` makes.
const submitReq core.ReqID = 1

// ownRosterFile is the repo-level supervisor definition that would shadow the
// plugin's roster: flow's pipeline runs the plugin's.
const ownRosterFile = ".claude/agents/plan-execution-supervisor.md"

// submitEstimate is `plan_estimate.py PLAN`'s stdout, run from the flow root;
// a non-zero exit is an error holding the script's first stderr line. Tests
// replace it.
var submitEstimate = func(root, plan string) (string, error) {
	var out, errOut bytes.Buffer
	code, err := flowScript(root, "plan_estimate.py", []string{plan}, strings.NewReader(""), &out, &errOut)
	switch {
	case err != nil:
		return "", err
	case code != 0:
		line, _, _ := strings.Cut(strings.TrimSpace(errOut.String()), "\n")
		return "", fmt.Errorf("plan_estimate.py exited %d: %s", code, line)
	}
	return out.String(), nil
}

// sendSubmit hands the submit to the daemon and returns the design session's
// ID; tests replace it.
var sendSubmit = submitToDaemon

// submitToDaemon sends submit and waits for its Reply: a refusal matching
// core.ErrRefused is exit 2, any other failure of the request exit 125.
func submitToDaemon(c *cobra.Command, submit core.FlowSubmit) (core.InstanceID, error) {
	var id core.InstanceID
	err := flowDaemon(c, func(d *client) error {
		d.SubmitFlow(submit, submitReq)
		r, err := d.awaitReply(submitReq)
		switch {
		case err != nil:
			return err
		case r.Err != nil:
			code := exitNotRun
			if errors.Is(r.Err, core.ErrRefused) {
				code = exitUsage
			}
			return &ExitError{Code: code, Msg: "loom flow submit: " + r.Err.Error()}
		}
		id = r.ID
		return nil
	})
	return id, err
}

// budgetValue is the text after **Budget:** on the plan's first line that
// starts with it, before the first story line or the stories' heading; ok is
// false for no such line or an empty value.
func budgetValue(text string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- **Story") || strings.HasPrefix(line, "## Stories") {
			break
		}
		if rest, found := strings.CutPrefix(line, "**Budget:**"); found {
			v := strings.TrimSpace(rest)
			return v, v != ""
		}
	}
	return "", false
}

func submitUsage(format string, args ...any) error {
	return &ExitError{Code: exitUsage, Msg: "loom flow submit: " + fmt.Sprintf(format, args...)}
}

func submitNotRun(err error) error {
	return &ExitError{Code: exitNotRun, Msg: "loom flow submit: " + err.Error()}
}

// checkSubmit makes the submit's checks in the order the command documents and
// returns the request they clear, or the refusal (exit 2) or failure (125) that
// stops it.
func checkSubmit(arg string) (core.FlowSubmit, error) {
	launch := os.Getenv(claudemod.EnvLaunch)
	if launch == "" {
		return core.FlowSubmit{}, submitUsage("runs inside a session loom launched: $LOOM_LAUNCH is not set")
	}
	root, err := flowRootOfSession()
	if err != nil {
		return core.FlowSubmit{}, err
	}
	cwd, here, err := atRepoTop()
	if err != nil {
		return core.FlowSubmit{}, submitNotRun(err)
	}
	plan, err := repoRelative(cwd, here, arg)
	if err != nil {
		return core.FlowSubmit{}, submitUsage("the plan %s", err)
	}
	tools := newDraftTools(root)
	git := &runFX{cwd: cwd}

	// The skeleton, as the draft engine reads it.
	probe := newDraftFX(&runFX{cwd: cwd}, tools, &flowdraft.State{Common: flowcore.Common{Plan: plan}})
	sk, fails, err := probe.Skeleton()
	switch {
	case err != nil:
		return core.FlowSubmit{}, submitNotRun(err)
	case fails != "":
		return core.FlowSubmit{}, submitUsage("loom flow check-plan --skeleton failed:\n%s", fails)
	case sk.Spec == "":
		return core.FlowSubmit{}, submitUsage("the plan names no spec: its head needs a **Spec:** line")
	}
	spec, err := repoRelative(cwd, cwd, sk.Spec)
	if err != nil {
		return core.FlowSubmit{}, submitUsage("the spec %s", err)
	}

	// The Budget line: its value is the plan's own text.
	text, err := os.ReadFile(filepath.Join(cwd, plan))
	if err != nil {
		return core.FlowSubmit{}, submitNotRun(err)
	}
	budget, ok := budgetValue(string(text))
	if !ok || sk.BudgetDraft == 0 {
		return core.FlowSubmit{}, submitUsage("the skeleton has no **Budget:** line (run loom flow estimate and paste its line under the title block)")
	}

	// A clean tree and a committed skeleton.
	if status, err := git.git("status", "--porcelain"); err != nil {
		return core.FlowSubmit{}, submitNotRun(err)
	} else if status != "" {
		return core.FlowSubmit{}, submitUsage("the tree isn't clean:\n%s", status)
	}
	for _, p := range []string{plan, spec} {
		if _, err := git.git("cat-file", "-e", "HEAD:"+p); err != nil {
			return core.FlowSubmit{}, submitUsage("%s is not committed", p)
		}
	}

	if err := checkAgentMode("submit"); err != nil {
		return core.FlowSubmit{}, err
	}
	out, ok, err := tools.Doctor()
	switch {
	case err != nil:
		return core.FlowSubmit{}, submitNotRun(err)
	case !ok:
		return core.FlowSubmit{}, submitUsage("loom flow conf doctor failed:\n%s", failLines(out))
	}
	if _, err := os.Stat(filepath.Join(cwd, filepath.FromSlash(ownRosterFile))); err == nil {
		return core.FlowSubmit{}, submitUsage("this repo defines its own roster (%s): flow's pipeline runs the plugin's, so remove it or run the plan by hand", ownRosterFile)
	} else if !errors.Is(err, os.ErrNotExist) {
		return core.FlowSubmit{}, submitNotRun(err)
	}
	estimate, err := submitEstimate(root, plan)
	switch {
	case err != nil:
		return core.FlowSubmit{}, submitUsage("loom flow estimate failed: %v", err)
	case len(estimate) > flowpipe.MaxEstimate:
		return core.FlowSubmit{}, submitUsage("the estimate is %d bytes, over the %d the first gate stores", len(estimate), flowpipe.MaxEstimate)
	}

	stories := make([]flowpipe.Entry, 0, len(sk.Stories))
	for _, s := range sk.Stories {
		stories = append(stories, flowpipe.Entry{ID: s.ID, Title: s.Title, Tier: s.Tier, Form: s.Form})
	}
	return core.FlowSubmit{
		Launch: launch, Worktree: cwd, Plan: plan, Spec: spec, Part: sk.Part,
		Budget: budget, Stories: stories, Estimate: estimate,
	}, nil
}

func newFlowSubmitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "submit PLAN",
		Short: "Hand a committed plan skeleton to the daemon: the first gate waits on the board",
		Long: "The design session's command, run inside a session loom launched; unlike the gate commands it is not " +
			"refused inside a process loom launched. Refuses (exit 2), sending nothing, in this order: no $LOOM_LAUNCH; " +
			"a skeleton that fails loom flow check-plan --skeleton, or a plan that names no spec; a plan with no " +
			"**Budget:** line; a dirty tree, or a plan or spec that is not committed; a Claude permission mode that " +
			"denies the agents' writes; a loom flow conf doctor FAIL; a repo that defines its own " +
			"plan-execution-supervisor; an estimate that cannot be made or is over the bound. Then the daemon writes the " +
			"pipeline record and shows the first gate; its refusals are exit 2 too, a daemon that cannot be reached 125.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			loomErrors(c)
			submit, err := checkSubmit(args[0])
			if err != nil {
				return err
			}
			if _, err := sendSubmit(c, submit); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "submitted %s: the first gate is on the board; end your turn here\n", submit.Plan)
			return nil
		},
	}
}

func newFlowPipelinesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pipelines",
		Short: "List this worktree's pipeline records and their states",
		Long: "Reads the worktree's pipeline records from the files and calls no daemon. Prints a line a record, by file " +
			"name: `<id>  <state>  <plan>`, or `<file>  unreadable: <why>` for a file that does not load. Prints nothing " +
			"when there is none, and makes no pipelines directory (resolving the state dir may make the flow tools' own).",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			conf, cleanup, err := newFlowConf()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: err.Error()}
			}
			defer cleanup()
			state, err := conf.State()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: err.Error()}
			}
			files, err := flowpipe.List(state)
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow pipelines: " + err.Error()}
			}
			out := c.OutOrStdout()
			for _, f := range files {
				if f.Err != nil {
					fmt.Fprintf(out, "%s  unreadable: %v\n", filepath.Base(f.Path), f.Err)
					continue
				}
				fmt.Fprintf(out, "%s  %s  %s\n", f.Rec.ID, f.Rec.State, f.Rec.Plan)
			}
			return nil
		},
	}
}
