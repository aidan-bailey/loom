# session/costs

Per-session cost and plan share: a Go port of `flow/lib/agent_costs.py`'s `session` counting that reads transcripts incrementally (`File`), the split of an account's plan windows by spend (`SplitPlan`), and the usage samples and killed sessions' spend it reads (`Store`). Full reference in [`README.md`](README.md).

## Rules when modifying this package

- **Change the counting here and in `flow/lib/agent_costs.py` together, and regenerate `testdata/script_figures.json` from the script when a fixture changes.** The daemon's figures and the flow's cost reports must agree to the token; a port that drifts reports different dollars for the same transcript, silently. **Enforced** by `TestFile_MatchesTheScript`, which compares the port with the committed figures and, where `python3` is installed, the figures with the script.
- **Price only from `flow.Prices()` (`LoadPrices`), and keep `ParsePrices` refusing what it doesn't know.** `flow/lib/prices.toml` is the one price table; a price literal in Go code goes stale at the next price change, and a guessed price is a wrong bill nobody sees. **Convention** for the source; `TestParsePrices_RefusesWhatLoadPricesRefuses` pins the refusals.
- **Keep the package free of tmux, UI and `core` imports.** It is a pure reader the daemon calls, testable without a terminal; `core` imports it. **Convention** — a cycle, or a test that needs tmux.
- **Never let `Compact` rewrite a file with unread lines (`ErrUnreadLines`).** A line it couldn't decode may be a newer loom's record or the only copy of a session's spend; rewriting drops it, silently. **Enforced** by `TestStore_UnreadLinesAreKeptAndBlockCompaction`.

## Pointers

- [`../CLAUDE.md`](../CLAUDE.md) — the session rules.
- [`../../flow/CLAUDE.md`](../../flow/CLAUDE.md) — the flow's tools, `agent_costs.py` among them.
