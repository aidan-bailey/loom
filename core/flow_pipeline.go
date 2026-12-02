package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/flow"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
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

// The state dir's resolver and the id's chooser; a test swaps them, as it
// does the variables of flows.go.
var (
	submitStateDir = flowview.StateDir
	submitNextID   = flowpipe.NextID
)

// submitStateTimeout bounds the state dir's resolution: flowview.StateDir
// runs git with no timeout of its own, and the hold is daemon-wide, so one
// stuck call would refuse every worktree's submit until the daemon restarts.
var submitStateTimeout = 30 * time.Second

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
	// The job reads no model state: all it needs is captured here.
	title, account, session := inst.Title, inst.Account(), uint64(id)
	submit.Stories = slices.Clone(submit.Stories)
	m.spawn(m.track(req, id, func() any {
		return submitFlowJob(inst, id, submit, session, title, account)
	}))
}

// submitFlowJob writes the submitted record for the session: it resolves the
// state dir, refuses a live or an unreadable record, takes a free id and
// creates the record, which never replaces one another writer made. It reads
// no model state; every refusal names the worktree and writes nothing.
func submitFlowJob(inst *session.Instance, id InstanceID, submit FlowSubmit, session uint64, title, account string) flowSubmitResult {
	refused := func(format string, args ...any) flowSubmitResult {
		return flowSubmitResult{id: id, inst: inst, err: refusedError{fmt.Errorf("%s: "+format, append([]any{submit.Worktree}, args...)...)}}
	}
	state, err := resolveStateDir(submit.Worktree)
	if err != nil {
		return refused("%w", err)
	}
	files, err := flowpipe.List(state)
	if err != nil {
		return refused("%w", err)
	}
	for _, f := range files {
		if f.Err != nil {
			return flowSubmitResult{id: id, inst: inst, err: refusedError{fmt.Errorf("%s has an unreadable pipeline record, %s: fix or remove it first", submit.Worktree, filepath.Base(f.Path))}}
		}
		if f.Rec.Live() {
			return flowSubmitResult{id: id, inst: inst, err: refusedError{fmt.Errorf("%s has a live pipeline, %s (%s)", submit.Worktree, f.Rec.ID, f.Rec.State)}}
		}
	}
	rid, err := submitNextID(state, strings.TrimSuffix(path.Base(submit.Plan), ".md"))
	if err != nil {
		return refused("%w", err)
	}
	p := flowpipe.Path(state, rid)
	err = flowpipe.Create(p, &flowpipe.Record{
		Schema: flowpipe.Schema, ID: rid, State: flowpipe.StateSubmitted,
		Plan: submit.Plan, Spec: submit.Spec, Part: submit.Part, Budget: submit.Budget,
		Stories: submit.Stories, Estimate: submit.Estimate,
		Session: session, Title: title, Account: account,
		Submitted: flowNow().UTC().Format(time.RFC3339),
	})
	switch {
	case errors.Is(err, os.ErrExist):
		return refused("the pipeline record %s was made meanwhile; try again", rid)
	case err != nil:
		return refused("save the pipeline record: %w", err)
	}
	return flowSubmitResult{id: id, inst: inst, file: filepath.Base(p)}
}

// resolveStateDir runs submitStateDir in a goroutine and waits for it up to
// submitStateTimeout; an abandoned call only resolves a directory, writes
// nothing, and its answer is dropped (the channel is buffered).
func resolveStateDir(worktree string) (string, error) {
	type answer struct {
		dir string
		err error
	}
	ch := make(chan answer, 1)
	resolve := submitStateDir // read here: the abandoned call outlives this one
	go func() {
		dir, err := resolve(worktree)
		ch <- answer{dir, err}
	}()
	timer := time.NewTimer(submitStateTimeout)
	defer timer.Stop()
	select {
	case a := <-ch:
		return a.dir, a.err
	case <-timer.C:
		return "", fmt.Errorf("the state dir was not resolved within %s", submitStateTimeout)
	}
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

// gitDirTimeout bounds flowGitDir's git call.
const gitDirTimeout = 10 * time.Second

// flowGitDir is worktree's absolute git directory (`git rev-parse
// --absolute-git-dir`): for a linked worktree <main>/.git/worktrees/<name>,
// where a pipeline's flow copy lives. An error when git fails or times out,
// prints nothing or prints a path that is not absolute, never a guess. It
// only reads, and runs on a job: the loop never calls it.
func flowGitDir(worktree string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitDirTimeout)
	defer cancel()
	out, err := internalexec.GitCommand(ctx, worktree, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if line := refusalLine(string(ee.Stderr)); line != "" {
				err = errors.New(line)
			}
		}
		return "", fmt.Errorf("the git directory of %s: %w", worktree, err)
	}
	dir := strings.TrimSpace(string(out))
	switch {
	case dir == "":
		return "", fmt.Errorf("the git directory of %s: git printed nothing", worktree)
	case !filepath.IsAbs(dir):
		return "", fmt.Errorf("the git directory of %s: git printed %q, which is not absolute", worktree, dir)
	}
	return dir, nil
}

// lookGitDir is flowGitDir as the look's job calls it; a test swaps it.
var lookGitDir = flowGitDir

// errGitDirUnknown is why a pipeline's environment can't be built before a
// flow look has read the worktree's git dir; a caller tells it from the final
// refusals with errors.Is.
var errGitDirUnknown = errors.New("the worktree's git directory is not known yet: no flow look has read it")

// flowGitDirOf is the git dir inst's last successful flow look read, and
// whether it is known; no I/O.
func (m *Model) flowGitDirOf(inst *session.Instance) (string, bool) {
	fs := m.flows[m.idOf(inst)]
	if fs == nil || fs.gitDir == "" {
		return "", false
	}
	return fs.gitDir, true
}

// pipelineEnv is the environment added to the daemon's for a flow command
// run for rec's pipeline: its flow copy as the flow root, its launch (which
// makes the design session the owner of every job the engine submits) and its
// account's entries, in that order. It refuses, with a nil slice, a record
// with no launch, one no longer live, an id that is no plain name, an unknown
// git dir (errGitDirUnknown) and an account the registry lacks, never the
// default account in its place. It does no I/O and never stats the copy, and
// never reads the instance's own launch or flow root.
func (m *Model) pipelineEnv(inst *session.Instance, rec *flowpipe.Record) ([]string, error) {
	switch {
	case rec.Launch == "":
		return nil, errors.New("the pipeline has no launch yet")
	case !rec.Live():
		return nil, errors.New("the pipeline has ended")
	case !flowpipe.PlainID(rec.ID):
		return nil, errors.New("the pipeline's id is not a plain name")
	}
	gitDir, ok := m.flowGitDirOf(inst)
	if !ok {
		return nil, errGitDirUnknown
	}
	acct, err := m.accountEnv(rec.Account)
	if err != nil {
		return nil, fmt.Errorf("the pipeline's account: %w", err)
	}
	env := []string{flow.EnvRoot + "=" + flowpipe.CopyDir(gitDir, rec.ID), claudemod.EnvLaunch + "=" + rec.Launch}
	return append(env, acct...), nil
}
