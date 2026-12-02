package core

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/session"
)

// FlowSubmit is what `loom flow submit` sends (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md T2): the design
// session's launch ($LOOM_LAUNCH), the worktree (the repository top the
// command ran in), the plan and the spec as repo-relative clean slash paths,
// the plan's part and budget line, the skeleton's stories as the first gate
// shows them, and the estimate's text.
type FlowSubmit struct {
	Launch   string
	Worktree string
	Plan     string
	Spec     string
	Part     string
	Budget   string
	Stories  []flowpipe.Entry
	Estimate string
}

// errSubmitStub stands in for the record's write until its job exists.
var errSubmitStub = errors.New("submit: the record is not written yet")

// flowSubmitResult is a submit job's result: the session it ran for, the base
// name of the record written (empty on a refusal) and the refusal.
type flowSubmitResult struct {
	id   InstanceID
	inst *session.Instance
	file string
	err  error
}

// SubmitFlow writes the pipeline record for the design session submit.Launch
// resolves to (spec T2). Every refusal before the job matches ErrRefused and
// changes nothing; the Reply's ID is the session's.
func (m *Model) SubmitFlow(submit FlowSubmit, req ReqID) {
	if submit.Launch == "" {
		m.refuse(req, 0, errors.New("no launch: loom flow submit runs inside a session loom launched ($LOOM_LAUNCH)"))
		return
	}
	inst := m.instByLaunch(submit.Launch)
	if inst == nil {
		m.refuse(req, 0, errors.New("the launch is no served session's"))
		return
	}
	if want := config.CanonicalPath(submit.Worktree); want == "" || want != config.CanonicalPath(inst.GetWorktreePath()) {
		m.refuse(req, 0, fmt.Errorf("%s is not %s's worktree", submit.Worktree, inst.Title))
		return
	}
	for _, p := range []struct{ name, value string }{{"plan", submit.Plan}, {"spec", submit.Spec}} {
		if !cleanRepoPath(p.value) {
			m.refuse(req, 0, fmt.Errorf("the %s path %q is not a clean path inside the worktree", p.name, p.value))
			return
		}
	}
	if _, _, ok := flowLookable(inst); !ok {
		m.refuse(req, 0, fmt.Errorf("%s is not a session the board shows flows for: %s", inst.Title, notLookableWhy(inst)))
		return
	}
	if m.flowSubmitting {
		m.refuse(req, 0, errors.New("a submit is in flight; try again when it has ended"))
		return
	}
	m.flowSubmitting = true
	id := m.idOf(inst)
	m.spawn(m.track(req, id, func() any {
		return flowSubmitResult{id: id, inst: inst, err: refusedError{errSubmitStub}}
	}))
}

// cleanRepoPath reports whether p is a non-empty, relative, clean slash path
// that stays inside the worktree.
func cleanRepoPath(p string) bool {
	return p != "" && !path.IsAbs(p) && path.Clean(p) == p && filepath.IsLocal(p)
}

// notLookableWhy says why flowLookable refused inst.
func notLookableWhy(inst *session.Instance) string {
	switch {
	case inst.IsWorkspaceTerminal:
		return "it is a workspace terminal"
	case !inst.Started():
		return "it has not started"
	}
	switch inst.GetStatus() {
	case session.Loading:
		return "it is loading"
	case session.Deleting:
		return "it is being deleted"
	case session.Recoverable:
		return "it is recoverable, not running"
	}
	return "it has no worktree with a base commit"
}

// deliverFlowSubmit clears the daemon-wide hold, whatever the job did, and
// asks for a flow look at a session still held, so the gate's card reaches the
// board without waiting for a tick. It never calls flowsOf: a session a kill
// removed from m.flows gets no flowState back.
func (m *Model) deliverFlowSubmit(r flowSubmitResult) {
	m.flowSubmitting = false
	if r.err == nil && m.holding(r.inst) != nil {
		m.wantFlowLook(r.inst)
	}
}

// recheckSubmit turns a success for a session no workspace holds, or whose
// flows flowLookable now refuses, into a refusal: the record stays, since
// nothing is deleted on a guess, but no gate will show for it.
func (m *Model) recheckSubmit(res flowSubmitResult) flowSubmitResult {
	if res.err != nil {
		return res
	}
	if _, _, ok := flowLookable(res.inst); m.holding(res.inst) == nil || !ok {
		res.err = refusedError{fmt.Errorf("%s ended while its submit ran; the record %s was written and no gate will show for it: remove it by hand", res.inst.Title, res.file)}
	}
	return res
}
