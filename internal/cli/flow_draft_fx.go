package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/internal/flowdraft"
)

// draftFX is flowdraft.Effects over the daemon (flow pipeline spec §12). The
// agent runs, the manager's run (its prefix file and LOOM_FLOW_PLAN as a
// run's manager has them), the spec's answers, Head, Dirty and Commit are
// runFX's, embedded as they are; the drafts directory's files, the plan's
// copies and diffs, and flow's plan tools are its own. runFX's methods the
// draft has its own form of (Save, CheckPlan, Premises, DropPlanEdit) are
// hidden by the draft's.
type draftFX struct {
	*runFX
	dtools draftTools // the tools, as the draft's: runFX.tools holds the same value
	drafts string     // the drafts directory, absolute
	id     string     // the draft's id
}

// newDraftFX is the effects of the draft st over rfx, the runFX of its
// worktree (its flow root, daemon command, agents dir, state path and output
// set by the caller): the plan, the spec and the base are the draft's, which
// the manager's run reads, and the tools are tools.
func newDraftFX(rfx *runFX, tools draftTools, st *flowdraft.State) *draftFX {
	rfx.plan, rfx.spec, rfx.base, rfx.tools = st.Plan, st.Spec, st.Base, tools
	return &draftFX{runFX: rfx, dtools: tools, drafts: st.Drafts, id: st.ID}
}

func (fx *draftFX) Save(st *flowdraft.State) error { return flowdraft.Save(fx.statePath, st) }

// writeWhole writes data to path through a temp file renamed into place,
// making its directory.
func writeWhole(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return config.AtomicWriteFile(path, data, mode)
}

// inDrafts is rel, a path the engine names relative to the drafts directory,
// made absolute; an empty, absolute or climbing path is refused.
func (fx *draftFX) inDrafts(rel string) (string, error) {
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%q is not a path inside the drafts directory", rel)
	}
	return filepath.Join(fx.drafts, rel), nil
}

// draftName is the file of story id's draft.
func draftName(id string) (string, error) {
	if !flowName.MatchString(id) {
		return "", fmt.Errorf("%q is no story id", id)
	}
	return "S" + id + ".md", nil
}

func (fx *draftFX) Read(path string) (string, error) {
	p, err := fx.inDrafts(path)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

func (fx *draftFX) Write(path, text string) error {
	p, err := fx.inDrafts(path)
	if err != nil {
		return err
	}
	return writeWhole(p, []byte(text), 0o600)
}

func (fx *draftFX) Copy(dir string, ids []string) error {
	if _, err := fx.inDrafts(dir); err != nil {
		return err
	}
	for _, id := range ids {
		name, err := draftName(id)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(filepath.Join(fx.drafts, name))
		if err != nil {
			return err
		}
		if err := writeWhole(filepath.Join(fx.drafts, dir, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (fx *draftFX) Differs(dir, id string) (bool, error) {
	if _, err := fx.inDrafts(dir); err != nil {
		return false, err
	}
	name, err := draftName(id)
	if err != nil {
		return false, err
	}
	now, err := os.ReadFile(filepath.Join(fx.drafts, name))
	if err != nil {
		return false, err
	}
	kept, err := os.ReadFile(filepath.Join(fx.drafts, dir, name))
	if err != nil {
		return false, err
	}
	return !bytes.Equal(now, kept), nil
}

// planFile is the plan's path in the session's worktree.
func (fx *draftFX) planFile() string {
	if filepath.IsAbs(fx.plan) {
		return fx.plan
	}
	return filepath.Join(fx.cwd, fx.plan)
}

// stepName reports whether name can name a step's directory under the agents
// dir: flowName's characters allow "." and "..", which name the dir itself and
// its parent.
func stepName(name string) bool {
	return flowName.MatchString(name) && name != "." && name != ".."
}

// keptPlan is where KeepPlan saves the plan for the step name: beside the
// step's other files, <agents dir>/<name>/plan-kept.md.
func (fx *draftFX) keptPlan(name string) (string, error) {
	if !stepName(name) {
		return "", fmt.Errorf("bad step name %q", name)
	}
	return filepath.Join(fx.agents, name, "plan-kept.md"), nil
}

// readKept is the copy KeepPlan saved for name.
func (fx *draftFX) readKept(name string) ([]byte, error) {
	path, err := fx.keptPlan(name)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("no copy of the plan was kept for %s: %w", name, err)
	}
	return b, nil
}

func (fx *draftFX) KeepPlan(name string) error {
	kept, err := fx.keptPlan(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(kept); err == nil {
		return nil // the copy already saved is the one a replay compares with
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	text, err := os.ReadFile(fx.planFile())
	if err != nil {
		return err
	}
	return writeWhole(kept, text, 0o600)
}

// joinMarkerPrefix starts the marker line plan_join.py writes below a plan's
// head.
const joinMarkerPrefix = "<!-- plan_join:"

// aboveMarker is text up to its marker line, which a fenced quote of the
// marker is not, and the whole text when it has none: the plan's head and
// names contract, the part the manager edits, and not the stories the join
// wrote.
func aboveMarker(text string) string {
	lines := strings.Split(text, "\n")
	at := len(lines)
	outsideFences(lines, 0, func(i int) bool {
		if strings.HasPrefix(lines[i], joinMarkerPrefix) {
			at = i
			return false
		}
		return true
	})
	if at == 0 {
		return ""
	}
	return strings.Join(lines[:at], "\n") + "\n"
}

func (fx *draftFX) PlanDiff(name string) (string, error) {
	kept, err := fx.readKept(name)
	if err != nil {
		return "", err
	}
	now, err := os.ReadFile(fx.planFile())
	if err != nil {
		return "", err
	}
	return unifiedDiff(aboveMarker(string(kept)), aboveMarker(string(now)))
}

func (fx *draftFX) DropPlanEdit(first, last string) (string, error) {
	kept, err := fx.readKept(first)
	if err != nil {
		return "", err
	}
	if !stepName(last) {
		return "", fmt.Errorf("bad step name %q", last)
	}
	path := fx.planFile()
	now, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	diff, err := unifiedDiff(string(kept), string(now))
	if err != nil {
		return "", err
	}
	saved := filepath.Join(fx.agents, last, "rejected-plan.diff")
	// A replay finds the plan restored, so its diff is empty: the file an
	// earlier call saved is kept.
	if _, statErr := os.Stat(saved); diff != "" || errors.Is(statErr, fs.ErrNotExist) {
		if err := writeWhole(saved, []byte(diff), 0o600); err != nil {
			return "", err
		}
	}
	if !bytes.Equal(kept, now) {
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if err := config.AtomicWriteFile(path, kept, info.Mode().Perm()); err != nil {
			return "", err
		}
	}
	return saved, nil
}

// unifiedDiff is the unified diff from the text from to the text to, "" when
// they are equal. git makes it, from two files in a temp dir of their own.
func unifiedDiff(from, to string) (string, error) {
	if from == to {
		return "", nil
	}
	dir, err := os.MkdirTemp("", "loom-plan-diff-")
	if err != nil {
		return "", err
	}
	before, after := filepath.Join(dir, "before"), filepath.Join(dir, "after")
	defer func() {
		_ = os.Remove(before)
		_ = os.Remove(after)
		_ = os.Remove(dir)
	}()
	if err := os.WriteFile(before, []byte(from), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(after, []byte(to), 0o600); err != nil {
		return "", err
	}
	var out, errOut bytes.Buffer
	cmd := internalexec.GitCommand(context.Background(), dir, "diff", "--no-index", "--no-color", "--no-ext-diff", "--no-prefix", "--", "before", "after")
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	var exit *exec.ExitError
	if err == nil || (errors.As(err, &exit) && exit.ExitCode() == 1) { // 1: the files differ
		return out.String(), nil
	}
	return "", fmt.Errorf("git diff --no-index: %v: %s", err, strings.TrimSpace(errOut.String()))
}

// The plan's Design stage line starts with designStageLabel, and sits
// directly above the heading planStoriesHeading.
const (
	designStageLabel   = "**Design stage:**"
	planStoriesHeading = "## Stories"
)

func (fx *draftFX) Stamp(line string) (int, error) {
	if strings.ContainsAny(line, "\r\n") || !strings.HasPrefix(line, designStageLabel) {
		return 0, fmt.Errorf("a Design stage line is one line starting %s, not %q", designStageLabel, line)
	}
	path := fx.planFile()
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	lines := strings.Split(string(data), "\n")
	heading := -1
	outsideFences(lines, 0, func(i int) bool {
		if strings.TrimRight(lines[i], " \t\r") == planStoriesHeading {
			heading = i
			return false
		}
		return true
	})
	if heading < 0 {
		return 0, fmt.Errorf("the plan has no %s heading to stamp above", planStoriesHeading)
	}
	at := -1
	outsideFences(lines[:heading], 0, func(i int) bool {
		if strings.HasPrefix(lines[i], designStageLabel) {
			at = i
			return false
		}
		return true
	})
	if at >= 0 {
		lines[at] = line
	} else {
		insert := []string{line, ""}
		if heading > 0 && strings.TrimSpace(lines[heading-1]) != "" {
			insert = []string{"", line, ""}
		}
		lines = slices.Insert(lines, heading, insert...)
	}
	text := strings.Join(lines, "\n")
	if err := config.AtomicWriteFile(path, []byte(text), info.Mode().Perm()); err != nil {
		return 0, err
	}
	return strings.Count(text, "\n"), nil
}

// Every method of flowdraft.Effects is draftFX's, its own or runFX's.
var _ flowdraft.Effects = (*draftFX)(nil)

func (fx *draftFX) Skeleton() (flowdraft.Skeleton, string, error) {
	raw, fails, err := fx.dtools.Skeleton(fx.plan)
	switch {
	case err != nil:
		return flowdraft.Skeleton{}, "", err
	case fails != "":
		return flowdraft.Skeleton{}, strings.TrimSpace(fails), nil
	}
	var sk flowdraft.Skeleton
	if err := json.Unmarshal(raw, &sk); err != nil {
		return flowdraft.Skeleton{}, "", fmt.Errorf("check_plan.py --skeleton --json: %w", err)
	}
	return sk, "", nil
}

func (fx *draftFX) Profile() (string, error) {
	path := filepath.Join(fx.drafts, "profile.md")
	if _, err := os.Stat(path); err == nil {
		return path, nil // written once: every brief names this file
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	block, err := fx.dtools.Drafter()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(block) == "" {
		return "", errors.New("flowconf.py show --for drafter printed no block")
	}
	if err := writeWhole(path, []byte(block), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func (fx *draftFX) Join() (flowdraft.JoinMap, string, error) {
	fails, err := fx.dtools.Join(fx.plan, fx.drafts)
	switch {
	case err != nil:
		return flowdraft.JoinMap{}, "", err
	case fails != "":
		return flowdraft.JoinMap{}, strings.TrimSpace(fails), nil
	}
	b, err := os.ReadFile(filepath.Join(fx.drafts, "join.json"))
	if err != nil {
		return flowdraft.JoinMap{}, "", fmt.Errorf("the join's map: %w", err)
	}
	var jm flowdraft.JoinMap
	if err := json.Unmarshal(b, &jm); err != nil {
		return flowdraft.JoinMap{}, "", fmt.Errorf("join.json: %w", err)
	}
	return jm, "", nil
}

func (fx *draftFX) CheckPlan() ([]flowdraft.Checked, string, []string, error) {
	raw, fails, err := fx.dtools.CheckPlan(fx.plan)
	if err != nil {
		return nil, "", nil, err
	}
	warns, err := fx.dtools.Lint(fx.plan)
	if err != nil {
		return nil, "", nil, err
	}
	if fails != "" {
		return nil, strings.TrimSpace(fails), warns, nil
	}
	var checked struct {
		Stories []flowdraft.Checked `json:"stories"`
	}
	if err := json.Unmarshal(raw, &checked); err != nil {
		return nil, "", nil, fmt.Errorf("check_plan.py --json: %w", err)
	}
	return checked.Stories, "", warns, nil
}

func (fx *draftFX) Premises() (string, error) { return fx.dtools.Premises(fx.plan, fx.base) }

func (fx *draftFX) RosterID() (string, error) { return fx.dtools.Roster() }

// packetLine is the line plan_packet.py prints when it has written a packet:
// the file, its length, and for a --changed packet how many shared names it
// lists.
var packetLine = regexp.MustCompile(`(?m)^wrote (.+): \d+ lines(?:, (\d+) shared names changed)?$`)

func (fx *draftFX) Packet(changed bool) (string, int, error) {
	out, err := fx.dtools.Packet(fx.plan, fx.drafts, fx.base, changed)
	if err != nil {
		return "", 0, err
	}
	m := packetLine.FindStringSubmatch(out)
	if m == nil {
		return "", 0, fmt.Errorf("plan_packet.py printed no `wrote` line: %q", strings.TrimSpace(out))
	}
	names := 0
	if changed {
		if m[2] == "" {
			return "", 0, fmt.Errorf("plan_packet.py --changed printed no count of shared names changed: %q", strings.TrimSpace(out))
		}
		names, _ = strconv.Atoi(m[2])
	}
	return m[1], names, nil
}

func (fx *draftFX) Select() ([]flowdraft.Selected, string, error) {
	out, fails, err := fx.dtools.Select(fx.plan)
	switch {
	case err != nil:
		return nil, "", err
	case fails != "":
		return nil, fails, nil
	}
	var sel []flowdraft.Selected
	for _, l := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimRight(l, "\r"), "Story ")
		if !ok {
			continue // the count line, `N of M stories to review: …`
		}
		id, why, ok := strings.Cut(rest, ": ")
		if !ok || id == "" {
			continue
		}
		sel = append(sel, flowdraft.Selected{ID: id, Review: why == "review" || strings.HasPrefix(why, "review "), Why: why})
	}
	if len(sel) == 0 {
		return nil, "", fmt.Errorf("plan_review.py --select printed no story: %q", strings.TrimSpace(out))
	}
	return sel, "", nil
}

func (fx *draftFX) Price() (flowdraft.Priced, error) {
	raw, err := fx.dtools.CostsDraft(fx.id)
	if err != nil {
		return flowdraft.Priced{}, err
	}
	var got struct {
		Total struct {
			USD     float64 `json:"usd"`
			InclEst float64 `json:"usd_incl_est"`
		} `json:"total"`
		Skeleton float64              `json:"skeleton_review"`
		Risk     float64              `json:"risk_review"`
		Manager  float64              `json:"manager"`
		Recon    float64              `json:"recon"`
		Premise  float64              `json:"premise"`
		Forms    []flowdraft.FormCost `json:"forms"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return flowdraft.Priced{}, fmt.Errorf("agent_costs.py draft --json: %w", err)
	}
	return flowdraft.Priced{USD: got.Total.USD, WithThinking: got.Total.InclEst,
		Skeleton: got.Skeleton, Risk: got.Risk, Manager: got.Manager,
		Recon: got.Recon, Premise: got.Premise, Forms: got.Forms}, nil
}
