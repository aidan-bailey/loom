# Feedback batch 1 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Fix five places where loom's flow tools and build sweep give a wrong answer without saying so.

**Architecture:** The flow tools are Python in `flow/lib`, embedded in the Go binary and run by `internal/cli` for the draft and run engines. The work makes the tools correct (premises, fences, costs), makes their Go callers fail closed, and carries two new facts (an unclosed fence, an unpriced model) to the places the owner reads.

**Tech Stack:** Go 1.x per `go.mod` (testify), Python 3 standard library only (`unittest`), React and TypeScript under `internal/web/ui` (vitest).

**Spec:** `docs/superpowers/specs/2026-12-22-feedback-batch-1-design.md`

## Global Constraints

- **Commit messages** start with the sub-item's ID in brackets, then a conventional subject: `[ADEVT-1896] fix(flow): …`. End each with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.
- **Commit by path** (`git add <paths>`, `git commit -- <paths>`), never `-a`, `git add -A` or `.`. Never amend, rebase, reset or stash. Stay on the branch.
- **Never run loom** (`./loom`, `go run .`, `loom serve`), and never touch the shared tmux server. Scratch files stay outside the worktree.
- **Everything that compiles or runs tests goes through the queue:** `loom job run -d "<what>" -- <cmd>` (exit 125 is loom's own, not the command's). Go tests run as `env CGO_ENABLED=0 go test …`.
- **Run a flow script by hand** with `python3 -B -I`. After any change under `flow/`, run `bash flow/lib/test.sh`.
- **Every new test must fail without its change.** Check it: write the test first and see it fail for the stated reason.
- **Never edit generated files by hand:** `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `docs/specs/web-api.md`, `internal/web/api.fields`, `internal/web/ui/src/api/gen.ts`, `internal/web/dist/`, `CHANGELOG.md`.
- **No rule goes into a CLAUDE.md** in this batch, except what the cherry-pick of Task 6 brings: `internal/cli/CLAUDE.md` has 2 bytes of room. Facts go in the package's `README.md`.
- **No agent's pins change** (`model`, `effort`, `maxTurns`, `tools`, cache lifetime). `flow/superpowers/` isn't touched.
- **Python stays on the standard library.** New JSON fields are additive; `rpc.Protocol` stays as it is.
- **Exact texts** the spec fixes are quoted in the tasks. Match them to the character.

## Review Focus

1. **A plan with Windows line endings:** a closing fence followed by `\r` still closes, in Python and in Go. (Task 3)
2. **A model with no price that only a manager session used:** it is named too, not only the agents' models. (Tasks 4 and 5)
3. **A flow copy from before this change:** its JSON has no `unpriced_models`, and the figures show unmarked, with no error and no empty line in the cost box. (Task 5)
4. **A traceback inside a script's normal stderr** (a warning that quotes one, indented): it isn't read as a crash. (Task 2)
5. **A marker line swallowed by a fence the manager left open in the plan's head:** the message names the fence, and doesn't tell the reader to add a marker that is there. (Task 3)

---

### Task 1: The premise check (ADEVT-1896 parts A and C, ADEVT-1897)

**Files:**
- Modify: `flow/lib/plan_premises.py` (`Tree.lines` :143, `Walker.walk` :383, `Checker.generated_types` and `check_generated` about :505, the docstring's `generated` entry)
- Modify: `flow/lib/plan_conformance.py:68-73`
- Modify: `flow/lib/langs.py`
- Modify: `flow/README.md:37`
- Test: `flow/lib/plan_premises_test.py`, `flow/lib/plan_conformance_test.py`, `flow/lib/langs_test.py`

**Interfaces:**
- Produces: `langs.is_script(tag: str) -> bool`, true for a fence word or a file extension of the TypeScript and JavaScript family; `Checker.generated_types() -> dict[str, list[tuple[str, int]]]`, every generated file that declares each name, in path order.

Three commits, in this order.

- [ ] **Step 1: Take the fix from PR #21**

```bash
git cherry-pick --no-commit 99d98521
git commit -m "[ADEVT-1896] fix(flow): premises --rev reads a binary generated file instead of crashing" -m "<the original body>" -m "(cherry picked from commit 99d98521edcfb3222a0a103bb7a3310f4de3f59c)" -m "Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>" -- flow/lib/plan_premises.py flow/lib/plan_premises_test.py
```

- [ ] **Step 2: Write the failing conformance test**, `test_a_diff_that_is_not_utf8_is_read`, in `plan_conformance_test.py`: a tracked text file whose new line holds the Latin-1 byte `\xe9` (git shows it as text) is committed as the head; `added_lines(root, base, head)` returns that file's line number. Today it raises `UnicodeDecodeError`.

- [ ] **Step 3: Make `added_lines` pass `errors="replace"`** to its `subprocess.run`. Commit Steps 2 and 3 with Step 5's work.

- [ ] **Step 4: Write the failing comparison tests** in `GeneratedClashTest` (it has `profile(text)` and a plan whose first block is a new Rust `ChartFrame`). Give each test its own plan text and generated files:

| Test | Generated files | Step's block | Result |
|---|---|---|---|
| `test_a_typescript_block_is_not_compared_with_generated_go` | `gen/types.go` with `type ChartFrame struct {` | ` ```ts ` declaring `export interface ChartFrame` into `web/chart.ts` | no `generated` flag |
| `test_a_rust_block_is_compared_with_every_generated_language` | in turn `gen/a.ts`, `gen/a.py`, `gen/a.go`, each declaring `ChartFrame` | ` ```rust ` `pub struct ChartFrame` | flagged each time, naming the file |
| `test_a_go_file_does_not_hide_the_typescript_one` | `gen/a.go` and `gen/b.ts`, both declaring `ChartFrame` | ` ```tsx ` | flagged, naming `gen/b.ts` and not `gen/a.go` |
| `test_a_block_with_no_fence_word_takes_its_files_language` | `gen/types.go` | ` ``` ` with no word, into `web/chart.ts` | no flag |
| `test_a_block_of_unknown_language_is_compared_with_everything` | `gen/types.go` | ` ``` ` with no word, into `notes/chart.txt` | flagged |
| `test_third_party_code_is_not_compared` | in turn `vendor/x/a.go`, `third_party/x/a.go`, `web/node_modules/x/a.ts`, all under generated globs | ` ```rust ` | no flag |
| `test_a_vendor_dir_below_the_top_level_is_compared` | `src/vendor/a.go` | ` ```rust ` | flagged |

- [ ] **Step 5: Implement the comparison.** In `langs.py`, one frozenset holds the family's words and extensions: `ts tsx mts cts js jsx mjs cjs typescript javascript`; `is_script` lower-cases its argument. In `check_generated`, a block's language is the first word of its fence's info string, else its target file's extension; when `is_script` says yes, only generated files whose extension is in the family count. The flag names the first file that counts. `generated_types` skips a path whose first segment is `vendor` or `third_party`, or that has a `node_modules` segment. Leave `glob_match` and `is_generated` alone. Pass `lang` from `on_block` to `check_generated`. Update the module docstring and `flow/README.md:37` to say what is compared with what.

- [ ] **Step 6: Run** `bash flow/lib/test.sh`. Expected: no `FAIL`, exit 0. Then commit: `[ADEVT-1896] fix(flow): premises compares a TypeScript block only with generated TypeScript`.

- [ ] **Step 7: Write the failing test for ADEVT-1897**, `test_an_underscore_item_is_no_name`, in `PlanPremisesTest`'s style with its own plan: a step adds `const _: () = assert!(LIMIT > 0);` and `pub const LIMIT: u32 = 5;` to a Rust file that already holds a `const _` and a `const LIMIT`; a second step adds `var _ io.Reader = (*T)(nil)` to a Go file that holds one. The output has a `defined` flag for `LIMIT` and none for `_`.

- [ ] **Step 8: Add `"_"` to `COMMON_NAMES`**, with a comment: Rust's `const _` and Go's `var _` define nothing, and the cost is that a real `_` in TypeScript or Python is no longer flagged. Run `bash flow/lib/test.sh`, then commit: `[ADEVT-1897] fix(flow): premises no longer flags _ as already defined`.

---

### Task 2: A crashed flow script stops its caller (ADEVT-1896 part B)

**Files:**
- Modify: `flow/embed.go` (new `SameTools`)
- Modify: `internal/cli/flow_conf.go` (`State`, `Gates`, `Vacuous` :85, `scriptTools.run` :253, `Doctor` :269, `DocsCheck` :333, `Select` :410)
- Modify: `internal/cli/flow_submit.go:26-40`
- Modify: `internal/flowpipe/record.go` (beside `CopyDir` :107)
- Modify: `internal/cli/README.md`, `flow/README.md`
- Test: `flow/embed_test.go`, `internal/cli/flow_conf_test.go`, `internal/cli/flow_gates_test.go`, `internal/cli/flow_submit_test.go`, `internal/flowpipe/record_test.go`

**Interfaces:**
- Produces:
  - `flow.SameTools(root string) bool`: whether `root/lib` holds every tool this build ships, byte for byte. `_test.py` files aren't shipped, and extra files in `root/lib` (a `__pycache__`) don't count. A file that is missing or can't be read makes it false.
  - `flowpipe.IsCopyDir(root string) bool`: whether `root` is shaped as `CopyDir` makes one (`…/loom-flow/<id>`).
  - in `internal/cli`: `crashLine(stderr string) (line string, crashed bool)` and `scriptFailure(root, what, why string) error`.

One commit.

- [ ] **Step 1: Write the failing test of `crashLine`**, a table in `flow_conf_test.go`:

| stderr | line | crashed |
|---|---|---|
| `Traceback (most recent call last):\n  File "x.py", line 1\n    f()\nValueError: bad byte\n` | `ValueError: bad byte` | true |
| two tracebacks joined by `During handling of the above exception, another exception occurred:` | the second's exception line | true |
| `Fatal Python error: init_fs_encoding: failed\n` | that line | true |
| `Traceback (most recent call last):\n` alone | that line | true |
| `Error processing line 1 of a.pth:\n\n  Traceback (most recent call last):\n    x\n  ImportError: y\n` | `""` | false |
| `flowconf: the profile can't be read\n`, and `""` | `""` | false |

- [ ] **Step 2: Write the failing tests of the methods.** `stubFlowRoot` and `stubScript{out, errOut, code}` already exist. Let `trace` be the first row's stderr above.
  - `TestScriptTools_ACrashIsAnErrorNamingTheException`: for each of `CheckPlan`, `Premises`, `Conformance`, `Skeleton`, `Join`, `Lint`, `Doctor`, `DocsCheck`, `Select`, a stub that exits 1 with blank stdout and `trace` gives an error containing `ValueError: bad byte`.
  - `TestScriptTools_ACrashAfterOutputIsAnError`: `Premises` with stdout `Story 1: …`, exit 1 and `trace` is an error.
  - `TestScriptTools_AnExitOneWithBlankOutputIsAnError`: `Premises`, exit 1, blank stdout and stderr, is an error saying `plan_premises.py exited 1 and printed nothing`.
  - `TestScriptTools_ANoteBesideOutputIsHarmless`: `Premises`, exit 1, stdout with a flag and stderr `plan_premises: the profile can't be read`, returns the flag.
  - `TestScriptTools_DoctorsExitOneNeedsAFailLine`: exit 1 with stdout `OK profile\n` is an error; exit 1 with a `FAIL` line returns `ok == false` and no error.
  - `TestScriptConf_AVacuousCheckThatCrashesIsAnError`: exit 1 with `trace`, and exit 1 with `flowconf: bad pattern`, are errors of one line; exit 1 with nothing, and with the indented `.pth` traceback, is "not vacuous" with no error.
  - `TestJudgeStep_ACrashedVacuousCheckIsInfraOnOneLine` (`flow_gates_test.go`): `judgeStep` on a `Done` job with a `scriptConf` whose stub crashes gives `verdictInfra`, and `Why` holds `ValueError: bad byte` and no newline.
  - `TestSubmitEstimate_NamesTheException` (`flow_submit_test.go`): the real `submitEstimate` on a stub that crashes gives an error containing `ValueError: bad byte`.
  - `TestScriptFailure_SaysWhenTheToolsAreAnotherBuilds`: a root from `flow.WriteTools` with `lib/plan_premises.py` replaced by a crashing stub gives an error that ends with the session sentence; the same root moved to `<tmp>/loom-flow/p1` gives the pipeline sentence; an unchanged root whose script exits 2 (`plan_join.py` with a bad flag, through `run`) gives neither.
  - Existing tests keep their texts (`flowconf.py docs-check exited 1 and listed no paths: why it failed`, `plan_review.py exited 1 and said nothing`, `check_plan.py exited 2: usage`).

- [ ] **Step 3: Write the failing tests** `TestSameTools` (`flow/embed_test.go`: true for a fresh `Write` and for one with an added `lib/__pycache__/x.pyc`; false with one script changed, and with one removed) and `TestIsCopyDir` (true for `CopyDir("/r/.git", "p1")`; false for `/tmp/loom-flow-123/flow`).

- [ ] **Step 4: Implement.**
  - `crashLine`: a crash starts at a line that begins, at the first column, with `Traceback (most recent call last)` or `Fatal Python error`. The line returned is the fatal line itself, or the first non-blank line after the last such traceback that starts at the first column; with none, the traceback line.
  - `scriptFailure` words every error as `<what>: <why>`, then, when `!flow.SameTools(root)`, `; ` and one sentence. For a session: `this session's flow tools are another build's: relaunch it (pause, then resume)`. For a pipeline's copy: `this pipeline's flow tools are another build's: cancel it and submit the plan again`. With a blank `why` it leaves out `: `.
  - `why` is the end of stderr through the existing `tailOf` (`flow_run_judge.go`), at most `maxRefusal` bytes; `Vacuous` passes one line instead: `crashLine`'s, or the `flowconf:` line.
  - `run`: a code that isn't in `ok` is an error as today. A non-zero code that is in `ok` is an error too when stdout is blank or `crashLine` reports a crash.
  - `Doctor`: a non-zero exit with no `FAIL` line is an error.
  - `Select`: exit 1 with a crash is an error; any other exit 1 stays a failure text.
  - `State`, `Gates`, `DocsCheck` and `submitEstimate` keep their logic and take their wording from `scriptFailure`.

- [ ] **Step 5: Run** `loom job run -d "flow and cli tests" -- env CGO_ENABLED=0 go test ./flow/ ./internal/cli/ ./internal/flowpipe/`. Expected: `ok` three times. If a test elsewhere in `internal/cli` stubs a script with exit 1 and blank stdout, give the stub the output the real script prints; don't weaken the check.

- [ ] **Step 6: Update the docs:** in `internal/cli/README.md` and `flow/README.md`, where they describe how the engines read the scripts' exits. Then commit: `[ADEVT-1896] fix(cli): a flow script that crashes stops its caller instead of reading as a pass`.

---

### Task 3: One reading of a code fence (ADEVT-1898)

**Files:**
- Modify: `flow/lib/check_plan.py` (`FENCE_RE` :113, `parse` :203, `plan_review_line`, `budget_line`, `part_line`, `declared_pairs`, `head_lines` :789)
- Modify: `flow/lib/plan_join.py` (`JoinError`, `unfenced` :101, `join` :171, `main`), `flow/lib/plan_premises.py` (`gather` :302, `Walker.walk` :383), `flow/lib/plan_skeleton.py` (`lint`)
- Modify: `flow/plugin/agents/drafter.md` (beside :214)
- Create: `internal/flowcore/fences.go`, `internal/flowcore/fences_test.go`
- Create: `flow/testdata/fences.md`, `flow/testdata/fences.json`
- Modify: `internal/cli/flow_run_judge.go:256-321`, `internal/cli/flow_draft_fx.go` (`aboveMarker`, `Stamp`), `internal/flowview/plan.go` (`fenceRE`, `parsePlan`, `skeletonOf`)
- Modify: `internal/flowcore/README.md`, `internal/flowview/README.md` (the `plan.go` row), `flow/README.md`
- Test: `check_plan_test.py`, `plan_join_test.py`, `plan_premises_test.py`, `plan_skeleton_test.py`, `internal/flowview/plan_test.go` (create), `internal/cli/flow_run_judge_test.go`, `internal/cli/flow_draft_fx_test.go`, `internal/flowdraft/check_test.go`

**Interfaces:**
- Produces, in Python: `check_plan.Fences`, fed each line in order:

```python
class Fences:
    """Which lines of a document are code, by the Markdown rule both the plan tools and the board follow."""
    line: int | None   # the line that opened the block being read, None outside one
    word: str          # that line's first info word, lower case, "" for none

    def read(self, n: int, line: str) -> str: ...   # "open", "code", "close" or "text"
```

- Produces, in Go: `flowcore.OutsideFences(lines []string, from, maxIndent int, visit func(i int) bool)` and the constant `flowcore.AnyIndent`.
- Produces: `check_plan.unclosed(text: str) -> int | None`, the line of the fence still open at the end; `check_plan.NEVER_CLOSES = "the code fence opened here never closes"`.

The Python and the Go change in one commit, so the board and `check-plan` never disagree.

**The rule, for both languages.** An opener is any indent of spaces and tabs, then three or more backticks or tildes, then an info string; after backticks, the info string holds no backtick. A closer is the same character, at least as long as the opener, indented at most three columns more than it, with nothing but white space after it (a `\r` counts as white space). A tab counts four columns. Everything between is code, and other fence-like lines there are code too. In Go, a line indented more than `maxIndent` opens nothing; `AnyIndent` sets no limit.

- [ ] **Step 1: Write the shared fixture.** `flow/testdata/fences.md` is a small valid plan with a `**Spec:**` line and Stories 1 to 6, each with its four field lines and one `### Task`. Between them they hold these cases, and every quoted heading is `## Story 9…` or `### Task 9…`, so that one read by mistake shows:
  1. a four-backtick `markdown` block that holds a whole three-backtick block, with `## Story 91` before and after it;
  2. a backtick block that holds `~~~` lines, with `## Story 92` between them;
  3. a three-backtick block with a ` ```rust ` line in it, then `## Story 93`, then the closer;
  4. a block indented four spaces inside a list item, closed at the same indent;
  5. a `python` block at column 0 that holds a string with a ` ``` ` line indented four spaces, then `## Story 95`;
  6. a tilde block closed by a longer tilde line with trailing spaces.

  `flow/testdata/fences.json` is `{"stories": [{"id": "1", "line": …, "tasks": 1}, …]}`. `flow/testdata` is outside the embed patterns, so it isn't shipped.

- [ ] **Step 2: Write the failing tests.** Python:
  - `test_the_shared_fixture_gives_its_stories` (`check_plan_test.py`): `parse` on the fixture gives the JSON's ids, lines and task counts and no problems, and gives the same with every line ending turned into `\r\n`.
  - `test_the_fence_rule`: a table over `Fences`: a closer of the other character, a shorter one, one with an info word, one indented four columns more, and one indented by a tab don't close; one indented three more does, and so does one followed by `\r`; ` ```a`b ` opens nothing.
  - `test_a_fence_that_never_closes_fails_first`: a plan whose second story opens a fence at line N and never closes it gives `line N: the code fence opened here never closes` as the first `FAIL [plan]` line, through `main`.
  - `plan_skeleton_test.py`: a fence opened above the marker gives `line N: the code fence opened here never closes` as the first problem; a spec with an unclosed fence before its `## Delivery` gives `the spec <path> line N: the code fence opened here never closes` first.
  - `plan_join_test.py`: `S1.md` and `S3.md` each with an unclosed fence give two lines, `FAIL [join] <plan>: S1.md line A: the code fence opened here never closes` and the same for `S3.md`, and nothing is written. A plan already joined, whose head has a fence left open above the marker, gives `line N: the code fence opened here runs past the marker line (line M)` even when a fence below closes it, and not `the plan has no marker line`. The plan with a marker only inside a closed example fence still says `the plan has no marker line`.
  - `plan_premises_test.py`: a `current` block in four backticks that holds a three-backtick block is matched against the file whole.

  Go:
  - `TestOutsideFences` (`internal/flowcore/fences_test.go`): the same table, plus an opener indented four columns with `maxIndent` 3 (opens nothing) and with `AnyIndent` (opens), and `\r` after a closer.
  - `TestParsePlan_ReadsTheSharedFixtureAsCheckPlanDoes` (`internal/flowview/plan_test.go`): `parsePlan` on `../../flow/testdata/fences.md` gives the JSON's ids and lines.
  - `TestSkeletonOf_StopsAtTheMarkerOutsideAFence`: a four-backtick block that quotes the marker and a three-backtick fence, then the real marker.
  - In `flow_run_judge_test.go`'s answers table: an example indented four spaces that holds ` ``` ` doesn't hide the `## Answers` after it.
  - `TestJoinItem` (`internal/flowdraft/check_test.go`): `S3.md line 40: the code fence opened here never closes` is Story 3's draft failure.

- [ ] **Step 3: Implement the Python.** `Fences` replaces the nine loops in `check_plan.py`, `plan_join.py` and `plan_premises.py`, and `FENCE_RE` goes (grep that nothing imports it). `Walker.walk` takes its `lang` from `Fences.word`. `parse` puts the unclosed fence first in its problems. `JoinError` may carry several messages (`JoinError(*problems)`), and `plan_join.main` prints one `FAIL [join]` line for each. When no marker stands outside a fence, `join` and `plan_skeleton.lint` take the reason from one function in `plan_join.py`, which picks the first that holds:
  1. a fence is still open at the end of the text: `line N: the code fence opened here never closes`;
  2. a line equal to the marker sits inside a fence, and a `## Story` line follows it (so the plan was joined, and the marker isn't an example): `line N: the code fence opened here runs past the marker line (line M)`, N the fence's line and M the last such marker's;
  3. `the plan has no marker line`, as each says it today.

- [ ] **Step 4: Implement the Go.** Move `outsideFences` to `internal/flowcore/fences.go` under the rule, with `fenceOf` unexported beside it. `answersSection` passes 3; `aboveMarker`, `Stamp`, `parsePlan` and `skeletonOf` pass `AnyIndent`. `fenceRE` goes from `plan.go`.

- [ ] **Step 5: Add the sentence to `drafter.md`** beside the line about quoting the marker inside a fenced block: a block whose text holds fences of its own is wrapped in a longer fence, four backticks around three. Leave its front matter alone.

- [ ] **Step 6: Run** `bash flow/lib/test.sh` and `loom job run -d "fence tests" -- env CGO_ENABLED=0 go test ./flow/ ./internal/flowcore/ ./internal/flowview/ ./internal/flowdraft/ ./internal/flowrun/ ./internal/cli/`. Expected: no `FAIL`. Update the three READMEs, then commit: `[ADEVT-1898] fix(flow): close a code fence only on a matching fence, and name one that never closes`.

---

### Task 4: Prices, and reports that name what has none (ADEVT-1895, the tools)

**Files:**
- Modify: `flow/lib/prices.toml`
- Modify: `flow/lib/agent_costs.py` (`figures_and_state` :511, `design_json` :673, `agents_report` :888, the `design` command about :1174)
- Modify: `flow/plugin/docs/records.md:96-113`
- Test: `flow/lib/agent_costs_test.py` (:131, :155, :599), `session/costs` (whatever pins the table)

**Interfaces:**
- Produces: `unpriced_models: list[str]` at the top level of `loom flow costs run|draft|design … --json`, sorted, `[]` for none. In `design` it covers what `total` covers; `builder_check` has its own.

One commit.

- [ ] **Step 1: Change and write the tests.**
  - `test_prices_keep_the_documented_ratios`: `reads` gains `"claude-opus-5-6": 0.05` and `"claude-sonnet-5-6": 0.05`.
  - `test_prices_each_message_once_by_type` and `test_a_model_with_no_price_is_reported_against_prices_toml` now expect `1 requests used claude-unknown-9, with no price in prices.toml; their cost is missing.` (each with its own fixture's model).
  - `test_the_report_names_every_unpriced_model_and_marks_the_total`: `claude-y-9` once and `claude-x-9` twice give `3 requests used claude-x-9, claude-y-9, with no price in prices.toml; their cost is missing.` and a row starting `| **Total (partial)** |`; with only priced models the row starts `| **Total** |` and `no price` appears nowhere.
  - `RunJSONTest`, `DraftCostsTest`, `DesignTest`: `unpriced_models` is the sorted names, taken from agent runs and manager sessions alike, and `[]` when all are priced. A draft's covers its agent records. In `DesignTest`, a builder check on an unpriced model is named in `builder_check.unpriced_models` and not at the top level.
  - The `design` text: `design <spec>: 1 sessions, $0.00 logged (partial: no price for claude-x-9), $0.00 with estimated thinking`, and no `(partial` when all are priced.

- [ ] **Step 2: Run** `python3 -B -m unittest -q agent_costs_test.py` in `flow/lib` and see the new ones fail.

- [ ] **Step 3: Implement.** The rows, as the spec gives them, above the 5.5 rows of their family:

```toml
read = 2026-12-22
claude-opus-5-6 = [4.0, 5.0, 8.0, 0.20, 20.0]
claude-sonnet-5-6 = [2.0, 2.5, 4.0, 0.10, 10.0]
```

  One helper gives the sorted names among a set of models that `price_of` has no row for, and one gives the text ` (partial: no price for a, b)` or `""`. The `agent-costs` comment's keys stay as they are.

- [ ] **Step 4: Run** `bash flow/lib/test.sh` and `loom job run -d "cost tests" -- env CGO_ENABLED=0 go test ./flow/ ./session/costs/ ./core/`. If a Go test used `claude-opus-5-6` or `claude-sonnet-5-6` as its unpriced model, give it `claude-unknown-9`.

- [ ] **Step 5: Update `records.md`:** the JSON objects name `unpriced_models`, and a report whose total is partial says so. Commit: `[ADEVT-1895] fix(flow): price Opus 5.6 and Sonnet 5.6, and name a model with no price`.

---

### Task 5: The board and the budget cards name an unpriced model (ADEVT-1895, the owner's views)

**Files:**
- Modify (first commit): `tools/webshot/fixture/launch-defaults.json`, `internal/web/ui/src/commands/launch.test.ts:25`, `internal/web/ui/src/panels/new/new.test.tsx:25`
- Create: `internal/flowcore/partial.go` with its test
- Modify: `internal/flowview/costs.go`, `core/flows.go` (`flowReadInput.design`, `cloneDesign`, `readFlowJob`, `priceDesign` :537, the cache at :665-676), `core/flow_cards.go:689`
- Modify: `internal/flowdraft/effects.go:140`, `state.go:100`, `commit.go`, `doc.go`; `internal/cli/flow_draft_fx.go:455`
- Modify: `internal/web/flow.go:225` and `costsOf`, `internal/web/ui/src/panels/flow/FlowBody.tsx:669`, `tools/webshot/fixture/flow.json`
- Regenerate: `gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`, `docs/specs/protocol.md`, `internal/web/dist/`
- Modify: `internal/flowview/README.md` (the `costs.go` row), `internal/flowdraft/README.md` if it lists the summary or the stage line
- Test: `internal/flowview/costs_test.go`, `core/flows_test.go`, `core/flow_cards_test.go:1159`, `internal/flowdraft/doc_test.go`, `commit_test.go`, `internal/cli/flow_draft_fx_test.go`, `internal/web/flow_test.go`, `flow.test.tsx:1137`

**Interfaces:**
- Consumes: Task 4's `unpriced_models`.
- Produces: `flowcore.PartialNote(models []string) string`, which is ` (partial: no price for a, b)` or `""`; `flowview.DesignCost{USD float64; UnpricedModels []string}`, which `CostsOf` takes as `design *DesignCost`; `UnpricedModels []string` on `flowview.Priced` (`json:"unpriced_models"`), `flowview.Costs`, `flowdraft.Priced` and `flowdraft.Summary` (`json:"unpriced_models,omitempty"`); the web's `FlowCosts.unpriced_models`.

Two commits.

- [ ] **Step 1: Repair the web check, red on main since ADEVT-1553.** Install the packages with `loom job run -d "web packages" -- pnpm -C internal/web/ui install --frozen-lockfile`. Run `loom job run -d "web check" -- pnpm -C internal/web/ui run check` and see it fail on the missing `instructions`. Add `instructions: true` to the fixture and to each `LaunchDefaults` in the two tests, and run it again: it passes. If anything else fails in it, stop and report it. Commit: `[ADEVT-1895] test(web): the launch defaults' fixtures carry instructions`.

- [ ] **Step 2: Write the failing tests.**
  - `TestPartialNote`: nil and `[]string{}` give `""`; two names give ` (partial: no price for claude-x-9, claude-y-9)`.
  - `TestCostsOf_NamesTheUnpricedModelsOfTheDesignAndTheRun`: a design with `claude-y-9, claude-x-9` and a run with `claude-x-9` give `["claude-x-9", "claude-y-9"]`; a failed pricer (`perr`) leaves the design's; none gives an empty list.
  - `core`: a design JSON with `unpriced_models` reaches `FlowView.Costs.UnpricedModels`, from the cache on a second read too; one without the key gives none.
  - `endedText`: `Cost: $38.20 (partial: no price for claude-x-9) against a budget of $43`, and unchanged with none.
  - `SummaryText`: `Cost: $20.00 (partial: no price for claude-x-9) against a budget of $43.`, and unchanged with none.
  - `DesignStage`: `… UTC: $12.40 logged (partial: no price for claude-x-9), $15.00 with estimated thinking; …`; `designStageUSD` still reads 12.40 from it, and Python's `LOGGED_RE` does too (one line in `agent_costs_test.py`).
  - `draftFX.Price` reads the key; the commit step puts the models in the summary.
  - Web Go: with none, the raw JSON holds `"unpriced_models":[]`.
  - `flow.test.tsx`: `["claude-x-9"]` shows `no price for claude-x-9: its cost is missing`; two names show `no price for claude-x-9, claude-y-9: their cost is missing`; `[]`, `null` and a missing key show no line with `no price`.

- [ ] **Step 3: Implement.** `CostsOf` merges the two lists sorted, each name once. The design cache keeps the names with the figure. The cost box's line has the `not priced yet` line's style and sits under it. The fixture `flow.json` gets `"unpriced_models": []`. The classic web app, the fleet row's chip and the Flows screen stay as they are.

- [ ] **Step 4: Regenerate:** `loom job run -d "web types" -- env CGO_ENABLED=0 go generate ./internal/web`, `loom job run -d "protocol reference" -- env CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update`, `loom job run -d "web bundle" -- pnpm -C internal/web/ui run build`.

- [ ] **Step 5: Run** `loom job run -d "flow cost tests" -- env CGO_ENABLED=0 go test ./core/... ./internal/flowcore/ ./internal/flowview/ ./internal/flowdraft/ ./internal/cli/ ./internal/web/... ./tools/webshot/`, the web check, and `pnpm -C internal/web/ui run dist:check`. Expected: all pass. Update the READMEs, then commit: `[ADEVT-1895] feat(web,core,flow): the cost box and the budget cards name a model with no price`.

---

### Task 6: Cargo 1.100's build layout (ADEVT-1904)

**Files:**
- Modify, by the cherry-pick: `session/README.md`, `session/buildsweep/CLAUDE.md`, `cargo_test.go`, `sweep.go`, `sweep_test.go`
- Modify: `USAGE.md:1808`

Two commits.

- [ ] **Step 1: Take the commit from PR #27** as it is: `git cherry-pick --no-commit 00b0c568`, then commit its five files with the subject `[ADEVT-1904] fix(buildsweep): sweep cargo 1.100's build-dir layout v2`, its original body, `(cherry picked from commit 00b0c568d21bef135a5700efb19c6ef955f25a73)` and the co-author line.

- [ ] **Step 2: Run** `loom job run -d "build sweep tests" -- env CGO_ENABLED=0 go test -v ./session/buildsweep/` and `go run ./tools/claudemd -v` (through the queue). Expected: `ok`; the real-cargo tests run in both layouts with this host's cargo 1.99 and aren't skipped; no budget is exceeded.

- [ ] **Step 3: Extend `USAGE.md`'s "What goes" line** with the new layout: since cargo 1.100, the executables are in `build/<package>/<hash>/out/` of units that build only binaries, tests, benches or examples, and carry no hash in their name. Keep what stays. Read `sweep.go` for the exact rule before writing it. Commit: `[ADEVT-1904] docs(usage): the build sweep reads cargo 1.100's layout`.

---

## After the last task

The closing review and the whole gate are the Epic Runner's: the Go suite, race, `flow/lib/test.sh`, vet, gofmt, the Windows build, the CLAUDE.md lint, the web check and the bundle check, on the tree with `main` merged in.
