# The Lean lane

Designed with the owner, 2026-11-30 to 2026-12-01 (session "brainstorming focus"), on top of superpowers v7
under flow (`docs/superpowers/specs/2026-11-30-superpowers-v7-flow-design.md`, merged into this branch).

## Goal

A third way to build a designed feature, between Native (the session builds it alone) and Supervised (flow's
drafted plan run by the engine): cheaper than flow for features of 3,000 to 10,000 code lines, and better than
Native on long features, where one context fills and nothing reviews the work until the end. The design session
recommends one of the three for each plan, with its price.

## Why

Measured over November's work (worktrees begun from 2026-11-03 with at least 500 code lines; every transcript of
each priced with `flow/lib/agent_costs.py` at API list prices; code lines are non-test code files' added lines with
moved lines and generated files taken out):

| Code lines | Flow, USD per 1,000 lines | Native and ad hoc |
|---|---|---|
| 500–3,000 | $41.80 (15 worktrees) | $26.41 (28) |
| 3,000–10,000 | $26.02 (17) | $17.27 (3) |
| 10,000+ | $15.82 (11) | $15.82 (1) |

- Flow's fixed cost (drafting 1.4 to 2.5 times the run, review of every story, the doc pass, the manager) makes a
  small feature cost 1.6 times Native per line; at 10,000 lines and more flow is as cheap as anything.
- Native seldom builds anything long: 4 of its 32 worktrees passed 3,000 lines.
- Escaped fixes (a `fix` commit written after the code it changes landed on main, within 14 days, traced by
  `git blame -w -M -C`): flow 0.31 per 1,000 code lines, Native 0.53. In prader-rs, where most flow runs are, the two
  are level (0.35 against 0.39).
- Flow's catches that pay: `flow:risk-reviewer` on risky plan tasks (22 behaviour bugs for $68.76, about $3 each,
  retro 2026-11-20), the first review of a story (30 behaviour bugs in 187 reviews), the final review (8 in 17 runs).
  Behaviour bugs sit in tasks that invent store-write, transaction, concurrency, outside-call, bounds or auth logic;
  mechanical stories drew none.
- Subagent-driven execution as upstream ships it reviews every task and picks each model by judgment; its controller
  was 32–70% of each session that used it. Flow's retired supervised option, an in-session controller with pinned
  agents, cost $2.35 a story in supervisor and manager against the engine manager's $0.52.

## Decisions

1. **Lean lives in flow's plugin as its own lane** (my call, against the first idea of a separate plugin): it needs
   the repo profile's gates and package rules, the pinned roster, `prices.toml`, the estimator and the record format,
   all of which flow already has. It shares no step with Supervised's drafting or engine.
2. **Superpowers stays as upstream ships it.** Brainstorming and writing-plans are unchanged; Lean is an execution
   skill, `/flow:lean`, steered to through loom's flow context as Supervised is.
3. **Lean reuses the roster's agents at their pins;** no pin changes. Its one new seat, the controller, runs on
   Sonnet at high.
4. **The controller is a fresh session** the owner starts on the plan after `/clear` (my call; the other option, a
   Sonnet orchestrator subagent dispatched from the design session, adds a layer every report passes through).
5. **Review is aimed:** each task the plan marks risky gets a first review; every other task has its gate and the
   final review.
6. **The bars are per 1,000 code lines and set at Lean's size**, not per feature (owner, 2026-12-01).

## §1 Choosing the approach

The design session chooses in two steps.

**Before writing anything.** Brainstorming has sized the work. A small change goes to Native without a question
(the owner may override). A project goes to Supervised when any of these holds, and writing-plans writes nothing,
the session writes the skeleton as today:

- the spec has a `## Delivery` section (an epic);
- the owner wants it to run unattended;
- the design session estimates it at over 10,000 code lines;
- it invents stateful or concurrent logic across many stories.

Otherwise writing-plans writes its plan, with §2's additions.

**After the plan.** The design session runs `loom flow estimate --lean <plan>` (§6) and offers the three approaches
by name, unnumbered, with a price each and one recommendation with a one-sentence reason:

Size decides first, and risk and coupling adjust it:

- **Under 3,000 code lines: Native,** unless at least two tasks are risky and stand alone (no other task uses their
  Interfaces), when Lean's aimed review is worth its controller.
- **3,000 to 10,000: Lean,** unless no task is risky and most tasks use another task's Interfaces, when one context
  that sees every seam (Native) is worth its length.
- **Over 10,000: Supervised.** The plan came out bigger than the spec suggested; the session writes the skeleton from
  the spec, not from the plan.

The 3,000 and 10,000 thresholds are the table's; the estimator's records retune them (§7). The owner may pick any.

**The flow context.** `session/loom_context_flow.md` names the three approaches and points at the rule in the
dispatch guide; it replaces the v7 sentences on the choice rather than adding to them. It reaches every subagent,
whose context Claude passes inline only under 10,000 characters (`TestSubagentContext_FitsClaudesInlineCap`), so
the fragment grows by at most 400 bytes net. Upstream's Subagent-driven is not offered in a repo with a flow profile.

## §2 The plan

A writing-plans plan as upstream writes it (`**Spec:**`, `## Global Constraints`, `## Review Focus`, tasks with
Interfaces blocks, decisions rather than code bodies), plus:

- **A Size line** in the head: `**Size:** about <N> code lines (<T> tasks)`, the design session's estimate.
- **A Risk line** in each task: `**Risk:** none`, or the categories its logic invents from store writes,
  transactions, concurrency, outside calls, bounds and auth, each with a clause saying where.
- **Parts.** A plan of more than 15 tasks is split into ordered parts of at most 15, each its own `## Part <n>`
  section, built and landed one after another (§4). A part may depend on an earlier one.

`loom flow check-plan --lean <plan>` checks the head lines, a Risk line in every task, the categories' names, and
the part sizes, and prints `--json` with each task's line range, risk categories and part. A plan without the Lean
lines is still a valid writing-plans plan for Native.

## §3 The risk review

Before execution, the design session dispatches `flow:risk-reviewer` once with the line ranges of the tasks whose
Risk line isn't `none`. It checks that each task's ordering holds, that each invariant survives each failure path,
and that a test pins it, as it does a brief story's sketch. The session fixes the plan on its findings and commits it.
No risky task, no review.

## §4 Execution: `/flow:lean <plan> [part]`

An owner-started skill in a fresh session on Sonnet at high. If a skill can pin the session's model and effort, the
skill does; if not, it refuses to start on any other model and says which `/model` to use.

The controller keeps the plan as the record of truth and a ledger at `<git-dir>/flow/lean/<plan>/ledger.md`, and per
task, in order:

1. **Builds.** It dispatches by the task's line range: `flow:junior-dev` (Haiku, xhigh) when the task names one or two
   files and specifies every behaviour, else `flow:intermediate-dev` (Sonnet, high), at xhigh when a file the task
   names holds one of the profile's landmine markers. The brief carries the Global Constraints by heading.
2. **Gates.** `loom flow gates start --story <the task's commits>`, read by `flow:verifier`. A failing gate goes back
   to the developer at its base effort.
3. **Reviews a risky task.** `flow:code-quality-reviewer` (Opus, high) reviews the task's commits, with the Review
   Focus lines the task owns. A fix goes to a developer at its base effort and is re-reviewed by
   `flow:story-reviewer`. A task whose Risk line is `none` gets no review here.
4. **Records** in the ledger: the task's commits, its gate verdict, its findings and fixes, and every ruling.

**Questions.** A developer's `NEEDS_CONTEXT` or a plan defect is decided by the controller from the spec and the
plan, and recorded as `Ruling: <what> — <why> — <what it costs if wrong>`; it stops and asks the owner only for an
irreversible or destructive step, a security-sensitive one, or a decision the spec contradicts. The owner reads the
rulings at the end.

**The end of a part, or of the plan.** One `flow:doc-writer` pass over the whole diff; the final gates
(`loom flow gates start --final`); a whole-branch review by `flow:code-quality-reviewer`; one fix round and a
`flow:story-reviewer` re-review. Then the controller writes the record (§5) and stops. The next part starts in a
fresh session.

The controller reads only the agents' report lines, never their transcripts, so its context grows with the
number of tasks, not with their size.

## §5 The record

A run record in flow's format under `$FLOW_DATA/records/<repo key>/`, with `- Lane: lean` in its head: the commit
range, a row a task (developer, tier, risk categories, gate verdict, review findings, fix rounds), the rulings, and
the `agent-costs` comment over the controller session and its agents. `loom flow costs records` and `/flow:retro`
read Lean records beside the engine's, with the lane as a column, so a retro compares them on the same terms.

## §6 The estimate

`loom flow estimate --lean <plan>` prints three prices and a basis for each:

- **Lean:** per task, the developer's figure from the roster's records (junior-dev or intermediate-dev by the task's
  shape), the controller's share, and for a risky task a first review plus the records' fix rounds and re-reviews;
  per part, the doc pass, final gates' verifier and final review; plus the risk review.
- **Native:** the plan's Size line at the Native rate for its size band.
- **Supervised:** the Size line at flow's rate for its size band.

The Native and Supervised rates per size band are this spec's table, held in `estimates.toml` as priors and
restated by a retro; no record holds a Native feature's cost. Until three Lean records exist in the home store, the
Lean figures come from the engine records' per-role averages (intermediate-dev $1.04, junior-dev $0.16, first review
$1.38, fix and re-review about $0.63 a reviewed story) and a controller prior of $0.70 a task, also in
`estimates.toml`.

## §7 Measurement and Wrong-if

Over Lean's first 3 to 5 features of 3,000 to 10,000 code lines, measured as in §Why:

- **Cost:** wrong if all-in spend (the design session, the plan, the risk review and the execution sessions) passes
  **$26 per 1,000 code lines**, flow's rate at that size. The target is about $20.
- **Robustness:** wrong if escaped fixes pass **0.53 per 1,000 code lines** 14 days after landing, Native's rate.
- **Tests:** flagged if tests are under 35% of added lines (Native's share), since test lines earn no credit in the
  cost bar.
- **Routing:** the thresholds of §1 are retuned at the first retro with ten Lean or Native features of a known size.

When the cost bar fails, the first suspects are the controller's share and unreviewed tasks' rework at the final
review; when the robustness bar fails, risky tasks the Risk line missed.

## What's left to the builder

- How the design session estimates code lines from a spec and from a plan (the records calibrate it).
- The ledger's exact layout, and how the controller tells a task's commits apart.
- Whether `flow:junior-dev`'s, `flow:intermediate-dev`'s and `flow:risk-reviewer`'s prompts need a Lean paragraph
  to read a writing-plans task (they were written for drafted stories and the draft's risk files).
- How `/flow:retro` lays out the lane column.

## Testing

- `flow/lib/check_plan_test.py`: `--lean` passes a plan with the head and Risk lines; fails a missing Size line, a
  task without a Risk line, an unknown category, a part over 15 tasks; `--json` carries ranges, risks and parts.
- `flow/lib/plan_estimate_test.py`: `--lean` prices from priors with no Lean records and from records once three
  exist; Native and Supervised by size band.
- `flow/lib/agent_costs_test.py` and the records reader: a `Lane: lean` record totals beside engine records.
- `session/loom_context_test.go`: the flow fragment names Native, Lean and Supervised;
  `TestSubagentContext_FitsClaudesInlineCap` holds.
- `flow/lib/check-agents.sh` lints the new skill.
- The repo gates: `CGO_ENABLED=0 go test ./...`, `bash flow/lib/test.sh`, `go vet`, gofmt, the CLAUDE.md lint.

## Rollout

1. The v7 rollout comes first: the two skeleton headings in pending drafts, then the daemon rebuild, then the
   superpowers switch.
2. Land this; rebuild the daemon (it writes the context and the plugin copy).
3. The next design session that sizes a project of 3,000 to 10,000 lines is the live check: the two-step choice, the
   prices, the risk review, `/flow:lean`, and a record with `Lane: lean`.
4. `flow/PROVENANCE.md` gains a `## Lean lane` entry with this date, the controller's model and effort, and the bars.

## Out of scope

- Unattended or headless Lean runs; Lean questions on the phone.
- Changing any roster pin, or trying Sonnet for re-reviews (a retro's call).
- Upstream's Subagent-driven in flow repos, and any change to superpowers itself.
- The headless design stage (the flow pipeline epic's part 3).
