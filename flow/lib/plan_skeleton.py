#!/usr/bin/env python3
"""Check a plan skeleton before the draft engine drafts it: its head, its names contract and its story list.

`check_plan.py --skeleton --json PLAN` runs the same `lint` and, when it finds no problem, prints `skeleton_object`
as one line of JSON: `spec`, `part` ("N of M", "" without a Part line), `budget_draft` (0 without a Budget line),
`contract_lines`, `parallel` (the `**Parallel:**` pairs as "a+b") and `stories`, one object per entry with its `id`,
`title`, `tier` (deep or light), `form`, `files` (normalised, deduplicated), `after` and `markers` (the profile's
landmine markers the entry's text names).

`check_plan.py --skeleton PLAN` runs `lint`, which reads the plan above its marker line
(plan_join.MARKER) and returns one problem per failure:

- the fences: one opened above the marker, or in the spec, that never closes, or that runs past the marker line;
- the head: a `**Spec:**` line naming a file that exists, the exact heading `## Names contract` above
  `## Stories`, one marker line, and no `## Story` or `###` heading;
- the header blocks (the superpowers v7 design, §4): `## Global Constraints` and `## Review Focus`, each above
  `## Names contract`, neither empty, either body `None.`; Review Focus holds `- ` lines (a line may wrap onto indented
  continuation lines), at most five, each naming exactly one listed story as `(Story <id>)`, the story whose
  test pins it;
- rule 1, every shared name in full, over each backticked span of the contract: no `..`, `...` or `…`
  in a span with parentheses or braces (a range such as `0..5` or `..=` passes); no parameter of a
  `name(args)` span that is a lone identifier starting in lower case, unless it is a primitive type
  or a receiver; no `struct`, `class`, `interface` or `enum` declared without `{`, a tuple form,
  `(opaque)` on its line or a bullet nested under it. Attributes (`#[`, `@`), spans holding a
  `<placeholder>`, and calls (a literal argument, or `Some`, `Ok`, `Err`) are not signatures;
- rule 2, an owner: a contract line holding a signature or a declaration names a listed story as
  `Story <id>` on itself, on a bullet it is nested under, or on the unindented line that introduces
  its list; a blank line ends the walk up;
- rule 3: `(Story <id> proposes)` names a listed story, and waives rule 1 on its line;
- the entries: each gives its Developer (a developer the run knows), a Files line with a backticked
  path, Interfaces, a Verify line with a backticked command, a Review line (when present) of deep or
  light, a Form line (when present) of full, mechanical or brief, and a Reading line, each once; and every bold Story bullet of the list is in the grammar the
  join reads (`- **Story <id>**` at column 0);
- the waves: a `**Drafts after:**` line names at least one listed story, never its own, and no chain of
  them comes back to where it started;
- the part: a `**Part:** N of M` line agreeing with the spec's `## Delivery` list (`N. **Part N: <title>.**`,
  numbered 1 to M), needed when the spec has one;
- the Budget line: at most one `**Budget:** draft $<X>; run $<Y> (estimate YYYY-MM-DD)` in the head, the
  owner's approved estimate (the plan treatment spec §5);
- the Parallel line: at most one `**Parallel:**` line in the head, each entry two story ids joined by `+`;
- the story budget: more stories than the profile's `[size] plan` (15 when unset) need a `**Size:**` line with a
  reason.

The rules are heuristics over backticked spans: a contract written as an expression rather than a
signature can draw a false flag, and the cure is to type it.
"""

from __future__ import annotations

import posixpath
import re
from pathlib import Path

from check_plan import (
    BUDGET_LABEL_RE, BUDGET_VALUE_RE, CODE_RE, CONSTRAINTS_HEADING, DEVELOPERS, FIELDS, FOCUS_HEADING, FOCUS_MAX, FORM_VALUE_RE, H2_RE,
    NEVER_CLOSES, OWNED_RE, PART_RE, PART_VALUE_RE, REVIEW_VALUE_RE, SPEC_RE, STORY_RE, TASK_RE,
    block, budget_line, declared_pairs, is_none, items, plan_part, repo_root, unclosed,
)
from flowconf import DEFAULT_PLAN_SIZE, FlowError, optional_profile
from plan_join import ENTRY_RE, MARKER, STORIES_HEADING, Entry, JoinError, entries, marker_hidden, unfenced

CONTRACT_HEADING = "## Names contract"
PRIMITIVES = frozenset(
    "bool char str String u8 u16 u32 u64 u128 usize i8 i16 i32 i64 i128 isize f32 f64 "
    "int int8 int16 int32 int64 uint uint8 uint16 uint32 uint64 float float32 float64 byte rune "
    "string number boolean bigint any unknown void never null undefined object bytes error".split()
)
RECEIVER_RE = re.compile(r"^(?:&\s*(?:'\w+\s+)?)?self$|^this$")
SIGNATURE_RE = re.compile(r"([A-Za-z_][\w:.<>']*)\s*(<[^()]*>)?\(([^()]*(?:\([^()]*\)[^()]*)*)\)")
DECLARATION_RE = re.compile(r"\b(struct|class|interface|enum)\s+([A-Z]\w*)")
ELISION_RE = re.compile(r"\.\.\.?|…")
RANGE_RE = re.compile(r"\d\.\.\d|\.\.=")
PLACEHOLDER_RE = re.compile(r"<[a-z][a-z ]*>")
VISIBILITY_RE = re.compile(r"\bpub\((?:crate|super|self|in [^)]*)\)")
LITERAL_RE = re.compile(r"'[^']*'|\"[^\"]*\"|-?\d+(?:\.\d+)?")
BARE_RE = re.compile(r"[a-z_][A-Za-z0-9_]*")
CALLS = frozenset({"Some", "Ok", "Err"})
OWNER_RE = re.compile(r"\bStor(?:y|ies)\s+([0-9A-Za-z][\w-]*)")
PROPOSES_RE = re.compile(r"\(Story\s+([0-9A-Za-z][\w-]*)\s+proposes\)")
BULLET_RE = re.compile(r"^\s*[-*]\s")
LOOSE_ENTRY_RE = re.compile(r"^\s*(?:[-*]|\d+\.)\s+\*\*Story\b")
SHORT = 80
SIZE_RE = re.compile(r"^\*\*Size:\*\*\s*(.*)$")
DELIVERY_HEADING = "## Delivery"
DELIVERY_ITEM_RE = re.compile(r"^(\d+)\.\s+\*\*Part\s+(\d+):")


def indent(line: str) -> int:
    return len(line) - len(line.lstrip())


def short(span: str) -> str:
    """A span cut to SHORT characters for a problem line."""
    return span if len(span) <= SHORT else span[: SHORT - 1] + "…"


def split_args(text: str) -> list[str]:
    """A parameter list split at its top-level commas; the `>` of `->` and `=>` is no bracket."""
    parts: list[str] = []
    depth = 0
    current = ""
    for i, ch in enumerate(text):
        if ch in "<([{":
            depth += 1
        elif ch in ")]}" or (ch == ">" and text[i - 1 : i] not in ("-", "=")):
            depth -= 1
        if ch == "," and depth == 0:
            parts.append(current)
            current = ""
        else:
            current += ch
    parts.append(current)
    return [part.strip() for part in parts if part.strip()]


def span_problems(span: str, fields_here: bool) -> list[str]:
    """What rule 1 finds in one backticked span; `fields_here` when its line says (opaque) or has bullets nested under it."""
    if span.startswith(("#[", "@")) or PLACEHOLDER_RE.search(span):
        return []
    span = VISIBILITY_RE.sub("pub", span)
    if ELISION_RE.search(span) and re.search(r"[({]", span) and not RANGE_RE.search(span):
        return [f"`{short(span)}` elides with .., ... or …: write every parameter and field"]
    problems: list[str] = []
    for signature in SIGNATURE_RE.finditer(span):
        args = split_args(signature.group(3))
        if signature.group(1).split("::")[-1] in CALLS or any(LITERAL_RE.fullmatch(arg) for arg in args):
            continue
        for arg in args:
            if ":" in arg or " " in arg.strip("&* ") or RECEIVER_RE.match(arg):
                continue
            bare = arg.lstrip("&*").strip()
            if BARE_RE.fullmatch(bare) and bare not in PRIMITIVES:
                problems.append(f"`{short(span)}` gives its parameter `{arg}` no type")
    for declared in DECLARATION_RE.finditer(span):
        kind, name = declared.groups()
        if "{" in span or fields_here or re.search(re.escape(name) + r"\s*(?:<[^>]*>)?\(", span):
            continue
        problems.append(
            f"`{short(span)}` declares {kind} {name} without its fields: "
            "list them inline or in bullets nested under it, or say (opaque)"
        )
    return problems


def defines(line: str) -> bool:
    """Whether a contract line holds a signature or a declaration outside an attribute."""
    return any(
        SIGNATURE_RE.search(span) or DECLARATION_RE.search(span)
        for span in CODE_RE.findall(line)
        if not span.startswith(("#[", "@"))
    )


def nested_below(contract: list[tuple[int, str]], i: int) -> bool:
    """Whether the next non-blank contract line is a bullet indented deeper than line i."""
    depth = indent(contract[i][1])
    for _, below in contract[i + 1 :]:
        if below.strip():
            return bool(BULLET_RE.match(below)) and indent(below) > depth
    return False


def owner_lines(contract: list[tuple[int, str]], i: int) -> list[str]:
    """Contract line i, the bullets it is nested under, and the unindented line that introduces its list."""
    line = contract[i][1]
    found = [line]
    if not BULLET_RE.match(line):
        return found
    depth = indent(line)
    for _, above in reversed(contract[:i]):
        if not above.strip():
            break
        if BULLET_RE.match(above):
            if indent(above) < depth:
                found.append(above)
                depth = indent(above)
        elif indent(above) == 0:
            found.append(above)
            break
        # An indented line that is no bullet continues one: skip it.
    return found


def block_problems(head: list[tuple[int, str]]) -> list[str]:
    """Each of the two header blocks present, above the names contract."""
    problems: list[str] = []
    places = {line.rstrip(): n for n, line in reversed(head) if line.rstrip() in (CONSTRAINTS_HEADING, FOCUS_HEADING, CONTRACT_HEADING)}
    for heading, what in ((CONSTRAINTS_HEADING, "the spec's project-wide rules"), (FOCUS_HEADING, "the inputs the spec implies")):
        if heading not in places:
            problems.append(f"no {heading} heading: {what} sit under it, above {CONTRACT_HEADING} (None. when it has none)")
            continue
        if CONTRACT_HEADING in places and places[heading] > places[CONTRACT_HEADING]:
            problems.append(f"the {heading} section must sit above {CONTRACT_HEADING}")
        if not any(line.strip() for _, line in block(head, heading) or []):
            problems.append(f"the {heading} section is empty: write its lines, or None.")
    return problems


def focus_problems(head: list[tuple[int, str]], ids: set[str]) -> list[str]:
    """The Review Focus block's lines: `- ` bullets (or `None.`), at most FOCUS_MAX, each owned by one listed story."""
    lines = block(head, FOCUS_HEADING)
    if lines is None or is_none(lines):
        return []
    problems: list[str] = []
    bulleted = False  # an indented line continues a bullet only once one has started
    for n, line in lines:
        bulleted = bulleted or line.startswith("- ")
        if line.strip() and not line.startswith("- ") and not (bulleted and line[0] in " \t"):
            problems.append(f"line {n}: {FOCUS_HEADING} holds - lines, or None.")
    bullets = items(lines)
    if len(bullets) > FOCUS_MAX:
        problems.append(f"{FOCUS_HEADING} has {len(bullets)} lines, at most {FOCUS_MAX}")
    for n, text in bullets:
        owners = OWNED_RE.findall(text)
        if len(owners) > 1:
            problems.append(f"line {n}: a Review Focus line names {len(owners)} stories; one story owns and pins it")
        elif not owners or owners[0] not in ids:
            problems.append(f"line {n}: a Review Focus line names no listed story: end it with (Story <id>)")
    return problems


def entry_problems(entry: Entry) -> list[str]:
    """What keeps an entry from giving the join its story's opening lines and the drafter its reading."""
    where = f"Story {entry.sid} entry (line {entry.line})"
    problems = [f"{where}: no **{name}:** line" for name in entry.missing()]
    developer = entry.fields.get("Developer", "").strip("` ").removeprefix("flow:")
    if developer and developer not in DEVELOPERS:
        problems.append(f"{where}: Developer '{developer}' is not one of {', '.join(DEVELOPERS)}")
    if entry.fields.get("Files") and not CODE_RE.search(entry.fields["Files"]):
        problems.append(f"{where}: **Files:** names no `backticked` path")
    if entry.fields.get("Verify") and not CODE_RE.search(entry.fields["Verify"]):
        problems.append(f"{where}: **Verify:** names no `backticked` command")
    if "Review" in entry.fields and not REVIEW_VALUE_RE.match(entry.fields["Review"]):
        problems.append(f"{where}: **Review:** must be deep or light, optionally with a reason in parentheses")
    if "Form" in entry.fields and not FORM_VALUE_RE.match(entry.fields["Form"]):
        problems.append(f"{where}: **Form:** must be full, mechanical or brief, optionally with a reason in parentheses")
    problems += [f"{where}: gives **{name}:** twice" for name in entry.repeated]
    if not entry.reading:
        problems.append(f"{where}: no **Reading:** line: the drafter reads what it names")
    return problems


def wave_problems(listed: list[Entry]) -> list[str]:
    """What keeps the entries' **Drafts after:** lines from ordering the drafting into waves."""
    ids = {entry.sid for entry in listed}
    problems: list[str] = []
    after: dict[str, list[str]] = {}
    for entry in listed:
        if entry.after is None:
            continue
        where = f"Story {entry.sid} entry (line {entry.line})"
        if not entry.after:
            problems.append(f"{where}: **Drafts after:** names no story")
        for sid in entry.after:
            if sid == entry.sid:
                problems.append(f"{where}: **Drafts after:** names its own story")
            elif sid not in ids:
                problems.append(f"{where}: **Drafts after:** names Story {sid}, which the list doesn't have")
        after[entry.sid] = [sid for sid in entry.after if sid in ids and sid != entry.sid]
    # A cycle would leave every story on it waiting for another: walk each story's chain.
    reported: set[frozenset[str]] = set()

    def walk(sid: str, path: list[str]) -> None:
        for nxt in after.get(sid, []):
            if nxt in path:
                cycle = path[path.index(nxt):]
                key = frozenset(cycle)
                if key not in reported:
                    reported.add(key)
                    chain = " -> ".join(f"Story {s}" for s in [*cycle, nxt])
                    problems.append(f"the **Drafts after:** lines wait in a circle ({chain}): no story on it can start")
            else:
                walk(nxt, [*path, nxt])

    for entry in listed:
        walk(entry.sid, [entry.sid])
    return problems


def contract_problems(contract: list[tuple[int, str]], ids: set[str]) -> list[str]:
    """Rules 1 to 3 over the names contract's lines."""
    problems: list[str] = []
    for i, (n, line) in enumerate(contract):
        proposes = PROPOSES_RE.findall(line)
        for sid in proposes:
            if sid not in ids:
                problems.append(f"line {n}: (Story {sid} proposes) names no story in the list")
        if not proposes:
            fields_here = "(opaque)" in line or nested_below(contract, i)
            for span in CODE_RE.findall(line):
                problems += [f"line {n}: {problem}" for problem in span_problems(span, fields_here)]
        if defines(line) and not any(sid in ids for part in owner_lines(contract, i) for sid in OWNER_RE.findall(part)):
            problems.append(
                f"line {n}: names no owner: put `Story <id>` on the line, on a bullet it is nested under, "
                "or on the line that introduces its list"
            )
    return problems


def delivery_parts(spec_text: str) -> list[tuple[int, int]] | None:
    """Each part of the spec's `## Delivery` list as (item number, part number), up to the section's first `###`;
    None when the spec has no such section."""
    found: list[tuple[int, int]] | None = None
    for _, line in unfenced(spec_text):
        if line.rstrip() == DELIVERY_HEADING:
            found = []
        elif found is not None and (H2_RE.match(line) or line.startswith("### ")):
            break
        elif found is not None:
            item = DELIVERY_ITEM_RE.match(line)
            if item:
                found.append((int(item.group(1)), int(item.group(2))))
    return found


def part_problems(head: list[tuple[int, str]], spec_text: str) -> list[str]:
    """What keeps the skeleton's `**Part:**` line and its spec's `## Delivery` list from agreeing."""
    parts = delivery_parts(spec_text)
    if parts is not None and (not parts or any(item != i or part != i for i, (item, part) in enumerate(parts, 1))):
        return ["the spec's ## Delivery list must number its parts 1 to M in order, each as `N. **Part N: <title>.**`"]
    raw = next((m.group(1).strip() for _, line in head if (m := PART_RE.match(line))), None)
    if raw is None:
        if parts:
            return [f"the spec delivers {len(parts)} parts: name this plan's part in a **Part:** line, as `**Part:** 1 of {len(parts)}`"]
        return []
    value = PART_VALUE_RE.match(raw)
    if not value:
        return [f"the **Part:** line must read `N of M`, not {raw!r}"]
    n, m = int(value.group(1)), int(value.group(2))
    if parts is None:
        return ["the **Part:** line names a part, but the spec has no ## Delivery section listing its parts"]
    if m != len(parts) or not 1 <= n <= m:
        return [f"**Part:** {n} of {m} doesn't match the spec's ## Delivery list of {len(parts)} parts"]
    return []


def size_problems(head: list[tuple[int, str]], stories: int, budget: int) -> list[str]:
    """The story budget: more stories than `budget` need a `**Size:**` line with a reason."""
    if stories <= budget:
        return []
    reason = next((m.group(1).strip() for _, line in head if (m := SIZE_RE.match(line))), None)
    if reason:
        return []
    problem = (
        f"{stories} stories, over the plan budget of {budget} ([size] plan in the profile): split the spec into an "
        "epic in its ## Delivery section, or say why it stays one plan in a **Size:** line"
    )
    return [problem + ("; the **Size:** line gives no reason" if reason == "" else "")]


def split_head(text: str) -> tuple[list[int], list[tuple[int, str]], str]:
    """The line numbers of the marker lines, the unfenced lines above the first as (line number, line), and
    the text above it (the whole text without a marker)."""
    numbered = [(index + 1, line) for index, line in unfenced(text)]
    marks = [n for n, line in numbered if line.rstrip() == MARKER]
    end = marks[0] if marks else len(text.split("\n")) + 1
    head = [(n, line) for n, line in numbered if n < end]
    return marks, head, "\n".join(text.split("\n")[: end - 1])


def lint(text: str, plan: Path) -> tuple[list[str], int, int]:
    """Every problem of the skeleton above its marker, its story count, and its contract's non-blank line count."""
    problems: list[str] = []
    marks, head, head_text = split_head(text)
    if not marks:
        problems.append(marker_hidden(text) or f"no marker line: the skeleton ends with {MARKER}")
    elif len(marks) > 1:
        problems.append(f"{len(marks)} marker lines, expected one")

    spec_text: str | None = None
    spec = next((CODE_RE.findall(m.group(1)) for _, line in head if (m := SPEC_RE.match(line))), None)
    if spec is None:
        problems.append("no **Spec:** line: the drafters and the run find the spec through it")
    elif not spec:
        problems.append("the **Spec:** line names no `backticked` path")
    elif not (repo_root(plan) / spec[0]).is_file():
        problems.append(f"the spec {spec[0]} does not exist")
    else:
        try:
            spec_text = (repo_root(plan) / spec[0]).read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError) as err:
            problems.append(f"the spec {spec[0]} cannot be read: {getattr(err, 'strerror', None) or err}")
    if spec_text is not None:
        at = unclosed(spec_text)
        if at is not None:
            problems.append(f"the spec {spec[0]} line {at}: {NEVER_CLOSES}")
        problems += part_problems(head, spec_text)
    budgets = [(n, line) for n, line in head if BUDGET_LABEL_RE.match(line)]
    if len(budgets) > 1:
        problems.append(f"{len(budgets)} **Budget:** lines, expected at most one")
    for n, line in budgets:
        if not BUDGET_VALUE_RE.match(line.split(":**", 1)[1].strip()):
            problems.append(f"line {n}: the **Budget:** line must read draft $<X>; run $<Y> (estimate YYYY-MM-DD)")
    problems += declared_pairs(head_text)[1]
    for n, line in head:
        if STORY_RE.match(line):
            problems.append(f"line {n}: a ## Story heading: the join writes the stories below the marker")
        elif TASK_RE.match(line):
            problems.append(f"line {n}: a ### heading: the skeleton's sections are ## headings or plain text")

    contract = block(head, CONTRACT_HEADING)
    if contract is None:
        problems.append(f"no {CONTRACT_HEADING} heading: the names contract sits under it, above {STORIES_HEADING}")
        contract = []
    headings = {line.rstrip(): n for n, line in reversed(head) if line.rstrip() in (CONTRACT_HEADING, STORIES_HEADING)}
    if len(headings) == 2 and headings[STORIES_HEADING] < headings[CONTRACT_HEADING]:
        problems.append(f"the names contract must sit above {STORIES_HEADING}")
    problems += block_problems(head)

    try:
        listed = entries(head_text)
    except JoinError as err:
        problems.append(str(err))
        listed = []
    for entry in listed:
        problems += entry_problems(entry)
    problems += wave_problems(listed)
    for n, line in block(head, STORIES_HEADING) or []:
        if LOOSE_ENTRY_RE.match(line) and not ENTRY_RE.match(line):
            problems.append(f"line {n}: the join reads an entry only as `- **Story <id>**` at column 0: {line.strip()}")
    if listed:
        problems += contract_problems(contract, {entry.sid for entry in listed})
        problems += focus_problems(head, {entry.sid for entry in listed})
    try:
        profile = optional_profile(repo_root(plan))
        budget = profile.plan_size if profile else DEFAULT_PLAN_SIZE
    except FlowError as err:
        problems.append(f"the profile can't be read: {err}")
        budget = DEFAULT_PLAN_SIZE
    if listed:
        problems += size_problems(head, len(listed), budget)
    return problems, len(listed), sum(1 for _, line in contract if line.strip())


def entry_title(line: str) -> str:
    """An entry line's text after its `- **Story <id>**`, less the leading spaces, dashes or colon and one trailing period."""
    rest = re.sub(r"^[\s\-\u2013\u2014:]+", "", line.split("**", 2)[2]).rstrip()
    return rest.removesuffix(".")


def skeleton_object(text: str, plan: Path, contract_lines: int) -> dict:
    """The story list the draft engine reads, from a skeleton `lint` found no problem with (see the module docstring)."""
    _, head, head_text = split_head(text)
    lines = head_text.split("\n")
    listed = entries(head_text)
    spec = next((CODE_RE.findall(m.group(1)) for _, line in head if (m := SPEC_RE.match(line))), None)
    part = plan_part(head_text)
    budget = budget_line(head_text)
    profile = optional_profile(repo_root(plan))
    markers = profile.markers if profile else ()
    stories = []
    for i, e in enumerate(listed):
        entry_text = "\n".join(lines[e.line - 1 : listed[i + 1].line - 1 if i + 1 < len(listed) else len(lines)])
        review = REVIEW_VALUE_RE.match(e.fields.get("Review", ""))
        form = FORM_VALUE_RE.match(e.fields.get("Form", ""))
        files = list(dict.fromkeys(posixpath.normpath(p) for p in CODE_RE.findall(e.fields.get("Files", ""))))
        stories.append({
            "id": e.sid,
            "title": entry_title(lines[e.line - 1]),
            "tier": review.group(1) if review else "deep",
            "form": form.group(1) if form else "full",
            "files": files,
            "after": e.after or [],
            "markers": [m for m in markers if m in entry_text],
        })
    return {
        "spec": spec[0] if spec else "",
        "part": f"{part[0]} of {part[1]}" if part else "",
        "budget_draft": budget[0] if budget else 0,
        "contract_lines": contract_lines,
        "parallel": [f"{a}+{b}" for a, b in declared_pairs(head_text)[0]],
        "stories": stories,
    }
