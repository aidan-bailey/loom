# Session cost and plan share (ADEVT-564) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every Claude session's `Session` object (device API and integration listener) carries a `usage` block: its cost at API list prices, its tokens by kind and model, and an estimate of its share of its account's 5-hour and 7-day plan windows.

**Architecture:** A new pure package `session/costs` ports `flow/lib/agent_costs.py session`'s counting to Go. It reads each transcript incrementally and keeps each message's state, prices requests with the build's embedded `flow/lib/prices.toml`, and splits plan-window rises across sessions by spend. `core` runs it as a gated job every 30 s over every Claude session's chat dir and puts the result on `InstanceView.Usage`. It also persists the account usage samples (now probed whenever a Claude session runs) and a ledger of killed sessions' spend. `internal/web` maps the result onto `sessionJSON.Usage`.

**Tech Stack:** Go 1.25 (stdlib only, no new dependency), testify, Python 3.11+ for the cross-check against the script.

**Spec:** the weaver repo's `docs/superpowers/specs/2026-12-10-agent-session-cost-design.md` (main), sections *The contract: `Session.usage`* and *Loom half*. It is restated in the Weaver item ADEVT-564, and the contract is copied under Global Constraints.

## Global Constraints

- Contract (field names exact; `usage` is `null`, never absent, when there are no figures):
  ```
  usage: SessionUsage | null      // null: not Claude, no transcript yet, or loom could not read one
  SessionUsage {
    account: string               // "default" for the default account (account.DefaultName), never ""
    usd: number                   // agent_costs.py's `usd`, at API list prices
    usd_thinking: number          // its `usd_thinking`
    unpriced: string[]            // models seen with no price; [] when every model is priced
    tokens: { input, output, cache_read, cache_write, thinking }   // cache_write = write_5m + write_1h
    by_model: [{ model, usd | null, usd_thinking | null, input, output, cache_read, cache_write, thinking }]  // most expensive first
    plan: { five_hour: number | null, seven_day: number | null } | null
    at: string                    // RFC 3339
  }
  ```
- **Counting equals the script.** `usd`, `usd_thinking` and every token field equal `agent_costs.py session`'s figures of the same names on the same transcripts, summed over every conversation in the session's Claude project dir with its subagents.
- **Read only what a transcript appended since the last pass**, never whole files every pass. The first pass after a daemon start reads each file once.
- **One price table:** `flow/lib/prices.toml`, read from the embedded flow copy. No price literal anywhere in Go.
- **No new module dependency** (the repo vendors; parse the TOML subset by hand).
- **The plan estimate is a function of the stored samples, the ledger and the transcripts.** It is never a running total kept only in memory, and a daemon restart leaves it unchanged.
- Repo rules that apply: no test touches the real `~/.loom`, daemon or tmux (`internal/testenv.IsolateLoomDirs`); git through `internalexec.GitCommand` only; `core` imports no UI; `Core` stays value-typed; scratch files outside the worktree; commit with `git commit -m … -- <paths>` and the `[ADEVT-564]` prefix; never edit generated files by hand (`core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `docs/specs/web-api.md`, `internal/web/api.fields`, `internal/web/ui/src/api/gen.ts`); never `git stash`, `--amend` or rebase.
- Run Python with `PYTHONDONTWRITEBYTECODE=1` so no `__pycache__` lands in the worktree.

## Review Focus

1. **A transcript caught mid-write.** A line without its newline at the end of a file must not be lost, and must not be counted twice once the newline arrives (Package A, `TestFile_IncrementalEqualsOneShot` with splits inside lines, and `TestFile_UnterminatedLastLine`).
2. **A transcript that shrinks or is replaced** (Resume's `claudetmp.Fill` restoring a deleted one) has to be re-read from the start, not read from a stale offset (`TestFile_ShrunkOrReplacedFileIsReread`).
3. **A sibling session killed mid-interval** must not hand its share to the survivors (Package B, `TestSessionCosts_AKilledSiblingKeepsItsShareOutOfTheSurvivors`).
4. **A probe whose `resets_at` jitters by seconds** must not count as a reset: that would credit the whole percentage again (Package A, `TestSplitPlan_ResetsAtJitterIsNotAReset`).
5. **A session whose chat dir can't be read**, or one file in it unreadable, shows `usage: null`, not a partial figure (Package B, `TestSessionCosts_AnUnreadableTranscriptGivesNoFigures`).

---

## Task 1 (Package A): `session/costs`, the port, the prices, the plan split (pure)

One implementer, one review, one commit, plus the Python fix commit.

**Files:**
- Modify: `flow/lib/agent_costs.py`: `transcript_usage` and `transcript_effort` read with `path.read_text(encoding="utf-8", errors="replace").split("\n")` in place of `.read_text(errors="replace").splitlines()`. `splitlines` also splits inside a JSON string at a raw U+2028/U+2029/U+0085, which Claude writes unescaped, and drops the record; the locale default can decode as ASCII.
- Modify: `flow/lib/agent_costs_test.py`: a test that a record whose text holds a raw U+2028 is counted (its usage appears in the total).
- Modify: `flow/embed.go`: `func Prices() []byte`, the embedded `lib/prices.toml`.
- Modify: `session/transcript/index.go`: `func Paths(dir string) (conversations []string, agents map[string][]string, err error)`. It lists the files `List` indexes, with `List`'s own filters (regular `<conversation id>.jsonl`; regular `agent-<valid agent id>.jsonl` in `subagent.SubagentsDir`), without reading them. `conversations` are paths sorted by name, and `agents[conversationPath]` that conversation's agent paths sorted by name. Refactor `List` and `agentFiles` so both use the same name predicates.
- Create: `session/costs/prices.go`, `session/costs/pyjson.go`, `session/costs/file.go`, `session/costs/figures.go`, `session/costs/plan.go`, `session/costs/store.go`, with `_test.go` beside each.
- Create: `session/costs/testdata/` (fixture project dir, `script_figures.json`).
- Create: `session/costs/README.md` (facts) and `session/costs/CLAUDE.md` (rules; `session/CLAUDE.md` is at its byte budget, so the package carries its own).

**Interfaces (Produces, for Packages B and C):**

```go
package costs

// Prices is prices.toml: rows in file order (the first prefix match wins, as price_of does).
type Prices struct { /* unexported */ }
func ParsePrices(data []byte) (Prices, error)
func LoadPrices() (Prices, error) // ParsePrices(flow.Prices())

// Usage is agent_costs.py's Usage dataclass, field for field.
type Usage struct {
	Requests, Input, Output, CacheRead, Write5m, Write1h, Over100k, Unpriced, OutputEstimated, Thinking int64
	USD, USDThinking float64
}
func (u *Usage) Add(o Usage)

// Spend is one priced request's place in time: its first record's timestamp and usd + usd_thinking.
type Spend struct { At time.Time; USD float64 }

// File is one transcript read incrementally. The zero value is ready to use.
type File struct { /* offset, file identity, per-message state in first-seen order */ }
func (f *File) Update(path string) error          // reads what was appended since the last call
func (f *File) Figures(p Prices) FileFigures

type FileFigures struct {
	Total   Usage
	ByModel map[string]Usage // keyed by the record's model, "?" when it has none
	Spend   []Spend          // one per request that has a parseable timestamp, in message order
	Ratio   float64          // characters per token used by the thinking estimate
}

// SessionUsage is the contract's block, as Go values. Core puts it on InstanceView.
type SessionUsage struct {
	Account          string
	USD, USDThinking float64
	Unpriced         []string // sorted; never nil
	Tokens           Tokens
	ByModel          []ModelUsage // most expensive first (usd + usd_thinking), unpriced last, ties by name
	Plan             *Plan        // nil: the account has no samples, or its latest sample is not Available
	At               time.Time
}
type Tokens struct{ Input, Output, CacheRead, CacheWrite, Thinking int64 }
type ModelUsage struct {
	Model            string
	USD, USDThinking *float64 // nil for an unpriced model
	Tokens           Tokens
}
type Plan struct{ FiveHour, SevenDay *float64 }

// Summarize sums files' figures (in the order given) into a SessionUsage without Plan and At,
// and returns the files' spend merged and sorted by time.
func Summarize(account string, files []FileFigures) (SessionUsage, []Spend)

// Sample is one account usage probe as it is stored.
type Sample struct {
	At                 time.Time
	Available          bool
	FiveHour, SevenDay *account.Window
}

// SplitPlan estimates each session's share of the plan windows from one account's samples.
// ended is killed sessions' spend: it counts in each interval's total and is credited to no one.
func SplitPlan[K comparable](samples []Sample, sessions map[K][]Spend, ended []Spend) map[K]Plan

// Store persists samples and the ledger under dir (<global dir>/usage).
type Store struct{ Dir string }
func (s Store) AppendSamples(account string, samples []Sample) error  // samples.jsonl
func (s Store) LoadSamples() (map[string][]Sample, error)              // sorted by At per account
func (s Store) AppendEnded(e Ended) error                               // ended.jsonl
func (s Store) LoadEnded() ([]Ended, error)
func (s Store) Compact(cutoff time.Time) error                          // rewrites both files; see A6

// Ended is a killed session's spend, bucketed per minute.
type Ended struct {
	Account string
	Session int64 // the InstanceID it had
	Title   string
	At      time.Time // when it was recorded
	Spend   []Spend   // one point per minute that had spend, stamped with that minute's last request
}
func Bucket(spend []Spend) []Spend // the per-minute bucketing AppendEnded's callers use
```

### A1. The Python fix

- [ ] Write `test_raw_line_separator_inside_text_is_counted` in `flow/lib/agent_costs_test.py`: a two-record transcript whose assistant text holds `" "` written raw (not escaped), and `transcript_usage(path, None, None)[0].requests == 1`.
- [ ] Run `PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -q agent_costs_test` in `flow/lib`. Expected: the new test FAILS (requests 0).
- [ ] Change both reads as in Files. Run `bash flow/lib/test.sh`. Expected: all pass.
- [ ] Commit: `[ADEVT-564] fix(flow): count a transcript record whose text holds a raw line separator`.

### A2. Prices

- [ ] Tests in `session/costs/prices_test.go`: `TestParsePrices_TheShippedTable` (`LoadPrices()` succeeds; `claude-opus-5-5` row is `[4.0, 5.0, 8.0, 0.20, 20.0]`; the Haiku long-prompt tier is `over 100000`, prices `[0.50, 0.625, 1.0, 0.05, 2.50]`; `us_only` is `1.1`). `TestParsePrices_RefusesWhatLoadPricesRefuses`, table-driven: no `us_only`, no `[models]`, no `[long_prompt]` table, a row of 4 numbers, a row holding a string, a tier missing `over` or `prices`, a non-integer `over`, and a line the subset parser doesn't know. Each returns an error.
- [ ] Implement `ParsePrices`, a strict line parser for the subset `prices.toml` uses: `#` comments (also trailing), bare keys, `key = number|date`, `key = [numbers]`, `[models]`, `[long_prompt]` and `[long_prompt.<model>]` headers, integers with `_`. Anything else is an error: fail closed, never a guessed price. `price(model)` returns the first row in file order whose name prefixes the model.

### A3. Python's `json.dumps` length and string lengths

`visible_chars` and `attachment_chars` measure `len(json.dumps(x))` with Python's defaults (`ensure_ascii=True`, separators `", "` and `": "`). `len(str)` counts code points, never bytes.

- [ ] `TestPyDumpsLen` in `pyjson_test.go`, table-driven over raw JSON, each value checked against Python. The implementer runs `python3 -c 'import json,sys; print(len(json.dumps(json.loads(sys.argv[1]))))' '<raw>'` once per case and pastes the number. Cases: `{}`, `[]`, `{"a": 1, "b": [1, 2]}` written without spaces, `"é"` (8), `"😀"` (14), `"\u007f"` written raw (8), `"a/b"` (5), `"\n\t\u0001"` (12), `1.50` (3), `1e5` (8), `1E400` (8, `Infinity`), `-0` (1), `0.00001` (5, `1e-05`), `1e16` (5, `1e+16`), `123456789012345678901234567890` (30), `true`, `null`, and a nested object with a duplicate key (Python keeps the last value at the first key's place, so the length counts the last value).
- [ ] Implement `pyDumpsLen(raw json.RawMessage) int` by walking objects and arrays as `map[string]json.RawMessage` and `[]json.RawMessage`. Length doesn't depend on key order. Strings: 2 quotes plus 2 per `\" \\ \n \r \t \b \f`, 6 per other code point below 0x20, 6 for 0x7f and every BMP code point above it, 12 per astral code point, 1 otherwise. Integers (no `.`, `e`, `E`) are their decimal digits with `-0` as `0`. Floats are Python's `repr`: the shortest round-trip digits (`strconv.FormatFloat(f, 'e', -1, 64)`) laid out in exponent form when the decimal exponent is below -4 or at least 16 (mantissa `d[.ddd]`, `e`, sign, at least 2 digits), else positional with `.0` added when there is no fraction; `±Inf` is `Infinity` or `-Infinity`.

### A4. `File`: the incremental reader and its figures

Port `transcript_usage` and its helpers (`request_usage`, `thinking_estimate`, `visible_chars`, `user_chars`, `result_chars`, `attachment_chars`, `_text_chars`, `has_thinking`, `geo_factor`, `is_long_prompt`, `tier_prices`) line by line. The script is the specification. Mirror its Python-specific behaviour:
- **Message key:** `message.id`, else `record.uuid`, else `strconv.Itoa(len(messages))` at that moment. Each falls through when it is not a non-empty string.
- **Usage values count only when the JSON number is an integer literal** (Python's `isinstance(v, int)`). Merging a repeated ID keeps each top-level integer at its largest. The nested `cache_creation` object stays the first record's.
- **Skips:** a record whose `message` isn't an object is an attachment only when `type == "attachment"`. A user message adds to `results[last]`. An assistant message with no usage object, or with model `<synthetic>`, sets `last` to none. The model is `message.model`, else `"?"`.
- **Floor and thinking:** `floor = ceil(visible / 4)`, and output is raised to it when the logged output is lower. `hidden = max(0, logged - floor)`. The thinking estimate uses banker's rounding (`math.RoundToEven`) over the whole file's steps, then `thinking = max(0, estimate - hidden)`.
- **Float arithmetic in the script's order:** usd is `(in*p_in + w5*p_5m + w1*p_1h + read*p_read + out*p_out) / 1e6 * geo`, totals added request by request in first-seen message order.
- **Lines:** a line is bytes up to `\n`. A line that is not a JSON object is skipped, as `json.loads` failing is.
- **Spend:** each request's `At` is the `timestamp` of the first record of its message ID (RFC 3339; a request without one gets no Spend). Its USD is `usd + usd_thinking`.

Incremental rules for `Update(path)`:
- Remember the byte offset after the last complete line, the file's identity (`os.SameFile` on the `FileInfo`) and the per-message state (key order, model, merged usage, visible chars, result chars, thinking flag, first timestamp, `last`).
- **Reset to zero state and read from 0 when** the file is smaller than the offset or is no longer the same file.
- **Read only from the offset.** Complete lines are consumed. A trailing piece without `\n` is consumed only when it parses as a whole JSON object (an object prefix never does), and the offset then moves past it. Otherwise it is left for the next call.
- **`Figures` recomputes from the state**: the thinking ratio is the whole file's, so a request's thinking estimate can change as the file grows. That is the script's behaviour.

- [ ] Fixtures in `session/costs/testdata/project/`: one or two conversations named by UUID, each with `<id>/subagents/agent-<id>.jsonl` and `.meta.json`. Together they cover:
  - a message logged as several records with growing usage;
  - the output floor (logged output below visible/4);
  - an unpriced model (`claude-unknown-1`);
  - a Haiku 5.5 request whose prompt is over 100,000 tokens;
  - `inference_geo: "us"`;
  - `thinking` and `redacted_thinking` blocks;
  - `tool_use` with non-ASCII input;
  - tool results as a string and as a list;
  - attachments (a `*_delta` with `…Names` keys, a `queued_command`, a `prompt_snapshot`);
  - a `<synthetic>` message;
  - a `cache_creation` object and a flat `cache_creation_input_tokens`;
  - a raw U+2028 in text;
  - one transcript with at least 10 non-thinking steps (its own measured ratio) and one with fewer (the default 2.2).
- [ ] `TestFile_MatchesTheScript`: for each fixture conversation, sum `Figures(LoadPrices()).Total` over the main file and its agents (in `Paths` order) and compare each field with that conversation's entry in `testdata/script_figures.json`: tokens and counts exactly, dollar fields `InDelta 1e-9`. When `python3` is on PATH (skip that half otherwise, as `internal/cli/flow_test.go`'s `needPython` does), it also runs `PYTHONDONTWRITEBYTECODE=1 python3 flow/lib/agent_costs.py session <main.jsonl>` from the repo root. It parses the `<!-- agent-costs {...} -->` comment's `total` and asserts it equals the committed JSON, so the golden can't drift from the script. Generate `script_figures.json` from the script once, after A1.
- [ ] `TestFile_IncrementalEqualsOneShot`: copy a fixture to a temp file a chunk at a time, splitting at every 97th byte (inside lines and inside multi-byte runes) with `Update` after each, and compare `Figures` with a single `Update` of the whole file.
- [ ] `TestFile_UnterminatedLastLine`: a file whose last record lacks `\n` is counted once. Appending `\n` and a new record counts the old one still once.
- [ ] `TestFile_ShrunkOrReplacedFileIsReread`: truncating, and replacing via rename with different content, both give the figures of the new content alone.
- [ ] `TestFile_ReadsOnlyTheAppendedBytes`: after a first `Update`, overwrite bytes before the offset in place (same size, same inode) and append a record. The figures count the append and are unchanged for the overwritten part, which shows the old bytes weren't re-read.
- [ ] `TestSummarize`: two files' figures sum. `CacheWrite = Write5m + Write1h`. `Unpriced` lists the unpriced model and is `[]`, not nil, when none. `ByModel` runs most expensive first with the unpriced model last and its USD fields nil. Spend comes back merged and sorted.
- [ ] Implement `File`, `Figures` and `Summarize`.

### A5. `SplitPlan`

Per window (5-hour, 7-day) separately:

```
points := the samples (sorted by At) whose window is non-nil      // a sample missing it is skipped
for each consecutive pair a, b in points:
    reset := (a.ResetsAt and b.ResetsAt both non-zero and b.ResetsAt - a.ResetsAt > time.Minute)
          || ((a.ResetsAt zero or b.ResetsAt zero) && b.Pct < a.Pct)
    rise := b.Pct if reset else b.Pct - a.Pct
    if rise <= 0: continue
    per session k: s_k := sum of k's Spend with a.At < At <= b.At
    total := sum s_k + sum of ended Spend in (a.At, b.At]
    if total <= 0: continue                                        // unassigned
    share_k += rise * s_k / total
```

Every session gets a non-nil 0 for a window with at least one sample, and nil for a window no sample has. The minute of slack is a deliberate reading of "`resets_at` moved forward": a real reset moves it by at least the window's length, and sub-minute jitter would otherwise re-credit the whole percentage.

- [ ] Tests in `plan_test.go`, each with exact expected numbers:
  - `TestSplitPlan_SplitsARiseBySpend`: two sessions spending $3 and $1 in one interval with a rise of 8 → 6 and 2.
  - `TestSplitPlan_AResetCreditsTheLaterPercentage`: `resets_at` moves forward by 5 h, pct 70 → 10 → rise 10.
  - `TestSplitPlan_ASampleWithNoResetsAt`: the pct falls → reset, rise = later pct. The pct rises → plain difference.
  - `TestSplitPlan_ANegativeRiseWithoutAResetCountsZero`.
  - `TestSplitPlan_AnIntervalWithNoSpendIsUnassigned`: the next interval is still credited.
  - `TestSplitPlan_AGapIsSplitBySpendInsideIt`: a middle sample missing the window is skipped, and spend anywhere in the joined interval counts.
  - `TestSplitPlan_SpendAtASampleBelongsToTheIntervalEndingThere`.
  - `TestSplitPlan_EndedSpendTakesItsPartOfTheTotal`: ended $1 and live $1 with a rise of 4 → live gets 2.
  - `TestSplitPlan_ResetsAtJitterIsNotAReset`: `resets_at` 30 s later and pct 40 → 42 → rise 2, not 42.
  - `TestSplitPlan_ASumCanPass100`.
  - `TestSplitPlan_NoSampleOfAWindowIsNil`.
- [ ] Implement `SplitPlan`. Sort copies of the spends and use prefix sums with binary search per interval, so the cost is O(samples × sessions × log n).

### A6. `Store`

- Both files are JSON lines, mode 0600, in a 0700 dir. Each line carries `"v":1`.
  - `samples.jsonl` line: `{"v":1,"account":"default","at":"<RFC3339Nano>","available":true,"five_hour":{"pct":12.5,"resets_at":"<RFC3339 or empty>"},"seven_day":null}`.
  - `ended.jsonl` line: `{"v":1,"account":…,"session":…,"title":…,"at":…,"spend":[["<RFC3339Nano>",1.25],…]}`.
- Appends open with `O_APPEND|O_CREATE` and write whole lines.
- **Load:** a line that fails to decode, or carries a `v` above 1, is skipped and reported in the returned error (`ErrUnreadLines`, wrapping a count). The good lines are still returned, and `Compact` then refuses to rewrite: nothing silently lost.
- **`Compact(cutoff)`:** per account, let `keep` be the `At` of the latest sample at or before `cutoff`; none means nothing is dropped for that account.
  - Drop that account's samples before `keep`, and every ended spend point at or before `keep`, then ended entries left with no points.
  - Then drop each sample whose neighbours on both sides (same account) are equal to it in `Available` and both windows (nil-ness, `Pct`, `ResetsAt`). That is exact: both of the intervals it bounds rise by 0.
  - Rewrite each file atomically (temp file in the same dir, then rename) only when something changed.
- [ ] Tests: `TestStore_RoundTrips` (samples per account sorted by At, windows and nil windows; ended with its points). `TestStore_UnreadLinesAreKeptAndBlockCompaction` (a garbage line and a `v:2` line: loads the rest, returns `ErrUnreadLines`, `Compact` returns an error and the file is byte-identical). `TestStore_CompactPrunesBeforeTheLastSampleAtTheCutoff`. `TestStore_CompactCollapsesRunsOfEqualSamples`. `TestStore_CompactLeavesTheEstimateUnchanged`: `SplitPlan` over fixture samples, live spend and ended spend gives equal results before and after `Compact` with a cutoff at or before every live session's first spend.
- [ ] `TestBucket`: spend in the same minute sums into one point stamped with its last request. Different minutes stay apart.

### A7. Docs and commit

- [ ] `session/costs/README.md`: what the package reads, the port's correspondence to `agent_costs.py` (function by function), the stored files' shapes, and that dollars are API list prices.
- [ ] `session/costs/CLAUDE.md`, in the repo's rule shape (each rule: what, why, what breaks, **Enforced** by / **Convention**):
  - Change the counting here and in `flow/lib/agent_costs.py` together: **Enforced** by `TestFile_MatchesTheScript`.
  - Price only from `flow.Prices()`: **Convention**.
  - Keep the package free of tmux, UI and core imports: **Convention**.
  - Never let `Compact` rewrite a file with unread lines: **Enforced** by `TestStore_UnreadLinesAreKeptAndBlockCompaction`.
- [ ] Add one line to the docstring of `flow/lib/agent_costs.py`: the daemon ports the `session` counting to Go in `session/costs`, kept equal by `TestFile_MatchesTheScript`.
- [ ] Gates: `CGO_ENABLED=0 go test ./session/... ./flow/...`, `bash flow/lib/test.sh`, `gofmt -l` on changed files, `go run ./tools/claudemd`.
- [ ] Commit: `[ADEVT-564] feat(costs): price a session's transcripts incrementally and split plan windows by spend`.

---

## Task 2 (Package B): core: the cost pass, the samples, the ledger, the probe

**Files:**
- Create: `core/session_costs.go` (+ `core/session_costs_test.go`).
- Modify: `core/gate.go` (a new `gateCosts` kind, interval `costsInterval = 30 * time.Second`), `core/tick.go` (dispatch it beside `maybeUsageProbe`), `core/usage.go` (probe condition, sample persistence), `core/load.go` (`Boot` calls `m.bootSessionCosts()` after `m.bootAttention()`), `core/completions.go` (`deliverKill` queues the ledger entry), `core/view.go` (`InstanceView.Usage *costs.SessionUsage`), `core/views.go` (fill it, and deep-copy it in `cloneViews`), the gated-job tests in `core/gate_test.go`, and whatever the rpc wire needs regenerated (`go generate ./core/rpc`; `go test ./core/rpc -run TestProtocolReference -update`).
- Read first: `docs/claude/adding-a-gated-job.md`, `core/CLAUDE.md`'s gate, job and save rules, and `core/flows.go` (`flowSummaries`) as the model for a per-instance figure in the view.

**Interfaces:**
- Consumes: everything Package A produces.
- Produces: `InstanceView.Usage *costs.SessionUsage`. It is nil for a non-Claude session or a workspace terminal, for a session with no chat dir or no transcript file yet, when any of its files failed to read in the last pass, and before the first pass delivered.

### B1. The model's state

`costState` on the model:
- `store costs.Store` (Dir `<global dir>/usage`; zero when the global dir can't be resolved, and then nothing is persisted, with a log line).
- `samples map[string][]costs.Sample`.
- `tracker *costTracker`, nil while a job holds it.
- `results map[InstanceID]costs.SessionUsage`.
- `ended []endedSession` ({id, account, title}) waiting for the next pass.

`costTracker` (touched only by the job that holds it):
- `files map[string]*costs.File` keyed by path;
- per instance its last file list and its cached chat dir (cached once non-empty);
- `ledger map[string][]costs.Spend`, killed sessions' spend per account, sorted.

### B2. Boot (`bootSessionCosts`)

- Resolve the store.
- `LoadSamples` and `LoadEnded`: an `ErrUnreadLines` keeps what loaded, logs, and sends a `Notice` that the file is left as it is.
- Build the tracker with the ledger.
- `Compact(cutoff)` with `cutoff = min(now − 90 days, the oldest CreatedAt of every instance the model holds)`. Skip compaction when any served workspace failed to load (its sessions' ages are unknown) or a load returned unread lines. Then reload the samples, so memory equals the file.

### B3. The probe

- `maybeUsageProbe`'s builder runs when `m.HasExtraAccounts() || m.claudeRunning()`. `claudeRunning` is true when any served, non-terminal instance runs a Claude program (`session.IsClaudeProgram(inst.Program())`) and is neither Paused nor Recoverable.
- The probe job appends each successful result to the store (`AppendSamples`) before it returns; a failed append is logged. The store path is captured at build.
- `deliverUsage` appends the results to `samples` in memory.
- Update the comment on `maybeUsageProbe` and the line in `docs/ARCHITECTURE.md`/`core/README.md` that says it runs only with an extra account.

### B4. The pass (`maybeSessionCosts`, gate `gateCosts`)

**Builder (on the loop).** Returns nil when there is nothing to do: no tracker (a job holds it), or no Claude instance and no pending ended session. Otherwise it captures:
- for each served Claude instance that is not a workspace terminal and not Recoverable: its `InstanceID`, the `*session.Instance` (only for `ChatDir()`, which `readChatsJob` already calls off the loop), and its account name (`inst.Account()`, `""` → `account.DefaultName`);
- a copy of `samples`;
- the pending `ended` list (then cleared);
- the tracker (then nil);
- the previous `results` (for `At`).

**Job.**
1. For each ended session, if the tracker knows its files, `Update` them once more, `Bucket` its spend and `AppendEnded`. Add the points to `ledger[account]` and forget its files.
2. For each instance:
   - its chat dir: the cached one, else `inst.ChatDir()`. An error, or `""`, gives no figures this pass.
   - `transcript.Paths(dir)`: no conversation gives no figures.
   - `Update` each file: any error gives no figures for the instance (log it).
   - Forget tracked files the instance no longer lists.
   - `costs.Summarize(account, figures in Paths order)`, where Paths order is each conversation followed by its agents.
3. Per account: `SplitPlan(samples[account], that account's instances' spend, ledger[account])`. `Plan` is nil when the account has no samples or its latest sample is not Available. Otherwise it is the result.
4. `At`: the previous result's `At` when every other field is equal, else the pass's time. Unchanged figures keep their time, so an idle fleet sends no view change every 30 s.

**Deliver.** Set the tracker back, replace `results`, and emit `InstancesChanged{}` only when some instance's result changed. Follow `flowSummaries` and `docs/claude/adding-a-gated-job.md` for the disarm order.

**Kill.** `deliverKill` appends {id, account, title} to `ended` when `results` holds the id, deletes it from `results`, and calls `m.gate(gateCosts).request()`.

### B5. Tests (`core/session_costs_test.go`)

Build models with `NewForTest` and `SetWorkspacesForTest`, a booted one with `bootModel`. Give instances real chat dirs: copy Package A's fixture project dir into a temp Claude config dir and point the instance at it the way `core/reads.go`'s chats tests do.

- [ ] `TestSessionCosts_AClaudeSessionGetsTheScriptsFigures`: after one pass, `InstanceView.Usage` equals `Summarize` over the fixture. `Account` is `"default"` for an instance with `""`.
- [ ] `TestSessionCosts_ANonClaudeSessionHasNoUsage`, and a Claude session with no transcript file has none either.
- [ ] `TestSessionCosts_AnUnreadableTranscriptGivesNoFigures`: chmod one agent file 0, and Usage is nil for that session only.
- [ ] `TestSessionCosts_ASecondPassReadsOnlyWhatWasAppended`: append a record between passes, and the figures move by exactly that record.
- [ ] `TestSessionCosts_UnchangedFiguresKeepTheirTime`.
- [ ] `TestSessionCosts_PlanSplitsAcrossTwoSessions`: two sessions on one account, two samples, spend inside the interval → shares per A5.
- [ ] `TestSessionCosts_AKilledSiblingKeepsItsShareOutOfTheSurvivors`: two sessions, kill one, one more pass. The survivor's plan figure is unchanged, `ended.jsonl` holds the killed session's spend, and after a restart (below) it is still unchanged.
- [ ] `TestSessionCosts_TheEstimateSurvivesARestart`: boot a model over a temp global dir with samples and transcripts and run a pass. Boot a fresh model over the same dirs and run a pass. Every `Usage` is equal, `Plan` included, `At` aside.
- [ ] `TestUsageProbe_RunsWithOnlyTheDefaultAccount`: no extra account and one running Claude instance → the probe job is dispatched with targets `[default]`. No running Claude instance and no extra account → no probe. A Paused Claude instance alone → no probe.
- [ ] `TestUsageProbe_PersistsItsSamples`: a delivered round lands in `samples.jsonl` and in memory.
- [ ] `TestBootSessionCosts_CompactsOnlyWhenEveryWorkspaceLoaded`.
- [ ] Add `gateCosts` to the gate tests the guide names (`TestGatedDeliveryDisarmsFirst`, `TestProductionGatedJobsYieldOneResult`).
- [ ] Gates: `CGO_ENABLED=0 go test -timeout 30m ./core/... ./session/... ./internal/...`, `CC=clang CGO_ENABLED=1 go test -race ./core/ ./session/costs/`, `CGO_ENABLED=0 go vet ./...`, `gofmt -l`, `GOOS=windows CGO_ENABLED=0 go build ./...`.
- [ ] Docs: `docs/ARCHITECTURE.md` persistent-state table gains `usage/` (global dir): `samples.jsonl` and `ended.jsonl`, their writers, the compaction at boot and the refusal on unread lines. `core/README.md` describes the cost pass.
- [ ] Commit: `[ADEVT-564] feat(core): price every Claude session every 30 s and estimate its plan share`.

---

## Task 3 (Package C): web: `Session.usage` and the route docs

**Files:**
- Modify: `internal/web/fleet.go`: `sessionJSON` gains `Usage *sessionUsageJSON \`json:"usage"\`` (always present, `null` for nil), with `sessionUsageJSON`, `tokensJSON`, `modelUsageJSON` and `planJSON` laid out exactly as the contract. `by_model` entries carry the token fields flat, not nested. Add `sessionUsageOf(*costs.SessionUsage) *sessionUsageJSON`, with `at` in UTC RFC 3339 and `unpriced` never null.
- Modify: `internal/web/routes.go`: the route doc of `GET /api/v1/sessions/{id}` (and of the list and stream entries that carry `Session`, where their docs describe fields) gains the block. It says `usd` and `usd_thinking` are at API list prices, not a bill; `plan` is an estimate in percentage points over the session's whole life that can pass 100; `null` means not Claude, no transcript yet, or a transcript loom could not read.
- Regenerate: run the generator that `internal/web/contract.go` names (`ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`), then check the result in.
- Test: `internal/web/fleet_test.go` and the integration listener's test file (find it next to the land route's integration tests from ADEVT-526).

- [ ] `TestSessionOf_CarriesTheUsageBlock`: a view with a `costs.SessionUsage` maps field for field. A nil one maps to `null`. `plan` nil maps to `null`. An unpriced model's `usd` and `usd_thinking` are `null`.
- [ ] `TestIntegration_SessionCarriesUsage`: `GET /api/v1/sessions/{id}` on the integration listener returns `usage` whose JSON keys are exactly `account, usd, usd_thinking, unpriced, tokens{input,output,cache_read,cache_write,thinking}, by_model[{model,usd,usd_thinking,input,output,cache_read,cache_write,thinking}], plan{five_hour,seven_day}, at`, decoded into a `map[string]any` and compared key set by key set. A non-Claude session returns `"usage": null`.
- [ ] Gates: `CGO_ENABLED=0 go test ./internal/web/...` (including the generated-files freshness tests), and the whole suite `CGO_ENABLED=0 go test -timeout 30m ./...`.
- [ ] Commit: `[ADEVT-564] feat(web): serve each session's usage block on the device API and the integration listener`.
