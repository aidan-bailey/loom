package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
)

// headlessPreamble goes before every agent run's first prompt (flow in loom
// part 3a, spec §5.4 and §2a, 9), so the agent definitions stay as they
// are. `--agent` turns `--json-schema` off, so the report ends in status
// lines instead.
const headlessPreamble = "You run headless as a loom agent job: nobody can message you, and SendMessage reaches no one. " +
	"Your final answer is your report. Its last line is its status: `STATUS: DONE`, `STATUS: DONE_WITH_CONCERNS`, `STATUS: BLOCKED` " +
	"or `STATUS: NEEDS_CONTEXT`. With NEEDS_CONTEXT, put a line `QUESTION: <your question>` just before it; the answer resumes you. " +
	"Run long steps through `loom flow wait`, as your rules say."

// reviewPreamble follows headlessPreamble for a reviewer's run (flow in loom
// part 3b, spec §5.6): loom flow run routes a review by these lines. The
// wording is the one the part 3b probe saw followed (2026-11-06).
const reviewPreamble = "Before your STATUS line, end your report with one line `FINDING: <severity> <file>:<line> <the fix>` per issue, " +
	"the severity being Critical, Important or Minor, followed by the word design when the fix needs a decision the spec doesn't make " +
	"(`FINDING: Important design a.go:12 <the fix>`), one line `PLAN: <the problem>` " +
	"per problem in the plan's own code, and then `VERDICT: APPROVED` or `VERDICT: CHANGES_REQUESTED`. Write no FINDING or PLAN line when there is none."

// developerPreamble follows headlessPreamble for a developer's run (part 3b,
// planning amendment 6): the run's record counts these lines.
const developerPreamble = "Before your STATUS line, list each deviation from the plan on its own line `DEVIATION: <what and why>`."

// docWriterPreamble follows headlessPreamble for a doc writer's run (the
// doc pass's spec, §4): loom flow run counts these lines and keeps the
// findings for the final round.
const docWriterPreamble = "Before your STATUS line, end your report with one line `DOC: <path> <what changed and why>` per file you changed, " +
	"one line `LESSON: <path> <the trap>` per lesson you wrote, and one line `FINDING: <severity> <file>:<line> <what the code does, and what the spec or plan says>` " +
	"per place the code contradicts the spec or the plan, the severity being Critical, Important or Minor. Write none of these lines when there is none."

// managerPreamble follows headlessPreamble for the manager's run (flow
// pipeline spec §4): the run engine's judge step reads these lines.
const managerPreamble = "Your report states your decision in tagged lines, each value on one physical line: `ANSWER: <the decision>`, " +
	"with `AMEND: <the text that records it in the spec>` when the spec should keep it; or `OWNER: <the question as the owner should read it>` " +
	"with `READING: <what the spec says on it>` and `RECOMMEND: <the answer you would give>`. " +
	"Never answer `stop`, and never end NEEDS_CONTEXT: hand any question the spec does not settle to the owner with `OWNER:`. " +
	"For a draft's settle, triage, plan-check and form questions, edit the plan or skeleton your brief names; after the edit the answer may list, " +
	"one line each with the value on one physical line, `SETTLED: <finding id>: <what changed>`, `CLOSE: <finding id>: <why it is wrong>`, " +
	"`SPLIT: <story id>: <half id>, <half id>`, `FIX: <story id>: <what changed for it>` and `WAVE: <finding id>: <story id>[, <story id>]`; " +
	"on a settle question every finding of the skeleton review gets a SETTLED or a CLOSE line, and on a triage question each finding a fixer left unapplied gets a CLOSE or a WAVE line. " +
	"Then end with `STATUS: DONE`."

// drafterPreamble follows headlessPreamble for a drafter's run (flow pipeline
// spec §13): the draft engine reads these lines.
const drafterPreamble = "Nobody can answer a message, so what you would send goes in your report. Before your STATUS line, write one line " +
	"`ENTRY: <the entry line>: <why it cannot hold>` per entry line that can't hold, and one line `UNAPPLIED: <finding id>: <why>` " +
	"per finding of a fix job that you did not apply, each value on one physical line. For a gap you cannot settle, write " +
	"`QUESTION: <the question>` as the line just before `STATUS: NEEDS_CONTEXT`."

// reconPreamble follows headlessPreamble for a recon's run: a seams review's
// lines, which the draft engine reads.
const reconPreamble = "When the brief asks for a seams review, your report is one line per defect, each on one physical line: " +
	"`FINDING <Critical|Important> Story <id>[, Story <id>]: <the defect, citing both lines>`, with ` ENTRY` after the ids when the finding is an entry's " +
	"(a file outside every Files line is reported against the story that should edit it); `FINDING none` when there is none; " +
	"and a last line before your STATUS line that starts `COVERAGE` and states what you checked."

// skeletonReviewerPreamble follows headlessPreamble for a skeleton review's
// run: the draft engine routes the findings by these lines.
const skeletonReviewerPreamble = "Before your STATUS line, end your report with one line per defect, each on one physical line: " +
	"`FINDING <Critical|Important> SPEC §<section>: <what it mandates or leaves out>; <the case that breaks>; <fix direction>`, " +
	"`FINDING <Critical|Important> CONTRACT <name>: <the defect>` or `FINDING <Critical|Important> ENTRY Story <id> <line>: <the defect>`; " +
	"`FINDING none` when there is none; and a last `COVERAGE` line stating what you checked."

// riskReviewerPreamble follows headlessPreamble for a plan risk review's run.
const riskReviewerPreamble = "Before your STATUS line, end your report with one line per defect, each on one physical line: " +
	"`FINDING <Critical|Important|Minor> plan:<n>: <defect>; <fix direction>` and `SPEC plan:<n>: <what the spec or entry mandates, and why it breaks>`; " +
	"on a re-check, `FIXED <finding>` or `OPEN <finding>: <why>` for each earlier finding; `FINDING none` when there is none; " +
	"and a last `COVERAGE Tasks <x.y, …> read` line."

// premiseCheckPreamble follows headlessPreamble for a premise check's run.
const premiseCheckPreamble = "Before your STATUS line, write one line per flag, each on one physical line: " +
	"`plan:LINE | VERDICT | COSMETIC, DESIGN, or - for HOLDS | evidence file:line | the fix, if any`, " +
	"then the count line `N flags: X hold, Y cosmetic, Z design, W unsure`."

// rolePreamble is headlessPreamble with role's own lines.
func rolePreamble(role string) string {
	switch role {
	case "manager":
		return headlessPreamble + " " + managerPreamble
	case "story-reviewer", "code-quality-reviewer":
		return headlessPreamble + " " + reviewPreamble
	case "junior-dev", "intermediate-dev", "senior-dev":
		return headlessPreamble + " " + developerPreamble
	case "doc-writer":
		return headlessPreamble + " " + docWriterPreamble
	case "drafter":
		return headlessPreamble + " " + drafterPreamble
	case "recon":
		return headlessPreamble + " " + reconPreamble
	case "skeleton-reviewer":
		return headlessPreamble + " " + skeletonReviewerPreamble
	case "risk-reviewer":
		return headlessPreamble + " " + riskReviewerPreamble
	case "premise-check":
		return headlessPreamble + " " + premiseCheckPreamble
	}
	return headlessPreamble
}

// agentTurnCap is an agent run's status when its job stopped at its turn
// cap (part 3b, spec §6): no report, but its session resumes.
const agentTurnCap = "TURN_CAP"

// envAgentRole names the flow agent an agent job runs. The guard doesn't
// need it (the hook's agent_type names the agent, spec §2a, 12); it is the
// job's own record of its role.
const envAgentRole = "LOOM_FLOW_AGENT"

// envFlowPlan names the one file the manager's guard lets it edit
// (flow/lib/git_guard.py --manager): the plan's absolute path. Only a
// manager's job carries it (agentJobEnv); every other agent's environment
// is stripped of it.
const envFlowPlan = "LOOM_FLOW_PLAN"

// maxBrief bounds a brief and an answer: a job's argv is capped at 64 KiB.
const maxBrief = 48 << 10

// agentStatuses are the statuses a report can end with.
var agentStatuses = []string{"DONE", "DONE_WITH_CONCERNS", "NEEDS_CONTEXT", "BLOCKED"}

// agentCommand is the argv of an agent job (spec §5.4): a first run when
// session is "", else a resume of it with prompt as the answer. settings is
// agentSettings' JSON. maxTurns, when positive, is passed as --max-turns:
// `--agent` doesn't apply a definition's maxTurns (part 3b's probe,
// 2026-11-06), so each job carries it. rules are the package rules
// directories it pre-loads, one --add-dir each (package rules spec §2.2).
// prefix, when it isn't "", is the file passed as --append-system-prompt-file:
// the manager's spec, the one placement of a prompt prefix that Claude caches
// (flow pipeline spec §3), on a resume too.
func agentCommand(program, role, effort string, maxTurns int, mode, root, settings, prompt, session string, rules []string, prefix string) []string {
	argv := []string{program, "-p", prompt, "--agent", "flow:" + role,
		"--plugin-dir", filepath.Join(root, "plugin"), "--settings", settings}
	for _, d := range rules {
		argv = append(argv, "--add-dir", d)
	}
	if prefix != "" {
		argv = append(argv, "--append-system-prompt-file", prefix)
	}
	if session != "" {
		argv = append(argv, "--resume", session)
	}
	if maxTurns > 0 {
		argv = append(argv, "--max-turns", strconv.Itoa(maxTurns))
	}
	if mode != "" && mode != "default" {
		argv = append(argv, "--permission-mode", mode)
	}
	if effort != "" {
		argv = append(argv, "--effort", effort)
	}
	return append(argv, "--output-format", "stream-json", "--verbose")
}

// agentSettings is the --settings an agent job runs with: loom's git guard
// on Bash, Write and Edit, and every plugin in off turned off (spec §2a, 11).
func agentSettings(guard string, off map[string]bool) (string, error) {
	doc := map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{
		"matcher": "Bash|Write|Edit",
		"hooks":   []any{map[string]any{"type": "command", "command": guard, "timeout": 10}},
	}}}}
	if len(off) > 0 {
		doc["enabledPlugins"] = off
	}
	b, err := json.Marshal(doc)
	return string(b), err
}

// pluginsOff is every plugin the account's settings (configDir's, else
// ~/.claude's) and the project's (cwd's .claude/settings.json and
// settings.local.json) enable, each mapped to false (spec §2a, 11). A
// settings file that exists but can't be read or decoded is an error: an
// agent never runs with plugins it was meant not to have.
func pluginsOff(configDir, cwd string) (map[string]bool, error) {
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("the account's settings: %w", err)
		}
		configDir = filepath.Join(home, ".claude")
	}
	off := map[string]bool{}
	for _, p := range []string{
		filepath.Join(configDir, "settings.json"),
		filepath.Join(cwd, ".claude", "settings.json"),
		filepath.Join(cwd, ".claude", "settings.local.json"),
	} {
		b, err := os.ReadFile(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		var s struct {
			EnabledPlugins map[string]bool `json:"enabledPlugins"`
		}
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		for name, on := range s.EnabledPlugins {
			if on {
				off[name] = false
			}
		}
	}
	return off, nil
}

// scrubbedVar reports whether an agent job drops the variable name from
// its submitter's environment (spec §2a, 4): the parent Claude session's
// own, which tie a process to that session (its messaging bridge, its mod
// link, its effort).
func scrubbedVar(name string) bool { return flowrun.ScrubbedVar(name) }

// envCache5m makes a Claude session write its prompt cache at five minutes
// where it would write at one hour.
const envCache5m = "FORCE_PROMPT_CACHING_5M"

// agentEnv is an agent job's environment: env without the scrubbed
// variables and LOOM_FLOW_PLAN (agentJobEnv sets it for a manager), with
// LOOM_FLOW_AGENT set to role, for a definition that pins
// `cacheTtl: 5m` the five-minute switch on, and with rules the switch that
// loads each --add-dir directory's CLAUDE.md. `--agent`'s main thread
// writes at the session's lifetime, one hour on a subscription, whatever
// the definition pins (the 2026-11-11 probe); any other ttl leaves the
// submitter's choice as it is.
func agentEnv(env []string, role, ttl string, rules bool) []string {
	out := make([]string, 0, len(env)+3)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if scrubbedVar(name) || name == envAgentRole || name == envFlowPlan || (ttl == "5m" && name == envCache5m) || (rules && name == envRulesFromDirs) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, envAgentRole+"="+role)
	if ttl == "5m" {
		out = append(out, envCache5m+"=1")
	}
	if rules {
		out = append(out, envRulesFromDirs+"=1")
	}
	return out
}

// agentProgram is the Claude CLI agent jobs run: the first word of the
// global config's program, as sessions launch it, else "claude".
func agentProgram() string {
	if words := strings.Fields(claudeProgram()); len(words) > 0 {
		return words[0]
	}
	return "claude"
}

// agentPermissionMode is the global config's Claude permission mode (plan
// amendment 8).
func agentPermissionMode() string {
	dir, err := config.GetGlobalConfigDir()
	if err != nil {
		return "default"
	}
	return config.LoadConfigFrom(dir).Snapshot().PermissionMode()
}

// agentGuard is the guard hook's command: this loom binary's `flow guard`.
func agentGuard() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if strings.Contains(exe, "'") {
		return "", fmt.Errorf("the loom binary's path %s holds a quote", exe)
	}
	return "'" + exe + "' flow guard", nil
}

// agentDefinition is role's definition in root's flow plugin, or false.
func agentDefinition(root, role string) ([]byte, bool) {
	if !flowName.MatchString(role) {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(root, "plugin", "agents", role+".md"))
	return b, err == nil
}

// preloadedSkills is what a first prompt carries for each skill role's
// definition preloads (spec §2a, 10): `--agent`'s main thread doesn't
// preload them as a subagent would. A skill outside the flow plugin is an
// error.
func preloadedSkills(root, role string, definition []byte) (string, error) {
	var out strings.Builder
	for _, name := range frontmatterSkills(definition) {
		short, ok := strings.CutPrefix(name, "flow:")
		if !ok || !flowName.MatchString(short) {
			return "", fmt.Errorf("flow:%s preloads %s, which is not in the flow plugin", role, name)
		}
		body, err := os.ReadFile(filepath.Join(root, "plugin", "skills", short, "SKILL.md"))
		if err != nil {
			return "", fmt.Errorf("flow:%s preloads %s: %w", role, name, err)
		}
		fmt.Fprintf(&out, "Your preloaded skill %s:\n\n%s\n\n", name, strings.TrimSpace(withoutFrontmatter(body)))
	}
	return out.String(), nil
}

// frontmatterSkills is the `skills:` list of a definition's frontmatter, in
// either form: `skills: [a, b]` or a block of `  - a` lines.
func frontmatterSkills(definition []byte) []string {
	front, ok := frontmatter(definition)
	if !ok {
		return nil
	}
	var skills []string
	block := false
	for _, line := range strings.Split(front, "\n") {
		if block {
			item, ok := strings.CutPrefix(strings.TrimSpace(line), "- ")
			if ok && strings.HasPrefix(line, " ") {
				skills = append(skills, strings.Trim(strings.TrimSpace(item), `"'`))
				continue
			}
			block = false
		}
		value, ok := strings.CutPrefix(line, "skills:")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if inline, ok := strings.CutPrefix(value, "["); ok {
			for _, item := range strings.Split(strings.TrimSuffix(inline, "]"), ",") {
				if item = strings.Trim(strings.TrimSpace(item), `"'`); item != "" {
					skills = append(skills, item)
				}
			}
			continue
		}
		block = value == ""
	}
	return skills
}

// frontmatterMaxTurns is a definition's `maxTurns:` value, 0 when it has none.
func frontmatterMaxTurns(definition []byte) int {
	front, ok := frontmatter(definition)
	if !ok {
		return 0
	}
	for _, line := range strings.Split(front, "\n") {
		if v, ok := strings.CutPrefix(line, "maxTurns:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

// frontmatterEffort is a definition's `effort:` value, "" when it has none.
func frontmatterEffort(definition []byte) string {
	front, ok := frontmatter(definition)
	if !ok {
		return ""
	}
	for _, line := range strings.Split(front, "\n") {
		if v, ok := strings.CutPrefix(line, "effort:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// agentEffort is the effort an agent job runs at: the run's own when it
// names one, else its definition's pin. `--agent`'s main thread takes the
// account's effort, and medium on Haiku, whatever the definition pins
// (the 2026-11-11 probe), so every job carries it.
func agentEffort(effort string, definition []byte) string {
	if effort != "" {
		return effort
	}
	return frontmatterEffort(definition)
}

// frontmatterCacheTTL is a definition's `experimental.cacheTtl` ("5m" or
// "1h", the two Claude Code takes), in block or flow form; "" when it pins
// neither.
func frontmatterCacheTTL(definition []byte) string {
	front, ok := frontmatter(definition)
	if !ok {
		return ""
	}
	ttl, block := "", false
	for _, line := range strings.Split(front, "\n") {
		if v, ok := strings.CutPrefix(line, "experimental:"); ok {
			v = strings.TrimSpace(v)
			block = v == ""
			if inner, ok := strings.CutPrefix(v, "{"); ok {
				ttl = cacheTTLValue(strings.TrimSuffix(strings.TrimSpace(inner), "}"))
			}
			continue
		}
		if block && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			if v := cacheTTLValue(line); v != "" {
				ttl = v
			}
			continue
		}
		block = false
	}
	return ttl
}

// cacheTTLValue is the "5m" or "1h" of a `cacheTtl: …` entry, else "".
func cacheTTLValue(entry string) string {
	v, ok := strings.CutPrefix(strings.TrimSpace(entry), "cacheTtl:")
	if !ok {
		return ""
	}
	if v = strings.TrimSpace(v); v == "5m" || v == "1h" {
		return v
	}
	return ""
}

// agentArgv is the argv of a first agent job of role with brief, run in cwd
// from the flow root root with the package rules directories rules (spec
// §5.4), or an *ExitError saying why not: an
// unknown role, an empty or oversized brief, a preloaded skill or the
// settings it can't read. prefix is agentCommand's.
func agentArgv(root, role, effort, cwd string, brief []byte, rules []string, prefix string) ([]string, error) {
	definition, ok := agentDefinition(root, role)
	if !ok {
		return nil, &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow agent: the flow plugin has no agent %s", role)}
	}
	switch {
	case strings.TrimSpace(string(brief)) == "":
		return nil, &ExitError{Code: exitUsage, Msg: "loom flow agent: the brief is empty; give it on stdin"}
	case len(brief) > maxBrief:
		return nil, &ExitError{Code: exitUsage, Msg: "loom flow agent: the brief is at most 48 KiB"}
	}
	skills, err := preloadedSkills(root, role, definition)
	if err != nil {
		return nil, &ExitError{Code: exitNotRun, Msg: "loom flow agent: " + err.Error()}
	}
	settings, err := runSettings(cwd)
	if err != nil {
		return nil, err
	}
	return agentCommand(agentProgram(), role, agentEffort(effort, definition), frontmatterMaxTurns(definition), agentPermissionMode(), root, settings,
		rolePreamble(role)+"\n\n"+skills+string(brief), "", rules, prefix), nil
}

// frontmatter is the text between a file's opening `---` line and the next.
func frontmatter(b []byte) (string, bool) {
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return "", false
	}
	front, _, ok := strings.Cut(rest, "\n---")
	return front, ok
}

// withoutFrontmatter is a file's text past its frontmatter.
func withoutFrontmatter(b []byte) string {
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return text
	}
	if _, body, ok := strings.Cut(rest, "\n---"); ok {
		_, body, _ = strings.Cut(body, "\n")
		return body
	}
	return text
}

// statusLines is a report's last STATUS line's value, markdown's wrapper
// taken off (spec §2a, 9; flowrun.TagLine), or, when it has none, its last
// line that is a status word alone; and for NEEDS_CONTEXT its last QUESTION
// line, wherever it stands. Real runs wrote the question before the status
// line, and once a bare NEEDS_CONTEXT (2026-11-06), and lost the question.
func statusLines(report string) (status, question string) {
	bare := ""
	for _, line := range strings.Split(report, "\n") {
		if v, ok := flowrun.TagLine(line, "STATUS:"); ok {
			status = v
		} else if v, ok := flowrun.TagLine(line, "QUESTION:"); ok {
			question = v
		} else if word := strings.Trim(strings.TrimSpace(line), "*`"); slices.Contains(agentStatuses, word) {
			bare = word
		}
	}
	if status == "" {
		status = bare
	}
	if status != "NEEDS_CONTEXT" {
		question = ""
	}
	return status, question
}

// agentResult is what an agent job's stream-json log says when it ended.
type agentResult struct {
	Session  string
	Status   string
	Report   string
	Question string
	CostUSD  float64
	Turns    int
	Limit    *flowrun.Limit // at flowrun.AgentUsageLimit; At is the caller's
	Why      string         // at flowrun.AgentAPIError: what the error result says
}

// readResult reads an ended agent job's stream-json log: the session from
// its init event, and the report, cost and turns from its result event. An
// error says why the job left no usable report; what was read stays in res.
func readResult(log []byte) (agentResult, error) {
	var res agentResult
	var final []byte
	sc := bufio.NewScanner(bytes.NewReader(log))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Type      string `json:"type"`
			Subtype   string `json:"subtype"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch {
		case ev.Type == "system" && ev.Subtype == "init":
			res.Session = ev.SessionID
		case ev.Type == "result":
			final = slices.Clone(sc.Bytes())
			if ev.SessionID != "" {
				res.Session = ev.SessionID
			}
		}
	}
	if err := sc.Err(); err != nil {
		return res, fmt.Errorf("its output can't be read: %w", err)
	}
	if final == nil {
		return res, errors.New("it ended with no result")
	}
	var result struct {
		Subtype string  `json:"subtype"`
		IsError bool    `json:"is_error"`
		Cost    float64 `json:"total_cost_usd"`
		Turns   int     `json:"num_turns"`
		Result  string  `json:"result"`
		// Set on an API error's result (Claude Code 2.1.322: a usage limit
		// is status 429, api_error "usage_limit_reached").
		APIStatus *int   `json:"api_error_status"`
		APIError  string `json:"api_error"`
	}
	if err := json.Unmarshal(final, &result); err != nil {
		return res, fmt.Errorf("its result can't be read: %w", err)
	}
	res.CostUSD, res.Turns = result.Cost, result.Turns
	// A turn cap ends the job with an error result and no report, but its
	// session resumes (part 3b's probe, 2026-11-06).
	if result.Subtype == "error_max_turns" {
		res.Status = agentTurnCap
		return res, nil
	}
	if result.IsError {
		// A usage limit is no broken agent: it resumes once the limit resets
		// (usage-limit hold spec §3), read as the daemon reads it.
		if l, ok := sched.UsageLimitOf(log); ok {
			res.Status, res.Limit = flowrun.AgentUsageLimit, &flowrun.Limit{Window: l.Window, Resets: l.Resets}
			return res, nil
		}
		why := errorResult(result.Result, result.APIStatus, result.APIError)
		// An API error (an overload, a Cloudflare 403, a dropped connection)
		// is no broken agent either: its session resumes, and the engine
		// retries it on its own before it asks (flowrun.AgentAPIError).
		if result.APIStatus != nil || result.APIError != "" {
			res.Status, res.Why = flowrun.AgentAPIError, why.Error()
			return res, nil
		}
		return res, why
	}
	status, question := statusLines(result.Result)
	switch {
	case status == "":
		return res, errors.New("its report has no STATUS line")
	case !slices.Contains(agentStatuses, status):
		return res, fmt.Errorf("its report has status %q", status)
	case status == "NEEDS_CONTEXT" && question == "":
		return res, errors.New("a question was asked but not given")
	}
	res.Status, res.Report, res.Question = status, result.Result, question
	return res, nil
}

// limitWhy is why a run stopped on l: "it stopped on the account's usage
// limit (5-hour, resets 16:30)".
func limitWhy(l *flowrun.Limit) string {
	return fmt.Sprintf("it stopped on the account's usage limit (%s, resets %s)", sched.WindowLabel(l.Window), sched.ResetText(l.Resets, l.At))
}

// errorResult says what an error result says: its text, and its API
// error's status and kind when it has them, so a usage limit's question names
// the limit and when it resets (thread 19).
func errorResult(text string, status *int, kind string) error {
	msg := "it ended with an error result"
	if t := strings.TrimSpace(text); t != "" {
		msg += ": " + t
	}
	var api []string
	if status != nil {
		api = append(api, fmt.Sprintf("API %d", *status))
	}
	if kind != "" {
		api = append(api, kind)
	}
	if len(api) > 0 {
		msg += " (" + strings.Join(api, ", ") + ")"
	}
	return errors.New(msg)
}

// flowRootOfSession is the launch's flow root, refused outside a session.
func flowRootOfSession() (string, error) {
	root := os.Getenv(flow.EnvRoot)
	switch {
	case root == "":
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow agent: " + flow.EnvRoot + " is unset; run it inside a session loom launched"}
	case !flow.IsRoot(root):
		return "", &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow agent: %s=%s is not a flow root", flow.EnvRoot, root)}
	}
	return root, nil
}
