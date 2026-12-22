#!/usr/bin/env python3
"""Check that a plan is ready for the `supervised` execution option.

A supervised plan names its spec before the first story, in a `**Spec:**` (or
`**Design:**`) line holding the spec's repo-relative path in backticks, and
groups its tasks into stories. Each story opens with four required lines (and an optional Review
line, below) loom flow run's engine routes and reviews from:

    ## Story 2: Wire the ledger route

    - **Developer:** intermediate-dev
    - **Files:** `server/src/routes/ledger.rs`, `server/tests/ledger.rs`
    - **Interfaces:** exposes `GET /ledger/{address}`; uses `LedgerStore` from Story 1
    - **Verify:** `cargo nextest run -p server ledger`

    ### Task 2.1: ...

A story may carry a fifth opening line, `- **Review:** deep` or `- **Review:** light`, either with
a reason in parentheses. A story without it is deep, and the run engine leaves the landmine notes out of
a light story's developer brief. And a sixth, `- **Form:** full`, `mechanical` or `brief`, each with an
optional reason in parentheses (the plan treatment spec §4): a full story's plan gives its code, a
mechanical one's lists what it moves or renames, a brief one's describes its code without writing it. A
story without the line is full. A light story whose fenced code holds one of the profile's landmine
markers fails the check unless its Review reason names the marker, and a mechanical or brief one unless
its Form reason does; a mechanical story's task whose fenced code passes `estimates.toml`'s
`[mechanical] code_cap` draws a lint warning, and so does each fenced block of a brief story and a brief
story longer than `[brief] line_cap` lines (the brief-default spec, 2026-11-30: a brief story gives its
behaviour, contract names and tests, never code or doc text). A brief story's `Fails without:` name is
held when another of its prose lines (its Tests list) names it, and a task its drafter's risk file
(D/risk/S<id>.md, when the plan's drafts exist) lists warns, on its heading line, unless it carries the
sketch's `**Sketch:**`, `**Invariants:**` and `**Failure paths:**` labels or the Form reason names it: the
draft engine gives each warning to its story's fix job. The run gives every story the full review.

A plan drafted before 2026-11-20 may carry a `**Plan review:**` line before its first story, which then
gave the stories it listed a narrower first review in the run. The owner removed that path that day, so
the check reads nothing from the line and prints a `WARN [lint]` line saying it is ignored, never a FAIL.

Two lints read the stories' text and print a `WARN [lint]` line each, never a FAIL (loom flow run
re-checks a parked run's plan, and a heuristic must not park it for good; the draft engine sends each to its
story's fix job; --json prints none). A `Fails without: <test>: <code>` line names its tests
(backticked, several joined by commas and `and`, or one name as written): an identifier that neither
the plan's code blocks nor the repo's tracked files hold is warned of, as a test renamed or never
written. And in a Rust block, a `pub` item's `///` docs that link unqualified (`[name]`,
`` [`name`] ``) to a top-level item the plan defines only without `pub`, and the tree defines no `pub`
item of: rustdoc's private_intra_doc_links warns on it, and a doc gate under `-D warnings` fails.

A plan may declare, before its first story, the pairs of stories whose second story's developer runs in
a lane beside the first under loom flow run: `**Parallel:** 3+4, 7+8`. Each pair is a story and the one
right after it, with disjoint Files and at most one exclusive build; a pair that isn't fails the check,
as does a second Parallel line. --json marks each pair's second story `"lane": true`.

check_plan.py --skeleton PLAN.md checks a skeleton before the draft engine drafts it instead: its head, its
names contract's rules and its story list (plan_skeleton.py says which). It needs no profile, prints
one FAIL line a problem, and on a pass `OK: <plan>: skeleton; <n> stories; contract <m> lines`. With --json
a pass prints one JSON line instead, the story list the draft engine reads: `spec`, `part`, `budget_draft`,
`contract_lines`, `parallel` and `stories` (each `id`, `title`, `tier`, `form`, `files`, `after`, `markers`).

Usage: check_plan.py PLAN.md [PLAN.md ...]
       check_plan.py --json PLAN.md
       check_plan.py --skeleton [--json] PLAN.md

The markers and the exclusive builds come from the profile of the repo holding each plan
(flowconf.py); a plan whose repo has no usable profile fails. For a plan that passes it prints the
spec's path, each story's developer, file count, whether its Verify line holds an exclusive build, its
tier, its form when that isn't full and the landmine markers its code holds, then the pairs of stories
that may run at once: disjoint files and at most one exclusive build. With --json, a plan that passes
prints one JSON object instead: its spec and each story's id, first and last plan lines, developer,
tier, form, landmines, Interfaces and Verify lines, which loom flow run reads (flow in loom part 3b),
and `part`, `[N, M]`, when the plan has a `**Part:** N of M` line; `constraints`, true, when its
`## Global Constraints` block holds more than `None.`; and on each story that owns lines of its
`## Review Focus` block, their text as `focus`, less the `(Story <id>)` owner (the superpowers v7 design, §4). A
failing one prints its FAIL lines.
Exit 0 when every plan passes, 1 when any fails, 2 on a usage error.
"""

from __future__ import annotations

import itertools
import json
import tomllib
import posixpath
import re
import subprocess
import sys
from collections.abc import Sequence
from dataclasses import dataclass, field
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import flowconf  # noqa: E402
from flowconf import FlowError, load_profile  # noqa: E402

DEVELOPERS = ("junior-dev", "intermediate-dev", "senior-dev")
# Opus writes code only as a last resort (owner, 2026-10-13): the run engine dispatches
# senior-dev after an intermediate-dev fails a slice twice, so a plan shouldn't assign it.
LAST_RESORT = {"senior-dev"}
FIELDS = ("Developer", "Files", "Interfaces", "Verify")
OPTIONAL = ("Review", "Form")

STORY_RE = re.compile(r"^##\s+Story\s+([^\s:.]+)[:.]?\s*(.*)$")
H2_RE = re.compile(r"^##\s")
TASK_RE = re.compile(r"^###\s")
FIELD_RE = re.compile(
    r"^\s*[-*]\s+\*\*(" + "|".join(re.escape(name) for name in FIELDS + OPTIONAL) + r"):\*\*\s*(.*)$"
)
SPEC_RE = re.compile(r"^\*\*(?:Spec|Design):\*\*\s*(.*)$")
# A line a plan drafted before 2026-11-20 may carry, which nothing reads now: it is only warned of.
PLAN_REVIEW_RE = re.compile(r"^\*\*Plan review:\*\*")
PART_RE = re.compile(r"^\*\*Part:\*\*\s*(.*)$")
PART_VALUE_RE = re.compile(r"^(\d+) of (\d+)\.?$")
PARALLEL_RE = re.compile(r"^\*\*Parallel:\*\*\s*(.*)$")
PAIR_RE = re.compile(r"^([^\s+,]+)\s*\+\s*([^\s+,]+)$")
# A line that may open or close a code block: its indent, its run of one fence character, and the text after it.
FENCE_LINE_RE = re.compile(r"^([ \t]*)(`{3,}|~{3,})(.*)")
CODE_RE = re.compile(r"`([^`]+)`")
FAILS_WITHOUT_RE = re.compile(r"^\s*(?:[-*]\s+)?(?:\*\*)?Fails without:(?:\*\*)?\s*(.*)$")
IDENT_RE = re.compile(r"[A-Za-z_$][\w$]*")
# A Rust item definition: group 1 its visibility (empty when private), group 2 its name.
RUST_ITEM_RE = re.compile(
    r"^\s*(pub(?:\([^)]*\))?\s+)?(?:(?:async|const|unsafe|extern(?:\s+\"\w+\")?)\s+)*"
    r"(?:fn|struct|enum|union|trait|type|const|static|mod)\s+(\w+)"
)
RUST_LANGS = frozenset({"rust", "rs"})
# An intra-doc link: `[name]` or ``[`name`]``, a path's last segment the item; never `[text](url)` or `[text][ref]`.
DOC_LINK_RE = re.compile(r"\[`?((?:[A-Za-z_]\w*::)*[A-Za-z_]\w*)(?:\(\))?`?\](?![(\[])")

# The deep criteria are the profile's landmines.markers: a light story's fenced code may hold one
# only when the story's Review reason names it.

REVIEW_VALUE_RE = re.compile(r"^(deep|light)(?:\s*\((.*)\))?$")
FORM_VALUE_RE = re.compile(r"^(full|mechanical|brief)(?:\s*\((.*)\))?$")
# The owner's approved budget, which the design session writes into the skeleton's head (plan treatment spec §5).
BUDGET_LABEL_RE = re.compile(r"^\*\*Budget:\*\*")
USD = r"\$([0-9][0-9,]*(?:\.[0-9]+)?)"
BUDGET_VALUE_RE = re.compile(r"^draft " + USD + r"; run " + USD + r" \(estimate (\d{4}-\d{2}-\d{2})\)$")
TASK_ID_RE = re.compile(r"^###\s+(Task\s+[^\s:]+)")
# writing-plans' two header blocks a skeleton carries (the superpowers v7 design, §4): the spec's project-wide
# rules, and at most FOCUS_MAX inputs the spec implies but no test would exercise, each `(Story <id>)`-owned.
CONSTRAINTS_HEADING = "## Global Constraints"
FOCUS_HEADING = "## Review Focus"
FOCUS_MAX = 5
OWNED_RE = re.compile(r"\(Story ([^\s)]+)\)")
# plan_join.MARKER's start: plan_join imports this module, so this one can't import it.
JOIN_MARKER_START = "<!-- plan_join:"

# The mechanical cap's file, beside this script: loom writes lib/ whole into each session's flow copy.
ESTIMATES = Path(__file__).resolve().with_name("estimates.toml")


@dataclass
class Story:
    """One `## Story` section: its header fields and how many tasks it holds."""

    sid: str
    line: int
    fields: dict[str, str] = field(default_factory=dict)
    # The story's last plan line: the line before the next story or H2 heading, or the plan's last.
    end: int = 0
    tasks: int = 0
    # Each `###` task heading: its plan line and its text.
    task_heads: list[tuple[int, str]] = field(default_factory=list)
    # Each fenced line inside the story's section, with its plan line number.
    code: list[tuple[int, str]] = field(default_factory=list)
    # Each fenced block: its opening fence's plan line, its language word (lower case, empty when none) and its lines.
    blocks: list[tuple[int, str, list[tuple[int, str]]]] = field(default_factory=list)
    # Each line outside a fence after the story's heading, with its plan line number.
    prose: list[tuple[int, str]] = field(default_factory=list)

    @property
    def files(self) -> set[str]:
        # Normalised, so `./src/x.rs` and `src/x.rs` are one file.
        return {posixpath.normpath(path) for path in CODE_RE.findall(self.fields.get("Files", ""))}

    def builds(self, exclusive: Sequence[str]) -> bool:
        """Whether the story's Verify line holds one of the profile's exclusive builds."""
        verify = self.fields.get("Verify", "")
        return any(entry in verify for entry in exclusive)

    @property
    def tier(self) -> str:
        """`deep` or `light`; `deep` when there is no Review line or its value doesn't parse."""
        value = REVIEW_VALUE_RE.match(self.fields.get("Review", ""))
        return value.group(1) if value else "deep"

    @property
    def reason(self) -> str:
        """The parenthesised text of the Review line, else an empty string."""
        value = REVIEW_VALUE_RE.match(self.fields.get("Review", ""))
        return (value.group(2) or "").strip() if value else ""

    @property
    def form(self) -> str:
        """`full`, `mechanical` or `brief`; `full` when there is no Form line or its value doesn't parse."""
        value = FORM_VALUE_RE.match(self.fields.get("Form", ""))
        return value.group(1) if value else "full"

    @property
    def form_reason(self) -> str:
        """The parenthesised text of the Form line, else an empty string."""
        value = FORM_VALUE_RE.match(self.fields.get("Form", ""))
        return (value.group(2) or "").strip() if value else ""


NEVER_CLOSES = "the code fence opened here never closes"


class Fences:
    """Which lines of a document are code, by the Markdown rule both the plan tools and the board follow.

    A block opens on three or more backticks or tildes at any indent, with an info string after them that holds no
    backtick when the fence is of backticks. It closes on the same character, at least as long, indented at most
    three columns more than the opener (a tab counts four), with only white space after it. The board's half is
    internal/flowcore/fences.go: change both, and flow/testdata/fences.md, which both read.
    """

    def __init__(self) -> None:
        # The line that opened the block being read, None outside one.
        self.line: int | None = None
        # That line's first info word, lower case, "" for none.
        self.word = ""
        self._mark = ""
        self._indent = 0

    def read(self, n: int, line: str) -> str:
        """What line n is, given the lines before it: "open", "code", "close" or "text"."""
        fence = FENCE_LINE_RE.match(line)
        mark, rest = (fence.group(2), fence.group(3)) if fence else ("", "")
        indent = sum(4 if ch == "\t" else 1 for ch in fence.group(1)) if fence else 0
        if self.line is None:
            if not mark or (mark[0] == "`" and "`" in rest):
                return "text"
            words = rest.split()
            self.line, self.word = n, words[0].lower() if words else ""
            self._mark, self._indent = mark, indent
            return "open"
        if mark.startswith(self._mark) and indent <= self._indent + 3 and not rest.strip(" \t\r\n\v\f"):
            self.line, self.word = None, ""
            return "close"
        return "code"


def unclosed(text: str) -> int | None:
    """The line of the code fence still open at the end of text, None when every fence closes."""
    fences = Fences()
    for n, line in enumerate(text.split("\n"), 1):
        fences.read(n, line)
    return fences.line


def parse(text: str) -> tuple[list[Story], list[str], str | None]:
    """Split a plan into stories, reading header fields up to each story's first task; a fence that never closes, which
    hides every line below it, is the first problem."""
    stories: list[Story] = []
    problems: list[str] = []
    spec: str | None = None
    current: Story | None = None
    in_header = False
    fences = Fences()
    lines = text.splitlines()
    for n, line in enumerate(lines, 1):
        state = fences.read(n, line)
        if state != "text":
            if current is not None and state == "open":
                current.blocks.append((n, fences.word, []))
            elif current is not None and state == "code":
                current.code.append((n, line))
                current.blocks[-1][2].append((n, line))
            continue
        if current is not None and not H2_RE.match(line):
            current.prose.append((n, line))
        if current is not None and (STORY_RE.match(line) or H2_RE.match(line)):
            current.end = n - 1
        named = SPEC_RE.match(line)
        if named and not stories and spec is None:
            paths = CODE_RE.findall(named.group(1))
            spec = paths[0] if paths else ""
        story = STORY_RE.match(line)
        if story:
            current = Story(story.group(1), n)
            stories.append(current)
            in_header = True
        elif H2_RE.match(line):
            current, in_header = None, False
        elif TASK_RE.match(line):
            if current is None:
                problems.append(f"line {n}: task heading outside any story: {line.strip()}")
            else:
                current.tasks += 1
                current.task_heads.append((n, line.strip()))
                in_header = False
        elif current is not None and in_header:
            header = FIELD_RE.match(line)
            if header:
                current.fields[header.group(1)] = header.group(2).strip()
    if current is not None:
        current.end = len(lines)
    if fences.line is not None:
        problems.insert(0, f"line {fences.line}: {NEVER_CLOSES}")
    return stories, problems, spec


def plan_review_line(text: str) -> int | None:
    """The plan line of the first `**Plan review:**` line before the first story, None when the plan has none."""
    fences = Fences()
    for n, line in enumerate(text.splitlines(), 1):
        if fences.read(n, line) == "text":
            if STORY_RE.match(line):
                return None
            if PLAN_REVIEW_RE.match(line):
                return n
    return None


def plan_review_warnings(text: str) -> list[str]:
    """A warning for a plan's `**Plan review:**` line, which nothing reads since the owner removed the narrower first
    review it gave on 2026-11-20; a WARN, never a FAIL, so a plan drafted before then still passes."""
    n = plan_review_line(text)
    if n is None:
        return []
    return [
        f"line {n}: the **Plan review:** line (from a plan drafted before 2026-11-20) is ignored: "
        "the run gives every story the full review"
    ]


def budget_line(text: str) -> tuple[float, float, str] | None:
    """The draft and run figures and the date of the plan's `**Budget:**` line before its first story, None
    when it has none or the line is out of shape (the skeleton check fails that)."""
    fences = Fences()
    for n, line in enumerate(text.splitlines(), 1):
        if fences.read(n, line) == "text":
            if STORY_RE.match(line):
                return None
            if BUDGET_LABEL_RE.match(line):
                value = BUDGET_VALUE_RE.match(line.split(":**", 1)[1].strip())
                if not value:
                    return None
                return float(value.group(1).replace(",", "")), float(value.group(2).replace(",", "")), value.group(3)
    return None


def part_line(text: str) -> str | None:
    """The text of the plan's `**Part:**` line before its first story, None when it has none."""
    fences = Fences()
    for n, line in enumerate(text.splitlines(), 1):
        if fences.read(n, line) == "text":
            if STORY_RE.match(line):
                return None
            named = PART_RE.match(line)
            if named:
                return named.group(1).strip()
    return None


def plan_part(text: str) -> tuple[int, int] | None:
    """The plan's part as (N, M) from a `**Part:** N of M` line, None when it has none or the line doesn't parse."""
    raw = part_line(text)
    value = PART_VALUE_RE.match(raw) if raw is not None else None
    return (int(value.group(1)), int(value.group(2))) if value else None


def declared_pairs(text: str) -> tuple[list[tuple[str, str]], list[str]]:
    """The pairs the plan's `**Parallel:**` line declares before its first story, and what keeps the line from parsing."""
    pairs: list[tuple[str, str]] = []
    problems: list[str] = []
    seen = False
    fences = Fences()
    for n, line in enumerate(text.splitlines(), 1):
        if fences.read(n, line) != "text":
            continue
        if STORY_RE.match(line):
            break
        declared = PARALLEL_RE.match(line)
        if not declared:
            continue
        if seen:
            problems.append(f"line {n}: a second **Parallel:** line: declare every pair on one line")
            continue
        seen = True
        for entry in (e.strip() for e in declared.group(1).strip().removesuffix(".").split(",")):
            pair = PAIR_RE.match(entry)
            if pair:
                pairs.append((pair.group(1), pair.group(2)))
            else:
                problems.append(f"line {n}: the **Parallel:** entry '{entry}' is not two story ids joined by +, as in 3+4")
    return pairs, problems


def markers_in(story: Story, markers: Sequence[str]) -> list[tuple[str, int]]:
    """Each marker found in the story's fenced code, with the first plan line holding it, in `markers` order."""
    found: list[tuple[str, int]] = []
    for marker in markers:
        for number, line in story.code:
            if marker in line:
                found.append((marker, number))
                break
    return found


def failing_names(rest: str) -> list[list[str]]:
    """The candidate test-name lists of a `Fails without:` line's text, shortest head first.

    The head runs to a `:` outside backticks; a head holding backticked spans names those, else it is one
    name as written. A test name may hold `: ` itself, so each later `:` gives a longer candidate. A line
    whose names follow on the next lines gives none.
    """
    candidates: list[list[str]] = []
    ticks = False
    for i, ch in enumerate(rest):
        if ch == "`":
            ticks = not ticks
        elif ch == ":" and not ticks and (i + 1 == len(rest) or rest[i + 1].isspace()):
            head = rest[:i].strip()
            spans = CODE_RE.findall(head)
            names = [span.strip().removesuffix("()") for span in spans] if spans else [head.strip("'\" ")]
            if all(names):
                candidates.append(names)
    return candidates


def holds_name(code: str, name: str) -> bool:
    """Whether code holds a test name: as a word when it is an identifier (its last `::` segment), else as text."""
    last = name.split("::")[-1]
    if IDENT_RE.fullmatch(last):
        return re.search(r"(?<![\w$])" + re.escape(last) + r"(?![\w$])", code) is not None
    return name in code or name.replace("'", "\\'") in code


def unheld_test_names(story: Story, plan_code: str) -> list[tuple[int, list[str]]]:
    """Each `Fails without:` line of the story with the identifier names it gives that no code block of the plan holds.

    Only identifiers are judged: a name written as prose (a TS test's title cut short, "the sweep") can't be told
    from a description, so it passes.
    """
    code = "\n".join(line for _, line in story.code)
    if story.form == "brief":
        # A brief story's code is its Tests list: the names it declares there hold its Fails without lines.
        code += "\n" + "\n".join(line for _, line in story.prose if not FAILS_WITHOUT_RE.match(line))
    found: list[tuple[int, list[str]]] = []
    for n, line in story.prose:
        named = FAILS_WITHOUT_RE.match(line)
        if not named:
            continue
        candidates = failing_names(named.group(1))
        if not candidates or any(all(holds_name(code, name) for name in names) for names in candidates):
            continue
        missing = [
            name for name in candidates[0]
            if IDENT_RE.fullmatch(name.split("::")[-1]) and not holds_name(code, name) and not holds_name(plan_code, name)
        ]
        if missing:
            found.append((n, missing))
    return found


def tree_words(root: Path, names: set[str]) -> set[str]:
    """Which of `names` the tracked files at `root` hold as a word (`git grep -w`); every name when git can't answer.

    A test the story doesn't add but leans on, such as an existing test its change keeps green, is in the tree.
    """
    if not names:
        return set()
    args = ["git", "-C", str(root), "grep", "-h", "-o", "-w", "-F", "-I"]
    for name in sorted(names):
        args += ["-e", name]
    try:
        done = subprocess.run(args, capture_output=True, text=True)
    except OSError:
        return set(names)
    if done.returncode not in (0, 1):
        return set(names)
    return {word for word in done.stdout.split() if word in names}


def fails_without_problems(stories: list[Story], root: Path) -> list[str]:
    """Each `Fails without:` line naming a test that neither the plan's code nor the tree holds."""
    plan_code = "\n".join(line for story in stories for _, line in story.code)
    lines = [(story, n, names) for story in stories for n, names in unheld_test_names(story, plan_code)]
    known = tree_words(root, {name.split("::")[-1] for _, _, names in lines for name in names})
    problems: list[str] = []
    for story, n, names in lines:
        missing = [name for name in names if name.split("::")[-1] not in known]
        if missing:
            problems.append(
                f"Story {story.sid}: line {n}: `Fails without:` names {', '.join(missing)}, which neither the plan's code "
                "nor the tree holds: name each test as its code does"
            )
    return problems


def rust_visibility(stories: list[Story]) -> tuple[set[str], set[str]]:
    """The names the plan's Rust blocks define with plain `pub`, and the top-level items they define only without it.

    A method (an indented `fn`) is left out of the second set: an unqualified link can't reach it, and a trait
    impl's methods carry no `pub` and are no private items.
    """
    public: set[str] = set()
    private: set[str] = set()
    for story in stories:
        for _, lang, block in story.blocks:
            if lang not in RUST_LANGS:
                continue
            for _, line in block:
                item = RUST_ITEM_RE.match(line)
                if not item:
                    continue
                if (item.group(1) or "").strip() == "pub":
                    public.add(item.group(2))
                elif line[:1] not in (" ", "\t"):
                    private.add(item.group(2))
    return public, private - public


def private_links(story: Story, private: set[str]) -> list[tuple[int, str, str]]:
    """Each unqualified intra-doc link in a `pub` item's `///` docs to an item the plan defines only without `pub`,
    as (plan line, the item documented, the item linked)."""
    found: list[tuple[int, str, str]] = []
    for _, lang, block in story.blocks:
        if lang not in RUST_LANGS:
            continue
        docs: list[tuple[int, str]] = []
        for n, line in block:
            stripped = line.strip()
            if stripped.startswith("///"):
                docs.append((n, stripped))
                continue
            if not stripped:
                docs = []
                continue
            if stripped.startswith("#["):
                continue
            item = RUST_ITEM_RE.match(line)
            if item and (item.group(1) or "").strip() == "pub":
                for at, doc in docs:
                    for link in DOC_LINK_RE.findall(doc):
                        if "::" not in link and link in private:
                            found.append((at, item.group(2), link))
            docs = []
    return found


def tree_public(root: Path, names: set[str]) -> set[str]:
    """Which of `names` a tracked Rust file at `root` defines with plain `pub`; every name when git can't answer.

    An unqualified link resolves to what is in scope, and a `pub` item of that name in the tree may be what it means.
    """
    if not names:
        return set()
    alternatives = "|".join(re.escape(name) for name in sorted(names))
    pattern = (
        r"pub[[:space:]]+((async|const|unsafe)[[:space:]]+)*(fn|struct|enum|union|trait|type|const|static|mod)"
        r"[[:space:]]+(" + alternatives + r")([^[:alnum:]_]|$)"
    )
    command = ["git", "-C", str(root), "grep", "-h", "-o", "-E", "-I", pattern, "--", "*.rs"]
    try:
        # The pattern takes the character after the name, which in a file that isn't UTF-8 may be a lone byte.
        done = subprocess.run(command, capture_output=True, text=True, errors="replace")
    except OSError:
        return set(names)
    if done.returncode not in (0, 1):
        return set(names)
    return {name for name in names if re.search(r"\b" + re.escape(name) + r"\b", done.stdout)}


def private_link_problems(stories: list[Story], root: Path) -> list[str]:
    """Each `pub` item whose docs link to an item the plan defines only without `pub` and the tree has no `pub` one of."""
    _, private = rust_visibility(stories)
    hits = [(story, *hit) for story in stories for hit in private_links(story, private)]
    public = tree_public(root, {link for *_, link in hits})
    return [
        f"Story {story.sid}: line {at}: the docs of `pub` {item} link to `{link}`, which the plan defines without `pub`: "
        "rustdoc's private_intra_doc_links warns, and a doc gate under -D warnings fails; name it in backticks only"
        for story, at, item, link in hits
        if link not in public
    ]


def repo_root(path: Path) -> Path:
    for parent in [path.resolve().parent, *path.resolve().parents]:
        if (parent / ".git").exists():
            return parent
    return flowconf.toplevel(Path.cwd())


def check(text: str, plan: Path, markers: Sequence[str]) -> tuple[list[Story], list[str], str | None]:
    """Parse a plan and list everything that keeps it from a supervised run."""
    stories, problems, spec = parse(text)
    if spec is None:
        problems.append("no **Spec:** line before the first story: the run engine and a fresh manager find the spec through it")
    elif not spec:
        problems.append("the **Spec:** line names no `backticked` path")
    elif not (repo_root(plan) / spec).is_file():
        problems.append(f"the spec {spec} does not exist")
    if not stories:
        problems.append('no "## Story" headings: a supervised plan groups its tasks into stories')
    seen: set[str] = set()
    for story in stories:
        where = f"Story {story.sid} (line {story.line})"
        if story.sid in seen:
            problems.append(f"{where}: duplicate story id")
        seen.add(story.sid)
        for name in FIELDS:
            if not story.fields.get(name):
                problems.append(f"{where}: missing **{name}:** line before its first task")
        developer = story.fields.get("Developer", "").strip("` ").removeprefix("flow:")
        if developer and developer not in DEVELOPERS:
            problems.append(f"{where}: Developer '{developer}' is not one of {', '.join(DEVELOPERS)}")
        if story.fields.get("Files") and not story.files:
            problems.append(f"{where}: **Files:** names no `backticked` path")
        if story.fields.get("Verify") and not CODE_RE.search(story.fields["Verify"]):
            problems.append(f"{where}: **Verify:** names no `backticked` command")
        if story.tasks == 0:
            problems.append(f"{where}: no ### task headings")
    for story in stories:
        where = f"Story {story.sid} (line {story.line})"
        if "Review" in story.fields and not REVIEW_VALUE_RE.match(story.fields["Review"]):
            problems.append(f"{where}: **Review:** must be deep or light, optionally with a reason in parentheses")
        if story.tier == "light":
            for marker, at in markers_in(story, markers):
                if marker not in story.reason:
                    problems.append(
                        f"{where}: light, but its code has {marker} (line {at}): "
                        "make it deep, or name the marker in the Review line's reason"
                    )
        if "Form" in story.fields and not FORM_VALUE_RE.match(story.fields["Form"]):
            problems.append(f"{where}: **Form:** must be full, mechanical or brief, optionally with a reason in parentheses")
        if story.form != "full":
            for marker, at in markers_in(story, markers):
                if marker not in story.form_reason:
                    problems.append(
                        f"{where}: {story.form}, but its code has {marker} (line {at}): "
                        "make it full, or name the marker in the Form line's reason"
                    )
    return stories, problems, spec


def lint_warnings(stories: list[Story], plan: Path) -> list[str]:
    """The lints over the stories' text: a WARN each, never a FAIL, since `loom flow run` re-checks a parked run's plan
    and a heuristic must not park it for good; the draft engine sends each to its story's fix job."""
    root = repo_root(plan)
    return (fails_without_problems(stories, root) + private_link_problems(stories, root) + cap_warnings(stories)
            + brief_warnings(stories) + sketch_warnings(stories, plan))


def mechanical_cap(path: Path) -> int:
    """`[mechanical] code_cap` of an estimates file; ValueError naming what is wrong with it."""
    try:
        data = tomllib.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as err:
        raise ValueError(f"{path} cannot be read: {err}") from None
    cap = data.get("mechanical", {}).get("code_cap") if isinstance(data.get("mechanical"), dict) else None
    if not isinstance(cap, int) or isinstance(cap, bool) or cap < 0:
        raise ValueError(f"{path} gives no [mechanical] code_cap as a whole number")
    return cap


def cap_warnings(stories: list[Story], estimates: Path = ESTIMATES) -> list[str]:
    """A warning for each task of a mechanical story whose fenced code passes the cap: it copies what it should list."""
    mechanical = [story for story in stories if story.form == "mechanical"]
    if not mechanical:
        return []
    try:
        cap = mechanical_cap(estimates)
    except ValueError as err:
        return [f"{err}: the mechanical cap is unchecked"]
    warnings: list[str] = []
    for story in mechanical:
        heads = story.task_heads
        for i, (start, heading) in enumerate(heads):
            stop = heads[i + 1][0] if i + 1 < len(heads) else story.end + 1
            count = sum(1 for n, _ in story.code if start < n < stop)
            if count > cap:
                task = TASK_ID_RE.match(heading)
                name = task.group(1) if task else heading.lstrip("#").strip()
                warnings.append(
                    f"Story {story.sid}: {name} has {count} fenced lines, over the mechanical cap of {cap}: "
                    "a mechanical story lists what it moves rather than copying it"
                )
    return warnings



def brief_cap(path: Path) -> int:
    """`[brief] line_cap` of an estimates file; ValueError naming what is wrong with it."""
    try:
        data = tomllib.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as err:
        raise ValueError(f"{path} cannot be read: {err}") from None
    cap = data.get("brief", {}).get("line_cap") if isinstance(data.get("brief"), dict) else None
    if not isinstance(cap, int) or isinstance(cap, bool) or cap < 1:
        raise ValueError(f"{path} gives no [brief] line_cap as a whole number")
    return cap


def brief_warnings(stories: list[Story], estimates: Path = ESTIMATES) -> list[str]:
    """A warning for each fenced block of a brief story, and for a brief story longer than the cap."""
    brief = [story for story in stories if story.form == "brief"]
    if not brief:
        return []
    try:
        cap = brief_cap(estimates)
    except ValueError as err:
        return [f"{err}: the brief cap is unchecked"]
    warnings: list[str] = []
    for story in brief:
        for at, _lang, _lines in story.blocks:
            warnings.append(
                f"Story {story.sid}: line {at}: a brief story holds no fenced code: give the behaviour and name the tests"
            )
        size = story.end - story.line + 1
        if size > cap:
            warnings.append(
                f"Story {story.sid} has {size} lines, over the brief cap of {cap}: "
                "a brief story gives behaviour, contract names and tests, not code or doc text"
            )
    return warnings

# The labels a brief task's sketch carries, each opening a prose line (the brief-default spec, 2026-11-30).
SKETCH_LABELS = ("**Sketch:**", "**Invariants:**", "**Failure paths:**")
# A drafter's risk files, under the plan's drafts directory: D/risk/S<id>.md.
RISK_DIR = "risk"


def risk_tasks(path: Path) -> tuple[str | None, list[str]]:
    """What a drafter's risk file says: a problem that sends its story to review, else the tasks it lists.

    The file is the single line `none`, or one `- Task <x.y>: <what it invents>` line a task; blank
    lines don't count. A missing file, or one that is neither, is a problem.
    """
    if not path.is_file():
        return "no risk file", []
    lines = [entry.strip() for entry in path.read_text(encoding="utf-8").splitlines() if entry.strip()]
    if lines == ["none"]:
        return None, []
    if not lines or not all(entry.startswith("- ") for entry in lines):
        return "risk file is neither `none` nor a list", []
    return None, [entry[2:].split(":", 1)[0].strip() for entry in lines]


def unnamed_tasks(tasks: list[str], reason: str) -> list[str]:
    """The tasks a Form reason doesn't name; `Task 1.1` is not named by `Task 1.10`."""
    return [task for task in tasks if not re.search(re.escape(task) + r"(?![\w.])", reason)]


def task_head(story: Story, task: str) -> tuple[int, int] | None:
    """The plan lines a story's task spans, its `### Task` heading to the line before the next, or None."""
    heads = story.task_heads
    for i, (start, heading) in enumerate(heads):
        found = TASK_ID_RE.match(heading)
        if found and found.group(1) == task:
            return start, (heads[i + 1][0] - 1 if i + 1 < len(heads) else story.end)
    return None


def sketch_gap(story: Story, task: str) -> str | None:
    """The first sketch label a story's task lacks among its prose lines, None when it carries all three."""
    span = task_head(story, task)
    body = [line for n, line in story.prose if span and span[0] <= n <= span[1]]
    for label in SKETCH_LABELS:
        if not any(line.lstrip().startswith(label) for line in body):
            return label
    return None


def sketch_warnings(stories: list[Story], plan: Path) -> list[str]:
    """A warning for each task a brief story's drafter lists as risky whose sketch lacks a label.

    It reads the risk files beside the plan's drafts, so it says nothing of a plan with none; placed on the task's
    heading line, the draft engine gives the warning to the story's fix job. A task the Form reason names is waived.
    """
    brief = [story for story in stories if story.form == "brief"]
    if not brief:
        return []
    root = repo_root(plan)
    try:
        drafts = flowconf.drafts_dir(root, flowconf.optional_profile(root)) / plan.stem
    except FlowError:
        return []
    warnings: list[str] = []
    for story in brief:
        _problem, tasks = risk_tasks(drafts / RISK_DIR / f"S{story.sid}.md")
        for task in unnamed_tasks(tasks, story.form_reason):
            label = sketch_gap(story, task)
            if label:
                span = task_head(story, task)
                warnings.append(
                    f"Story {story.sid}: line {span[0] if span else story.line}: {task} is on its drafter's risk list "
                    f"and has no {label}: give it a Sketch with its Invariants and Failure paths"
                )
    return warnings


def parallel_safe(stories: list[Story], exclusive: Sequence[str]) -> list[tuple[str, str]]:
    """Pairs of stories with disjoint files of which at most one holds an exclusive build."""
    return [
        (a.sid, b.sid)
        for a, b in itertools.combinations(stories, 2)
        if not (a.files & b.files) and not (a.builds(exclusive) and b.builds(exclusive))
    ]


def pair_problems(stories: list[Story], pairs: list[tuple[str, str]], exclusive: Sequence[str]) -> list[str]:
    """What keeps each declared pair's second story from running its developer in a lane beside its first."""
    index = {story.sid: i for i, story in enumerate(stories)}
    problems: list[str] = []
    seen: set[tuple[str, str]] = set()
    for a, b in pairs:
        name = f"the **Parallel:** pair {a}+{b}"
        if (a, b) in seen:
            problems.append(f"{name} is declared twice")
            continue
        seen.add((a, b))
        missing = [sid for sid in (a, b) if sid not in index]
        if missing:
            problems.append(f"{name} names {', '.join('Story ' + sid for sid in missing)}, which the plan doesn't have")
            continue
        first, second = stories[index[a]], stories[index[b]]
        if index[b] != index[a] + 1:
            problems.append(f"{name}: Story {b} must be the story right after Story {a}")
        shared = sorted(first.files & second.files)
        if shared:
            problems.append(f"{name}: both stories' **Files** name {', '.join(shared)}")
        if first.builds(exclusive) and second.builds(exclusive):
            problems.append(f"{name}: both stories' **Verify** run an exclusive build")
    return problems


def head_lines(text: str) -> list[tuple[int, str]]:
    """The plan's lines outside fences above its join marker, or above its first `## Story` heading, as (line number, line)."""
    out: list[tuple[int, str]] = []
    fences = Fences()
    for n, line in enumerate(text.split("\n"), 1):
        if fences.read(n, line) == "text":
            if line.startswith(JOIN_MARKER_START) or STORY_RE.match(line):
                break
            out.append((n, line))
    return out


def block(head: list[tuple[int, str]], heading: str) -> list[tuple[int, str]] | None:
    """The numbered lines under a `##` heading up to the next one; None without the heading."""
    out: list[tuple[int, str]] | None = None
    for n, line in head:
        if line.rstrip() == heading:
            out = []
        elif H2_RE.match(line):
            if out is not None:
                break
        elif out is not None:
            out.append((n, line))
    return out


def items(lines: list[tuple[int, str]]) -> list[tuple[int, str]]:
    """Each `- ` bullet at column 0, its indented continuation lines joined on with a space, as (its first line, text)."""
    out: list[tuple[int, str]] = []
    for n, line in lines:
        if line.startswith("- "):
            out.append((n, line[2:].strip()))
        elif out and line.strip() and line[0] in " \t":
            out[-1] = (out[-1][0], f"{out[-1][1]} {line.strip()}")
    return out


def is_none(lines: list[tuple[int, str]]) -> bool:
    """Whether a block's body is the single line `None.`."""
    return [line.strip() for _, line in lines if line.strip()] == ["None."]


def head_blocks(text: str) -> tuple[bool, dict[str, list[str]]]:
    """Whether the plan has a Global Constraints block with a body other than `None.`, and the text of each Review
    Focus line owned by exactly one story, by its story id, less its `(Story <id>)`."""
    head = head_lines(text)
    constraints = block(head, CONSTRAINTS_HEADING) or []
    present = any(line.strip() for _, line in constraints) and not is_none(constraints)
    focus: dict[str, list[str]] = {}
    for _, item in items(block(head, FOCUS_HEADING) or []):
        owners = OWNED_RE.findall(item)
        if len(owners) == 1:
            focus.setdefault(owners[0], []).append(OWNED_RE.sub("", item).strip())
    return present, focus


def story_json(story: Story, markers: Sequence[str], lane: bool = False, focus: Sequence[str] = ()) -> dict:
    """A story as `--json` gives it, for loom flow run (flow in loom part 3b); a laned story carries `"lane": true`,
    and one that owns Review Focus lines their text as `focus`."""
    out = {
        "id": story.sid, "line": story.line, "end": story.end,
        "developer": story.fields["Developer"].strip("` ").removeprefix("flow:"),
        "tier": story.tier, "form": story.form,
        "landmines": [marker for marker, _ in markers_in(story, markers)],
        "interfaces": story.fields.get("Interfaces", ""), "verify": story.fields.get("Verify", ""),
        "files": sorted(story.files),
    }
    if lane:
        out["lane"] = True
    if focus:
        out["focus"] = list(focus)
    return out


USAGE = "usage: check_plan.py [--json PLAN.md | --skeleton [--json] PLAN.md | PLAN.md [PLAN.md ...]]"


def repo_problem(plan: Path) -> str | None:
    """The FAIL line for a plan outside the repo this session runs in, or for a repo flowconf can't place."""
    try:
        plan_main, cwd_main = flowconf.main_checkout(repo_root(plan)), flowconf.main_checkout(Path.cwd())
    except FlowError as err:
        return f"FAIL [repo] {plan}: {err}"
    if plan_main != cwd_main:
        # Every flowconf command reads the profile of the repo the session runs in, so a plan elsewhere would be checked against another profile.
        return f"FAIL [repo] {plan}: the plan is in {plan_main} but this session is in {cwd_main}; keep the plan in the repo it changes"
    return None


def skeleton_main(arg: str, as_json: bool = False) -> int:
    """`--skeleton PLAN`: plan_skeleton's problems, one FAIL line each, or the OK line; with `--json`, the story list as one JSON line."""
    # Imported here: plan_skeleton imports plan_join, which imports this module.
    from plan_skeleton import lint, skeleton_object

    plan = Path(arg)
    try:
        text = plan.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as err:
        print(f"FAIL [skeleton] {arg}: {getattr(err, 'strerror', None) or err}")
        return 1
    problem = repo_problem(plan)
    if problem:
        print(problem)
        return 1
    problems, stories, contract = lint(text, plan)
    for problem in problems:
        print(f"FAIL [skeleton] {arg}: {problem}")
    if problems:
        return 1
    if as_json:
        print(json.dumps(skeleton_object(text, plan, contract)))
        return 0
    print(f"OK: {arg}: skeleton; {stories} stories; contract {contract} lines")
    return 0


def main(argv: list[str]) -> int:
    if argv and argv[0] == "--skeleton":
        as_json = argv[1:2] == ["--json"]
        rest = argv[2:] if as_json else argv[1:]
        if len(rest) != 1:
            print(USAGE, file=sys.stderr)
            return 2
        return skeleton_main(rest[0], as_json)
    as_json = bool(argv) and argv[0] == "--json"
    if as_json:
        argv = argv[1:]
    if not argv or (as_json and len(argv) != 1):
        print(USAGE, file=sys.stderr)
        return 2
    failed = False
    for arg in argv:
        try:
            text = Path(arg).read_text()
        except (OSError, UnicodeDecodeError) as err:
            print(f"FAIL [plan] {arg}: {getattr(err, 'strerror', None) or err}")
            failed = True
            continue
        problem = repo_problem(Path(arg))
        if problem:
            print(problem)
            failed = True
            continue
        plan_repo = repo_root(Path(arg))
        try:
            profile = load_profile(plan_repo)
        except FlowError as err:
            print(f"FAIL [profile] {arg}: {err}")
            failed = True
            continue
        stories, problems, spec = check(text, Path(arg), profile.markers)
        pairs, pair_errors = declared_pairs(text)
        problems += pair_errors + pair_problems(stories, pairs, profile.exclusive)
        # --json's stdout is the engine's to parse: it prints no warnings.
        warnings = [] if as_json else plan_review_warnings(text) + lint_warnings(stories, Path(arg))
        if problems:
            failed = True
            for problem in problems:
                print(f"FAIL [plan] {arg}: {problem}")
            for warning in warnings:
                print(f"WARN [lint] {arg}: {warning}")
            continue
        if as_json:
            laned = {b for _, b in pairs}
            constraints, focus = head_blocks(text)
            out = {"spec": spec, "stories": [story_json(s, profile.markers, s.sid in laned, focus.get(s.sid, ())) for s in stories]}
            if constraints:
                out["constraints"] = True
            part = plan_part(text)
            if part:
                out["part"] = list(part)
            print(json.dumps(out))
            continue
        print(f"OK: {arg}: {len(stories)} stories; spec {spec}")
        for story in stories:
            developer = story.fields["Developer"].strip("` ").removeprefix("flow:")
            if developer in LAST_RESORT:
                print(f"  WARN Story {story.sid}: names {developer}, the last resort. Opus writes code only after an "
                      "intermediate-dev fails a slice twice: name intermediate-dev and settle in the plan what the story leaves to judgment")
            build = "build" if story.builds(profile.exclusive) else "no build"
            found = ", ".join(marker for marker, _ in markers_in(story, profile.markers))
            landmines = f"  landmines: {found}" if found else ""
            form = f"  form: {story.form}" if story.form != "full" else ""
            row = f"  Story {story.sid:<4} {developer:<17} {len(story.files):>3} files  {build:<8}  {story.tier:<5}{form}{landmines}"
            print(row.rstrip())
        safe = parallel_safe(stories, profile.exclusive)
        listed = ", ".join(f"{a}+{b}" for a, b in safe) if safe else "none"
        print(f"  Parallel-safe pairs (disjoint files, at most one exclusive build): {listed}")
        declared = ", ".join(f"{a}+{b}" for a, b in pairs) if pairs else "none, so every story runs in order"
        print(f"  Declared pairs (the second story's developer runs in a lane): {declared}")
        for warning in warnings:
            print(f"WARN [lint] {arg}: {warning}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
