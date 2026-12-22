#!/usr/bin/env python3
"""Exact token usage and API-price cost for a Claude Code session's agents.

Claude Code keeps every agent's transcript on disk: the main conversation at
<projects>/<project>/<session>.jsonl, and each subagent at
<projects>/<project>/<session>/subagents/agent-<id>.jsonl beside a .meta.json
naming its type. Every assistant message records its request's usage — input,
output, cache reads and cache writes split by lifetime — and its model. This
script prices that usage and groups it by agent and by agent type. A message's
usage repeats on each content block it was logged with, so each message id
counts once, at its largest values. A subagent's transcript logs output tokens
as the reply starts (8 tokens for a 16,655-character report, 2026-10-13), so a
message's output is never counted below its visible text at 4 characters a
token, and the report says how many requests were estimated. Retained thinking
is logged as a signature with no text, so it is estimated separately from each
request's context growth (see thinking_estimate) into its own columns, and the
logged-only totals stay so records before and after compare. Where a transcript
logs a request's final output count it already holds that request's thinking, so
only the estimate beyond it is booked. It reads files only and costs no model tokens.

    agent_costs.py session [SESSION] [--since ISO] [--until ISO]
    agent_costs.py records [FILE ...]
    agent_costs.py run RUN [--json] [--session NAME=ID ...]
    agent_costs.py draft DRAFT [--json]
    agent_costs.py design SPEC [--plan PLAN] [--json]
    agent_costs.py epic SPEC
    agent_costs.py reprice [--write] [FILE ...]

`reprice` prices the starting session of each run record whose cost comment left it unpriced, when that
session ran on one model `prices.toml` prices now (Fable 5.2 before 2026-11-30): a dry run unless --write.

`session` prints markdown tables and closes with an `<!-- agent-costs {...} -->`
comment carrying the same totals as JSON. SESSION is a session id, a session
transcript (.jsonl) or its directory; without one, the newest session of the
current worktree. `records` reads those comments from run records and totals
them across runs, for a retro: without FILEs, every record in the home store
($FLOW_DATA/records/<key>/*.md). A FILE is a path, or a record's name in that
store (<key>/<file>.md), and one beginning with '-' is still a file. Records from more than one repo directory get
a table each, then a pooled one. A run that spanned several manager sessions
carries one comment per session, and its sessions are summed into one run. `run` prices a loom flow
run (flow in loom part 3b): its manager sessions as `main` and each headless agent run by its role,
over the run's window, read from the run's state file and the agent records it names; a second
`<!-- agent-costs-managers {...} -->` comment gives each manager session's models. `run --json` prints the
same figures as one object for loom's flow board: a row per agent run (priced to now while the run has no end,
marked running while its record says so, usd null with no transcript) and per manager session; `--session`
names the session of an agent run whose record has none yet. `design` prices the design session: the
transcripts in the worktree's project dir that wrote SPEC with a request in the window, up to the commit that
added PLAN; for a later part of an epic (PLAN's `**Part:** N of M`, N above 1) the window opens at the previous
part's last commit to its plan, and the sessions earlier parts' Design stage lines and run records name are left
out; its `builder_check` prices those sessions' builder check subagents apart from the total.
A model with no row in prices.toml adds no cost: `run --json`, `draft --json` and `design` name it in
`unpriced_models`, and the reports and `design`'s text say their figure is partial. `epic` prints a row per part of SPEC's epic (design, draft and run cost, plan lines, $ per 1,000
lines) and the total, from the plans' Part and Design stage lines and the run records' Part lines.

The daemon ports the `session` counting to Go in session/costs, kept equal by TestFile_MatchesTheScript.

Prices are Anthropic API list prices, read from prices.toml beside this script;
on a subscription read them as relative weights for comparing agents, not as a bill.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from collections.abc import Iterable
from dataclasses import asdict, dataclass, fields
from datetime import datetime
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from flowconf import flow_data, repo_key  # noqa: E402
import check_plan  # noqa: E402
import plan_measures  # noqa: E402
from plan_join import JoinError, entries  # noqa: E402

import tomllib  # noqa: E402  (after flowconf, whose Python-version message comes first)

PRICES_FILE = Path(__file__).with_name("prices.toml")


def load_prices(
    path: Path = PRICES_FILE,
) -> tuple[dict[str, tuple[float, ...]], dict[str, tuple[int, tuple[float, ...]]], float]:
    """The price table, the long-prompt tiers and the US-only multiplier, from prices.toml: the one
    place to update them. Prices are USD per million tokens: input, 5-minute cache write, 1-hour
    cache write, cache read, output."""
    data = tomllib.loads(path.read_text())
    for key in ("us_only", "models", "long_prompt"):  # long_prompt may be an empty table, but it must be there
        if key not in data:
            raise ValueError(f"{path}: no `{key}` (prices.toml needs it; nothing defaults)")

    def row(model: str, values: object) -> tuple[float, ...]:
        wrong = (f"{path}: the price row of {model} must be 5 numbers "
                 "(input, 5-minute cache write, 1-hour cache write, cache read, output)")
        if not isinstance(values, list) or len(values) != 5:
            raise ValueError(wrong)
        try:
            return tuple(float(x) for x in values)
        except (TypeError, ValueError):
            raise ValueError(wrong) from None

    prices = {name: row(name, values) for name, values in data["models"].items()}

    def tier_of(model: str, tier: object) -> tuple[int, tuple[float, ...]]:
        if not isinstance(tier, dict) or "over" not in tier or "prices" not in tier:
            raise ValueError(f"{path}: the long_prompt tier of {model} needs `over` and `prices`")
        over = tier["over"]
        if isinstance(over, bool) or not isinstance(over, int):
            raise ValueError(f"{path}: the long_prompt `over` of {model} must be an integer token count")
        return over, row(model, tier["prices"])

    long_prompt = {name: tier_of(name, tier) for name, tier in data["long_prompt"].items()}
    return prices, long_prompt, float(data["us_only"])


PRICES, LONG_PROMPT, US_ONLY = load_prices()
COMMENT_RE = re.compile(r"<!-- agent-costs (\{.*?\}) -->", re.S)
CHARS_PER_TOKEN = 4  # visible-output floor: characters of reply text per output token
# Characters added per token of context growth, measured 2026-10-14 on steps without thinking (2.1-2.4).
DEFAULT_CHARS_PER_TOKEN = 2.2
MIN_RATIO_STEPS = 10  # steps without thinking an agent needs before its own ratio replaces the default
# A measured ratio outside this band (characters per token) means the steps' text is only part of what entered
# the context, so it is not believed and the default stands.
MIN_CHARS_PER_TOKEN, MAX_CHARS_PER_TOKEN = 1.5, 4.0
# Attachment fields whose strings enter the context, wherever they sit in the attachment. A `*_delta`
# attachment (mcp_instructions, agent_listing, deferred_tools) is counted whole, less its name lists.
ATTACHMENT_TEXT_KEYS = frozenset({"text", "content", "prompt", "snippet"})
# Attachments that log tool schemas or prompt text (about 5.6K characters under prompt/content) the model
# did not read as conversation.
ATTACHMENT_SKIPPED_TYPES = frozenset({"prompt_snapshot", "deferred_tools_record"})


@dataclass
class Usage:
    """Token counts and cost summed over requests."""

    requests: int = 0
    input: int = 0
    output: int = 0
    cache_read: int = 0
    write_5m: int = 0
    write_1h: int = 0
    over_100k: int = 0
    unpriced: int = 0
    output_estimated: int = 0
    usd: float = 0.0
    thinking: int = 0  # estimated hidden output tokens, from context growth; not in `output`
    usd_thinking: float = 0.0  # `thinking` at the model's output rate; not in `usd`

    def add(self, other: Usage) -> None:
        for f in fields(self):
            setattr(self, f.name, getattr(self, f.name) + getattr(other, f.name))


def price_of(model: str) -> tuple[str, tuple[float, ...]] | None:
    for name, prices in PRICES.items():
        if model.startswith(name):
            return name, prices
    return None


def unpriced_names(models: Iterable[str]) -> list[str]:
    """The models among these with no row in prices.toml, sorted."""
    return sorted({model for model in models if price_of(model) is None})


def partial_mark(unpriced: list[str]) -> str:
    """What follows a logged figure that lacks the cost of these models' requests; "" when it lacks none."""
    return f" (partial: no price for {', '.join(unpriced)})" if unpriced else ""


def is_long_prompt(model: str, prompt: int) -> bool:
    """Whether a prompt of this many tokens is priced at the model's long-prompt tier."""
    priced = price_of(model)
    return bool(priced and priced[0] in LONG_PROMPT and prompt > LONG_PROMPT[priced[0]][0])


def tier_prices(model: str, long_prompt: bool) -> tuple[float, ...] | None:
    """A model's prices at the tier a request's prompt length put it in (None for an unpriced model)."""
    priced = price_of(model)
    if priced is None:
        return None
    name, prices = priced
    return LONG_PROMPT[name][1] if long_prompt and name in LONG_PROMPT else prices


def geo_factor(usage: dict) -> float:
    """The price multiplier of a request's inference geography."""
    return US_ONLY if usage.get("inference_geo") == "us" else 1.0


def request_usage(model: str, usage: dict) -> Usage:
    """Usage and cost of one request."""

    def count(key: str, source: dict = usage) -> int:
        value = source.get(key)
        return value if isinstance(value, int) else 0

    creation = usage.get("cache_creation")
    if isinstance(creation, dict):
        write_5m, write_1h = count("ephemeral_5m_input_tokens", creation), count("ephemeral_1h_input_tokens", creation)
    else:
        write_5m, write_1h = count("cache_creation_input_tokens"), 0
    u = Usage(1, count("input_tokens"), count("output_tokens"), count("cache_read_input_tokens"), write_5m, write_1h)
    long_prompt = is_long_prompt(model, u.input + u.cache_read + u.write_5m + u.write_1h)
    prices = tier_prices(model, long_prompt)
    if prices is None:
        u.unpriced = 1
        return u
    u.over_100k = int(long_prompt)
    p_in, p_5m, p_1h, p_read, p_out = prices
    usd = u.input * p_in + u.write_5m * p_5m + u.write_1h * p_1h + u.cache_read * p_read + u.output * p_out
    u.usd = usd / 1e6 * geo_factor(usage)
    return u


def parse_time(value: str | None) -> datetime | None:
    return datetime.fromisoformat(value.replace("Z", "+00:00")) if value else None


def thinking_estimate(steps: list[tuple[int, int, bool]]) -> tuple[list[int], float]:
    """Estimated hidden output tokens of each request, and the characters-per-token ratio used.

    `steps` is each request in order as (context, chars_added, has_thinking): the context is input plus
    cache reads plus cache writes; chars_added is the request's visible text and tool input plus the tool
    results that follow it. A request's growth is the next request's context less its own. The ratio is
    sum(chars_added) / sum(growth) over the steps without thinking whose growth is positive, when there
    are at least MIN_RATIO_STEPS of them and it lies within MIN_CHARS_PER_TOKEN..MAX_CHARS_PER_TOKEN,
    else DEFAULT_CHARS_PER_TOKEN. A step with thinking gets its
    growth less chars_added / ratio, never below 0; every other step, and the last, gets 0.
    """
    growth = [steps[i + 1][0] - steps[i][0] for i in range(len(steps) - 1)]
    sample = [i for i, g in enumerate(growth) if g > 0 and not steps[i][2]]
    ratio = DEFAULT_CHARS_PER_TOKEN
    if len(sample) >= MIN_RATIO_STEPS:
        measured = sum(steps[i][1] for i in sample) / sum(growth[i] for i in sample)
        if MIN_CHARS_PER_TOKEN <= measured <= MAX_CHARS_PER_TOKEN:
            ratio = measured
    estimates = [0] * len(steps)
    for i, g in enumerate(growth):
        if steps[i][2]:
            estimates[i] = max(0, round(g - steps[i][1] / ratio))
    return estimates, ratio


def has_thinking(content: object) -> bool:
    """Whether one logged content list holds a thinking block (its text is empty; only the signature is kept)."""
    return isinstance(content, list) and any(
        isinstance(block, dict) and block.get("type") in ("thinking", "redacted_thinking") for block in content
    )


def result_chars(content: object) -> int:
    """Characters of the tool_result blocks in one logged user content list (a string or a list of text parts)."""
    if not isinstance(content, list):
        return 0
    chars = 0
    for block in content:
        if not isinstance(block, dict) or block.get("type") != "tool_result":
            continue
        body = block.get("content")
        if isinstance(body, str):
            chars += len(body)
        elif isinstance(body, list):
            chars += sum(len(part.get("text") or "") for part in body
                         if isinstance(part, dict) and part.get("type") == "text")
    return chars


def user_chars(content: object) -> int:
    """Characters one logged user record adds to the context: a string, or its text and tool_result blocks.

    Hand-back reports and notices of finished subagents arrive as string records (isMeta among them), so
    they count like any other user text.
    """
    if isinstance(content, str):
        return len(content)
    if not isinstance(content, list):
        return 0
    text = sum(len(block.get("text") or "") for block in content
               if isinstance(block, dict) and block.get("type") == "text")
    return text + result_chars(content)


def _text_chars(node: object, counting: bool) -> int:
    """Characters of the strings under an attachment node, counted once inside an ATTACHMENT_TEXT_KEYS key."""
    if isinstance(node, str):
        return len(node) if counting else 0
    if isinstance(node, list):
        return sum(_text_chars(item, counting) for item in node)
    if isinstance(node, dict):
        return sum(_text_chars(value, counting or key in ATTACHMENT_TEXT_KEYS) for key, value in node.items())
    return 0


def attachment_chars(attachment: object) -> int:
    """Characters one logged attachment adds to the context.

    A `*_delta` attachment (session-start listings of MCP instructions, agents and deferred tools, 5-25K
    characters each) is counted whole, less its name lists, which only repeat its lines. Any other
    attachment counts the text it carries under ATTACHMENT_TEXT_KEYS: a queued_command's prompt (a finished
    subagent's notice), a skill_listing's or hook_additional_context's content, an invoked skill's body,
    a file's content, a loaded CLAUDE.md's files, an edit's snippet and the small reminders. A hook_success
    counts too: its SessionStart brief is read as context. prompt_snapshot and deferred_tools_record are
    skipped by type, since their schema text is not conversation, and environment carries no text.
    """
    if not isinstance(attachment, dict) or attachment.get("type") in ATTACHMENT_SKIPPED_TYPES:
        return 0
    if str(attachment.get("type") or "").endswith("_delta"):
        kept = {k: v for k, v in attachment.items() if not k.endswith(("Names", "Types"))}
        return len(json.dumps(kept))
    return _text_chars(attachment, False)


def transcript_usage(path: Path, since: datetime | None, until: datetime | None) -> tuple[Usage, set[str], float]:
    """Sum one transcript's requests, each message id once at its largest values; also the ratio used.

    Each request's hidden thinking is estimated by thinking_estimate from the context growth to the next
    request, and priced at the model's output rate into usd_thinking. A logged final output count already
    holds the request's thinking, so the part of it above the visible text is taken off the estimate.
    """
    messages: dict[str, tuple[str, dict]] = {}
    visible: dict[str, int] = {}
    results: dict[str, int] = {}  # tool-result characters that followed each message id
    thinking: set[str] = set()
    last: str | None = None  # the request the next tool results belong to
    for line in path.read_text(encoding="utf-8", errors="replace").split("\n"):
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if not isinstance(record, dict):
            continue
        message = record.get("message")
        when = parse_time(record.get("timestamp"))
        outside = bool(when and ((since and when < since) or (until and when > until)))
        if not isinstance(message, dict):
            if record.get("type") == "attachment" and last is not None and not outside:
                results[last] = results.get(last, 0) + attachment_chars(record.get("attachment"))
            continue
        if message.get("role") == "user":
            if last is not None and not outside:
                results[last] = results.get(last, 0) + user_chars(message.get("content"))
            continue
        if message.get("role") != "assistant":
            continue
        usage, model = message.get("usage"), message.get("model") or "?"
        if not isinstance(usage, dict) or model == "<synthetic>" or outside:
            last = None
            continue
        key = message.get("id") or record.get("uuid") or str(len(messages))
        last = key
        visible[key] = visible.get(key, 0) + visible_chars(message.get("content"))
        if has_thinking(message.get("content")):
            thinking.add(key)
        if key in messages:
            kept = messages[key][1]
            for k, v in usage.items():
                if isinstance(v, int) and v > kept.get(k, 0):
                    kept[k] = v
        else:
            messages[key] = (model, dict(usage))
    total, models = Usage(), set()
    requests: list[tuple[Usage, dict, str, int]] = []
    steps: list[tuple[int, int, bool]] = []
    for key, (model, usage) in messages.items():
        floor = -(-visible.get(key, 0) // CHARS_PER_TOKEN)
        logged = usage.get("output_tokens", 0)
        estimated = floor > logged
        if estimated:
            usage["output_tokens"] = floor
        request = request_usage(model, usage)
        request.output_estimated = int(estimated)
        requests.append((request, usage, model, max(0, logged - floor)))
        context = request.input + request.cache_read + request.write_5m + request.write_1h
        steps.append((context, visible.get(key, 0) + results.get(key, 0), key in thinking))
        models.add(model)
    estimates, ratio = thinking_estimate(steps)
    for (request, usage, model, hidden), estimate in zip(requests, estimates):
        request.thinking = max(0, estimate - hidden)  # the logged count above the visible floor is already in output
        prices = tier_prices(model, bool(request.over_100k))
        if prices is not None:
            request.usd_thinking = request.thinking * prices[4] / 1e6 * geo_factor(usage)
        total.add(request)
    return total, models, ratio


def transcript_effort(path: Path, since: datetime | None, until: datetime | None) -> str:
    """The effort a transcript's requests ran at, as Claude Code logs it on each assistant record: one level,
    or several in the order they first appear; "" when the transcript logs none. A retro reads it beside the
    agent's pin: `--agent` once ran headless agents at the account's effort, whatever their definition said."""
    seen: list[str] = []
    for line in path.read_text(encoding="utf-8", errors="replace").split("\n"):
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if not isinstance(record, dict) or not isinstance(record.get("message"), dict):
            continue
        message, effort = record["message"], record.get("effort")
        if message.get("role") != "assistant" or message.get("model") == "<synthetic>" or not isinstance(effort, str):
            continue
        when = parse_time(record.get("timestamp"))
        if when and ((since and when < since) or (until and when > until)):
            continue
        if effort not in seen:
            seen.append(effort)
    return ", ".join(seen)


def visible_chars(content: object) -> int:
    """Characters of text, visible thinking and tool input in one logged content list."""
    if not isinstance(content, list):
        return 0
    chars = 0
    for block in content:
        if not isinstance(block, dict):
            continue
        if block.get("type") == "text":
            chars += len(block.get("text") or "")
        elif block.get("type") == "thinking":
            chars += len(block.get("thinking") or "")
        elif block.get("type") == "tool_use":
            chars += len(json.dumps(block.get("input") or {}))
    return chars


def projects_root() -> Path:
    return Path(os.environ.get("CLAUDE_CONFIG_DIR") or Path.home() / ".claude") / "projects"


def find_session(arg: str | None) -> Path:
    """The main transcript (<session>.jsonl) a SESSION argument names."""
    if arg:
        path = Path(arg).expanduser()
        if path.is_file() and path.suffix == ".jsonl":
            return path
        if path.is_dir() and path.with_suffix(".jsonl").is_file():
            return path.with_suffix(".jsonl")
        matches = sorted(projects_root().glob(f"*/{arg}.jsonl"))
        if len(matches) == 1:
            return matches[0]
        sys.exit(f"agent_costs: {len(matches)} session transcripts match {arg!r}")
    top = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True).stdout.strip()
    project = projects_root() / re.sub(r"[^A-Za-z0-9]", "-", top or os.getcwd())
    sessions = sorted(project.glob("*.jsonl"), key=lambda p: p.stat().st_mtime)
    if not sessions:
        sys.exit(f"agent_costs: no session transcripts under {project}")
    return sessions[-1]


def run_inputs(run: str, hints: dict[str, str] | None = None, kind: str = "runs") -> tuple[dict, list, list]:
    """A loom flow run's (or, with kind "drafts", a draft's) state and its transcripts, from <state>/<kind>/RUN.json
    and the agent records it names:
    each manager session as (label, session id, its entries: its own transcript as `main`, then its subagents'),
    and each agent run as (name, role, transcript or None, status). An agent run whose record has no session yet
    takes its session from hints (name: session id). What can't be read is said on stderr, as run_report says it."""
    import flowconf  # noqa: PLC0415  (flow_data is imported above; the rest only here)

    hints = hints or {}
    top = flowconf.toplevel(Path.cwd())
    state = flowconf.state_dir(top, flowconf.optional_profile(top))
    try:
        st = json.loads((state / kind / f"{run}.json").read_text())
    except (OSError, ValueError) as err:
        sys.exit(f"agent_costs: the {'draft' if kind == 'drafts' else 'run'} {run}: {err}")
    managers: list[tuple[str, str, list[tuple[str, str, Path, bool]]]] = []
    # A draft run has no session to price: the session that started it stays in the state's managers for the cards,
    # and work done in it during the draft is not the draft's (spec §14).
    for sid in (st.get("managers") or []) if kind != "drafts" else []:
        path = locate_session(sid)
        if path is None:
            print(f"agent_costs: no transcript for manager session {sid}", file=sys.stderr)
            continue
        label = f"session {sid[:8]}"  # the session that started the run; the flow:manager judge is an agent run
        managers.append((label, sid, [("main", label, path, True), *subagent_entries(path)]))
    agents: list[tuple[str, str, Path | None, str]] = []
    for name in st.get("agents") or []:
        try:
            rec = json.loads((state / "agents" / f"{name}.json").read_text())
        except (OSError, ValueError) as err:
            print(f"agent_costs: the agent run {name}: {err}", file=sys.stderr)
            agents.append((name, "?", None, ""))
            continue
        path = locate_session(rec.get("session") or hints.get(name, ""))
        if path is None:
            print(f"agent_costs: no transcript for agent run {name}", file=sys.stderr)
        agents.append((name, rec.get("role", "?"), path, rec.get("status", "")))
    return st, managers, agents


def run_report(run: str, kind: str = "runs") -> str:
    """A loom flow run's agents (flow in loom part 3b): each manager session and its subagents as `main`,
    and each headless agent run by its role, over the run's window, from <state>/runs/RUN.json and the
    agent records it names. The comment carries the run and each manager session's models."""
    st, managers, agents = run_inputs(run, kind=kind)
    since, until = parse_time(st.get("start")), parse_time(st.get("end"))
    entries: list[tuple[str, str, Path, bool]] = []
    for _, _, own in managers:
        entries += own
    entries += [(role, name, path, True) for name, role, path, _ in agents if path is not None]
    models_of: dict[str, set[str]] = {}
    report = agents_report(f"{'Draft' if kind == 'drafts' else 'Run'} `{run}`" + (f", {since.isoformat()} to {until.isoformat() if until else 'end'}" if since else ""),
                           entries, since, until, {"session": run, "run": run}, models_of)
    # The managers' models go in a comment of their own: the totals comment's shape stays the one records reads.
    return report + "\n" + f"<!-- agent-costs-managers {json.dumps({sid: sorted(models_of.get(label, ())) for label, sid, _ in managers}, sort_keys=True)} -->"


def usd_cells(usage: Usage) -> dict:
    return {"usd": usage.usd, "usd_incl_est": usage.usd + usage.usd_thinking}


def run_figures(run: str, hints: dict[str, str], kind: str = "runs") -> dict:
    """run_report's figures (flow visualisation spec §3): a row per agent run, in dispatch
    order, priced to now while the run has no end and marked running while its record says so, with usd null
    for one no transcript was found for; a row per manager session, its subagents summed into it; the total."""
    return figures_and_state(run, hints, kind)[0]


def figures_and_state(run: str, hints: dict[str, str], kind: str = "runs") -> tuple[dict, dict]:
    """run_figures, and the state it read the figures from."""
    st, managers, agents = run_inputs(run, hints, kind)
    since, until = parse_time(st.get("start")), parse_time(st.get("end"))
    total = Usage()
    used_models: set[str] = set()
    mans = []
    for label, sid, own in managers:
        summed, models = Usage(), set()
        for _, _, path, _ in own:
            usage, used, _ = transcript_usage(path, since, until)
            summed.add(usage)
            models |= used
        total.add(summed)
        used_models |= models
        mans.append({"name": label, "role": "manager", "session": sid, "model": ", ".join(sorted(models)), **usd_cells(summed)})
    rows = []
    for name, role, path, status in agents:
        row = {"name": name, "role": role, "model": "", "usd": None, "usd_incl_est": None, "running": status == "running"}
        if path is not None:
            usage, models, _ = transcript_usage(path, since, until)
            total.add(usage)
            used_models |= models
            row.update(model=", ".join(sorted(models)), **usd_cells(usage))
        rows.append(row)
    return {"run": run, "since": st.get("start"), "until": st.get("end"), "agents": rows,
            "managers": mans, "total": usd_cells(total), "unpriced_models": unpriced_names(used_models)}, st


def run_json(run: str, hints: dict[str, str], kind: str = "runs") -> str:
    """run_figures as one JSON object."""
    return json.dumps(run_figures(run, hints, kind), sort_keys=True)


# The tools whose input names a file the session wrote.
WRITE_TOOLS = ("Write", "Edit", "MultiEdit", "NotebookEdit")


def wrote(path: Path, target: Path) -> bool:
    """Whether transcript path holds a Write or Edit of target."""
    try:
        text = path.read_text(errors="replace")
    except OSError:
        return False
    for line in text.splitlines():
        if '"tool_use"' not in line:
            continue
        try:
            content = (json.loads(line).get("message") or {}).get("content") or []
        except ValueError:
            continue
        for block in content if isinstance(content, list) else []:
            if not isinstance(block, dict) or block.get("type") != "tool_use" or block.get("name") not in WRITE_TOOLS:
                continue
            named = (block.get("input") or {}).get("file_path") or (block.get("input") or {}).get("notebook_path")
            if isinstance(named, str) and named and Path(named).expanduser().resolve() == target:
                return True
    return False


PLAN_SPEC_RE = re.compile(r"^\*\*(?:Spec|Design):\*\*\s*.*?`([^`]+)`", re.M)
PLAN_PART_RE = re.compile(r"^\*\*Part:\*\*\s*(\d+) of (\d+)\.?\s*$", re.M)
PLAN_STAGE_RE = re.compile(r"^\*\*Design stage:\*\*\s*(.*)$", re.M)
SESSION_ID_RE = re.compile(r"\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b")
LOGGED_RE = re.compile(r"\$([0-9][0-9,]*(?:\.[0-9]+)?) logged")
PLAN_LINES_RE = re.compile(r"([0-9][0-9,]*) plan lines")
RECORD_SPEC_RE = re.compile(r"^- Spec: (.*)$", re.M)
RECORD_PART_RE = re.compile(r"^- Part: (\d+) of (\d+)", re.M)
# The header line naming the sessions that started a run: "Started from" since 2026-12-01, "Manager" before, when
# that session also answered the run's questions.
RECORD_MANAGER_RE = re.compile(r"^- (?:Started from|Manager): (.*)$", re.M)
MANAGERS_RE = re.compile(r"<!-- agent-costs-managers (\{.*?\}) -->", re.S)
DELIVERY_ITEM_RE = re.compile(r"^(\d+)\.\s+\*\*Part\s+(\d+):", re.M)


def toplevel() -> Path:
    return Path(subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True).stdout.strip() or os.getcwd())


def plan_head(text: str) -> str:
    """A plan's text before its first story."""
    cut = re.search(r"^## Story\s", text, re.M)
    return text[: cut.start()] if cut else text


def read_text(path: Path) -> str:
    try:
        return path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""


def epic_plans(top: Path, spec: str) -> dict[int, tuple[str, int]]:
    """{N: (plan path, M)} for each tracked plan whose **Spec:** line names spec and that has a **Part:** line."""
    listed = subprocess.run(["git", "-C", str(top), "grep", "-l", "-F", "**Part:**", "--", "*.md"],
                            capture_output=True, text=True).stdout.split()
    plans: dict[int, tuple[str, int]] = {}
    for rel in listed:
        head = plan_head(read_text(top / rel))
        named, part = PLAN_SPEC_RE.search(head), PLAN_PART_RE.search(head)
        if named and part and named.group(1) == spec:
            plans[int(part.group(1))] = (rel, int(part.group(2)))
    return plans


def epic_records(top: Path, spec: str) -> dict[int, list[Path]]:
    """{N: run records} of this repo's records whose Spec line is spec and that carry a Part line, by name."""
    found: dict[int, list[Path]] = {}
    for path in sorted((flow_data() / "records" / repo_key(top)).glob("*.md")):
        text = read_text(path)
        named, part = RECORD_SPEC_RE.search(text), RECORD_PART_RE.search(text)
        if named and part and named.group(1).strip() == spec:
            found.setdefault(int(part.group(1)), []).append(path)
    return found


def record_managers(path: Path) -> set[str]:
    """The ids of the sessions that started a run, as its record names them: its Started from (or older Manager)
    line and its agent-costs-managers comment."""
    text = read_text(path)
    ids = set()
    line = RECORD_MANAGER_RE.search(text)
    if line:
        ids |= set(SESSION_ID_RE.findall(line.group(1)))
    for comment in MANAGERS_RE.finditer(text):
        ids |= set(json.loads(comment.group(1)))
    return ids


def record_usd(path: Path) -> float | None:
    """A run record's total USD from its agent-costs comments, None without one."""
    comments = [json.loads(m.group(1)) for m in COMMENT_RE.finditer(read_text(path))]
    return merge_sessions(comments)["total"].get("usd", 0.0) if comments else None


def design_window(top: Path, spec: str, plan: str) -> tuple[datetime | None, set[str], str | None]:
    """For a part after the first: the time its design window opens (the previous part's last commit to its plan),
    the sessions earlier parts' Design stage lines and run records name, and a note when the previous part has no
    plan; (None, set(), None) for anything else."""
    part = PLAN_PART_RE.search(plan_head(read_text(top / plan)))
    if not part or int(part.group(1)) < 2:
        return None, set(), None
    n = int(part.group(1))
    plans = epic_plans(top, spec)
    if n - 1 not in plans:
        return None, set(), f"part {n - 1} has no plan in the repo: priced as a single plan's design"
    last = subprocess.run(["git", "-C", str(top), "log", "-1", "--format=%cI", "--", plans[n - 1][0]],
                          capture_output=True, text=True).stdout.strip()
    excluded: set[str] = set()
    for k, (rel, _) in plans.items():
        stage = PLAN_STAGE_RE.search(plan_head(read_text(top / rel)))
        if k < n and stage:
            excluded |= set(SESSION_ID_RE.findall(stage.group(1)))
    for k, records in epic_records(top, spec).items():
        if k < n:
            for path in records:
                excluded |= record_managers(path)
    return (parse_time(last) if last else None), excluded, None


# The agent types brainstorming's builder check runs as: loom's superpowers' agent, and flow's before 2026-12-02 (the
# superpowers v7 design, §3; the flow injections design, decision 4).
BUILDER_CHECKS = ("superpowers:builder-check", "flow:builder-check")


def design_json(spec: str, plan: str | None) -> dict:
    """The design session's cost (flow visualisation spec §3): the transcripts in the worktree's project dir that
    wrote the spec, each priced from its first request up to the commit that added the plan (now while it isn't
    committed). For a later part of an epic (the spec-splitting spec, §7) the window opens at the previous part's
    last commit to its plan, and the sessions earlier parts name are left out. `builder_check` prices those sessions'
    builder check subagents (BUILDER_CHECKS) over the same window, apart: `total` is the main transcripts' alone,
    and each names in `unpriced_models` the models its own figure lacks."""
    top = toplevel()
    target = (top / spec).resolve()
    until = None
    since, excluded, note = (design_window(top, spec, plan) if plan else (None, set(), None))
    if plan:
        added = subprocess.run(["git", "-C", str(top), "log", "-1", "--diff-filter=A", "--format=%cI", "--", plan],
                               capture_output=True, text=True).stdout.strip()
        until = parse_time(added) if added else None
    # The worktree's spellings: Claude names a project dir after the cwd it ran in, which may be a symlinked path.
    spellings = {str(top), os.getcwd(), os.path.realpath(top), os.path.realpath(os.getcwd())}
    projects = sorted({projects_root() / re.sub(r"[^A-Za-z0-9]", "-", s) for s in spellings})
    sessions, total, builder = [], Usage(), Usage()
    used_models: set[str] = set()
    builder_models: set[str] = set()
    for project in projects:
        for path in sorted(project.glob("*.jsonl")):
            if path.stem in excluded or not wrote(path, target):
                continue
            usage, models, _ = transcript_usage(path, since, until)
            if not usage.requests:
                continue  # it wrote the spec, but outside this design's window
            total.add(usage)
            used_models |= models
            sessions.append({"session": path.stem, **usd_cells(usage)})
            for kind, _, sub, _ in subagent_entries(path):
                if kind in BUILDER_CHECKS:
                    usage, models, _ = transcript_usage(sub, since, until)
                    builder.add(usage)
                    builder_models |= models
    return {"spec": spec, "since": since.isoformat() if since else None, "until": until.isoformat() if until else None,
            "excluded": sorted(excluded), "note": note, "sessions": sessions, "total": usd_cells(total),
            "unpriced_models": unpriced_names(used_models),
            "builder_check": {**usd_cells(builder), "unpriced_models": unpriced_names(builder_models)}}


def epic_report(spec: str) -> tuple[str, int]:
    """One row per part of the epic: design, draft and run cost, plan lines and $ per 1,000 lines; then the total."""
    top = toplevel()
    spec_text = read_text(top / spec)
    delivery = spec_text.split("\n## Delivery\n", 1)[1] if "\n## Delivery\n" in spec_text else ""
    delivery = re.split(r"^#{2,3} ", delivery, maxsplit=1, flags=re.M)[0]
    listed = [int(m.group(2)) for m in DELIVERY_ITEM_RE.finditer(delivery)]
    plans, records = epic_plans(top, spec), epic_records(top, spec)
    if not listed and not plans:
        return f"agent_costs: {spec} is no epic: no ## Delivery section and no plan with a **Part:** line", 1
    rows = ["| Part | Plan | Design | Draft | Run | Plan lines | $ per 1,000 lines |", "|---:|---|---:|---:|---:|---:|---:|"]
    sums = [0.0, 0.0, 0.0, 0]
    for n in sorted(set(listed) | set(plans)):
        if n not in plans:
            rows.append(f"| {n} | not designed | — | — | — | — | — |")
            continue
        rel = plans[n][0]
        text = read_text(top / rel)
        design = design_json(spec, rel)["total"]["usd"]
        stage = PLAN_STAGE_RE.search(plan_head(text))
        logged = LOGGED_RE.search(stage.group(1)) if stage else None
        counted = PLAN_LINES_RE.search(stage.group(1)) if stage else None
        draft = float(logged.group(1).replace(",", "")) if logged else None
        lines = int(counted.group(1).replace(",", "")) if counted else len(text.splitlines())
        run = record_usd(records[n][-1]) if records.get(n) else None
        spent = design + (draft or 0.0) + (run or 0.0)
        sums = [sums[0] + design, sums[1] + (draft or 0.0), sums[2] + (run or 0.0), sums[3] + lines]
        cell = lambda v: fmt(v, usd=True) if v is not None else "—"  # noqa: E731
        rows.append(f"| {n} | {rel} | {cell(design)} | {cell(draft)} | {cell(run)} | {lines:,} | {fmt(spent * 1000 / lines, usd=True) if lines else '—'} |")
    total = sum(sums[:3])
    rows.append(f"| **Total** | | {fmt(sums[0], usd=True)} | {fmt(sums[1], usd=True)} | {fmt(sums[2], usd=True)} | {sums[3]:,} | "
                f"{fmt(total * 1000 / sums[3], usd=True) if sums[3] else '—'} |")
    return f"Epic {spec}\n\n" + "\n".join(rows), 0


def locate_session(sid: str) -> Path | None:
    """The transcript of session sid under the projects root, or None."""
    if not sid:
        return None
    matches = sorted(projects_root().glob(f"*/{sid}.jsonl"))
    return matches[0] if len(matches) == 1 else None


def fmt(n: float, usd: bool = False) -> str:
    if usd:
        return f"${n:,.4f}" if n < 1 else f"${n:,.2f}"
    return f"{n:,}"


def usage_cells(u: Usage, estimated: bool = True) -> list[str]:
    """A table row's cells; the two estimate cells read n/a when no run behind the row carries an estimate."""
    estimate = [fmt(u.thinking), fmt(u.usd + u.usd_thinking, usd=True)] if estimated else ["n/a", "n/a"]
    return [fmt(u.requests), fmt(u.input), fmt(u.output), fmt(u.cache_read), fmt(u.write_5m),
            fmt(u.write_1h), fmt(u.over_100k), fmt(u.usd, usd=True), *estimate]


USAGE_HEADER = ("Requests | Input | Output | Cache read | Write 5m | Write 1h | Over 100K | USD"
                " | Est. thinking | USD incl. est.")
USAGE_COLUMNS = len(USAGE_HEADER.split(" | "))


def subagent_entries(main: Path) -> list[tuple[str, str, Path, bool]]:
    """A main transcript's subagents, as agents_report takes them: type, label, transcript, kept when idle."""
    entries = []
    for path in sorted((main.with_suffix("") / "subagents").glob("agent-*.jsonl")):
        meta_path = path.with_name(path.stem + ".meta.json")
        meta = json.loads(meta_path.read_text()) if meta_path.is_file() else {}
        label = f"{path.stem.removeprefix('agent-')[:7]} {meta.get('description', '')}".strip()
        entries.append((meta.get("agentType", "?"), label, path, False))
    return entries


# A story a drafter's label names: `S3`, `S10b` (`S5-S6` names both), or `Story 7`.
STORY_TOKEN_RE = re.compile(r"\bS([0-9]\w*)\b|\bStor(?:y|ies) ([0-9]\w*)")
# Rows the Design stage line prices in segments of their own (`skeleton review $X; risk review $Y`, and
# `plan review $Y` before 2026-11-20). plan-reviewer stays although the owner removed it that day: draft
# sessions from before still hold its rows to price.
NO_FORM_TYPES = frozenset({"skeleton-reviewer", "plan-reviewer", "risk-reviewer"})
FORM_ORDER = ("full", "mechanical", "brief")
# The draft engine's rows a form's figure holds: a story's drafter and fixer rows (both run as flow:drafter, named
# `<draft>-s<story>-draft<k>`, `-fix<k>` and `-minorfix<k>`). The risk reviews (`-risk<k>`, `-recheck<k>`), the skeleton review, the
# manager, the seams recon and the premise checks belong to no form, each with its own figure.
DRAFT_FORM_ROLES = frozenset({"drafter"})
# What flowcore.StoryPrefix turns a story id's other characters into.
NOT_NAME_RE = re.compile(r"[^A-Za-z0-9._-]")


def draft_json(draft: str) -> str:
    """A draft's figures: run_figures of its state and agent records (the session that started the draft is not
    priced: the draft is its agent records), plus the skeleton review's, the risk review's, the manager's, the seams
    recon's and the premise checks' logged USD, the total with estimated thinking, and the per-form split: each form
    a story has, with its story count and the USD of its stories' drafter and fixer rows
    (`<draft>-s<story>-<draft|fix|minorfix><k>`); the risk review, skeleton review, manager, recon and premise rows are in no
    form, so a form's figures plus those five and the rest sum to the total."""
    out, st = figures_and_state(draft, {}, "drafts")
    rows = out["agents"]

    def role_usd(role: str) -> float:
        return sum(r["usd"] for r in rows if r["role"] == role and r["usd"] is not None)

    stories = [(str(s.get("id", "")), s.get("form") if s.get("form") in FORM_ORDER else "full")
               for s in st.get("stories") or []]
    counts = {form: 0 for form in FORM_ORDER}
    usd = {form: 0.0 for form in FORM_ORDER}
    for sid, form in stories:
        counts[form] += 1
        pattern = re.compile(re.escape(f"{draft}-s{NOT_NAME_RE.sub('-', sid)}") + r"-[a-z]+[0-9]+")
        for row in rows:
            if row["role"] in DRAFT_FORM_ROLES and row["usd"] is not None and pattern.fullmatch(row["name"]):
                usd[form] += row["usd"]
    out.update(skeleton_review=role_usd("skeleton-reviewer"), risk_review=role_usd("risk-reviewer"),
               manager=role_usd("manager"), recon=role_usd("recon"), premise=role_usd("premise-check"), usd_est=out["total"]["usd_incl_est"],
               forms=[{"form": f, "stories": counts[f], "usd": usd[f]} for f in FORM_ORDER if counts[f]])
    return json.dumps(out, sort_keys=True)


def plan_forms(plan: Path) -> dict[str, str]:
    """Each story's id and form: the joined plan's stories, else its skeleton's entries."""
    text = plan.read_text(encoding="utf-8")
    stories, _problems, _spec = check_plan.parse(text)
    if stories:
        return {story.sid: story.form for story in stories}
    try:
        listed = entries(text)
    except JoinError:
        return {}
    forms = {}
    for entry in listed:
        value = check_plan.FORM_VALUE_RE.match(entry.fields.get("Form", "full"))
        forms[entry.sid] = value.group(1) if value else "full"
    return forms


def forms_segment(rows: list[tuple[str, str, float]], forms: dict[str, str]) -> str:
    """The Design stage line's `forms:` segment from a draft session's rows (type, label, USD): each drafter row
    goes to the plan stories its label names, split evenly; the skeleton, plan and risk reviewers' rows to no form;
    every other row, and a drafter's naming no plan story, spread evenly over the stories (part 2 settlements)."""
    if not forms:
        return ""
    owned = {sid: 0.0 for sid in forms}
    unowned = 0.0
    for kind, label, usd in rows:
        kind = kind.removeprefix("flow:")
        if kind in NO_FORM_TYPES:
            continue
        named = [sid for m in STORY_TOKEN_RE.finditer(label) if (sid := m.group(1) or m.group(2)) in forms]
        named = list(dict.fromkeys(named))
        if kind == "drafter" and named:
            for sid in named:
                owned[sid] += usd / len(named)
        else:
            unowned += usd
    share = unowned / len(forms)
    by_form: dict[str, tuple[int, float]] = {}
    for sid, form in forms.items():
        count, amount = by_form.get(form, (0, 0.0))
        by_form[form] = (count + 1, amount + owned[sid] + share)
    return "forms: " + ", ".join(
        f"{form} {n} {'story' if n == 1 else 'stories'} ${amount:,.2f}"
        for form in FORM_ORDER if form in by_form for n, amount in [by_form[form]]
    )


def session_report(main: Path, since: datetime | None, until: datetime | None, plan: Path | None = None) -> str:
    entries_ = [("main", "main session", main, True), *subagent_entries(main)]
    title = f"Session `{main.stem}`" + (f", {since.isoformat()} to {until.isoformat() if until else 'end'}" if since else "")
    rows: list[tuple[str, str, float]] = []
    report = agents_report(title, entries_, since, until, {"session": main.stem}, rows=rows)
    if plan is None:
        return report
    segment = forms_segment(rows, plan_forms(plan))
    body, comment = report.rsplit("\n", 1)
    section = ("\n### Cost by form\n\n" + (segment or f"no stories in {plan}") + "\n\nEach drafter row goes to the "
               "stories its label names; the skeleton, plan and risk reviewers' rows to no form; every other row is spread "
               "evenly over the plan's stories. Copy the segment into the Design stage line, summed over the draft's sessions.\n")
    return body + "\n" + section + "\n" + comment


def agents_report(title: str, entries: list[tuple[str, str, Path, bool]], since: datetime | None,
                  until: datetime | None, extra: dict, models_of: dict[str, set[str]] | None = None,
                  rows: list[tuple[str, str, float]] | None = None) -> str:
    """The tables and the agent-costs comment over entries (type, label, transcript, kept when idle); extra
    goes into the comment's data, models_of, when given, gets each entry's models by label, and rows, when
    given, each reported agent's type, label and USD."""
    agents: list[tuple[str, str, Usage, set[str], str]] = []
    ratios: dict[str, float] = {}
    for kind, label, path, keep in entries:
        usage, models, ratio = transcript_usage(path, since, until)
        if models_of is not None:
            models_of[label] = models
        if keep or usage.requests:
            agents.append((kind, label, usage, models, transcript_effort(path, since, until)))
            ratios[label] = ratio
    by_type: dict[str, tuple[int, Usage]] = {}
    total = Usage()
    if rows is not None:
        rows.extend((kind, label, usage.usd) for kind, label, usage, _, _ in agents)
    for kind, _, usage, _, _ in agents:
        count, summed = by_type.get(kind, (0, Usage()))
        summed.add(usage)
        by_type[kind] = (count + 1, summed)
        total.add(usage)
    lines = [title, "",
             "### Cost by agent", "", f"| Agent | Type | Model | Effort | {USAGE_HEADER} |",
             "|---|---|---|---|" + "---:|" * USAGE_COLUMNS]
    for kind, label, usage, models, effort in agents:
        lines.append(f"| {label} | {kind} | {', '.join(sorted(models))} | {effort or '—'} | "
                     + " | ".join(usage_cells(usage)) + " |")
    lines += ["", "### Cost by type", "", f"| Type | Agents | {USAGE_HEADER} |", "|---|---:|" + "---:|" * USAGE_COLUMNS]
    for kind, (count, usage) in sorted(by_type.items(), key=lambda kv: -kv[1][1].usd):
        lines.append(f"| {kind} | {count} | " + " | ".join(usage_cells(usage)) + " |")
    unpriced = unpriced_names(model for _, _, _, models, _ in agents for model in models)
    label = "**Total (partial)**" if unpriced else "**Total**"
    lines.append(f"| {label} | {len(agents)} | " + " | ".join(usage_cells(total)) + " |")
    if unpriced:
        lines += ["", f"{total.unpriced} requests used {', '.join(unpriced)}, with no price in prices.toml; "
                  "their cost is missing."]
    if total.output_estimated:
        lines += ["", f"Output for {total.output_estimated} requests is estimated from their visible text at "
                  f"{CHARS_PER_TOKEN} characters a token: their transcripts log output only as the reply starts. "
                  "Hidden thinking isn't in the Output column, so that output is a lower bound."]
    lines += ["", "Est. thinking is estimated from each request's context growth to the next request, less the "
              "characters it added at the agent's measured characters per token (measured on its steps without "
              f"thinking when there are {MIN_RATIO_STEPS} or more and it lies within {MIN_CHARS_PER_TOKEN}-"
              f"{MAX_CHARS_PER_TOKEN}, else {DEFAULT_CHARS_PER_TOKEN}), and priced at the model's output rate. "
              "Where a transcript logs a request's final output count, the thinking already in it is taken off. "
              "It is not billing data. USD incl. est. is USD plus that estimate."]
    data = {**extra, "since": since.isoformat() if since else None,
            "until": until.isoformat() if until else None,
            "by_type": {kind: {"agents": count, **asdict(usage)} for kind, (count, usage) in by_type.items()},
            # chars_per_token is recorded for diagnosis only; no report or `records` reads it back.
            "total": asdict(total), "chars_per_token": ratios}
    lines += ["", f"<!-- agent-costs {json.dumps(data, sort_keys=True)} -->"]
    return "\n".join(lines)


def add_counts(into: dict, row: dict) -> None:
    for key, value in row.items():
        if isinstance(value, (int, float)) and not isinstance(value, bool):
            into[key] = into.get(key, 0) + value


def merge_sessions(comments: list[dict]) -> dict:
    """One run's totals from its record's comments, one per manager session."""
    by_type: dict[str, dict] = {}
    total: dict = {}
    for data in comments:
        for kind, row in data["by_type"].items():
            add_counts(by_type.setdefault(kind, {}), row)
        add_counts(total, data["total"])
    return {"by_type": by_type, "total": total, "sessions": len(comments)}


def records_report(paths: list[str]) -> tuple[str, int]:
    """Totals across the records' runs: one table when the records share a directory (a repo's key),
    else one per directory and then the pooled one."""
    runs: list[tuple[str, dict]] = []
    measures: list[plan_measures.RunMeasures] = []
    for arg in paths:
        text = Path(arg).read_text()
        comments = [json.loads(m.group(1)) for m in COMMENT_RE.finditer(text)]
        if comments:
            data = merge_sessions(comments)
            runs.append((arg, data))
            measured = plan_measures.measure(Path(arg).stem, text, data["total"]["usd"])
            if measured is not None:
                measures.append(measured)
        else:
            print(f"WARN {arg}: no agent-costs comment", file=sys.stderr)
    if not runs:
        return "agent_costs: no run records with an agent-costs comment", 1
    plan_code = "\n\n" + plan_measures.table(measures) if measures else ""
    estimate = plan_measures.estimate_table(measures)
    plan_code += "\n\n" + estimate if estimate else ""
    groups: dict[Path, list[tuple[str, dict]]] = {}
    for path, data in runs:
        groups.setdefault(Path(path).resolve().parent, []).append((path, data))
    if len(groups) == 1:
        return runs_table(runs) + plan_code, 0
    names = [directory.name for directory in groups]
    sections = [
        f"## {directory.name if names.count(directory.name) == 1 else directory}\n\n{runs_table(group)}"
        for directory, group in sorted(groups.items(), key=lambda item: (item[0].name, str(item[0])))
    ]
    sections.append(f"## Pooled\n\n{runs_table(runs)}")
    return "\n\n".join(sections) + plan_code, 0


def runs_table(runs: list[tuple[str, dict]]) -> str:
    """The by-type table and the per-run list for these runs."""
    by_type: dict[str, tuple[int, int, Usage]] = {}
    estimated: set[str] = set()  # types with at least one run whose comment carries the estimate
    for _, data in runs:
        for kind, row in data["by_type"].items():
            run_count, agents, summed = by_type.get(kind, (0, 0, Usage()))
            summed.add(Usage(**{f.name: row.get(f.name, 0) for f in fields(Usage)}))
            by_type[kind] = (run_count + 1, agents + row.get("agents", 0), summed)
            if "thinking" in row:
                estimated.add(kind)
    lines = [f"Across {len(runs)} run{'' if len(runs) == 1 else 's'}", "",
             f"| Type | Runs | Agents | {USAGE_HEADER} | USD per run |",
             "|---|---:|---:|" + "---:|" * (USAGE_COLUMNS + 1)]
    for kind, (run_count, agents, usage) in sorted(by_type.items(), key=lambda kv: -kv[1][2].usd):
        lines.append(f"| {kind} | {run_count} | {agents} | " + " | ".join(usage_cells(usage, kind in estimated))
                     + f" | {fmt(usage.usd / run_count, usd=True)} |")
    lines += ["", "Est. thinking sums only the runs whose comment carries an estimate, and USD incl. est. adds that "
              "to the USD of every run; n/a where no run does."]
    lines += ["", "| Run | Sessions | USD |", "|---|---:|---:|"]
    lines += [f"| {path} | {data['sessions']} | {fmt(data['total']['usd'], usd=True)} |" for path, data in runs]
    return "\n".join(lines)


def home_records() -> list[str]:
    """Every run record loom keeps, $FLOW_DATA/records/<key>/*.md, the retros left out."""
    root = flow_data() / "records"
    return sorted(str(path) for path in root.glob("*/*.md") if path.parent.name != "retros")


def record_path(arg: str) -> str:
    """arg when it names a file from here, else the record of that name in $FLOW_DATA/records, which is how
    the retro lists them (<key>/<file>.md)."""
    if Path(arg).exists():
        return arg
    stored = flow_data() / "records" / arg
    return str(stored) if stored.exists() else arg


def reprice_entry(entry: dict, model: str) -> tuple[float, float] | None:
    """An unpriced cost-comment entry's (usd, usd_thinking) at model's current prices, from its token counts; None
    when the entry isn't wholly unpriced, the model has no price, or it has a long-prompt tier, which totals can't
    place a request in. Requests are priced at the standard geography: totals don't say which ran US-only."""
    requests, unpriced = entry.get("requests", 0), entry.get("unpriced", 0)
    priced = price_of(model)
    if not requests or unpriced != requests or priced is None or priced[0] in LONG_PROMPT:
        return None
    p_in, p_5m, p_1h, p_read, p_out = priced[1]
    usd = (entry.get("input", 0) * p_in + entry.get("write_5m", 0) * p_5m + entry.get("write_1h", 0) * p_1h
           + entry.get("cache_read", 0) * p_read + entry.get("output", 0) * p_out) / 1e6
    return usd, entry.get("thinking", 0) * p_out / 1e6


def reprice_record(text: str, today: str) -> tuple[str, list[str], list[str]]:
    """A run record's text with each cost comment's `main` entry priced when its requests were all unpriced and the
    sessions that started the run (its agent-costs-managers comment) ran on one model now priced; the comment is
    marked `repriced` and a note above it says so, while the cost table keeps the figures of the day it was written.
    Also the changes made and the unpriced entries left as written."""
    models: set[str] = set()
    for comment in MANAGERS_RE.finditer(text):
        for names in json.loads(comment.group(1)).values():
            models |= set(names)
    changes: list[str] = []
    left: list[str] = []

    def one(match: re.Match) -> str:
        data = json.loads(match.group(1))
        changed = False
        for kind, entry in sorted((data.get("by_type") or {}).items()):
            if not entry.get("unpriced"):
                continue
            got = reprice_entry(entry, next(iter(models))) if kind == "main" and len(models) == 1 else None
            if got is None:
                left.append(f"{kind}, {entry.get('unpriced')} of {entry.get('requests')} requests unpriced, models "
                            f"{', '.join(sorted(models)) or 'unnamed'}: left as written")
                continue
            usd, thinking = got
            total = data.setdefault("total", {})
            total["usd"] = total.get("usd", 0.0) + usd
            total["usd_thinking"] = total.get("usd_thinking", 0.0) + thinking
            total["unpriced"] = total.get("unpriced", 0) - entry["unpriced"]
            changes.append(f"{kind}, {next(iter(models))}, {entry['requests']} requests, ${usd:,.2f} "
                           f"(${usd + thinking:,.2f} with estimated thinking)")
            entry.update(usd=usd, usd_thinking=thinking, unpriced=0)
            changed = True
        if not changed:
            return match.group(0)
        data["repriced"] = today
        note = (f"Repriced {today}: the starting session's {next(iter(models))} requests had no price when this "
                f"record was written; the comment below prices them at flow/lib/prices.toml, and the cost table "
                f"keeps the figures of the day it was written.\n\n")
        return note + f"<!-- agent-costs {json.dumps(data, sort_keys=True)} -->"

    return COMMENT_RE.sub(one, text), changes, left


def reprice_report(paths: list[str], write: bool) -> tuple[str, int]:
    """`reprice`: each record whose starting session is now priced, and with write, each such record rewritten."""
    from datetime import date  # noqa: PLC0415
    lines: list[str] = []
    count = 0
    for name in paths:
        path = Path(name)
        text = read_text(path)
        if not text:
            return f"agent_costs: {name}: no such record", 1
        new, changes, left = reprice_record(text, date.today().isoformat())
        lines += [f"{name}: {c}" for c in changes] + [f"{name}: {x}" for x in left]
        if changes:
            count += 1
            if write:
                tmp = path.with_name(path.name + ".reprice")
                tmp.write_text(new, encoding="utf-8")
                os.replace(tmp, path)
    if not count:
        lines.append("no record needs repricing")
    elif write:
        lines.append(f"repriced {count} record{'s' if count != 1 else ''}")
    else:
        lines.append(f"{count} record{'s' if count != 1 else ''} would be repriced; run again with --write to rewrite them")
    return "\n".join(lines), 0


def main(argv: list[str]) -> int:
    if argv[:1] == ["reprice"] and "--" not in argv[1:] and not {"-h", "--help"} & set(argv[1:]):
        # Record names begin with '-' (see records below): every argument but --write is a file.
        argv = ["reprice", *(["--write"] if "--write" in argv[1:] else []), "--", *[a for a in argv[1:] if a != "--write"]]
    if argv[:1] == ["records"] and "--" not in argv[1:] and not {"-h", "--help"} & set(argv[1:]):
        # A record's key is a path with its slashes as dashes, so every name begins with '-', which argparse
        # reads as an option; records takes none, so every argument is a file (feedback thread 21).
        argv = ["records", "--", *argv[1:]]
    parser = argparse.ArgumentParser(description="Token usage and API-price cost of a session's agents.")
    sub = parser.add_subparsers(dest="command", required=True)
    session = sub.add_parser("session", help="price one session's agents")
    session.add_argument("session", nargs="?", help="session id, transcript (.jsonl) or its directory")
    session.add_argument("--since", help="ISO time: skip requests before it")
    session.add_argument("--until", help="ISO time: skip requests after it")
    session.add_argument("--plan", type=Path, help="a plan the draft engine drafted: add its cost by form, for the Design stage line")
    records = sub.add_parser("records", help="total run records' costs (default: every record in the home store)")
    records.add_argument("files", nargs="*")
    run = sub.add_parser("run", help="price a loom flow run's manager sessions and agent runs")
    run.add_argument("run", help="the run's ID, as loom flow run list prints it")
    run.add_argument("--json", action="store_true", help="one JSON object: a row per agent run and manager session")
    run.add_argument("--session", action="append", default=[], metavar="NAME=ID",
                     help="the session of an agent run whose record has none yet (repeatable)")
    draft = sub.add_parser("draft", help="price a loom flow draft's agent runs")
    draft.add_argument("draft", help="the draft's ID, as loom flow draft list prints it")
    draft.add_argument("--json", action="store_true", help="one JSON object: the run's figures and the per-form split")
    design = sub.add_parser("design", help="price the design session: the transcripts that wrote the spec")
    design.add_argument("spec", help="the spec's path from the top level")
    design.add_argument("--plan", help="the plan, whose adding commit ends the design")
    design.add_argument("--json", action="store_true", help="one JSON object")
    epic = sub.add_parser("epic", help="price an epic part by part: design, draft and run")
    epic.add_argument("spec", help="the epic's spec, from the top level")
    reprice = sub.add_parser("reprice", help="price run records' starting sessions that ran on a model priced later "
                                             "(default: every record in the home store; a dry run without --write)")
    reprice.add_argument("--write", action="store_true", help="rewrite the records")
    reprice.add_argument("files", nargs="*")
    args = parser.parse_args(argv)
    if args.command == "reprice":
        text, code = reprice_report([record_path(arg) for arg in args.files] or home_records(), args.write)
        print(text, file=sys.stderr if code else sys.stdout)
        return code
    if args.command == "session":
        print(session_report(find_session(args.session), parse_time(args.since), parse_time(args.until), args.plan))
        return 0
    if args.command == "run":
        if not args.json:
            print(run_report(args.run))
            return 0
        hints = {}
        for hint in args.session:
            name, sep, sid = hint.partition("=")
            if not sep or not name or not sid:
                parser.error(f"--session {hint!r}: give NAME=ID")
            hints[name] = sid
        print(run_json(args.run, hints))
        return 0
    if args.command == "draft":
        print(draft_json(args.draft) if args.json else run_report(args.draft, kind="drafts"))
        return 0
    if args.command == "design":
        data = design_json(args.spec, args.plan)
        if args.json:
            print(json.dumps(data, sort_keys=True))
        else:
            check = data["builder_check"]
            print(f"design {args.spec}: {len(data['sessions'])} sessions, ${data['total']['usd']:.2f} logged"
                  f"{partial_mark(data['unpriced_models'])}, ${data['total']['usd_incl_est']:.2f} with estimated thinking")
            print(f"builder check: ${check['usd']:.2f} logged{partial_mark(check['unpriced_models'])}")
            if data["note"]:
                print(f"note: {data['note']}")
        return 0
    if args.command == "epic":
        text, code = epic_report(args.spec)
        print(text, file=sys.stderr if code else sys.stdout)
        return code
    text, code = records_report([record_path(arg) for arg in args.files] or home_records())
    print(text, file=sys.stderr if code else sys.stdout)
    return code


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
