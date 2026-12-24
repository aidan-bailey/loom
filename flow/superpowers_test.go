package flow

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The checks on loom's copy of superpowers (superpowers/, spec
// docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md).
// They read the source tree, by slash paths from this package's dir.

// skillSizeCap is where Claude Code cuts a skill it re-attaches after a
// compaction (about 5,000 tokens); a rule past it is lost for the rest of the
// session.
const skillSizeCap = 20000

// skillSizeTargets are tighter caps, by skill name, leaving room for flow's
// later injections.
var skillSizeTargets = map[string]int{"subagent-driven-development": 16000, "executing-plans": 16000}

// substitutionAllowed counts the intended $N and $ARGUMENTS in a SKILL.md, by
// path: Claude Code substitutes them when the skill loads.
var substitutionAllowed = map[string]int{"superpowers/skills/delegated-subagent-driven-development/SKILL.md": 1}

// removedFiles are files loom deleted from upstream; no shipped file may name
// one.
var removedFiles = []string{
	"codex-tools.md", "gemini-tools.md", "pi-tools.md", "antigravity-tools.md", "hermes-tools.md", "muse-tools.md",
	"run-hook.cmd", "hooks-cursor.json", "gemini-extension.json",
	"implementer-prompt.md", "task-reviewer-prompt.md", "re-review-prompt.md", "code-reviewer.md", "builder-check-prompt.md",
	"claude-code-tools.md",
}

// shippedDirs are the parts of superpowers/ that flow.Write ships.
var shippedDirs = []string{"superpowers/.claude-plugin", "superpowers/agents", "superpowers/hooks", "superpowers/skills"}

// shippedFiles is every file flow.Write ships from superpowers/, by slash path
// from this package's dir, sorted.
func shippedFiles(t *testing.T) []string {
	t.Helper()
	out := append([]string{"superpowers/LICENSE"}, filesUnder(t, shippedDirs...)...)
	sort.Strings(out)
	return out
}

// filesUnder is every file below dirs, by slash path from this package's dir.
func filesUnder(t *testing.T, dirs ...string) []string {
	t.Helper()
	var out []string
	for _, dir := range dirs {
		err := filepath.WalkDir(filepath.FromSlash(dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				out = append(out, filepath.ToSlash(p))
			}
			return nil
		})
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
	}
	return out
}

// read is a source file's text.
func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(p))
	require.NoError(t, err)
	return string(b)
}

// frontmatter is a Markdown file's YAML front matter as top-level keys (a list
// value joined with ", ") and the body after it.
func frontmatter(t *testing.T, p string) (map[string]string, string) {
	t.Helper()
	text := read(t, p)
	rest, ok := strings.CutPrefix(text, "---\n")
	require.True(t, ok, "%s has no front matter", p)
	fm, body, ok := strings.Cut(rest, "\n---\n")
	require.True(t, ok, "%s's front matter is unterminated", p)
	out := map[string]string{}
	var key string
	sc := bufio.NewScanner(strings.NewReader(fm))
	for sc.Scan() {
		line := sc.Text()
		if item, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok && key != "" && strings.HasPrefix(line, " ") {
			if out[key] != "" {
				out[key] += ", "
			}
			out[key] += item
			continue
		}
		if strings.HasPrefix(line, " ") || !strings.Contains(line, ":") {
			continue
		}
		k, v, _ := strings.Cut(line, ":")
		key = k
		out[k] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	return out, body
}

// skillFiles is every superpowers/skills/<name>/SKILL.md, by name.
func skillFiles(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.FromSlash("superpowers/skills/*/SKILL.md"))
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	out := map[string]string{}
	for _, p := range paths {
		p = filepath.ToSlash(p)
		out[path.Base(path.Dir(p))] = p
	}
	return out
}

func TestSuperpowers_SkillsFitTheCompactionCut(t *testing.T) {
	for name, p := range skillFiles(t) {
		n := utf8.RuneCountInString(read(t, p))
		limit := skillSizeCap
		if target, ok := skillSizeTargets[name]; ok {
			limit = target
		}
		t.Logf("%-36s %6d characters, %6d to spare under %d", name, n, limit-n, limit)
		assert.LessOrEqual(t, n, limit, "%s is past %d characters", p, limit)
	}
}

// mdLink is a Markdown link's target.
var mdLink = regexp.MustCompile(`\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)

func TestSuperpowers_RelativeLinksResolve(t *testing.T) {
	for _, p := range shippedFiles(t) {
		if !strings.HasSuffix(p, ".md") {
			continue
		}
		fenced := false
		for i, line := range strings.Split(read(t, p), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				fenced = !fenced
				continue
			}
			if fenced {
				continue
			}
			for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
				target := strings.Trim(m[1], "<>")
				if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "#") {
					continue
				}
				target, _, _ = strings.Cut(target, "#")
				resolved := path.Join(path.Dir(p), target)
				_, err := os.Stat(filepath.FromSlash(resolved))
				assert.NoError(t, err, "%s:%d links %q, which doesn't exist", p, i+1, m[1])
			}
		}
	}
}

// substitution is what Claude Code replaces in a SKILL.md as it loads.
var substitution = regexp.MustCompile(`\$[0-9]|\$ARGUMENTS`)

func TestSuperpowers_NoUnintendedSubstitution(t *testing.T) {
	for _, p := range skillFiles(t) {
		got := len(substitution.FindAllString(read(t, p), -1))
		assert.Equal(t, substitutionAllowed[p], got, "%s holds %d of $N or $ARGUMENTS, which Claude Code would substitute", p, got)
	}
}

func TestSuperpowers_NoMentionOfRemovedFiles(t *testing.T) {
	for _, p := range shippedFiles(t) {
		text := read(t, p)
		for _, gone := range removedFiles {
			assert.NotContains(t, text, gone, "%s names %s, which loom removed", p, gone)
		}
	}
}

// The names flow's guides (plugin/docs/design-session.md, dispatch.md) and
// loom flow's skeleton tools rely on.
func TestSuperpowers_NamesLoomReliesOn(t *testing.T) {
	plans := read(t, "superpowers/skills/writing-plans/SKILL.md")
	for _, want := range []string{"Subagent-driven", "Native", "**Spec:**", "## Global Constraints", "## Review Focus", "docs/superpowers/plans/"} {
		assert.Contains(t, plans, want, "writing-plans")
	}
	brainstorming := read(t, "superpowers/skills/brainstorming/SKILL.md")
	for _, want := range []string{"A small change", "A project", "Builder check", "docs/superpowers/specs/"} {
		assert.Contains(t, brainstorming, want, "brainstorming")
	}
}

// writing-plans' flow branch (the flow injections design, decision 3): only
// where a flow profile exists and the repo defines no supervised option, and
// only when no method was chosen, it asks first and offers Supervised.
func TestSuperpowers_WritingPlansCarriesTheFlowBranch(t *testing.T) {
	plans := read(t, "superpowers/skills/writing-plans/SKILL.md")
	for _, want := range []string{"loom flow conf status", "CLAUDE.md", "already chose", "**Supervised**", "loom flow submit <plan>", "small change", "loom flow path docs/design-session.md", "an earlier choice of Supervised"} {
		assert.Contains(t, plans, want, "writing-plans")
	}
	for _, gone := range []string{"/flow:draft", "/flow:run", "/clear"} {
		assert.NotContains(t, plans, gone, "writing-plans names a removed skill")
	}
	// It asks before the plan is written, so it runs ahead of the plan's
	// steps and the handoff; an upstream pull that moves it below them
	// would ask only once a plan exists.
	flow := strings.Index(plans, "\n## In a Repo with a Flow Profile\n")
	require.NotEqual(t, -1, flow, "writing-plans has no flow section heading")
	for _, later := range []string{"\n## Scope Check\n", "\n## Execution Handoff\n"} {
		assert.Less(t, flow, strings.Index(plans, later), "the flow section comes before %q", strings.TrimSpace(later))
	}
}

// brainstorming's lookups go to flow's pinned agents, and its spikes stay out
// of the repo (the flow injections design, decision 2).
func TestSuperpowers_BrainstormingRoutesItsLookups(t *testing.T) {
	brainstorming := read(t, "superpowers/skills/brainstorming/SKILL.md")
	for _, want := range []string{"flow:recon", "flow:glance", "never Explore", "scratchpad", "one short command", "web research stays yours"} {
		assert.Contains(t, brainstorming, want, "brainstorming")
	}
}

// The builder check reads the repo's code and rules and weighs a gap only the
// owner could close as important: flow's retired builder check's paragraphs,
// ported on the owner's instruction (2026-12-02, PROVENANCE).
func TestSuperpowers_BuilderCheckReadsTheRepoAndWeighsOwnerGaps(t *testing.T) {
	check := read(t, "superpowers/agents/builder-check.md")
	for _, want := range []string{"the CLAUDE.md of each package", "only your human partner could close", "read-only"} {
		assert.Contains(t, check, want, "builder-check")
	}
}

// agentPin is what spec §3 pins for one of superpowers' agents (the owner's
// defaults, 2026-12-02): tools "" means no tools line, so every tool, and
// cacheTTL "" means no experimental.cacheTtl, so Claude's default.
type agentPin struct{ model, effort, tools, skills, cacheTTL string }

var agentPins = map[string]agentPin{
	"implementer":    {"sonnet", "high", "Bash, Read, Write, Edit, SendMessage, ToolSearch", "superpowers:test-driven-development, superpowers:verification-before-completion", ""},
	"task-reviewer":  {"sonnet", "high", "Bash, Read, SendMessage", "", ""},
	"re-reviewer":    {"sonnet", "high", "Bash, Read, SendMessage", "", ""},
	"code-reviewer":  {"opus", "high", "Bash, Read, SendMessage", "", ""},
	"builder-check":  {"opus", "medium", "Bash, Read, SendMessage", "", "5m"}, // the owner: the cache from flow's builder check (2026-12-02), opus at medium after the 5.6 replay (2026-12-23)
	"sdd-controller": {"sonnet", "high", "", "", ""},
}

func TestSuperpowers_AgentsCarryTheirPins(t *testing.T) {
	paths, err := filepath.Glob(filepath.FromSlash("superpowers/agents/*.md"))
	require.NoError(t, err)
	var names []string
	for _, p := range paths {
		names = append(names, strings.TrimSuffix(filepath.Base(p), ".md"))
	}
	var want []string
	for name := range agentPins {
		want = append(want, name)
	}
	assert.ElementsMatch(t, want, names, "superpowers ships exactly the agents spec §3 names")
	for name, pin := range agentPins {
		p := "superpowers/agents/" + name + ".md"
		if _, err := os.Stat(filepath.FromSlash(p)); err != nil {
			continue // reported above
		}
		fm, body := frontmatter(t, p)
		assert.Equal(t, name, fm["name"], p)
		assert.NotEmpty(t, fm["description"], p)
		assert.NotEmpty(t, strings.TrimSpace(body), p)
		assert.Equal(t, pin.model, fm["model"], "%s model", p)
		assert.Equal(t, pin.effort, fm["effort"], "%s effort", p)
		tools, hasTools := fm["tools"]
		if pin.tools == "" {
			assert.False(t, hasTools, "%s has every tool, so no tools line", p)
		} else {
			assert.Equal(t, pin.tools, tools, "%s tools", p)
			assert.NotContains(t, strings.Split(tools, ", "), "Agent", "%s must not dispatch subagents", p)
		}
		assert.Equal(t, pin.skills, fm["skills"], "%s preloads", p)
		raw, _, _ := strings.Cut(read(t, p), "\n---\n")
		raw += "\n"
		if pin.cacheTTL == "" {
			assert.NotContains(t, raw, "cacheTtl", "%s keeps Claude's default cache lifetime", p)
		} else {
			assert.Contains(t, raw, "\nexperimental:\n  cacheTtl: "+pin.cacheTTL+"\n", "%s cache lifetime", p)
		}
		for _, skill := range strings.Split(pin.skills, ", ") {
			if skill == "" {
				continue
			}
			assert.FileExists(t, filepath.FromSlash("superpowers/skills/"+strings.TrimPrefix(skill, "superpowers:")+"/SKILL.md"), "%s preloads %s", p, skill)
		}
		for _, ignored := range []string{"hooks", "mcpServers", "permissionMode"} {
			_, has := fm[ignored]
			assert.False(t, has, "%s sets %s, which Claude ignores in a plugin agent", p, ignored)
		}
	}
}

// Another plugin's agent can share a bare name (feature-dev:code-reviewer), so
// every skill dispatches superpowers' agents by their namespaced names, and
// none of the dispatches these agents replaced goes to a general-purpose one.
func TestSuperpowers_DispatchesNameTheirAgents(t *testing.T) {
	var all strings.Builder
	for _, p := range shippedFiles(t) {
		if strings.HasPrefix(p, "superpowers/skills/") && strings.HasSuffix(p, ".md") {
			all.WriteString(read(t, p))
		}
	}
	for name := range agentPins {
		assert.Contains(t, all.String(), "superpowers:"+name, "no skill dispatches superpowers:%s", name)
	}
	for _, p := range []string{
		"superpowers/skills/subagent-driven-development/SKILL.md",
		"superpowers/skills/requesting-code-review/SKILL.md",
		"superpowers/skills/brainstorming/SKILL.md",
		"superpowers/skills/executing-plans/SKILL.md",
	} {
		assert.NotContains(t, read(t, p), "general-purpose", "%s still dispatches a general-purpose subagent for a pinned agent's job", p)
	}
}

// hookRun runs superpowers' SessionStart hook as Claude does: the event on
// stdin, CLAUDE_PLUGIN_ROOT the plugin and CLAUDE_PROJECT_DIR the project. It
// returns the injected context, "" when the hook printed nothing.
func hookRun(t *testing.T, source, project string, env ...string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	require.NoError(t, err)
	root, err := filepath.Abs("superpowers")
	require.NoError(t, err)
	cmd := exec.Command(bash, filepath.Join(root, "hooks", "session-start"))
	cmd.Stdin = strings.NewReader(`{"session_id":"s","hook_event_name":"SessionStart","source":"` + source + `"}`)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "CLAUDE_PLUGIN_ROOT=" + root, "CLAUDE_PROJECT_DIR=" + project}, env...)
	out, err := cmd.Output()
	require.NoError(t, err, "the hook exits 0")
	if strings.TrimSpace(string(out)) == "" {
		return ""
	}
	var got struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	require.NoError(t, json.Unmarshal(out, &got), "the hook prints JSON: %s", out)
	assert.Equal(t, "SessionStart", got.HookSpecificOutput.HookEventName)
	return got.HookSpecificOutput.AdditionalContext
}

// gitRepo is a fresh repository with a ledger per plan name, each holding its
// first line, and returns its resolved root.
func gitRepo(t *testing.T, ledgers map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, exec.Command("git", "-C", dir, "init", "-q").Run())
	for name, first := range ledgers {
		p := filepath.Join(dir, ".superpowers", "sdd", name, "progress.md")
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(first+"\nTask 1: complete\n"), 0o600))
	}
	return dir
}

func ledgerLine(plan, ledger string) string {
	root, _ := filepath.Abs("superpowers")
	return "SDD in flight: plan " + plan + ", ledger " + ledger + ". If you are executing that plan, read the ledger and " +
		root + "/skills/subagent-driven-development/references/resuming.md before your next dispatch or task."
}

const bootstrap = "You have superpowers"

func TestSuperpowersSessionStart_StartupAndClearInjectOnlyTheBootstrap(t *testing.T) {
	repo := gitRepo(t, map[string]string{"a": "# SDD ledger — plan: docs/a.md"})
	for _, source := range []string{"startup", "clear"} {
		got := hookRun(t, source, repo)
		assert.Contains(t, got, bootstrap, source)
		assert.NotContains(t, got, "SDD in flight", "%s lists no ledger", source)
	}
}

func TestSuperpowersSessionStart_CompactListsEachLedger(t *testing.T) {
	repo := gitRepo(t, map[string]string{"a": "# SDD ledger — plan: docs/a.md", "b": "# SDD ledger — plan: docs/b.md"})
	got := hookRun(t, "compact", repo)
	assert.Contains(t, got, bootstrap)
	assert.Contains(t, got, ledgerLine("docs/a.md", filepath.Join(repo, ".superpowers/sdd/a/progress.md")))
	assert.Contains(t, got, ledgerLine("docs/b.md", filepath.Join(repo, ".superpowers/sdd/b/progress.md")))
}

func TestSuperpowersSessionStart_ResumeListsLedgersWithoutTheBootstrap(t *testing.T) {
	repo := gitRepo(t, map[string]string{"a": "# SDD ledger — plan: docs/a.md"})
	got := hookRun(t, "resume", repo)
	assert.Contains(t, got, ledgerLine("docs/a.md", filepath.Join(repo, ".superpowers/sdd/a/progress.md")))
	assert.NotContains(t, got, bootstrap, "the resumed transcript already holds it")

	assert.Empty(t, hookRun(t, "resume", gitRepo(t, nil)), "nothing to inject, nothing printed")
}

func TestSuperpowersSessionStart_ALedgerThatNamesNoPlan(t *testing.T) {
	repo := gitRepo(t, map[string]string{"stray": "notes"})
	got := hookRun(t, "compact", repo)
	assert.Contains(t, got, ledgerLine("(unnamed)", filepath.Join(repo, ".superpowers/sdd/stray/progress.md")))
}

func TestSuperpowersSessionStart_UnreadableLedger(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	repo := gitRepo(t, map[string]string{"a": "# SDD ledger — plan: docs/a.md"})
	ledger := filepath.Join(repo, ".superpowers/sdd/a/progress.md")
	require.NoError(t, os.Chmod(ledger, 0))
	got := hookRun(t, "compact", repo)
	assert.Contains(t, got, "SDD ledger unreadable: "+ledger+".")
	assert.Contains(t, got, bootstrap)
}

func TestSuperpowersSessionStart_NotARepo(t *testing.T) {
	got := hookRun(t, "compact", t.TempDir())
	assert.Contains(t, got, bootstrap)
	assert.NotContains(t, got, "SDD")
}

// A SessionStart:startup hook can run with a broken PATH
// (anthropics/claude-code#43127): no git means no ledger lines, and the
// bootstrap still lands.
func TestSuperpowersSessionStart_NoGitOnPath(t *testing.T) {
	repo := gitRepo(t, map[string]string{"a": "# SDD ledger — plan: docs/a.md"})
	got := hookRun(t, "compact", repo, "PATH="+t.TempDir())
	assert.Contains(t, got, bootstrap)
	assert.NotContains(t, got, "SDD")
}

// The delegated controller runs SDD one layer down: a forked skill on the
// sdd-controller agent, which carries the model, with the plan as its argument.
func TestSuperpowers_DelegatedControllerForks(t *testing.T) {
	p := "superpowers/skills/delegated-subagent-driven-development/SKILL.md"
	fm, body := frontmatter(t, p)
	assert.Equal(t, "delegated-subagent-driven-development", fm["name"])
	assert.Equal(t, "fork", fm["context"])
	assert.Equal(t, "superpowers:sdd-controller", fm["agent"])
	assert.Equal(t, 1, strings.Count(body, "$ARGUMENTS"), "the plan path, once")
	assert.Contains(t, body, "Rulings I made")
}

// A skill's model or effort would override the session's while it runs.
func TestSuperpowers_MainSessionSkillsSetNoModel(t *testing.T) {
	for _, p := range skillFiles(t) {
		fm, _ := frontmatter(t, p)
		for _, key := range []string{"model", "effort"} {
			_, has := fm[key]
			assert.False(t, has, "%s sets %s", p, key)
		}
	}
}

func TestSuperpowers_PickPointsUseAskUserQuestion(t *testing.T) {
	for _, skill := range []string{"brainstorming", "writing-plans", "finishing-a-development-branch", "using-git-worktrees"} {
		assert.Contains(t, read(t, "superpowers/skills/"+skill+"/SKILL.md"), "AskUserQuestion", skill)
	}
}

// hooks.json's own command, run as Claude does, with the broken startup PATH
// anthropics/claude-code#43127 describes: it must start the script without
// looking anything up on PATH, and say nothing on stderr.
func TestSuperpowersSessionStart_HooksCommandNeedsNoPath(t *testing.T) {
	var cfg struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
				Shell   string `json:"shell"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	require.NoError(t, json.Unmarshal([]byte(read(t, "superpowers/hooks/hooks.json")), &cfg))
	require.Len(t, cfg.Hooks["SessionStart"], 1)
	require.Len(t, cfg.Hooks["SessionStart"][0].Hooks, 1)
	hook := cfg.Hooks["SessionStart"][0].Hooks[0]
	assert.Equal(t, "bash", hook.Shell, "Claude Code resolves the shell itself")

	bash, err := exec.LookPath("bash")
	require.NoError(t, err)
	root, err := filepath.Abs("superpowers")
	require.NoError(t, err)
	cmd := exec.Command(bash, "-c", hook.Command)
	cmd.Stdin = strings.NewReader(`{"source":"startup"}`)
	cmd.Env = []string{"PATH=", "CLAUDE_PLUGIN_ROOT=" + root, "CLAUDE_PROJECT_DIR=" + t.TempDir()}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Run(), "stderr: %s", stderr.String())
	assert.Contains(t, stdout.String(), bootstrap)
	assert.Empty(t, stderr.String())
}

// What superpowers' agents expect from their dispatch, SDD tells its
// controller to give: the old templates carried these, and "only" lists would
// drop them.
func TestSuperpowers_SDDDispatchesGiveWhatItsAgentsAsk(t *testing.T) {
	sdd := read(t, "superpowers/skills/subagent-driven-development/SKILL.md")
	assert.NotContains(t, sdd, "carries only")
	assert.Contains(t, sdd, "the task's number and name and the working tree to work from")
	assert.Contains(t, sdd, "the BASE and HEAD commits")
	fix := read(t, "superpowers/skills/subagent-driven-development/references/fix-loop.md")
	assert.Contains(t, fix, "dispatch a fresh `superpowers:implementer`", "rounds 4-5 name the agent")
}

// unwrapped is a source file's text with each run of white space as one space,
// so that a sentence reads the same however its lines are wrapped.
func unwrapped(t *testing.T, p string) string {
	t.Helper()
	return strings.Join(strings.Fields(read(t, p)), " ")
}

// namesADispatch matches text that tells a dispatch to take a name: the
// implementer's old name, a name parameter spelled out, the two imperatives,
// and a lookup by name. It spares the rule itself and what says what a name
// does.
var namesADispatch = regexp.MustCompile(strings.Join([]string{
	`task-(?:<N>|N|[0-9]+)-impl`,
	"`name: *[^` ]", // with a value: a bare `name:` is the frontmatter key
	"(?i:\\b(?:dispatch|launch|spawn)\\b[^.]{0,80}\\bwith (?:a |the )?`?name\\b)",
	`(?i:\bgive (?:each|every|the|a|an|it|them|your)\b[^.]{0,40}\ba name\b)`,
	`(?i:\b(?:to|by) (?:the|its|their|that) name\b)`,
}, "|"))

// With agent teams on, a named agent loses its preloaded skills and wakes only
// the main session (ADEVT-1925), so no text loom ships tells anyone to name one.
func TestSuperpowers_NoDispatchIsNamed(t *testing.T) {
	for _, caught := range []string{
		"Send it the findings, to `task-3-impl`.",
		"Set `name: review-<N>` on the call.",
		"Dispatch each reviewer with a name you can message.",
		"Give each dispatch a name.",
		"Send it the findings, to the name the ledger records.",
	} {
		assert.Regexp(t, namesADispatch, caught)
	}
	for _, spared := range []string{
		"Give no dispatch a name: with agent teams on.",
		"Give none of them a name: with agent teams on.",
		"Dispatched with a `name`, an agent joins the session as a teammate.",
		"So dispatch an agent that dispatches others without a name.",
		"The lint fails on a `name:` that doesn't match the filename.",
		"Send it the findings, to the agent ID the ledger records.",
		"A change goes back to the names contract.",
	} {
		assert.NotRegexp(t, namesADispatch, spared)
	}

	guides := filesUnder(t, "plugin/agents", "plugin/docs", "plugin/skills")
	// filesUnder passes over a missing dir, so hold one file of each.
	require.Subset(t, guides, []string{"plugin/agents/recon.md", "plugin/docs/dispatch.md", "plugin/skills/habits/SKILL.md"})
	for _, p := range append(shippedFiles(t), guides...) {
		assert.Empty(t, namesADispatch.FindString(unwrapped(t, p)), "%s tells a dispatch to take a name", p)
	}

	for p, rule := range map[string]string{
		"superpowers/skills/subagent-driven-development/SKILL.md": "Give no dispatch a name: with agent teams on, a named agent loses its skills and wakes only the main session.",
		"superpowers/agents/sdd-controller.md":                    "Give none of them a name: with agent teams on, a named agent's end never reaches you, and you would sleep until someone messages you.",
		"plugin/docs/dispatch.md":                                 "Give no dispatch a name: a teammate also starts without the skills its definition preloads (`flow:habits` for the developers), and nothing wakes it when a background command of its own ends.",
	} {
		assert.Contains(t, unwrapped(t, p), rule, p)
	}
}

// ledgerTemplate is a ledger line as a skill's text spells it.
var ledgerTemplate = regexp.MustCompile("`(Task <N>: [^`]*)`")

// otherImplementerLines is each ledger line text spells that records an
// implementer or an agent ID, and doesn't begin with form.
func otherImplementerLines(text, form string) []string {
	var out []string
	for _, m := range ledgerTemplate.FindAllStringSubmatch(text, -1) {
		line := m[1]
		records := strings.Contains(line, "<ID>") || strings.Contains(line, "implementer")
		if records && !strings.HasPrefix(line, form) {
			out = append(out, line)
		}
	}
	return out
}

// The fix loop finds its implementer by the agent ID the ledger records, which
// resumes an agent where a name doesn't after a restart.
func TestSuperpowers_FixLoopResumesTheLedgersAgent(t *testing.T) {
	const dir = "superpowers/skills/subagent-driven-development/"
	const form = "Task <N>: implementer <ID>"
	skill := unwrapped(t, dir+"SKILL.md")
	fix := unwrapped(t, dir+"references/fix-loop.md")
	resuming := unwrapped(t, dir+"references/resuming.md")

	assert.Contains(t, skill, "Ledger the implementer's agent ID from the dispatch result (`"+form+"`) — fix-loop rounds 1-3 resume this agent.")
	assert.Contains(t, fix, "to the last agent ID the ledger records for the task.")
	assert.Contains(t, fix, "ledgered as `"+form+" (round <R>)`")
	assert.Contains(t, fix, "If that ID can't be resumed (the ledger is from another session), dispatch a fresh implementer carrying the brief path, the report-file path, and the findings, and ledger its ID with its round (`"+form+" (round <R>)`).")
	assert.Contains(t, resuming, "A task whose last line is its implementer's ID may not have reported: read its report file and `git log` before you dispatch it again.")
	assert.Contains(t, resuming, "When that line ends in a round (`"+form+" (round <R>)`), the task is mid-loop at that round: go on with the loop there, instead of dispatching the task again.")

	assert.Equal(t, []string{"Task <N>: dispatched <ID>", "Task <N>: implementer <name>"},
		otherImplementerLines("`Task <N>: dispatched <ID>`, then `Task <N>: implementer <name>`", form))
	assert.Empty(t, otherImplementerLines("`"+form+" (round <R>)`, then `Task <N>: minor (deferred): <one-liner>`", form))
	for p, text := range map[string]string{"SKILL.md": skill, "fix-loop.md": fix, "resuming.md": resuming} {
		assert.Contains(t, text, "`"+form, "%s spells the implementer's ledger line", p)
		assert.Empty(t, otherImplementerLines(text, form), "%s spells it in another form", p)
	}
}

// An implementer whose report only says that it waits for a job reports again
// once the job's message wakes it: reviewing it or replacing it then would be
// work on half a task. The message can go to the controller instead, which then
// passes the result on. A report without a status can also come after the real
// one, from an agent the message woke. SKILL.md opens the file that says so for
// a report with no status too.
func TestSuperpowers_AWaitingImplementerHasNotReported(t *testing.T) {
	handling := unwrapped(t, "superpowers/skills/subagent-driven-development/references/handling-reports.md")
	const waiting = "**Only waiting for a job:** An implementer that reports only that it waits for a job has not reported. Don't review its work, and don't dispatch in its place: its job's message wakes it, and it reports again. If you are a subagent yourself, wait for that job in your own turn, with `loom job wait N --for 170`, again for as long as it says that the job hasn't ended. If the job's message comes to you instead, or the job has ended and the implementer stays silent, send it the result with SendMessage, to the last agent ID the ledger records for the task."
	const noStatus = "**No status:** If the report says only that nothing has changed, a job's message woke the implementer after it had reported: its last report stands, so go on from that. Otherwise ask it for its status with SendMessage, to the last agent ID the ledger records for the task, and don't review its work before it answers."
	assert.Contains(t, handling, waiting+" "+noStatus+" **NEEDS_CONTEXT:**")
	skill := unwrapped(t, "superpowers/skills/subagent-driven-development/SKILL.md")
	assert.Contains(t, skill, "**Any other status, or none** (DONE_WITH_CONCERNS, NEEDS_CONTEXT, BLOCKED): read [references/handling-reports.md](references/handling-reports.md) and follow it, every time you get one.")
}
