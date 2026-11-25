package core

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
)

// The owner's cards (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md §7): a flow run
// parked on a question, or whose engine is lost past repair, is a FlowCard
// in its summary (FlowSummary.Card), which counts its session as needing the
// owner (InstanceView.NeedsYou). The model builds each card from the
// summaries of its last look, so every client sees it without a read.

// flowCardOf is the card for the open question q of run: the question's own
// words and paths, and the answer's form as flowrun.AnswerForm gives it.
func flowCardOf(run string, q flowrun.Question) *FlowCard {
	words, text := flowrun.AnswerForm(q.Kind)
	return &FlowCard{
		Run: run, Key: q.Key, Kind: q.Kind, Story: q.Story, Text: q.Text,
		Ask: q.Ask, Reading: q.Reading, Recommend: q.Recommend,
		Paths: slices.Clone(q.Paths), Words: words, FreeText: text,
	}
}

// cardOf is the card of s, nil for none.
func (fs *flowState) cardOf(s flowview.Summary) *FlowCard {
	if s.OpenQuestion != nil {
		return flowCardOf(s.Run, *s.OpenQuestion)
	}
	return nil
}

// flowActTimeout bounds one run of a flow command for a session (answer,
// resume): it takes the run's lock, may read the plan again and queues the
// engine.
const flowActTimeout = 2 * time.Minute

// runFlowAct runs this binary's `loom flow <args>` in dir, with env added to
// the daemon's environment and stdin as the command's input, and returns an
// error carrying the command's first stderr line when it fails. A test swaps
// it.
var runFlowAct = loomFlowAct

func loomFlowAct(dir string, env []string, stdin string, args ...string) error {
	_, err := loomFlow(dir, env, flowActTimeout, stdin, append([]string{"flow"}, args...)...)
	return err
}

// errLaunchNotAdopted is why a session whose launch no hook scan has adopted
// yet can't be acted for: it has no launch id, so the run's jobs would have no
// owner.
var errLaunchNotAdopted = errors.New("the session has no launch id, so the run's jobs would have no owner")

// flowCommandEnv is the environment added to the daemon's for a flow command
// run for inst, as a command typed in inst's pane would have it: its launch
// (LOOM_LAUNCH, which makes the session the owner of every job the run
// submits: its looks, its cancel when the session is killed), its flow root
// (LOOM_FLOW_ROOT, which the engine and its agent jobs need) and its
// account's env. The command copies its environment into the engine job it
// queues, so each of the three is the run's for good. A session that has
// none of them, or whose account the registry lacks (no fallback account),
// gets an error saying which. A few stats on the loop: the flow root's.
//
// errLaunchNotAdopted is the one error that is not final: a session restored
// after a daemon restart has no launch id until its first hook scan adopts
// it, so it can't be acted for yet, and the next look can. Every other error
// is for good (the launch has no hooks or no flow files, the account is not
// registered).
func (m *Model) flowCommandEnv(inst *session.Instance) ([]string, error) {
	launch, hooked := inst.HookLaunch()
	switch {
	case launch == "":
		return nil, errLaunchNotAdopted
	case !hooked:
		return nil, errors.New("the session's launch has no hooks, so the run's jobs would have no owner")
	}
	flowEnv := inst.FlowEnv()
	root := envValue(flowEnv, flow.EnvRoot)
	switch {
	case root == "":
		return nil, errors.New("the session's launch has no flow files")
	case !flow.IsRoot(root):
		return nil, fmt.Errorf("the session's flow files are gone (%s is no flow root); relaunching its agent writes them again", root)
	}
	acct, err := m.accountEnv(inst.Account())
	if err != nil {
		return nil, fmt.Errorf("the session's account: %w", err)
	}
	env := append(slices.Clone(flowEnv), claudemod.EnvLaunch+"="+launch)
	return append(env, acct...), nil
}

// flowCmd is a flow command's place and environment, taken on the model's
// goroutine for a job: the session it runs for, its worktree, and what is
// added to the daemon's environment.
type flowCmd struct {
	inst *session.Instance
	dir  string
	env  []string
}

// flowRunOf is the summary of session id's flow whose run is run, from the
// last look; an empty run is none.
func (m *Model) flowRunOf(id InstanceID, run string) (flowview.Summary, bool) {
	if fs := m.flows[id]; fs != nil && run != "" {
		for _, s := range fs.sums {
			if s.Run == run {
				return s, true
			}
		}
	}
	return flowview.Summary{}, false
}

// flowCommand admits op for session id and checks what its command needs, on
// the model's goroutine: the session is one a look can read, run is a run of
// its flows (a lost one when lost: the run goes into the command's argv, so
// a name the session does not hold is never passed on), and its launch, flow
// files and account are there to take the command's environment from. A
// refusal answers req, naming op, the session and why, and runs nothing.
func (m *Model) flowCommand(op requestOp, id InstanceID, run string, lost bool, req ReqID) (flowCmd, bool) {
	inst, _, ok := m.admit(op, id, req)
	if !ok {
		return flowCmd{}, false
	}
	refuse := func(why string) (flowCmd, bool) {
		m.refuse(req, id, fmt.Errorf("%s %s: %s", op, inst.Title, why))
		return flowCmd{}, false
	}
	dir, _, lookable := flowLookable(inst)
	if !lookable {
		return refuse("the session has no worktree to read its flows from")
	}
	s, found := m.flowRunOf(id, run)
	switch {
	case !found:
		return refuse(fmt.Sprintf("%q is not a run of the session's flows", run))
	case lost && !m.engineLost(s):
		return refuse(fmt.Sprintf("the engine of %q is not lost (its run isn't running, or its engine job hasn't ended)", run))
	}
	env, err := m.flowCommandEnv(inst)
	if err != nil {
		return refuse(err.Error())
	}
	return flowCmd{inst: inst, dir: dir, env: env}, true
}

// flowActResult is AnswerFlow's and ResumeFlow's job result: the session the
// command ran for, and how it ended.
type flowActResult struct {
	inst *session.Instance
	err  error
}

// flowActJob runs a flow command for c, the answer or nothing on stdin.
func flowActJob(c flowCmd, stdin string, args []string) any {
	return flowActResult{inst: c.inst, err: runFlowAct(c.dir, c.env, stdin, args...)}
}

// AnswerFlow answers the open question key of run, a flow run of session
// id's worktree, as its owner: it runs `loom flow run answer <run> --from
// owner --key=<key>` there with the answer on stdin, so the command (which
// holds the run's lock) takes the head and queues the engine, and refuses an
// answer to any question but the one its sender saw. The Reply comes when the
// command ends: Err is nil, or the command's first stderr line; a session
// that cannot act for the run is refused (ErrRefused) before any command.
func (m *Model) AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID) {
	c, ok := m.flowCommand(opAnswerFlow, id, run, false, req)
	if !ok {
		return
	}
	args := []string{"run", "answer", run, "--from", flowrun.FromOwner, "--key=" + key}
	m.spawn(m.track(req, id, func() any { return flowActJob(c, answer, args) }))
}

// ResumeFlow queues the engine of run, a flow run of session id's worktree
// whose engine is lost, again: it runs `loom flow run resume <run>` there,
// the owner's way after the daemon's own resume did not (`--auto`). The Reply
// comes when the command ends, as AnswerFlow's does.
func (m *Model) ResumeFlow(id InstanceID, run string, req ReqID) {
	c, ok := m.flowCommand(opResumeFlow, id, run, true, req)
	if !ok {
		return
	}
	args := []string{"run", "resume", run}
	m.spawn(m.track(req, id, func() any { return flowActJob(c, "", args) }))
}

// deliverFlowAct asks for a fresh look at the session's flows once a command
// ended, whatever came of it: a command that failed late may have changed the
// run. The Reply is deliverTracked's.
func (m *Model) deliverFlowAct(r flowActResult) {
	if m.holding(r.inst) == nil {
		return
	}
	m.wantFlowLook(r.inst)
}
