# flow

The agent flow: supervised plan execution with a pinned roster of subagents. Loom's draft engine has drafters write a plan's stories from its spec and skeleton, checks and reviews them, and commits the plan, a Go process like the run engine and asking `flow:manager` the same way (`loom flow draft`, in [`../internal/flowdraft`](../internal/flowdraft)), started by `loom flow submit` and the owner's approval of the first gate; loom's run engine runs them story by story, a Go process that dispatches a developer per story, reviewers for each story and the whole, and a doc writer after each story's reviews, each as a headless agent job, runs the gates itself, and asks `flow:manager`, a headless agent, each judgement, and the owner only what it hands over (`loom flow run`, in [`../internal/flowrun`](../internal/flowrun)), started by the owner's start of the second gate; each run leaves a record, and an owner-started retro turns the records into roster changes (`/flow:retro`). `/flow:init` drafts a repo's profile. The rules every controller follows are in [`plugin/docs/dispatch.md`](plugin/docs/dispatch.md); the records' format in [`plugin/docs/records.md`](plugin/docs/records.md).

Moved into loom from the private claude-flow repo at d937675 on 2026-11-05. Its history, its evidence document and its pin provenance before the move stay there. Design: [`../docs/superpowers/specs/2026-11-05-flow-in-loom-distribution-design.md`](../docs/superpowers/specs/2026-11-05-flow-in-loom-distribution-design.md).

## Layout

| Path | What |
|---|---|
| `plugin/.claude-plugin/plugin.json` | the plugin's manifest, name `flow` |
| `plugin/agents/` | the 15 pinned agents: `drafter`, `junior-dev`, `intermediate-dev`, `senior-dev`, `doc-writer`, `verifier`, `spec-reviewer`, `code-quality-reviewer`, `story-reviewer`, `skeleton-reviewer`, `risk-reviewer`, `premise-check`, `recon`, `glance`, `manager` |
| `plugin/skills/` | `init` and `retro` (owner-started, `disable-model-invocation: true`) and `habits` (preloaded by the developers) |
| `plugin/docs/` | `plugin/docs/dispatch.md`, `plugin/docs/design-session.md` (the design session's side of the supervised option), `plugin/docs/records.md` |
| `lib/` | the Python and bash tools, their tests (`*_test.py`, `lib/test.sh`), `lib/guarded-agents.txt`, `lib/banned-tokens.txt`, `lib/prices.toml`, `lib/estimates.toml` (the mechanical form's code cap) |
| `superpowers/` | loom's copy of superpowers, specialised for Claude Code: a squashed subtree of obra/superpowers; `superpowers/UPSTREAM.md` names the upstream version and lists every change loom made |
| `embed.go` | the Go package: the embed, `Write`, `SuperpowersDir`, `RosterID`, `Guarded`, `GuardedMode`, `IsRoot`, `SameTools` |
| `PROVENANCE.md` | pin changes from the move on |

## Names

Claude namespaces a plugin's names: the skills are `/flow:init`, `/flow:retro` and `flow:habits`, and the agents `flow:<name>` (`flow:verifier`, …). Plans name a story's developer bare (`intermediate-dev`); `check_plan.py` also reads `flow:intermediate-dev`.

## A launch's copy

`session` writes a copy into each Claude launch's hooks folder, `<hooks folder>/flow/`, as `Write` lays it out: `plugin/`, `lib/` without its tests, `superpowers/` (its manifest, agents, hooks, skills and licence; scripts keep their execute bit), and `ROSTER`, the roster ID (`loom flow roster <12 hex>`, the SHA-256 over `plugin/`'s files). The launch gets `--plugin-dir <hooks folder>/flow/plugin` and `--plugin-dir <hooks folder>/flow/superpowers` (Claude loads that copy in place of an installed superpowers), `LOOM_FLOW_ROOT=<hooks folder>/flow`, and a PreToolUse hook on Bash, Write and Edit running `loom flow guard`, which runs `lib/git_guard.py` for the agents `lib/guarded-agents.txt` lists. The `flow` setting (`config.json`, default on) turns all of it off.

## Tools

`loom flow <tool>` runs a script from the launch's root (`LOOM_FLOW_ROOT`), or outside a session from a temp copy of the binary's, with `FLOW_ROOT`, `FLOW_DATA` (`<global dir>/flow`) and `FLOW_ROSTER` set.

| Tool | Runs |
|---|---|
| `conf` | `flowconf.py`: key, status, show, state, drafts, vacuous, roster, gates, docs-check, doctor |
| `check-plan` | `check_plan.py`, with three lints over the stories' text, printed as `WARN [lint]` lines: a `Fails without:` test that neither the plan nor the tree holds, a `pub` Rust item's doc link to an item the plan keeps private, a mechanical story's task whose fenced code passes the cap, and a brief story's fenced block, its length past `[brief] line_cap`, and a task its drafter's risk file lists without its sketch's labels; each story's **Form** (full, mechanical or brief); a lint warning for a plan's `**Plan review:**` line, which a plan drafted before 2026-11-20 may carry and the run ignores; `--skeleton PLAN` checks a skeleton's names contract, story list, **Drafts after:** lines, an epic's Part line and the story budget (`plan_skeleton.py`); `--skeleton --json PLAN` prints the story list the draft engine reads (spec, part, budget, contract lines, `**Parallel:**` pairs, and each entry's id, title, tier, form, files, **Drafts after:** ids and landmine markers) |
| `join` | `plan_join.py`: the stories from the drafts, each story's opening lines from its skeleton entry |
| `premises` | `plan_premises.py`, which also flags a type a step adds that a generated file (the profile's `generated` globs) already declares: a TypeScript or JavaScript block is compared with generated TypeScript and JavaScript only, any other block with every generated file, and third-party code (a top-level `vendor/` or `third_party/`, any `node_modules/`) with none |
| `plan-review` | `plan_review.py --select`: which stories the draft engine's plan review (`flow:risk-reviewer`) reads: a landmine marker in a full story's code, or a task its drafter's risk file (`D/risk/`) lists, a brief story's sketches included; never a mechanical story, and a failure when a mechanical story's risk file lists a task its Form reason doesn't name or a brief story's listed task has no sketch |
| `estimate` | `plan_estimate.py`: a skeleton's stories priced by form, stage by stage, from the run records (the repo's once it has 3 engine runs, else the home store's) or `lib/estimates.toml`'s priors, with the `**Budget:**` line to paste |
| `conformance` | `plan_conformance.py` |
| `costs` | `agent_costs.py`: `session` (with `--plan PLAN`, the draft session's cost by form for the Design stage line), `records [FILE ...]` (a path, or a record's name in the home store: `<key>/<file>.md`; a Plan code table gives each engine run's flow copies, plan-code questions and drafting plus run USD per 1,000 plan lines, the fix and re-review cost of those questions' stories, the plan review's USD per story and the skeleton review's USD a plan, from `plan_measures.py`; an Estimate table gives each budgeted run against its Budget line and each form's cost a story), `run RUN [--json] [--session NAME=ID]` (the JSON is loom's flow board's), `draft DRAFT [--json]` (a loom flow draft's agent runs priced from `<state>/drafts/<id>.json`, with the skeleton review, the risk review, the manager and the per-form split), `design SPEC [--plan PLAN] [--json]` (the design session: the transcripts that wrote the spec, up to the plan's commit; for a later part of an epic, without earlier parts' sessions), `epic SPEC` (an epic's parts: design, drafting and run cost each); `records` and `epic` read both shapes of the Design stage line |
| `doctor` | `flowconf.py doctor` |
| `check-agents` | `lib/check-agents.sh` |
| `wait start NAME -- CMD`, `wait wait (NAME \| --job N) [SECONDS]` | Go: a step as a job in loom's queue, and a bounded wait for it |
| `agent run ROLE < BRIEF`, `agent wait\|answer\|show\|list\|cancel` | Go: a flow agent run headless as an agent job in loom's queue (at its definition's pinned effort unless `--effort` names another, and with a five-minute prompt cache when it pins `cacheTtl: 5m`), its report, and an answer that resumes it, or a second brief that resumes a run that finished (DONE or DONE_WITH_CONCERNS) |
| `gates start (--story COMMIT… \| --final)`, `gates wait [RUN] [SECONDS]`, `gates cancel [RUN]` | Go: the gates as a chain of jobs, each step's verdict, and the resubmission after a final FAIL |
| `draft start PLAN`, `draft wait\|answer\|show\|list\|cancel\|resume` | Go: the draft engine, which `loom flow approve` starts, a `run` job in loom's queue: its state, its questions as cards, its lost-engine resume, and its summary |
| `guard` | Go: the PreToolUse hook |
| `path FILE` | Go: the absolute path of a file in this session's plugin (inside a session only) |
| `import CHECKOUT` | Go: copy a claude-flow checkout's `records/` into `<global dir>/flow/records`, and say where its profiles go |

The engines read a script's answer from its exit code and output. Where 1 is an answer (`check-plan`, `premises`, `conformance`, `join`, `doctor`), the script prints what it found to stdout first: Python exits 1 for an uncaught exception too, so an exit 1 with nothing on stdout, or with a traceback on stderr, stops the engine with the reason. A script that adds such an exit must keep to this. `SameTools` compares a root's `lib/` with the build's, and the error of a root that differs says to replace the copy.

The tools that read a plan's text (`check-plan`, `join`, `premises`, `conformance`) take a code block's ends from one rule, `Fences` in `lib/check_plan.py`: a fence opens at any indent, and closes only on the same character, at least as long, indented at most three columns more (a tab counts four), with nothing but white space after it. So a longer fence holds a shorter one. The Go side reads plans by the same rule (`internal/flowcore/fences.go`), and the tests of both read `testdata/fences.md`, a plan of quoted headings, with the stories it holds in `testdata/fences.json` (neither is embedded). A fence that never closes hides everything below it, so it is named by its line: by `check-plan` before the problems it causes, by `check-plan --skeleton` for the head and the spec, and by `join` for the head and for each draft that has one.

## Data

- A repo's profile is its own `<repo>/.claude/flow.toml`, committed there.
- Run records and retros: `<global dir>/flow/records/<key>/` and `<global dir>/flow/records/retros/` (`~/.loom/flow/…` by default), no repository.
- Words the agents and skills must not hold: `lib/banned-tokens.txt`, plus the owner's private `<global dir>/flow/banned-tokens.txt` when it exists.
