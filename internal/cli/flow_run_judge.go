package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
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
	return fx.manager(name, brief, true)
}

// Advisor is Manager with no LOOM_FLOW_PLAN in the run's environment or its
// record, so its guard refuses every write, on a resume too: the advice step
// of a question the owner decides (flowcore.Judge.Advise).
func (fx *runFX) Advisor(name, brief string) (flowrun.Report, error) {
	return fx.manager(name, brief, false)
}

// manager is Manager, whose run may edit the plan only when edits says so.
func (fx *runFX) manager(name, brief string, edits bool) (flowrun.Report, error) {
	started, err := fx.AgentStarted(name)
	if err != nil {
		return flowrun.Report{}, err
	}
	if !started {
		prefix, err := fx.writePrefix(name)
		if err != nil {
			return flowrun.Report{Status: agentFailed, Why: err.Error()}, nil
		}
		plan := ""
		if edits {
			plan = fx.plan
			if !filepath.IsAbs(plan) {
				plan = filepath.Join(fx.cwd, plan)
			}
		}
		argv, err := agentArgv(fx.root, managerRole, "", fx.cwd, []byte(brief), nil, prefix)
		if msg, ok := refused(err); ok {
			return flowrun.Report{Status: agentFailed, Why: msg}, nil
		}
		if err != nil {
			return flowrun.Report{}, err
		}
		fx.logf("start %s: flow:%s, its prefix the spec at %s", name, managerRole, shortSHA(fx.base))
		return fx.startAndFollow(name, &agentRun{Schema: agentRunSchema, ID: name, Role: managerRole, Cwd: fx.cwd, Prefix: prefix, Plan: plan}, argv, brief)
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

// topPath is the pathspec for p, a repository-relative path (State.Plan or
// State.Spec), that names it whatever directory git runs in: top-anchored
// and literal. An absolute path is already unambiguous.
func topPath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return ":(top,literal)" + p
}

// Dirty is the repo-relative paths `git status --porcelain=v1 -z
// --untracked-files=all` lists in the session's worktree, both paths of a
// rename or a copy. Porcelain v1 paths are the repository's, whatever
// directory git runs in.
func (fx *runFX) Dirty() ([]string, error) {
	out, err := fx.gitRawIn(fx.cwd, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	return porcelainPaths(out), nil
}

// porcelainPaths is every path in `git status --porcelain=v1 -z` output:
// "XY path" entries, and for a rename or copy "XY to" followed by its source
// as an entry of its own.
func porcelainPaths(out string) []string {
	var paths []string
	entries := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		paths = append(paths, e[3:])
		if strings.ContainsAny(e[:2], "RC") && i+1 < len(entries) {
			i++
			paths = append(paths, entries[i])
		}
	}
	return paths
}

// checkedStories is check-plan's stories for plan, or its FAIL lines when
// it fails. An error is a script that could not run or whose output could
// not be read.
func checkedStories(tools runTools, plan string) (stories []flowrun.Story, fails string, err error) {
	raw, fails, err := tools.CheckPlan(plan)
	switch {
	case err != nil:
		return nil, "", err
	case fails != "":
		return nil, fails, nil
	}
	var checked struct {
		Stories []flowrun.Story `json:"stories"`
	}
	if err := json.Unmarshal(raw, &checked); err != nil {
		return nil, "", fmt.Errorf("check_plan.py --json: %w", err)
	}
	return checked.Stories, "", nil
}

// CheckPlan is check-plan's stories for the run's plan, and its FAIL lines
// when it fails.
func (fx *runFX) CheckPlan() ([]flowrun.Story, string, error) {
	stories, fails, err := checkedStories(fx.tools, fx.plan)
	return stories, strings.TrimSpace(fails), err
}

// DropPlanEdit writes the plan's uncommitted diff against HEAD to
// <agents dir>/<name>/rejected-plan.diff, name a manager step's, restores
// the plan file to HEAD, and is the diff's path. It touches no other file. A
// call that finds the plan clean (a replay after the restore) keeps the diff
// an earlier call saved.
func (fx *runFX) DropPlanEdit(name string) (string, error) {
	plan := topPath(fx.plan)
	diff, err := fx.gitRawIn(fx.cwd, "diff", "HEAD", "--", plan)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(fx.agents, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	saved := filepath.Join(dir, "rejected-plan.diff")
	if _, statErr := os.Stat(saved); diff != "" || errors.Is(statErr, fs.ErrNotExist) {
		if err := config.AtomicWriteFile(saved, []byte(diff), 0o600); err != nil {
			return "", err
		}
	}
	if _, err := fx.git("checkout", "HEAD", "--", plan); err != nil {
		return "", err
	}
	return saved, nil
}

// Commit commits the repo-relative path alone by pathspec with subject,
// never with --no-verify, so the repo's hooks run. A path with nothing to
// commit gives Committed{Head: the current HEAD}, so a replayed commit
// changes nothing. A commit git refuses (a hook, or an identity it lacks)
// is not an error: it is Committed{Refused: the tail of git's output, capped
// at maxRefusal}, the head "", and the change stays in the tree for a retry.
func (fx *runFX) Commit(path, subject string) (flowrun.Committed, error) {
	spec := topPath(path)
	status, err := fx.git("status", "--porcelain=v1", "--untracked-files=all", "--", spec)
	if err != nil {
		return flowrun.Committed{}, err
	}
	if status == "" {
		head, err := fx.Head("")
		return flowrun.Committed{Head: head}, err
	}
	if strings.HasPrefix(status, "??") {
		if _, err := fx.git("add", "--", spec); err != nil {
			return flowrun.Committed{}, err
		}
	}
	var out bytes.Buffer
	cmd := internalexec.GitCommand(context.Background(), fx.cwd, "commit", "-q", "-m", subject, "--", spec)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		refusal := strings.TrimSpace(out.String())
		if refusal == "" {
			refusal = err.Error()
		}
		return flowrun.Committed{Refused: tailOf(refusal, maxRefusal)}, nil
	}
	head, err := fx.Head("")
	return flowrun.Committed{Head: head}, err
}

// maxRefusal caps the hook output a refused commit keeps in Committed.Refused,
// which lands in state.json, the record and the owner's card: a hook that runs
// a linter or the tests can print thousands of lines.
const maxRefusal = 2000

// tailOf is s when it is at most max bytes, else its last max bytes (from a
// rune's start), after a marker line that says the start was cut: the end is
// where a linter's summary and a hook's verdict are.
func tailOf(s string, max int) string {
	if len(s) <= max {
		return s
	}
	tail := s[len(s)-max:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return "…\n" + tail
}

// answersHeading is the heading of the spec's last section, where the engine
// records what settles a question (flow pipeline spec §3, §5).
const answersHeading = "## Answers"

// fenceOf is the fence marker a markdown line opens or closes a fenced code
// block with (three or more backticks or tildes, after at most three spaces),
// or "".
func fenceOf(line string) string {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 || len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return ""
	}
	n := 0
	for n < len(t) && t[n] == t[0] {
		n++
	}
	if n < 3 {
		return ""
	}
	return t[:n]
}

// outsideFences calls visit with the index of each line of lines that is not
// inside a fenced code block, nor a fence line itself, until visit says to
// stop. A spec about specs quotes `## Answers` lines inside fences.
func outsideFences(lines []string, from int, visit func(i int) bool) {
	fence := ""
	for i := from; i < len(lines); i++ {
		if m := fenceOf(lines[i]); m != "" {
			switch {
			case fence == "":
				fence = m
			case strings.HasPrefix(m, fence) && strings.TrimSpace(strings.TrimLeft(lines[i], " ")[len(m):]) == "":
				fence = "" // a closing fence is at least as long and has no info string
			}
			continue
		}
		if fence == "" && !visit(i) {
			return
		}
	}
}

// answersSection finds the answers section in a spec's lines: the index of
// its heading (the last `## Answers` line outside a fenced code block) and
// the index one past its last line (the next `## ` heading outside a fence,
// or the end), or -1 and 0 when the spec has no such heading.
func answersSection(lines []string) (head, end int) {
	head = -1
	outsideFences(lines, 0, func(i int) bool {
		if strings.TrimRight(lines[i], " \t\r") == answersHeading {
			head = i
		}
		return true
	})
	if head < 0 {
		return -1, 0
	}
	end = len(lines)
	outsideFences(lines, head+1, func(i int) bool {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			return false
		}
		return true
	})
	return head, end
}

// specFile is the spec's path in the session's worktree.
func (fx *runFX) specFile() string {
	if filepath.IsAbs(fx.spec) {
		return fx.spec
	}
	return filepath.Join(fx.cwd, fx.spec)
}

// Answers is the text under the spec's `## Answers` heading, or "" when it
// has none. A spec that can't be read is an error.
func (fx *runFX) Answers() (string, error) {
	data, err := os.ReadFile(fx.specFile())
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	head, end := answersSection(lines)
	if head < 0 {
		return "", nil
	}
	return strings.TrimSpace(strings.Join(lines[head+1:end], "\n")), nil
}

// AmendSpec appends entry, one line, on a line of its own after the last
// line of the spec's `## Answers` section, adding the heading at the file's
// end when it is missing. It changes nothing when the section already holds
// entry as a whole line, so a replayed amendment adds nothing. The file keeps
// its mode.
func (fx *runFX) AmendSpec(entry string) error {
	if strings.TrimSpace(entry) == "" || strings.ContainsAny(entry, "\r\n") {
		return fmt.Errorf("a spec amendment is one non-empty line, not %q", entry)
	}
	path := fx.specFile()
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	head, end := answersSection(lines)
	var text string
	if head < 0 {
		text = strings.TrimRight(string(data), "\n") + "\n\n" + answersHeading + "\n\n" + entry + "\n"
	} else {
		for _, l := range lines[head+1 : end] {
			if strings.TrimRight(l, "\r") == entry {
				return nil
			}
		}
		at := end
		for at > head+1 && strings.TrimSpace(lines[at-1]) == "" {
			at-- // after the section's last line, before the blank lines that part it from the next
		}
		insert := []string{entry}
		if at == head+1 {
			insert = []string{"", entry}
		}
		text = strings.Join(slices.Insert(lines, at, insert...), "\n")
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
	}
	return config.AtomicWriteFile(path, []byte(text), info.Mode().Perm())
}

// printAsk prints what the manager made of a question, each of its Ask,
// Reading and Recommend that it has, on a line of its own: the card's words,
// for an owner at a terminal.
func printAsk(w io.Writer, q *flowrun.Question) {
	for _, f := range []struct{ label, text string }{{"ask", q.Ask}, {"reading", q.Reading}, {"recommend", q.Recommend}} {
		if text := oneLineFields(f.text); text != "" {
			fmt.Fprintf(w, "%s: %s\n", f.label, text)
		}
	}
}
