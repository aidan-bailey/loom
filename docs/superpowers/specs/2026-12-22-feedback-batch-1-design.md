# Feedback batch 1: what is wrong on main today

Epic ADEVT-1894, batch 1: ADEVT-1895, 1896, 1897, 1898 and 1904. Status: waiting for approval.

## Why

Five faults the feedback notes and CI report, each giving a wrong answer without saying so:

| Item | Today | Who it hurts |
|---|---|---|
| 1895 | Opus 5.6 and Sonnet 5.6 usage counts as $0, and the flow board shows the low figure with no mark | anyone reading a cost |
| 1896 | a binary file crashes `loom flow premises --rev`, and the draft and run engines read the crash as "nothing flagged" | every plan in a repo with a vendored image or font |
| 1897 | `const _: () = assert!(…)` is flagged as already defined | plans that add compile-time asserts |
| 1898 | a three-backtick line closes a four-backtick block, so quoted headings read as real stories | plans that carry a Markdown file |
| 1904 | the build sweep finds nothing under cargo 1.100, and two of its tests fail in CI | disk space, and CI on main |

## Goals

- A flow script that crashes stops its caller with the reason. It never reads as a pass.
- A cost that is missing a price says so and names the model: in the cost reports, in the board's cost box, and on the two cards that set a cost against its budget.
- The plan tools and the plan board agree on where a code block ends, by the Markdown rule.

## Non-goals

- No change to how requests are counted (`Usage`, `session/costs`), only prices and wording.
- Stored run records, and what is computed from them (the `records` and `epic` tables, the estimate, the Flows screen's past runs, the median and the projection), stay unmarked. `loom flow costs reprice` repairs only a starting session that ran wholly on one model. Of the 150 records in the home store, one holds unpriced requests: 3 of 14.
- The one-figure chips (the fleet row and the Flows screen) stay unmarked: the board they open carries the mark. The classic web app is frozen and stays as it is.
- No change to superpowers' `task-brief` script, which has the same fence fault: that copy takes only mechanical changes. It goes in the epic's closing summary as something to report upstream.
- No promise that CI turns green. Other workflows on main are red for reasons not yet read.
- Closing PR #21, PR #27 and the feedback threads stays the owner's.

## Constraints

- In 1896, part A lands with or before part B. Otherwise every draft and run in a repo with a binary vendored file stops where today it is skipped.
- `docs/specs/protocol.md`, `docs/specs/web-api.md`, `internal/web/api.fields`, `gen.ts` and `internal/web/dist/` are generated. New JSON fields are additive, so `rpc.Protocol` stays.
- `internal/cli/CLAUDE.md` has 2 bytes left. Its gate rule already says a step whose vacuous check could not run is never a PASS, so no rule is added there.
- A running session keeps the flow copy it launched with, and a pipeline the copy it was approved with. When a script crashes in a copy whose tools aren't this build's, the error says so and how to replace the copy.

## ADEVT-1895: prices, and naming what has none

1. `flow/lib/prices.toml`: `claude-opus-5-6 = [4.0, 5.0, 8.0, 0.20, 20.0]`, `claude-sonnet-5-6 = [2.0, 2.5, 4.0, 0.10, 10.0]`, `read = 2026-12-22`. Both were read on Anthropic's pricing page that day, and neither has a long-prompt tier.
2. `agents_report` (the session, run and draft reports) names the models: `3 requests used claude-x-9, claude-y-9, with no price in prices.toml; their cost is missing.` The total row becomes `**Total (partial)**`. The `agent-costs` comment's shape stays as it is.
3. The JSON of `run`, `draft` and `design` gains `unpriced_models`: the sorted names, `[]` for none. The `design` text line says partial too.
4. The board's cost box shows `no price for claude-x-9: its cost is missing`, for the run's or draft's models and the design session's together. The names go through `flowview.Priced`, core's `priceDesign` and `flowview.Costs` to the web's `FlowCosts.unpriced_models`.
5. The two cards with a budget say `Cost: $12.40 (partial: no price for claude-x-9) against a budget of $30`: the finished draft, where the owner approves the run, and the ended pipeline. The plan's **Design stage** line gains the same words after its `$X logged`, which stays as it is because two readers parse it.

A missing key reads as none, so an older flow copy's figures show as they do today.

The existing `unpriced` list (agents with no transcript yet, shown as `not priced yet: N running`) keeps its meaning.

**Other ways.** Rows alone: the next new model is silently $0 again. Marking every figure, chips and stored records too: more fields through the daemon, for a fault a new row ends. Reporting an unpriced agent as having no figure: no new field, but the board would call a finished agent "running", and a manager with a mix of models would still look cheap.

## ADEVT-1896: premises and crashed scripts

**A. Don't crash.** Take 99d98521 from PR #21: `Tree.lines()` decodes `git show` with `errors="replace"`. `plan_conformance.added_lines` reads its diff the same way.

**B. Fail closed.** In `internal/cli`:

- `scriptTools.run`: an accepted non-zero exit is an error when stdout is blank or stderr shows a crash. A crash is a line that starts, at the first column, with `Traceback (most recent call last)` or `Fatal Python error`. Every script that exits 1 on purpose through this function prints to stdout first. A stderr note beside normal output (premises prints one when the profile can't be read) stays harmless.
- `Doctor`: a non-zero exit with no `FAIL` line is an error.
- `scriptConf.Vacuous`: exit 1 is an error when stderr shows a crash or a line starting `flowconf:`, which the gate already turns into `FAIL (infra)`. A real "not vacuous" prints nothing on stdout, so blank stdout can't be the test here; and other noise on stderr (a broken `.pth` file, `LD_PRELOAD`) must not fail every gate.
- One helper words the error for these and for `DocsCheck`, `Select` and the submit's estimate, which today keeps only the line `Traceback (most recent call last):`. It gives the end of stderr, where Python names the exception; `Vacuous` gives one line, since it lands in a table row.
- When the copy's `lib/` differs from this build's, the helper adds that the tools are another build's, and what to do: relaunch the session (pause, then resume), or for a pipeline cancel it and submit the plan again. `copyWarning` can't tell: it compares the prompts only.

**What the owner sees:** a draft or run whose premise check crashes now stops at that step with the reason, where it used to carry on.

**C. Compare only what can clash.** The check exists because a generator gathers types into one file. A block in the TypeScript and JavaScript family is compared only with generated files of that family. Every other block is compared with every generated file, as today. The block's language is its fence word, else its target file's extension; one that gives neither is compared with everything. The family's words and extensions sit in `langs.py`. `generated_types` keeps every file that declares a name, not the first, so a Go file can't hide the TypeScript one.

`generated_types` also skips third-party code: anything under a top-level `vendor/` or `third_party/`, or under any `node_modules/`. The shared `glob_match` and `is_generated` don't change, so conformance and the docs check still treat those files as generated.

The cost: a TypeScript type that a generator writes out in another language is no longer flagged.

**Other ways.** A and B alone would leave TypeScript names flagged against Go types. Comparing each language only with itself and TypeScript would also drop Rust types generated into Python. Dropping `vendor/**` from the profile would make the docs check and conformance read it as hand-written.

## ADEVT-1897: `_` is no name

Add `_` to `COMMON_NAMES` in `langs.py`. The comment says why (Rust's `const _` and Go's `var _` define nothing) and what it costs: in TypeScript and Python `_` can be a real name, and such a clash is no longer flagged.

## ADEVT-1898: one reading of a code fence

**The rule.** A fence opens on three or more backticks or tildes, at any indent, with an optional info string; after backticks, the info string holds no backtick. It closes only on a line of the same character, at least as long, indented at most three columns more than the opener, with nothing after it but white space. Everything between is code. Indents are spaces or tabs, a tab counting four. Any indent may open a fence, as today, because plans nest blocks in lists; the closer's limit keeps an indented fence inside a code string from ending the block.

**Python.** One small class in `check_plan.py` holds the state and the info word. The nine loops in `check_plan.py`, `plan_join.py` and `plan_premises.py` use it, and `FENCE_RE` goes.

**Go.** `fenceOf` and `outsideFences` move from `internal/cli/flow_run_judge.go` to `internal/flowcore`, following the same rule, with the opener's largest indent as a parameter. Everything that reads a plan passes no limit and so agrees with `check-plan`: the board (`parsePlan`, `skeletonOf`) and the draft's `aboveMarker` and `Stamp`. Only `answersSection`, which reads specs, keeps its limit of three.

**A fence that never closes** now swallows the rest of the plan, where the old toggle would often recover by accident. So it is reported by name:

- `check-plan` FAILs with `line 214: the code fence opened here never closes`, listed before the problems it causes.
- the skeleton check does the same for a fence that opens above the marker, and for one in the spec, where it would hide the `## Delivery` list.
- the join FAILs with the draft's own file and line, `S3.md line 40: …`, one line for each draft that has one, since the draft engine stops after three failed joins.

**The drafter's instructions** gain one sentence: wrap text that holds fences of its own in a longer fence. Its pins don't change.

I ran both rules over 4,714 Markdown files in 47 local repos. No file that closes today stops closing, and ten that don't close today do. Eighteen are unclosed under both; one of those that is a plan would FAIL if `check-plan` ran on it again.

**Other ways.** Python alone: the board would list quoted stories that `check-plan` ignores. A Markdown library: a new dependency for one rule, on tools that run on bare Python.

## ADEVT-1904: cargo 1.100

Take 00b0c568 from PR #27 as it is. It applies cleanly to main. A profile directory in the new layout is swept by each unit's kind, and the old layout is still read. `USAGE.md`'s "What goes" line, which the commit misses, gains the new layout in a commit of its own. The rest of PR #27 is batch 7's.

## Tests

Each new test must fail without its change.

- **1895:** the report names two unpriced models and labels the total partial; with none, neither shows. `run`, `draft` and `design` list the models, and `[]` when all are priced. `CostsOf` merges the design's and the run's. The web API sends `[]`, never null. The cost box shows the line, and hides it for an empty or missing list. Both cards and the Design stage line, with and without. The price table's ratio test gains both rows, and the two tests that pin today's sentence change.
- **1896 A:** PR #21's test, and the same for conformance.
- **1896 B:** for each method, a stub script that exits 1 with blank stdout is an error naming the exception, and exit 1 with real output still works. `Doctor` with exit 1 and no FAIL line. `Vacuous`: a crash and a `flowconf:` line are errors; exit 1 with nothing, or with an indented traceback from a `.pth` file, is "not vacuous". A gate whose vacuous check crashes ends `FAIL (infra)` on one line. The old-copy sentence appears for a copy with this build's roster and one changed script, and not for this build's own.
- **1896 C:** a TypeScript block against a generated Go file isn't flagged; a Rust struct against generated TypeScript, Python or Go is; a TypeScript type declared in both a generated `.go` and a generated `.ts` is; a block of unknown language is compared with everything; `vendor/` is skipped at the top level, and `src/vendor/` is not.
- **1897:** Rust and Go steps adding `_` flag nothing, and a real `const LIMIT` clash in the same block is still flagged.
- **1898:** a four-backtick block holding a three-backtick block with `## Story 9` and `### Task` lines; tildes inside backticks; an info string on a would-be closer; an indented block in a list; an indented fence inside a Python string, with a second story after it; the unclosed reports, with two bad drafts in one join. The same fixture text goes through Go's `parsePlan` and gives the same stories. `## Answers` is found as before, including beside an example indented four spaces.
- **1904:** the commit's own tests, run with the real cargo here (1.99, which builds both layouts).

Then the whole gate: the Go suite, race, `flow/lib/test.sh`, vet, gofmt, the Windows build, the CLAUDE.md lint, and the web check and bundle check. golangci-lint can't run in the dev shell and will be reported as skipped.

The web check is already red on main: ADEVT-1553 added `instructions` to the launch defaults, and one fixture and two tests lack it. A small commit adds it first, because the cost box's tests can't run through the check without it.

## Order

1896 A, then B and C; 1897; 1898; 1895; 1904. 1896 and 1897 share `langs.py`, and 1896 and 1898 share `plan_premises.py`. Each item is its own commit or commits, under its own ID. 1898's Python and Go change in one commit, so the board and `check-plan` never disagree on main.

The merge message says `Closes #1` (premises) and `Closes #7` (fences). Loom has to be rebuilt and running sessions relaunched before any of this takes effect. A pipeline approved before the rebuild, in a repo with a binary file under a generated glob, stops at its premise check with the message above.

## Left to the builder

Names and signatures of the fence helpers, the wording of errors beyond the texts quoted here, how much of stderr an error keeps, and the docs that follow (`internal/flowview/README.md` names the moved patterns and the cost fields, `flow/plugin/docs/records.md` the JSON).
