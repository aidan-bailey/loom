# session/costs

Per-session cost and plan share for Claude sessions: a Go port of the `session` counting of [`flow/lib/agent_costs.py`](../../flow/lib/agent_costs.py), read incrementally, plus the split of an account's plan windows across its sessions by their spend, and the files that split reads. A pure reader: no tmux, UI or `core` import.

Dollars are Anthropic API list prices from [`flow/lib/prices.toml`](../../flow/lib/prices.toml) (embedded, `flow.Prices()`), the one price table. On a subscription they are relative weights for comparing sessions, not a bill.

## What it reads

A Claude session's transcripts: `<project>/<conversation>.jsonl` and each subagent's `<conversation>/subagents/agent-<id>.jsonl`, as `transcript.Paths` lists them. A session's figures are the sum of its files' figures in that order (main transcript, then its agents by name), which is the order `agent_costs.py session` sums them in.

## The port

| `agent_costs.py` | Go |
|---|---|
| `load_prices`, `price_of`, `is_long_prompt`, `tier_prices`, `geo_factor` | `ParsePrices`/`LoadPrices` (a strict parser of the TOML subset the file uses), `Prices.price`, `isLongPrompt`, `tierPrices`, `geoFactor` (`prices.go`) |
| `Usage`, `Usage.add` | `Usage`, `Usage.Add` (`figures.go`) |
| `transcript_usage`, its loop | `File.Update` and `File.record` (`file.go`): the per-message state, kept between calls |
| `transcript_usage`, after its loop | `File.Figures` (`figures.go`): the visible floor, the thinking estimate and the prices |
| `request_usage` | `requestUsage` (`figures.go`) |
| `thinking_estimate` | `thinkingEstimate` (`figures.go`), with `math.RoundToEven` for Python's `round` |
| `visible_chars`, `user_chars`, `result_chars`, `attachment_chars`, `_text_chars`, `has_thinking` | `visibleChars`, `userChars`, `resultChars`, `attachmentChars`, `textChars`, `hasThinking` (`file.go`) |
| `len(str)`, `len(json.dumps(x))`, truthiness, `read_text(errors="replace")` | `pyLen`, `pyDumpsLen`, `pyFalsy`, `pyDecodeReplace` (`pyjson.go`) |

Python behaviour the port keeps: a message's key is `message.id`, else the record's `uuid`, else the count of messages so far; a usage value counts only when it is an integer literal; a repeated ID keeps each top-level integer at its largest and the first record's nested `cache_creation`; a line is the bytes up to `\n` (never U+2028, which Claude writes raw), decoded with one U+FFFD per invalid sequence; totals are summed request by request in first-seen order, in the script's operand order.

`File.Update` reads only what the file appended since the last call: it keeps the offset after the last line consumed and the file's identity, and starts again from zero when the file shrank or was replaced. A last line without its newline is consumed only when it is a whole JSON object. `File.Figures` recomputes from the kept state, so a request's thinking estimate moves as the file's measured ratio does, as the script's would. It keeps its result, keyed by the prices' parse (`Prices.id`), until `Update` consumes a line or resets, so an idle file costs one open and stat a pass and no recomputation; the kept value's map and slice are shared, so callers must not change them.

Beyond the script: `FileFigures.ByModel` and `FileFigures.Spend` (each request's first-record timestamp and `usd + usd_thinking`), and `Summarize`, which sums files into a `SessionUsage` (models most expensive first, unpriced last) and merges their spend by time.

## The plan split

`SplitPlan` takes one account's usage samples and each live session's spend. For each window (5-hour, 7-day), between consecutive samples that carry it, the rise of its percentage (the later percentage after a reset: `resets_at` moved forward by more than a minute, or, without `resets_at`, a fall) is split across the sessions by their spend in `(a, b]`. Killed sessions' spend counts in each interval's total and is credited to no one. An interval with no spend is assigned to nobody. The walk starts at the last sample with the window before the earliest live spend: earlier intervals hold no live spend and credit no one, so the result is bit-equal to a walk over every sample (`TestSplitPlan_LeadingSamplesChangeNothing`), and a pass costs what the live sessions' lifetimes hold, not what the daemon has kept (`BenchmarkSplitPlan_NinetyDaysOfSamples`: 90 days of 2-minute samples and 50 sessions, about 8 ms against 244 ms walking every sample, on a Ryzen 7 7700X). The shares are a function of the inputs, but compaction changes the prefix sums' base, so equal inputs after `Compact` agree to float rounding, not to the bit.

## Stored files

`Store` keeps two JSON-lines files under `<global dir>/usage` (dir 0700, files 0600), each line carrying `"v":1`:

- `samples.jsonl`: `{"v":1,"account":"default","at":"<RFC3339Nano>","available":true,"five_hour":{"pct":12.5,"resets_at":"<RFC3339, or empty>"},"seven_day":null}`
- `ended.jsonl`: `{"v":1,"account":"default","session":7,"title":"…","at":"<RFC3339Nano>","spend":[["<RFC3339Nano>",1.25],…]}`, a killed session's spend bucketed by its account's sample intervals (`Bucket`): one point per interval `(a, b]` between consecutive samples (any window's), stamped with its last request and holding its spend summed, plus one point before the first sample and one after the last. Every window's samples are a subset of the account's, compaction only removes boundaries, and later samples come after the spend, so a point never changes interval and the survivors' shares stay as they were, up to float summation order.

Appends write whole lines with `O_APPEND`. A load skips a line it can't decode or whose `v` isn't 1, returns the rest, and reports `ErrUnreadLines` with the count. `Compact(cutoff)` drops, per account, samples before the latest sample at or before the cutoff and ended spend at or before it, then each sample equal to both neighbours, and rewrites a changed file atomically; it refuses while either file has unread lines.
