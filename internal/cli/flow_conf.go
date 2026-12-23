package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
)

// flowConf is what flow's Go tools ask flowconf.py (flow in loom part 2,
// spec §5): the worktree's state dir, a gate expansion's lines, and whether
// a step's output is vacuous. Tests replace newFlowConf.
type flowConf interface {
	State() (string, error)
	Gates(args ...string) ([]string, error)
	Vacuous(file string) (match string, vacuous bool, err error)
}

// newFlowConf is the flowConf of this session's flow root (flowRoot), with
// the cleanup that removes a temp copy.
var newFlowConf = func() (flowConf, func(), error) {
	root, cleanup, err := flowRoot()
	if err != nil {
		return nil, nil, err
	}
	return scriptConf{root: root}, cleanup, nil
}

// scriptConf answers from root's lib/flowconf.py.
type scriptConf struct{ root string }

func (s scriptConf) run(args ...string) (stdout, stderr string, code int, err error) {
	var out, errOut bytes.Buffer
	code, err = flowScript(s.root, "flowconf.py", args, strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), code, err
}

// State is `flowconf.py state`: the state dir, made if missing.
func (s scriptConf) State() (string, error) {
	out, errOut, code, err := s.run("state")
	switch {
	case err != nil:
		return "", fmt.Errorf("loom flow conf state: %w", err)
	case code != 0:
		return "", scriptFailure(s.root, fmt.Sprintf("loom flow conf state exited %d", code), errOut)
	}
	return strings.TrimSpace(out), nil
}

// Gates is `flowconf.py gates ARGS…`'s lines. It exits 1 both when a line
// is FAIL, which is still an expansion, and when it has none to give (no
// profile, git failing), which is an error.
func (s scriptConf) Gates(args ...string) ([]string, error) {
	out, errOut, code, err := s.run(append([]string{"gates"}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("loom flow conf gates: %w", err)
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			lines = append(lines, l)
		}
	}
	failLine := slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "FAIL ") })
	if code > 1 || (code == 1 && !failLine) {
		return nil, scriptFailure(s.root, fmt.Sprintf("loom flow conf gates exited %d", code), errOut)
	}
	return lines, nil
}

// Vacuous is `flowconf.py vacuous FILE`: exit 0 with the matching lines, 1
// for none, anything else an error. A crash and flowconf.py's own error exit
// 1 too, and are errors. Its error is one line, since it lands in a gate
// table's row.
func (s scriptConf) Vacuous(file string) (string, bool, error) {
	out, errOut, code, err := s.run("vacuous", file)
	switch {
	case err != nil:
		return "", false, fmt.Errorf("loom flow conf vacuous: %w", err)
	case code == 0:
		first, _, _ := strings.Cut(out, "\n")
		return first, true, nil
	}
	if _, crashed := crashLine(errOut); !crashed {
		own := ""
		for _, l := range strings.Split(errOut, "\n") {
			if strings.HasPrefix(l, "flowconf:") {
				own = l
				break
			}
		}
		switch {
		case own != "":
			errOut = own
		case code == 1:
			return "", false, nil
		}
	}
	return "", false, errors.New(failureLine(fmt.Sprintf("loom flow conf vacuous exited %d", code), errOut, copyAdvice(s.root, errOut)))
}

// crashLine is the line of a Python script's stderr that names what stopped
// it, and whether it shows a crash at all: a line starting, at the first
// column, with a traceback's head or a fatal error's. Indented or otherwise
// worded noise (a broken .pth file) is not one. The line is the fatal error
// itself, or the first line at the first column after the last traceback's
// head, the head when there is none.
func crashLine(stderr string) (line string, crashed bool) {
	const head = "Traceback (most recent call last)"
	lines := strings.Split(stderr, "\n")
	last := -1
	for i, l := range lines {
		if strings.HasPrefix(l, head) || strings.HasPrefix(l, "Fatal Python error") {
			last = i
		}
	}
	if last < 0 {
		return "", false
	}
	if strings.HasPrefix(lines[last], head) {
		for _, l := range lines[last+1:] {
			if strings.TrimSpace(l) != "" && l[0] != ' ' && l[0] != '\t' {
				return strings.TrimRight(l, "\r"), true
			}
		}
	}
	return strings.TrimRight(lines[last], "\r"), true
}

// stderrEnd is the end of a script's stderr, where Python names the
// exception, at most maxRefusal bytes.
func stderrEnd(stderr string) string { return tailOf(strings.TrimSpace(stderr), maxRefusal) }

// whyLimit is the most characters of a script's stderr failureWhy gives.
const whyLimit = 300

// failureWhy is the line of a failed script's stderr that says why it failed,
// cut to whyLimit: crashLine's for a crash, else the last non-blank one, ""
// when there is none.
func failureWhy(stderr string) string {
	why, crashed := crashLine(stderr)
	if !crashed {
		said := strings.TrimSpace(stderr)
		why = said[strings.LastIndexByte(said, '\n')+1:]
	}
	r := []rune(strings.TrimSpace(oneLine(why)))
	if len(r) > whyLimit {
		return string(r[:whyLimit]) + "…"
	}
	return string(r)
}

// copyAdvice says how to replace root's tools when they aren't this build's
// and may be why the script failed: it crashed, it said nothing, it doesn't
// know its arguments (argparse's usage), or the copy doesn't hold it (python3
// can't open it). It is "" for a refusal in the script's own words, which
// another copy would repeat. A running session keeps the copy it launched
// with, and a pipeline the one it was approved with.
func copyAdvice(root, stderr string) string {
	said := strings.TrimSpace(stderr)
	if _, crashed := crashLine(stderr); !crashed && said != "" &&
		!strings.HasPrefix(said, "usage:") && !strings.Contains(said, "python3: can't open file ") {
		return ""
	}
	switch {
	case flow.SameTools(root):
		return ""
	case flowpipe.IsCopyDir(root):
		return "; this pipeline's flow tools are another build's: cancel it and submit the plan again"
	}
	return "; this session's flow tools are another build's: relaunch it (pause, then resume)"
}

// failureLine is what happened, why, and the advice (copyAdvice's), on one
// line.
func failureLine(what, stderr, advice string) string {
	if why := failureWhy(stderr); why != "" {
		what += ": " + why
	}
	return what + advice
}

// scriptFailure is the error of a flow script run from root: what happened,
// and its stderr. The first line is failureLine, since the daemon keeps only
// a failed command's first line for a card. The end of stderr follows when it
// holds more than that line gives, with the advice again, since the card of
// an engine that stopped quotes its log's last line.
func scriptFailure(root, what, stderr string) error {
	advice := copyAdvice(root, stderr)
	msg := failureLine(what, stderr, advice)
	if end := stderrEnd(stderr); end != failureWhy(stderr) {
		msg += "\n" + end + advice
	}
	return errors.New(msg)
}

// flowScript runs root's lib/<script> with args, stdio as given, in flow's
// environment (flow in loom spec §5.5), and returns its exit code. An error
// is one the script never got to answer: no interpreter, no roster, no data
// dir, a failed start.
func flowScript(root, script string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	interp, argv := "python3", []string{"-I", filepath.Join(root, "lib", script)}
	if strings.HasSuffix(script, ".sh") {
		interp, argv = "bash", argv[1:]
	}
	bin, err := exec.LookPath(interp)
	if err != nil {
		return 0, fmt.Errorf("%s is not on PATH; flow's tools need it", interp)
	}
	roster, err := os.ReadFile(filepath.Join(root, flow.RosterFile))
	if err != nil {
		return 0, err
	}
	data, err := flowDataDir()
	if err != nil {
		return 0, err
	}
	runner := exec.Command(bin, append(argv, args...)...)
	runner.Stdin, runner.Stdout, runner.Stderr = stdin, stdout, stderr
	runner.Env = append(os.Environ(),
		flow.EnvRoot+"="+root, "FLOW_ROOT="+root, "FLOW_DATA="+data,
		"FLOW_ROSTER="+strings.TrimSpace(string(roster)), "FLOW_INSTALLED_ROSTER="+flow.RosterID())
	err = runner.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return exit.ExitCode(), nil
	}
	return 0, err
}

// flowStateDir is sub under the worktree's state dir, made if missing.
func flowStateDir(conf flowConf, sub string) (string, error) {
	state, err := conf.State()
	if err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: err.Error()}
	}
	dir := filepath.Join(state, sub)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow: %v", err)}
	}
	return dir, nil
}

// flowDaemon is withDaemon for flow's job commands: a daemon it can't reach
// ends the command with exitNotRun, as a tool that could not run.
func flowDaemon(c *cobra.Command, fn func(d *client) error) error {
	err := withDaemon(c, fn)
	var join *joinError
	if errors.As(err, &join) {
		return &ExitError{Code: exitNotRun, Msg: "loom flow: " + err.Error()}
	}
	return err
}

// flowJob is a flow step's job (spec §5.1, §5.5): argv in dir with this
// shell's environment, owned by its launch, and with no message when it
// ends, since the agent that started it waits on it. The environment is this
// shell's less config.EnvDaemonChild, which marks only the process the daemon
// runs: carried into the queued engine, agents and gates, it would keep a
// loom they start from replacing its own daemon.
func flowJob(argv []string, desc, dir string, after sched.JobID) sched.Submit {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == config.EnvDaemonChild
	})
	return sched.Submit{
		Argv: slices.Clone(argv), Cwd: dir, Env: env, Description: cutDescription(desc),
		Tail: defaultTail, Launch: os.Getenv(claudemod.EnvLaunch), After: after,
	}
}

// cutDescription is s on one line, cut to descriptionLimit characters.
func cutDescription(s string) string {
	r := []rune(oneLine(s))
	if len(r) > descriptionLimit {
		r = r[:descriptionLimit]
	}
	return string(r)
}

// submitFlowJob submits sub. Tests replace it to refuse one.
var submitFlowJob = func(d *client, sub sched.Submit) (sched.JobID, error) {
	id, _, err := d.submitJob(sub)
	return id, err
}

// cancelJobs asks the daemon to cancel ids, the last first, so a held job
// is cancelled before the job it runs after. Each refusal is said on
// stderr; the first is returned.
func (d *client) cancelJobs(ids []sched.JobID) error {
	var first error
	for _, id := range slices.Backward(ids) {
		if err := d.request(func(req core.ReqID) { d.CancelJob(id, core.CancelFromCLI, req) }); err != nil {
			d.say("job %d was not cancelled: %v (loom job cancel %d cancels it)", id, err, id)
			if first == nil {
				first = err
			}
		}
	}
	return first
}

// runTools runs flow's scripts for loom flow run (flow in loom part 3b);
// tests replace newRunTools.
type runTools interface {
	// Doctor is `flowconf.py doctor`'s output, and whether it has no FAIL.
	Doctor() (out string, ok bool, err error)
	// CheckPlan is `check_plan.py --json PLAN`'s JSON, or its FAIL lines.
	CheckPlan(plan string) (json []byte, fails string, err error)
	Show() (string, error)       // flowconf.py show --for supervisor
	Services() ([]string, error) // flowconf.py services
	Key() (string, error)        // flowconf.py key
	// Premises is plan_premises.py's output when it flagged anything, else "".
	Premises(plan, rev string) (string, error)
	Conformance(plan, story, base, head string) (string, error)
	DocsCheck(base, head string) ([]string, error) // flowconf.py docs-check: the paths that aren't docs
	Costs(run string) (string, error)              // agent_costs.py run RUN
}

// newRunTools is the runTools of the flow root root.
var newRunTools = func(root string) runTools { return scriptTools{root: root} }

// draftTools is runTools and the tools only a draft runs (flow in loom
// pipeline part 2): `loom flow draft`'s effects call them. They sit beside
// runTools, not in it, so the run's fakes need none of them; tests replace
// newDraftTools.
type draftTools interface {
	runTools
	// Skeleton is `check_plan.py --skeleton --json PLAN`'s JSON, or its FAIL
	// lines when the skeleton check fails.
	Skeleton(plan string) (json []byte, fails string, err error)
	// Drafts is `flowconf.py drafts STEM`: the plan's drafts directory, made
	// if missing and kept out of git.
	Drafts(stem string) (string, error)
	Drafter() (string, error) // flowconf.py show --for drafter: the drafter's profile block
	Roster() (string, error)  // flowconf.py roster
	// Join is plan_join.py's FAIL lines when the join fails, else "".
	Join(plan, drafts string) (fails string, err error)
	// Lint is the WARN [lint] lines of a plain check_plan.py run.
	Lint(plan string) ([]string, error)
	// Select is plan_review.py --select's lines, or, when it exits 1, its
	// stderr as fails.
	Select(plan string) (out, fails string, err error)
	CostsDraft(id string) ([]byte, error) // agent_costs.py draft ID --json
}

// newDraftTools is the draftTools of the flow root root.
var newDraftTools = func(root string) draftTools { return scriptTools{root: root} }

// scriptTools runs flow's scripts from root.
type scriptTools struct{ root string }

// call runs script: its stdout, its stderr and its exit code, and an error
// naming it when it could not run.
func (s scriptTools) call(script string, args ...string) (stdout, stderr string, code int, err error) {
	var out, errOut bytes.Buffer
	code, err = flowScript(s.root, script, args, strings.NewReader(""), &out, &errOut)
	if err != nil {
		return "", "", 0, fmt.Errorf("%s: %w", script, err)
	}
	return out.String(), errOut.String(), code, nil
}

// exited is the error of script ending with code.
func (s scriptTools) exited(script string, code int, stderr string) error {
	return scriptFailure(s.root, fmt.Sprintf("%s exited %d", script, code), stderr)
}

// check is call for a script whose codes in ok are answers. A non-zero one
// is an answer only with something on stdout and no crash on stderr: Python
// exits 1 for an uncaught exception too, which must not read as "nothing
// found" (fail closed).
func (s scriptTools) check(script string, ok []int, args ...string) (stdout, stderr string, code int, err error) {
	stdout, stderr, code, err = s.call(script, args...)
	if err != nil {
		return "", "", 0, err
	}
	switch {
	case !slices.Contains(ok, code):
		return "", "", code, s.exited(script, code, stderr)
	case code == 0:
		return stdout, stderr, code, nil
	case strings.TrimSpace(stdout) == "":
		return "", "", code, scriptFailure(s.root, fmt.Sprintf("%s exited %d and printed nothing", script, code), stderr)
	}
	if _, crashed := crashLine(stderr); crashed {
		return "", "", code, s.exited(script, code, stderr)
	}
	return stdout, stderr, code, nil
}

// run is check's stdout and exit code.
func (s scriptTools) run(script string, ok []int, args ...string) (string, int, error) {
	out, _, code, err := s.check(script, ok, args...)
	return out, code, err
}

func (s scriptTools) Doctor() (string, bool, error) {
	out, stderr, code, err := s.check("flowconf.py", []int{0, 1}, "doctor")
	if err != nil {
		return "", false, err
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "FAIL") {
			return out, false, nil
		}
	}
	if code != 0 {
		return "", false, scriptFailure(s.root, fmt.Sprintf("flowconf.py doctor exited %d and listed no FAIL", code), stderr)
	}
	return out, true, nil
}

func (s scriptTools) CheckPlan(plan string) ([]byte, string, error) {
	out, code, err := s.run("check_plan.py", []int{0, 1}, "--json", plan)
	if err != nil {
		return nil, "", err
	}
	if code == 1 {
		return nil, out, nil
	}
	return []byte(out), "", nil
}

func (s scriptTools) Show() (string, error) {
	out, _, err := s.run("flowconf.py", []int{0}, "show", "--for", "supervisor")
	return out, err
}

func (s scriptTools) Services() ([]string, error) {
	out, _, err := s.run("flowconf.py", []int{0}, "services")
	if err != nil {
		return nil, err
	}
	var services []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			services = append(services, l)
		}
	}
	return services, nil
}

func (s scriptTools) Key() (string, error) {
	out, _, err := s.run("flowconf.py", []int{0}, "key")
	return strings.TrimSpace(out), err
}

func (s scriptTools) Premises(plan, rev string) (string, error) {
	out, code, err := s.run("plan_premises.py", []int{0, 1}, plan, "--rev", rev)
	if err != nil || code == 0 {
		return "", err
	}
	return out, nil
}

func (s scriptTools) Conformance(plan, story, base, head string) (string, error) {
	out, _, err := s.run("plan_conformance.py", []int{0, 1}, plan, "--story", story, "--base", base, "--head", head)
	return out, err
}

// DocsCheck is `flowconf.py docs-check`'s strays. Exit 1 lists them; a
// crash exits 1 too, listing none, and must not read as a pass that
// changed only docs (fail closed).
func (s scriptTools) DocsCheck(base, head string) ([]string, error) {
	out, stderr, code, err := s.call("flowconf.py", "docs-check", "--base", base, "--head", head)
	if err != nil {
		return nil, err
	}
	var strays []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			strays = append(strays, l)
		}
	}
	switch {
	case code == 0 && len(strays) == 0, code == 1 && len(strays) > 0:
		return strays, nil
	case code == 1:
		return nil, scriptFailure(s.root, "flowconf.py docs-check exited 1 and listed no paths", stderr)
	}
	return nil, s.exited("flowconf.py docs-check", code, stderr)
}

func (s scriptTools) Costs(run string) (string, error) {
	out, _, err := s.run("agent_costs.py", []int{0}, "run", run)
	return out, err
}

func (s scriptTools) Skeleton(plan string) ([]byte, string, error) {
	out, code, err := s.run("check_plan.py", []int{0, 1}, "--skeleton", "--json", plan)
	if err != nil {
		return nil, "", err
	}
	if code == 1 {
		return nil, out, nil
	}
	return []byte(out), "", nil
}

func (s scriptTools) Drafts(stem string) (string, error) {
	out, _, err := s.run("flowconf.py", []int{0}, "drafts", stem)
	return strings.TrimSpace(out), err
}

func (s scriptTools) Drafter() (string, error) {
	out, _, err := s.run("flowconf.py", []int{0}, "show", "--for", "drafter")
	return out, err
}

func (s scriptTools) Roster() (string, error) {
	out, _, err := s.run("flowconf.py", []int{0}, "roster")
	return strings.TrimSpace(out), err
}

func (s scriptTools) Join(plan, drafts string) (string, error) {
	out, code, err := s.run("plan_join.py", []int{0, 1}, plan, "--drafts", drafts)
	if err != nil || code == 0 {
		return "", err
	}
	return out, nil
}

// Lint reads the warnings a plain run prints after its OK or FAIL lines.
func (s scriptTools) Lint(plan string) ([]string, error) {
	out, _, err := s.run("check_plan.py", []int{0, 1}, plan)
	if err != nil {
		return nil, err
	}
	var warns []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimRight(l, "\r"); strings.HasPrefix(l, "WARN [lint]") {
			warns = append(warns, l)
		}
	}
	return warns, nil
}

// Select runs the plan review's selection. Exit 1 is the manager's to
// settle, with the reason on stderr, so it is a failure text, not an error,
// unless that stderr shows the script crashed.
func (s scriptTools) Select(plan string) (string, string, error) {
	out, stderr, code, err := s.call("plan_review.py", "--select", plan)
	if err != nil {
		return "", "", err
	}
	_, crashed := crashLine(stderr)
	switch {
	case code == 0:
		return out, "", nil
	case code == 1 && !crashed:
		if why := strings.TrimSpace(stderr); why != "" {
			return "", why, nil
		}
		return "", "plan_review.py exited 1 and said nothing", nil
	}
	return "", "", s.exited("plan_review.py", code, stderr)
}

func (s scriptTools) CostsDraft(id string) ([]byte, error) {
	out, _, err := s.run("agent_costs.py", []int{0}, "draft", id, "--json")
	return []byte(out), err
}
