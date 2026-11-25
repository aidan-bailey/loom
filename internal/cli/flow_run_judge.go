package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowrun"
)

// managerRole is the flow agent the run engine's judge step runs (flow
// pipeline spec §4).
const managerRole = "manager"

// Manager starts, or follows, the flow:manager agent run name in the
// session's worktree with brief, and is its report. Its system prompt is the
// spec as it stood at the run's base commit, written to <agents dir>/<name>/
// prefix.md and passed as --append-system-prompt-file: byte for byte the same
// in every call of the run, the one placement Claude caches (spec §3). Its
// environment holds LOOM_FLOW_PLAN, the plan's absolute path, which its guard
// reads (git_guard.py --manager). Both are kept in the run's record, so a
// resume passes them again. A manager that can't start (a spec the base
// lacks, an older flow root with no manager agent, a brief past the agent
// jobs' 48 KiB) is a failed report, which the judge hands to the owner with
// the reason, not an error that stops the engine.
func (fx *runFX) Manager(name, brief string) (flowrun.Report, error) {
	started, err := fx.AgentStarted(name)
	if err != nil {
		return flowrun.Report{}, err
	}
	if !started {
		prefix, err := fx.writePrefix(name)
		if err != nil {
			return flowrun.Report{Status: agentFailed, Why: err.Error()}, nil
		}
		plan := fx.plan
		if !filepath.IsAbs(plan) {
			plan = filepath.Join(fx.cwd, plan)
		}
		argv, err := agentArgv(fx.root, managerRole, "", fx.cwd, []byte(brief), nil, prefix)
		if msg, ok := refused(err); ok {
			return flowrun.Report{Status: agentFailed, Why: msg}, nil
		}
		if err != nil {
			return flowrun.Report{}, err
		}
		fx.logf("start %s: flow:%s, its prefix the spec at %s", name, managerRole, shortSHA(fx.base))
		err = fx.daemon(func(d *client) error {
			if ok, err := fx.AgentStarted(name); err != nil || ok {
				return err // a start the lost daemon took after all
			}
			return d.startAgent(io.Discard, fx.agents, fx.root, &agentRun{Schema: agentRunSchema, ID: name, Role: managerRole, Cwd: fx.cwd, Prefix: prefix, Plan: plan}, argv, []byte(brief))
		})
		if msg, ok := refused(err); ok {
			return flowrun.Report{Status: agentFailed, Why: msg}, nil
		}
		if err != nil {
			return flowrun.Report{}, err
		}
	}
	return fx.follow(name)
}

// writePrefix writes the spec as it stood at the run's base commit to the
// manager run name's prefix.md, and is its path. A base or spec the run does
// not have, or a spec the base does not hold, is an error: git show with an
// empty base would read the index.
func (fx *runFX) writePrefix(name string) (string, error) {
	if fx.base == "" || fx.spec == "" {
		return "", fmt.Errorf("the spec at the run's base can't be read: the run has no base commit or no spec")
	}
	spec, err := fx.gitRawIn(fx.cwd, "show", fx.base+":"+fx.spec)
	if err != nil {
		return "", fmt.Errorf("the spec %s at the run's base %s can't be read: %v", fx.spec, shortSHA(fx.base), err)
	}
	dir := filepath.Join(fx.agents, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("the manager's prefix can't be written: %v", err)
	}
	path := filepath.Join(dir, "prefix.md")
	if err := config.AtomicWriteFile(path, []byte(spec), 0o600); err != nil {
		return "", fmt.Errorf("the manager's prefix can't be written: %v", err)
	}
	return path, nil
}
