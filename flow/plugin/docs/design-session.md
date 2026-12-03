# The design session

The design session's side of the supervised option: offering it, the plan
skeleton it writes and its story forms, the design of a later part of an epic,
the agents a brainstorm may reach for, and the builder check. Loom's copy of
`superpowers:writing-plans` sends a design session here when the owner picks
Supervised in a repo with a flow profile; `flow:skeleton-reviewer`, the draft
engine and `loom flow check-plan --skeleton` check skeletons in the formats it
fixes. The drafting, the run and the roster
are in [the dispatch guide](dispatch.md).

## Offering the execution choice

`superpowers:writing-plans` (v6.4.1 and later) ends by offering two
approaches, unnumbered, with a recommendation: **Subagent-driven** (a
fresh subagent per task, reviewed before the next, then a whole-branch review)
and **Native** (the session implements every task itself, then one
whole-branch review). In a repo with a flow profile whose CLAUDE.md defines no
supervised option of its own, it asks for the approach before it writes
anything, since Supervised writes a skeleton rather than a plan, and offers a
third beside them (loom's copy of writing-plans says so). It recommends by
brainstorming's size: Native for a small change, Supervised for a project,
with the reason in one sentence. Supervised for a small change first writes
the full design, with its builder check ([the builder
check](#the-builder-check)): `flow:manager` answers a run's questions from the
spec alone, so a short design doc turns most of them into owner cards.

**Supervised.** A skeleton now; then `loom flow submit <plan>`, and the
owner approves the skeleton at the first gate and starts the run at the second.
`flow:drafter`s write the stories from the skeleton ([the skeleton](#the-skeleton)),
then loom's run engine runs the plan story by story
([the run engine](dispatch.md#the-run-engine)). It dispatches a developer per
story, reviews each story and the whole, and asks you what the spec doesn't
settle.

**The design stage and the run each start from a fresh session.** Every
manager turn re-reads the whole conversation. The drafting manager's turns are
its agents' reports, and the run session has only the few it takes to start
the run, so a design conversation carried into either is paid for again on
each of them. A quiet spell longer than the cache lifetime (one hour on a
subscription, five minutes on usage credits) makes the next turn write that
whole context again. The design session therefore ends at a committed spec and
skeleton, and ends its turn at `loom flow submit`; the daemon pauses it when
the owner approves, so neither engine pays for the design conversation again.
When the option is chosen, the design session:

1. Moves every decision the conversation made into the spec, since after the
   handover the spec is the only record of the design. That includes the limits
   a run would otherwise stop to ask about: for every outside service the
   feature calls, a rate budget, a timeout and what happens when it fails;
   and for every number an agent or a user supplies, a bound. A limit the
   spec never set holds a story up while the manager asks the owner.
2. Writes the plan skeleton ([the skeleton](#the-skeleton)): the header, the
   file structure, the names contract and the story list, and none of the
   stories' code. A plan is drafted from its spec, never generated from a
   prototype of the code. It runs `loom flow check-plan --skeleton <plan>`
   until it passes: the names contract's rules and the story list
   ([the skeleton](#the-skeleton)). When the spec splits into an epic, it
   writes only the next part's skeleton ([epics](#epics)).
3. Proposes how the plan is written and what it will cost. It writes each
   entry's **Form** line with a one-line reason ([story forms](#story-forms)),
   runs `loom flow estimate <plan>`, and shows the owner the forms, their
   reasons and the estimate: a row a story with what a full story would cost
   as mechanical or brief, the draft and run totals, the design session's
   spend so far, and each figure's basis (the records, or a prior from loom's
   `flow/lib/estimates.toml`). It changes the forms the owner changes and runs
   the estimate again until the owner approves, then writes the `**Budget:**`
   line the estimate prints into the skeleton's head, beside the `**Spec:**`
   line, and runs the skeleton check again. A plan that moved code between
   crates once cost $171 before anything ran, a figure no one saw coming (the
   owner, 2026-11-16).
4. Commits the spec and the skeleton by pathspec, runs `loom flow submit <plan>`
   and ends its turn. It doesn't draft, check or review, and asks the owner to
   type nothing: the owner approves on the board, or sends the skeleton back
   with a note, which arrives as a message in this session. It never runs
   `loom flow approve`, `send-back`, `start` or `cancel`: those are the
   owner's gates, and they refuse inside a session.

## The skeleton

The design session writes the skeleton beside the spec: what takes judgment,
and none of the stories' code. The draft engine's question round reviews its
design before anything is drafted ([drafting the stories](dispatch.md#drafting-the-stories)).
It holds, in order:

- the header: writing-plans' title, Goal, Architecture and Tech Stack, the
  `**Spec:**` line, and, when stories may overlap under the run engine, a
  `**Parallel:**` line ([parallel pairs](dispatch.md#parallel-pairs)); for a part of an
  epic, a `**Part:** N of M` line ([epics](#epics)); for a plan over the
  story budget, a `**Size:**` line with its reason; and the owner's
  approved `**Budget:** draft $<X>; run $<Y> (estimate YYYY-MM-DD)` line,
  which the draft engine's Design stage line and the run's record measure each
  stage against;
- the file structure;
- `## Global Constraints`: the spec's project-wide rules (version floors,
  dependency limits, naming and copy rules, platform requirements), values
  copied verbatim, or `None.`. Every story's drafter and developer and every
  review read it;
- `## Review Focus`: at most five inputs or conditions the spec implies but
  no test would otherwise exercise, each
  `- <input> → <what a reasonable user expects> (Story <id>)`, owned by the
  story that pins it with a test, or `None.` (writing-plans v6+ carries both
  blocks; upstream added this one after every implementer in its evals
  shipped the same crash on an input the spec implied). The owning story's
  drafter writes the test, its review checks it, and the final review checks
  every line. The run reads a line only through its `(Story <id>)` owner, so
  a hand-written plan's line without one reaches no brief;
- the names contract: every name, type and signature one story defines for
  another, such as functions and their signatures, types and their fields,
  file paths, CLI flags, configuration keys and the messages tests match.
  The design session writes it, and after that only the draft engine's manager
  edits it. It sits under the exact heading `## Names contract`, above
  `## Stories`;
- the story list, under the exact heading `## Stories`;
- the marker line, which ends it:
  `<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->`

The contract's rules are what lets every drafter write against it at once:

1. **Every shared name is written in full.** A function or method gives
   every parameter's name and type and its return type. A type lists its
   fields with their types, inline (`{ a: T, b: U }`, or a tuple's
   `(T, U)`) or in bullets nested under it, or says `(opaque)` when no other
   story reads its fields. No `..`, `...` or `…` stands for parameters or
   fields.
2. **Every line that defines a name names its owning story:** `Story <id>`
   on the line, on a bullet it is nested under, or on the unindented line
   that introduces its list (`**crate-a** (Story 1)`).
3. **A line may hand its exact form on:** `(Story N proposes)` waives rule 1
   on that line, and the question round asks Story N's drafter for the form.

`loom flow check-plan --skeleton <plan>` checks them, with the head (the
`**Spec:**` line, the headings, the marker) and each entry's lines, and prints
one FAIL line a problem. Its rules are heuristics over backticked spans: a
contract written as an expression draws a false flag, and the cure is to type
it. It also fails a skeleton listing more stories than the profile's
`[size] plan` (15 when unset) unless a `**Size:**` line says why it stays one
plan, and a `**Part:**` line that disagrees with the spec's `## Delivery`
list, or is missing when the spec has one, and a **Drafts after:** line that
names no listed story, its own story, or a circle of stories. It fails a
skeleton without either header block, or with one below `## Names contract`,
and a Review Focus that holds more than five lines, prose, or a line that
names no listed story or more than one. Story count predicts a plan's size
well (r = 0.82 over 51 past plans), and plans over 15 stories mostly ran at
$9 to $10 a story against $3 to $4 for the three parts of a split spec.

Each list entry gives the story's id, a paragraph and its six opening lines
(**Developer**, **Files**, **Interfaces**, **Verify**, **Review**, **Form**), which the
join writes into the story (a draft holds none of them), then a **Reading**
line, which only the drafter reads: the spec sections the story needs, by § number or heading,
never by line number (the spec's lines move while the draft engine writes answers
into it), and the file and recon line ranges it needs. The drafter reads the
skeleton above `## Stories`, its entry and what that line names, and reads
further only for what those lack. Each opening line, in the story list and in
every story, is one physical line, because `loom flow check-plan` reads only a
field's first line. The join parses the list by its grammar, so an entry is a
`-` bullet at column 0 whose bold label is `**Story <id>**`, followed by a
space or the end of the line, never by a colon, inside the bold or after it;
its paragraph and six lines are indented below it:

    ## Stories

    - **Story 1** — <title>.

      <the paragraph: what the story does and why>

      - **Developer:** intermediate-dev
      - **Files:** `lib/a.py`, `lib/a_test.py`
      - **Interfaces:** what it exposes to later stories and uses from earlier ones, or none
      - **Verify:** `the command`
      - **Review:** deep
      - **Form:** brief
      - **Reading:** spec §4, §6.2; `lib/b.py:10-80`

An entry may add a **Drafts after:** line, which, like **Reading**, only the
drafter reads: `- **Drafts after:** Story 3, Story 6`. Give it to a story
whose code documents, tests or renders what other stories add (a docs story,
an end-to-end story, a UI story over another story's service): its drafter
drafts once those stories' drafts exist, and writes against their code
rather than their contract lines. Drafted beside its subjects, such a story
guessed at their behaviour: in the runs of 2026-11-10 to 2026-11-12, docs
tables missed the tests later stories added, and a test expected a box
another story always renders.

The skeleton names the code a story reuses, on its **Reading** line, never
code to mirror or copy: entries that said "mirroring `X`" or "copied where its
shape fits" got copies, and the run's reviews asked for them to be shared.

`- **Story 1:** title`, `- **Story 1**: title`, `1. **Story 1**`, an indented
bullet and a heading other than `## Stories` (`### Stories`, `## Story list`)
are not read, and the join fails with "the plan has no ## Stories section" or
"the ## Stories section lists no stories", or, when other entries parse,
"S<id>.md is not in the plan's story list". The skeleton holds no `## Story`
heading, and no `###` heading either: `loom flow check-plan` fails on a `###`
heading above the first story, so the skeleton's sections are `##` or plain
text.

## Story forms

An entry's **Form** line says how its story is written, and the design
session chooses it, with the owner. Brief is the default for new behaviour
(the brief-default spec, 2026-11-30): plan code landed as written (23 of 26
blocks in one story), so the drafters were writing the code twice, blind,
and drafting cost 1.4 to 2.5 times the run; and a brief story's drafting
and run cost $7.14 against a full one's $10.71 for one more finding in nine
stories. Full is for code whose exact bytes are the spec and code that must
hold a landmine marker. A plan that moved code between crates paid $61 for
drafters to copy 7,766 lines of it, and $45 more to review and fix the
copies (the owner, 2026-11-16): moves are mechanical.

| | brief | mechanical | full |
|---|---|---|---|
| For | new behaviour, risky logic included: store writes and ids, transactions, concurrency, outside calls, bounds, auth | where code lives or what it is called, not what it does: moves, renames, visibility, import rewiring, dead code | code whose exact bytes are the spec (a wire layout, a file format); code that must hold a landmine marker |
| Plan text | per task: Files and Reading, the behaviour naming its contract items, each test by name with what it asserts and its `Fails without:` line, and for a risk-listed task a `**Sketch:**` (its steps) with `**Invariants:**` and `**Failure paths:**`, each pinned by a test; no fenced block, doc changes as one-line pointers | per task, the items it moves or renames (now, new path, new visibility), the grep that lists their uses, the rewrites, the gate; fenced code only for glue | the complete code and tests |
| Developer | `flow:intermediate-dev` | as the code needs | as the code needs |
| Plan review | when its risk file lists tasks (their sketches), or is missing | never | when `loom flow plan-review --select` marks it |
| First run review | `flow:code-quality-reviewer`, told the plan holds none of the code and to check the story's exposed items against their Behaviour sentences | `flow:code-quality-reviewer`, told to read the diff with git's moved-code detection and review only what isn't a move | `flow:code-quality-reviewer` |

`loom flow check-plan` fails a mechanical or brief story whose code holds a
landmine marker its Form reason doesn't name; warns on each mechanical task
whose fenced code passes `[mechanical] code_cap` in loom's
`flow/lib/estimates.toml`, on each fenced block of a brief story, on a brief
story longer than `[brief] line_cap`, and on a risk-listed brief task without
its sketch's three labels (the draft engine gives each warning to the
story's fix job). `loom flow plan-review --select` fails a mechanical story
whose drafter's risk file lists a task its Form reason doesn't name, and a
brief story whose listed task still lacks its sketch: the owner decides, make
the story full (or, for brief, have it sketched), or name the task in the
reason.

## Epics

A spec too big for one plan is an epic: a `## Delivery` section names its
parts, each a plan merged to main before the next part is designed, so each
later part is designed and drafted against the code as it landed.

    ## Delivery

    An epic of 3 parts, each a plan merged to main before the next part is designed.

    1. **Part 1: kernel and ops.** Stages 0 and 1: …
    2. **Part 2: markets, trading and ledger.** Stages 2 to 4: …

Each item is `N. **Part N: <title>.** <scope>`, numbered 1 to M in merge
order. The first design session writes the spec with this section and only
part 1's skeleton, with `**Part:** 1 of M` beside its `**Spec:**` line. When a
run ends on part N of M with N below M, the owner merges it and starts part
N+1's design session, on a branch cut from main, which:

1. reads the spec, its Delivery section and the settlements so far;
2. runs a fresh recon at the new main, scoped to part N+1 and to what earlier
   parts landed: the names, files and seams it builds on, and what came out
   other than the spec said;
3. appends `### Part N+1 settlements (YYYY-MM-DD)` under `## Delivery`: the
   recon's findings and the decisions made with the owner, which hold where
   they disagree with earlier sections, and any re-cut of the parts not yet
   started (a merged part stays as it landed);
4. writes the skeleton with `**Part:** N+1 of M`, runs
   `loom flow check-plan --skeleton <plan>` until it passes, and commits the
   spec and the skeleton by pathspec.

A run's record copies the Part line, `loom flow costs design` prices a later
part's design session without earlier parts' sessions, and
`loom flow costs epic <spec>` gives each part's design, drafting and run
cost.

## Dispatching during a brainstorm

Agents get pulled into design conversations without any skill asking for it:
the controller reaches for one mid-discussion. Three things make that
different from every other dispatch in [the dispatch guide](dispatch.md).

**There is no gate upstream of a spec.** `flow:spec-reviewer` checks a diff against
its task, `flow:code-quality-reviewer` checks craftsmanship, the verifier checks
the build — all of them verify work *against the spec*, so none can report
that the spec was wrong. Cheap tiers are safe downstream because something
checks them; at design time nothing does, and an error propagates into the
plan and every task cut from it. That asymmetry is why `flow:recon` runs on Sonnet
at **medium** rather than low.

Safe to reach for mid-design:

- `flow:recon` — the workhorse. When a discussion turns on "does this API actually
  behave that way?", dispatch one rather than raising the session's effort.
- `flow:glance` — for lookups. A premise the design rests on goes to `flow:recon`
  instead: `flow:glance` runs on Haiku, and nothing downstream would catch its
  mistake.
- `flow:verifier` — executing gate commands doesn't depend on the conversation.
- `superpowers:builder-check` — brainstorming's builder check, once the full
  design is written ([the builder check](#the-builder-check)).

**A spike stays out of the tree.** Brainstorming may offer a quick throwaway
build to learn what the owner wants. The session builds it itself, in its
scratchpad outside the worktree, and never commits it; what it teaches goes
into the spec, and a plan is drafted from the spec, never from the spike.

**Do not dispatch a developer during a brainstorm.** The
developers assume a plan task and are told to commit (format, follow the
commit convention, stage what they touched), and they share the controller's
git index, so an exploratory "could this even work?" spike can land a commit
in the middle of a design conversation. If a design question turns on how
existing code behaves, dispatch `flow:recon`. `flow:spec-reviewer` and
`flow:code-quality-reviewer` don't apply: both need a real `BASE_SHA..HEAD_SHA`,
which doesn't exist yet.

## The builder check

Brainstorming (superpowers v7) runs a builder check once a project's full
design is written: a fresh agent reads the spec, the code it names and the
CLAUDE.md of each package the work would touch, as the person who must plan
from it with no way to ask its author, and lists where it would have to
guess, weighing a gap only the owner could close as important.
Loom's copy of brainstorming sends it to `superpowers:builder-check`
(Sonnet @ high, a 5-minute cache) with the domain and the spec's path, never to
a general-purpose subagent, which would run at the session's model. Its report
is the questions, ranked, each with what its answer changes about the plan, or
"nothing important left". The session sorts them as
brainstorming says (answered already, minor and its own call, the owner's)
and brings the owner's in one round, before the owner approves the spec.

It finds gaps; `flow:skeleton-reviewer` later finds flaws (ordering,
atomicity, failure paths) in the design the skeleton fixes. A gap it closes
is a question `flow:manager` would otherwise hand the owner mid-run.
`loom flow costs design` prices it on its own line.
