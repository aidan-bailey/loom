# Dispatching the flow's agents

The definitions in the flow plugin's `agents/` (loom's `flow/plugin/agents/`)
encode what an *agent* must do.
This guide covers the other half: what the **controller** (the main session,
or loom's run engine) must do. Nothing enforces any of it; every
failure below is silent. The history and measurements behind these rules are
in claude-flow's archived `docs/evidence.md`, which no agent loads.

## Offering the execution choice

`superpowers:writing-plans` (v6.4.1 and later) ends by offering two
approaches, unnumbered, with a recommendation: **Subagent-driven** (a
fresh subagent per task, reviewed before the next, then a whole-branch review)
and **Native** (the session implements every task itself, then one
whole-branch review). In a repo with a flow profile whose CLAUDE.md defines no
supervised option of its own, it asks for the approach before it writes
anything, since Supervised writes a skeleton rather than a plan, and offers a
third beside them (loom's context says so in every session). It recommends by
brainstorming's size: Native for a small change, Supervised for a project,
with the reason in one sentence. Supervised for a small change first writes
the full design, with its builder check ([the builder
check](#the-builder-check)): `flow:manager` answers a run's questions from the
spec alone, so a short design doc turns most of them into owner cards.

**Supervised.** A skeleton now; `/clear`, then `/flow:draft <plan>`;
`/clear`, then `/flow:run <plan>`. `flow:drafter`s write the stories from the
skeleton ([the skeleton](#the-skeleton)), then loom's run engine runs the plan
story by story ([the run engine](#the-run-engine-flowrun)). It dispatches a
developer per story, reviews each story and the whole, and asks you what the
spec doesn't settle.

A plan for it names its spec in a `**Spec:**` (or `**Design:**`) line before
the first story, and groups its tasks into `## Story` sections. Each story
opens with four lines before its first `###` task, and may add a fifth:

    - **Developer:** junior-dev | intermediate-dev (senior-dev only as a last resort)
    - **Files:** `every/file.py`, `the/story/creates-or-edits.ts`
    - **Interfaces:** what it exposes to later stories and uses from earlier ones, or none
    - **Verify:** `the command that proves the story done`
    - **Review:** deep | light, either optionally followed by a reason in parentheses
    - **Form:** full | mechanical | brief, each optionally followed by a reason in parentheses

A story without a **Review** line is deep, and one without a **Form** line is
full ([story forms](#story-forms)). Each opening line is one physical
line, because `loom flow check-plan` reads only a field's first line, and the plan
holds no `###` heading outside a `## Story` section.

`loom flow check-plan <plan>` checks that shape,
confirms the spec exists, lists the pairs of stories that may run at once
(disjoint files, at most one exclusive build), fails a light story whose code
holds a landmine marker its Review reason doesn't name, and prints each story's
tier and the landmine markers its code holds. The markers and the exclusive builds
come from the repo's profile.
`loom flow premises <plan>` checks what the plan
quotes of the tree: the files its tasks modify and the lines they name, every
"current" block a step replaces, and the items a step adds beside existing ones.
It prints only what fails, and `flow:premise-check` (Haiku) settles each flag by
reading the flagged plan lines and the code they name. What no script checks
goes two ways: the contracts between stories go to the skeleton review, which
checks the names contract's Behaviour sentences, and to the run's developers,
who check the code an earlier story landed against them; behaviour the plan
gets wrong goes to the per-story and final reviews. For the developer tiers, see [Picking a
developer](#picking-a-developer).

The tiers spend each model where it pays. In a run, `flow:manager`, a headless
agent the engine asks one question at a time, holds the judgment, and the owner
answers only what it hands over; the session that starts the run ends its turn
at once. Loom's run engine, a Go process, routes the work and spends no tokens. The developers (Haiku or
Sonnet, by story) spend most of the tokens, and the reviewers (Opus) judge.
Questions climb a ladder — developer, manager, owner — and each rung costs
more than the one below, which is why the engine has `loom flow premises`
check the plan's code against the tree before the first story.

**The design stage and the run each start from a fresh session.** Every
manager turn re-reads the whole conversation. The drafting manager's turns are
its agents' reports, and the run session has only the few it takes to start
the run, so a design conversation carried into either is paid for again on
each of them. A quiet spell longer than the cache lifetime (one hour on a
subscription, five minutes on usage credits) makes the next turn write that
whole context again. The design session therefore ends at a committed spec and
skeleton, and the owner clears twice: once before `/flow:draft`, once before
`/flow:run`. When the option is chosen, the design session:

1. Moves every decision the conversation made into the spec, since after the
   clear the spec is the only record of the design. That includes the limits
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
4. Commits the spec and the skeleton by pathspec and hands over: the owner
   types `/clear`, then `/flow:draft <plan>`. The design session doesn't
   draft, check or review.

`/flow:draft` starts the rest of the design stage from a fresh session, and
loom's draft engine runs it ([the draft engine](#the-draft-engine-flowdraft)):
it checks the skeleton, settles the names contract with the `flow:drafter`s in a
question round and has them draft ([drafting the stories](#drafting-the-stories)),
joins and checks the drafts, has `flow:risk-reviewer` read the risky tasks
([the plan review](#the-plan-review)), has fresh drafters fix what the
checks found ([fixing the plan](#fixing-the-plan)), writes the
`**Design stage:**` line and commits the plan by pathspec; the skill ends with
"run `/clear`, then `/flow:run <plan>`" for the owner. The engine asks the owner
only what the spec and the names contract don't settle, writes each answer into
the spec and commits it at once, and reads the agents' reports, never the drafts.

The draft's memory is its state, `<state>/drafts/<draft>.json`, which the engine
replays from its memoized steps: a restarted or resumed engine (`loom flow draft
resume`) follows the agent jobs it had queued and queues no second one, so no
session's context holds anything a `/clear` can lose. `STATE.md` in the plan's
drafts directory is a reserved name the join skips, not a file the engine reads.

`/flow:run` also runs a plan written by hand, as every plan was before
`/flow:draft`, once `loom flow check-plan` passes it. `loom flow run start`
checks the repo with `loom flow conf doctor` and the plan with
`loom flow check-plan`, and the engine ([the run engine](#the-run-engine-flowrun))
writes the run's record to `~/.loom/flow/records/` ([`records.md`](records.md)
gives the format), with a copy in the repo when the profile asks for one. The
record's header copies the plan's `**Design stage:**` line, when it has one,
so `/flow:retro` reads the design stage and its run together. Facts only: the
owner starts retros with `/flow:retro`.

### The skeleton

The design session writes the skeleton beside the spec: what takes judgment,
and none of the stories' code. `/flow:draft`'s question round reviews its
design before anything is drafted ([drafting the stories](#drafting-the-stories)).
It holds, in order:

- the header: writing-plans' title, Goal, Architecture and Tech Stack, the
  `**Spec:**` line, and, when stories may overlap under `/flow:run`, a
  `**Parallel:**` line ([parallel pairs](#parallel-pairs)); for a part of an
  epic, a `**Part:** N of M` line ([epics](#epics)); for a plan over the
  story budget, a `**Size:**` line with its reason; and the owner's
  approved `**Budget:** draft $<X>; run $<Y> (estimate YYYY-MM-DD)` line,
  which `/flow:draft`'s Design stage line and the run's record measure each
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
  The design session writes it, and after that only `/flow:draft`'s manager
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
never by line number (the spec's lines move while `/flow:draft` writes answers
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

### Story forms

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

### Drafting the stories

The draft engine ([the draft engine](#the-draft-engine-flowdraft)) carries out
this section and the four after it; `/flow:draft` only starts it. What they say
is the procedure its briefs and steps follow.

`/flow:draft` dispatches one `flow:drafter` per one or two stories, all in one
parallel batch and without a name. Drafters are fresh agents, never forks: a
fork re-reads its parent's whole context on every request, while a fresh agent
starts small. A drafter runs on Sonnet at high, and `/flow:draft` dispatches
it with `effort: xhigh` for a story whose entry names one of the profile's
`landmines.markers`, as a developer is; a shape only its notes describe, and a
fix job, run at high. Notes sent drafters to xhigh until the 2026-11-11 retro:
those stories cost three times as much to draft and drew more review findings
than their stage mates. The Agent
tool sets a per-call effort only when written instructions name a level, and
the skill is that instruction for drafters.

A drafter's brief holds the plan's and the spec's paths, the drafts directory
D, its story ids and their files, `D/S<id>.md`, and the drafter's profile
block (`loom flow conf show --for drafter`: the prefix, the story gates, the
generated globs, the landmine markers and notes, the idioms and the design
registries). It writes each task's commands from those values and never runs
them, checks its own quotes of the tree with `loom flow premises`, and reports
in at most 15 lines.

Before drafting, it reads, with the Read tool, every CLAUDE.md on the path to
the directories its **Files** lines name: Claude Code loads a directory's
CLAUDE.md when a file under it is Read, never for Bash output, and drafters
read code through Bash (7,366 Bash calls to 220 Reads in 66 drafters of
2026-11-10 to 2026-11-13, of which 52 never loaded a package's CLAUDE.md). It reuses
what the tree has rather than copying it, and a file reuse needs goes in its
report as an entry line that can't hold, which the manager adds to the
entry's **Files** line: the Files line is the design session's estimate, not
a fence. What its story exposes to another carries a Behaviour sentence in
the names contract, and what it relies on from another is that story's
sentence: a sentence the contract lacks is a question.

The batch drafts in two phases. In the question round, each drafter reads what
its entries need and writes only `D/questions/S<first id>.md`: the names its
stories use from others and those they define for others that the contract
doesn't give exactly (each with its proposed form, a clash with the tree's
names included), its `(Story N proposes)` lines with their forms, and the
entry lines that can't hold, and each story's size: the subtasks it will
need, with a proposed split for a story over 7 (the p90 of 526 past stories),
which the manager accepts or rejects in its settlement. In the same batch one
`flow:skeleton-reviewer` (Opus @ high) reviews the design the spec and the
names contract fix: ordering when a later step fails, atomicity, where an
async signature's blocking work runs, failure paths, the spec's invariants
against the mechanisms it mandates, ids and bounds, and the repo's rules for
the names the contract mandates. About 19 of the ~95 defects in the plans'
own code drafted from 2026-11-10 to 2026-11-13 were the spec's or the
skeleton's, copied faithfully ("rotate, then mint" lost a token; async
signatures said nothing of where SQLite runs), and the plan review catches
them only after drafting, a fix job per story they reach. Its report goes to
`D/findings/skeleton.md`. The manager waits for every drafter and the
reviewer, settles everything in one pass (contract, entries, the skeleton
review's findings, the owner's answers in the spec),
runs the skeleton check, then resumes every drafter with the lines that
changed. Every drafter waits, one that asked nothing included: a name it
defines may change in the settlement. A story with a **Drafts after:** line
is resumed later, once the stories it names have reported their drafts, and
its drafter reads those drafts. A gap that shows only while drafting
takes the old path: the drafter stops and reports NEEDS_CONTEXT, the manager
amends the contract and answers, and once the drafters whose stories use an
amended name have reported, a fresh drafter per affected story fixes its
draft. An amended entry costs nothing: the join writes it. The manager never
sends a running drafter new work by message: a parent's message arrives framed
as another agent's request.

D is `<drafts>/<plan stem>/` under the worktree's top level, where `<drafts>`
is the profile's `paths.drafts`, `.flow/drafts` by default: inside the
worktree, because in auto mode a drafter's Write and Edit need no permission
prompt there. Default mode asks before any edit, there as anywhere.
`loom flow conf drafts <plan stem>` makes D and, when git doesn't ignore it, adds
`/<the path's first directory>/` once to the file
`git rev-parse --git-path info/exclude` names. In a linked worktree that file
is the common directory's, so one line covers every worktree and no tracked
file changes. It refuses a first directory of `.git`, and refuses when that
directory holds tracked files. A profile may point `paths.drafts` at a
directory the repo already ignores.

The drafts are the plan's source until the commit. Every change, a fix
included, is made in a draft, and
`loom flow join <plan>` regenerates everything
after the skeleton's marker line, in story-list order: each story is its
draft's heading, its entry's opening lines, and the rest of its draft (a block
of opening lines a draft copied is dropped, with a note). It writes
`D/join.json`: each story's `start`, `lines`, and `entry`, the plan lines of
its opening lines. Joining twice
gives the same file. The join reads the story list only from above the marker,
doesn't take `STATE.md` for a draft, and fails on a missing or unlisted draft
and on a draft that holds the marker line outside a fence (a draft quotes it
inside one). Nothing edits a joined story in the plan file. The checks cite
plan lines and a fixer works in its draft, so `/flow:draft` converts: draft
line = plan line − the story's `start` in `join.json` + 1. A finding inside a
story's `entry` lines is the entry's, which the manager amends.

### Contracts between stories

The seams packet and its `flow:recon` checked, until 2026-11-30, every name
one story's draft defined and another used, and the behaviour across them.
They were removed with the brief default (the brief-default spec): a brief
draft holds no code to cross-check. What crosses a story boundary is the
names contract's: each item one story exposes to another carries a Behaviour
sentence (the result and error envelope, the order of events, who owns what
it writes, its bounds), the skeleton review checks the sentences against the
entries, and the run's developer checks the code an earlier story landed
against each sentence its story uses, asking `CONTRACT <item>:` when they
differ. The files outside the plan that list or count what it adds (the
profile's `design.registries`) are the drafters' and the reviews' to name.

### The plan review

Nothing else reviews a story's own code before the run, and nearly every
plan-code defect that reaches it sits inside one story: in the 7 engine runs
of 2026-11-11 to 2026-11-13, the 53 stories with a plan-code question took 65
fix rounds and $74.70 of fix and re-review, the 22 without one 4 rounds and
$1.60. A per-story review loop once cost about as much as the run it planned,
so this review is one pass that must pay for itself (the owner, 2026-11-13;
loom's `flow/PROVENANCE.md` has the evidence). It reads only the stories that
invent risky logic: on its first plan, a review of all 14 stories cost $33,
and $45 with the fixes it sent, $3.26 a story against the $0.74 a story that
plan-code fix rounds and re-reviews had cost over 23 runs, and about half its
Critical and Important findings were what the compiler and lints report,
which a developer fixes in place as a deviation (the owner, 2026-11-16). Each
drafter writes `D/risk/S<id>.md`, the tasks whose code invents logic for store
writes, transactions, concurrency, outside calls, bounds or auth, or `none`,
and `loom flow plan-review --select <plan>` marks a story for review when that
file lists a task (or is missing) or its code holds a landmine marker. A
mechanical story ([story forms](#story-forms)) is always skipped, since it
invents nothing; a brief story is read on its risk file, its listed tasks'
sketches in place of code. Every other story is skipped. In one batch, one
`flow:risk-reviewer` (Opus @ high) per marked story reads the tasks its risk
file lists, each task whose code holds a marker, or every task when the file
is missing, and checks that the logic
holds when callers race, a step fails halfway, a service is slow or down, at
the limits and across users, and that a test fails when it is wrong. It may
report a `SPEC` finding: code that follows a spec or entry that is itself
wrong, settled like a DESIGN verdict. Findings join the story's fix job.
After the fixes, a reviewed story whose draft changed since its review gets
one re-check of the diff and of the uses of what it changed, never a loop.

The run reviews every story in full. Until 2026-11-20 a `flow:plan-reviewer`
(Sonnet @ high) read each marked story whole first and escalated its risky
tasks, and a story both passed got a narrower first review in the run; the
owner removed both that day. In the review files of 10 plans, 30 of
its 114 Critical and Important findings were what the compiler and lints
report (all 17 of its Criticals), 45 were tests the run's review raises at
about $1.17 each to fix, and 5 were behaviour bugs; over the 8 plans priced it
cost $123 against the risk reviewer's $69, which found 22 behaviour bugs, 3 of
them Critical (the owner, 2026-11-20; loom's `flow/PROVENANCE.md` has the
evidence).

`/flow:draft` copies every draft to `D/reviewing/` as the review starts, a
skipped story's too: the risk re-check diffs against it.
A plan drafted before 2026-11-20 may carry a `**Plan review:**` line:
`loom flow check-plan` warns that it ignores the line, and the run reviews
those stories in full too.

### Fixing the plan

1. **Settle what spans stories first.** `/flow:draft` reads the findings,
   never the drafts, and decides every cross-story name, type and seam they
   touch, writing each decision into the names contract. A design question
   the spec doesn't settle goes to the owner, and the answer into the spec,
   committed at once. Opus decides; a `flow:drafter` writes, since Opus writes
   code only as a last resort. Name there, too, each text a later story quotes
   from an earlier one (its "current" block). Every fixer leaves a named text
   unchanged, so fixers working at once can't break a later story's quote. A
   finding states the defect and the result it needs, never the lines to edit:
   one that said "edit only lines 137-141" put a bullet under the wrong
   heading. A defect with two sides names both, and a decision between two
   stories' versions names what each keeps and drops, in both stories'
   findings in the same round: two fixers given halves of one duplicate's
   decision left a test that the kept code fails.
2. **Fix each story in place.** One fresh `flow:drafter` per story with findings
   edits `D/S<id>.md` and nothing else, so no two agents edit one file. It gets
   its story's findings, as the path of its findings file, the story's `start` from
   `D/join.json`, the contract, the spec and the drafter's profile block. A
   finding that states its fix goes to the drafter as it stands. A finding on
   a story's opening lines goes to its entry, which the manager amends; no
   fixer copies it. A fix job
   runs at the drafter's pinned high, whatever the story's shape: its fixes
   are decided before it starts, and a re-check or the run's full review
   checks the story again (the owner, 2026-10-31; claude-flow's archived `PROVENANCE.md` has the evidence). A
   findings file bundles the story's `flow:premise-check` rows
   still open after the check stage's last run (the check stage runs once more
   after its own fix jobs: one more check, not a second fix round), the
   skeleton findings that name the story, and its plan review's open findings. A fixer
   also fixes what its fixes make false in its own draft, grepping it for the
   uses of each name whose code or behaviour it changed.
3. **Join and check again:** `loom flow join`, `loom flow check-plan` and
   `loom flow premises`, with `flow:premise-check` on any new flag. Then the
   wave: the findings the manager settled for it (a fixer left them
   unapplied) and the drafts its `FIX:` amendments make wrong go to one wave
   of fresh drafters, one per story they name, which runs once: a wave fixer
   that would change what another story uses reports it instead. After the
   wave, join and check once more, and a reviewed story whose draft changed
   since its plan review gets its one re-check; a skipped one gets none.
4. **One round.** A finding still open after its fix round and the wave goes
   to the owner; there is no further automatic round. Each finding a fixer
   leaves unapplied, and each clash it reports, is settled: closed with a
   reason, given to the wave, or taken to the owner.
5. **Record and commit.** `/flow:draft` prices its sessions with
   `loom flow costs session` unless `STATE.md`'s Design stage slot already holds
   the line, which it reuses (as after a session that died before the commit),
   then writes the `**Design stage:**` line into the skeleton's head, directly
   above `## Stories`, and into the slot. It joins and checks once more, and
   commits the plan by pathspec; each spec answer was committed as it was
   written.



### Epics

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
## The repo's profile

Each repo the flow runs in has a profile: `.claude/flow.toml` in the repo,
committed there. Its key is the main checkout's path made into a name
(`loom flow conf key`). `/flow:init` drafts it and `loom flow conf doctor`
checks it. It holds the command prefix, the services
to start, the story and final gates, the patterns of a run that tested
nothing, the exclusive builds, the landmine markers and notes, the review
idioms, the globs of generated files `loom flow conformance` ignores
(`generated`), the state, record-copy and drafts paths, and the design
registries: the places outside a story's own files that list or count what
stories add, which the drafters and the reviews read. Repo rules stay in
the repo's CLAUDE.md, which every subagent loads.

No agent reads the profile. `loom flow run start` runs
`loom flow conf show --for supervisor` once (the role keeps the name of the
controller that first read it), and the engine pastes each role's block into
that role's briefs: a developer gets the prefix, the services (to start, as
written, before the tests that need them), the generated globs (to
regenerate and commit what its change alters, never to edit by hand) and,
on a deep story, the landmine notes; and a reviewer gets the prefix (it runs its check-only commands, such
as the formatter check, inside it), the notes and the idioms. The engine runs
the gates itself: per story `loom flow gates start --story <the story's
commits>`, which expands `{packages}` to the Cargo packages the story changed
and the packages that depend on them, and after the last story
`loom flow gates start --final`. A controller that dispatches `flow:verifier`
gives it the `[verifier]` block: the services and the vacuous patterns.
`/flow:draft` runs `loom flow conf show --for drafter`
once, which the `supervisor` block leaves out, and pastes it into each
drafter's brief: the prefix, the story gates, the generated globs, the
landmine markers and notes, the idioms and the design registries.

## Picking a developer

| Task shape | Developer |
|------------|-----------|
| The plan gives the task's code in full and it lands in one or two files with no wiring between them; or a fully specified procedure | `flow:junior-dev` (Haiku @ xhigh) |
| The plan gives the code, or a writing-plans plan gives signatures and tests for the developer to fit, and fitting it spans several files | `flow:intermediate-dev` (Sonnet @ high) |
| The last resort: a slice an `flow:intermediate-dev` failed twice, the second time with the answer to its question in its brief, or one the owner asks for | `flow:senior-dev` (Opus @ high) |

**Opus writes code only as a last resort.** Sonnet writes every story that
needs fitting, Haiku the fully specified small ones, and Opus designs and
reviews. What a story leaves to judgment is decided before a developer writes
it: in the plan, or by the manager when a developer reports
`BLOCKED` or NEEDS_CONTEXT. A reviewer that isn't the writer's model doesn't
share its blind spots. `flow:senior-dev` stays for the rare case Sonnet can't
handle, so a plan shouldn't assign it: `loom flow check-plan` warns when one does.

All three preload [one skill](#the-developers-share-one-preloaded-skill): the
plan's code is the spec, every deviation is listed, and a decision outside the
developer's lane goes back as a question to whoever dispatched it. A junior's
`BLOCKED` moves the slice to `flow:intermediate-dev`; an intermediate's is a
question the engine puts to `flow:manager` (and to the owner when it hands it
over), and the answer goes to a fresh `flow:intermediate-dev`, and only if that
fails as well to `flow:senior-dev`. Outside a plan, dispatch a developer with a
complete brief; the brief takes the plan's place. The plan's code doubles as
the reviewer's yardstick, which is why cheaper models are safe writing it.

`flow:intermediate-dev` runs at high. Dispatch it with `effort: xhigh` when
`loom flow check-plan` lists landmines for the story: shapes that compile and pass a
naive suite, which the profile's `landmines.markers` names and its notes
explain. A fix round runs at high whatever the story's shape: its brief
carries the decided fixes, and `flow:story-reviewer` re-reviews it (the owner,
2026-10-31). A landmine in lines the plan doesn't cover, and a developer report of
DONE_WITH_CONCERNS, also bring in the combined `flow:code-quality-reviewer` pass
(see [Review sequence](#review-sequence)). A seam
between packages whose design the plan leaves open is no developer's call at
any effort: settle it first. The engine starts such a story's developer job
with `--effort xhigh`. A session dispatching through the Agent tool sets a
per-call effort only when written instructions name a level; per-call
`effort` needs Claude Code 2.1.292 or later, and `CLAUDE_CODE_EFFORT_LEVEL`
overrides it.

## Route to pinned agents, not built-ins

The built-in agent types (`Explore`, `Plan`, `general-purpose`) have no pinned
model: they inherit the **session's**, so from an expensive session an
"Explore" dispatch runs at that session's prices. The pinned roster exists to
divert that spend:

| Work shape | Dispatch |
|------------|----------|
| A quick lookup with one answer: where X is defined, what Y returns, which file handles Z, what the spec says about W, a summary of one file | `flow:glance` |
| Enumeration sweeps, `file:line` inventories, verifying a claim against source, absence claims, live-endpoint probes | `flow:recon` |
| Settling the plan premises `loom flow premises` flags (missing paths, stale "current" blocks, clashing definitions) | `flow:premise-check` |
| Reviewing a story's risky tasks in `/flow:draft`'s plan review, and re-checking their fixes | `flow:risk-reviewer` |
| Brainstorming's builder check, once the full design is written | `flow:builder-check` |
| Reviewing the design a spec and skeleton fix, in `/flow:draft`'s question round | `flow:skeleton-reviewer` |
| Writing a plan's stories from its skeleton, and fixing the drafts | `flow:drafter`, from `/flow:draft` |
| Every re-review of a fix round under `supervised`, a story's or the final round's | `flow:story-reviewer` |
| Running the profile's gates (check-only, in the background) | `flow:verifier` |
| Plan-task implementation | a developer: `flow:junior-dev` or `flow:intermediate-dev`; `flow:senior-dev` only as a last resort |
| Review outside the `supervised` option | `flow:spec-reviewer`, then `flow:code-quality-reviewer` |
| A story's docs, after its review and fix rounds | `flow:doc-writer` |
| Design, planning, prod ops, anything judgment-maximal | stays in the main session |

**Never fork a briefed worker.** A `fork` starts with its parent's whole
context, re-reads it on every request, and runs at the parent's model and
effort whatever `model` says, while a fresh agent starts at a few tens of
thousands of tokens. Fork only when the brief would have to be the
conversation itself.

**Read inline only what you need to keep.** Whatever you read stays in your
context and is re-read on every later turn: a 5K-token file read at turn 50
of a 180-turn session is re-read 130 times, about 650K cached tokens or 13
cents on Opus, against about a cent for a `flow:glance` that hands back three
lines. So when you would read files only to answer a question, send
`flow:glance`; the earlier in a long session, the stronger the case. Read inline
when you need the text itself (you are about to edit it) or when the answer
is one short command's output, such as a `git log` or a single grep. Larger
jobs — sweeps, inventories, anything that must be complete — go to `flow:recon`,
never to Explore, which runs at the session's model. Corollary: don't ack an
agent that has already delivered and gone idle, and keep relay turns terse —
every coordination turn is the expensive part of the dispatch.

## Dispatching during a brainstorm

Agents get pulled into design conversations without any skill asking for it:
the controller reaches for one mid-discussion. Two things make that different
from every other dispatch in this guide.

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
- `flow:builder-check` — brainstorming's builder check, once the full design is
  written ([the builder check](#the-builder-check)).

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

### The builder check

Brainstorming (superpowers v7) runs a builder check once a project's full
design is written: a fresh agent reads the spec as the person who must plan
from it, with no way to ask its author, and lists where it would have to
guess. In a flow repo it goes to `flow:builder-check` (Sonnet @ high) with the
spec's path, never to a general-purpose subagent, which would run at the
session's model. Its report is `QUESTION: <q> — CHANGES: <what it changes>`
lines, ranked, or `NOTHING IMPORTANT LEFT`. The session sorts them as
brainstorming says (answered already, minor and its own call, the owner's)
and brings the owner's in one round, before the owner approves the spec.

It finds gaps; `flow:skeleton-reviewer` later finds flaws (ordering,
atomicity, failure paths) in the design the skeleton fixes. A gap it closes
is a question `flow:manager` would otherwise hand the owner mid-run.
`loom flow costs design` prices it on its own line.

## Dispatch by plan reference, not inlined text

Point the agent at a **line range in the plan file** (`docs/plans/foo.md` lines
120–184), not a retyped summary of the task. Retyping is where scope silently
drifts: the controller paraphrases, the paraphrase loses a constraint, and
`flow:spec-reviewer` then verifies the implementation against the *paraphrase* it
was also handed — so the two agents agree with each other and both are wrong.
A line range makes the plan the single source of truth for developer and
reviewer alike.

Developers put plan code in place by line range too. The `flow:habits` skill
gives them a short Python script that copies a block from the plan file into
the source file, so the code never passes through the model's output, and it
lands exactly as written, which is what `loom flow conformance` matches.

## The git index is shared

Subagents run against the controller's working tree and its **one** git index.
Consequences:

- A subagent's `git commit` commits everything staged, including whatever the
  controller or a sibling agent staged. The agent prompts forbid `git add -A`
  for this reason; the controller must likewise not leave unrelated files
  staged across a dispatch.
- Run two developers at once in one worktree only when their files are
  disjoint and at most one of them runs an exclusive build. Pathspec commits
  keep their commits apart, but build directories and the machine's RAM are
  shared, and the out-of-memory killer stops concurrent heavy builds.
- If a subagent commits work that wasn't its own, the controller recovers with
  `git reset --soft HEAD~1` and stages again deliberately — the objects are
  intact. Developers never do this themselves.
- The index can grow **ghost entries**: newly created paths (editor
  atomic-write temp files, occasionally the real target path itself) get
  staged as the empty blob `e69de29…` while the content sits only in the
  worktree. `git status` shows one as an ordinary added file; the truth check
  is `git diff-index --cached --name-status HEAD`. Run it before
  every commit, and commit by pathspec (`git commit -m … -- <files>`), never a
  bare `git commit` after a directory-scoped `git add`: a directory add is the
  shape that sweeps a ghost into the tree as a 0-byte file. For NEW files the
  name-status check is not enough, because a ghost shows as a
  legitimate-looking `A` while holding the empty blob. After staging your own
  new files, run `git diff --cached --numstat` and confirm every added path
  reports its real line count; an entry showing `0	0` for a file you know has
  content is a ghost that a fresh `git add` of the explicit path fixes.
- A dev shell that evaluates a flake can mark the worktree's untracked files
  intent-to-add in the shared index, so logs belong under the state directory,
  and the `diff-index` check above runs before a pathspec commit.
- **Never rewrite history from a subagent.** The controller also commits in
  this worktree, and it may commit *your* in-tree edits. A clean tree with
  your edits already in HEAD means the controller committed them: report the
  sha; don't `git reset --soft` and `--amend` to "reclaim" them. That rewrite
  orphans shas that reviewers were dispatched against. The `flow:habits`
  skill all three developers preload forbids `reset`, `--amend`, `rebase`,
  `stash`, `clean` and `checkout`/`restore`, and carries the index checks
  above; `flow/lib/check-agents.sh` fails an editing agent whose body and preloaded
  skills drop either.

## Reports come back through the hand-back

When a subagent finishes, Claude Code delivers its final report to whoever
dispatched it through a hand-back call the harness requires
(`SubagentHandback`). Long reports arrive whole that way, so they come back
inline, and `SendMessage` is for answers. A report sent with `SendMessage` as well arrives twice, in the
dispatcher's context, the most expensive one.

Questions travel the same way. A subagent that ends its turn without handing
back is told at once to hand back, and the call ends its run. So an agent
never asks and waits. It stops and reports NEEDS_CONTEXT with the question,
and the answer, sent with `SendMessage` to the id on its report, resumes it
with its context; its next report goes to the same dispatcher. An agent with a
child still running is not told to hand back, which is how a dispatcher
waits for its own agents. A child's completion notice can still wake a
dispatcher that has already handed back; it must then stop without reporting
again.

### A named agent is a teammate

Dispatched with a `name`, an agent joins the session as a teammate, not a
subagent, and its own dispatches can't hand back to it: their reports fail
with "the agent that spawned you is no longer running". Dispatched without a
name, an agent's own dispatches report back to it. So dispatch an agent that
dispatches others without a name, and message it by the agent id the launch
returns. A teammate can't name its own dispatches either.

If a dispatch goes quiet, suspect the agent before the channel: check `ps`
and `git log`.

## Tool allowlists fail open, then silently narrow

A `tools:` frontmatter entry naming a tool the harness does not provide is
**dropped without error**: no warning at load, no failure at dispatch. `Grep`
and `Glob` are not tools in this harness (search runs through `Bash`), so a
definition listing them runs without them, and one that leaves out
`SendMessage` can't answer.

Verify a name before adding it: `ToolSearch` with `select:<Name>` returns the
schema for a tool that exists and nothing for one that doesn't. Don't copy
`tools:` lines from plugin agent definitions written against a different
harness build.

`flow/lib/check-agents.sh` (run by `flow/lib/test.sh`) fails on any tool name outside
its verified allowlist, a missing `SendMessage`, an unpinned or invalid
`model:` or `effort:`, a `name:` that doesn't match the filename, a preloaded
skill that is missing or can't be preloaded, a definition without an explicit
`experimental.cacheTtl`, an editing agent without the shared-index rules
(`diff-index` and `--amend`, read from the body together with its preloaded
skills), the git-guard hook or a `maxTurns` cap, a description over 400
characters, a skill no agent preloads that doesn't set
`disable-model-invocation: true` (an owner's command the model could start),
and any word from `lib/banned-tokens.txt`. The `flow:drafter`, whose guard runs
with `--drafter` and which never commits, needs no shared-index rules, but its
guard must run on a `Bash|Write|Edit` matcher; the `flow:manager`, listed with
mode `manager`, needs no shared-index rules either. Adding a genuinely new
tool means verifying it with `ToolSearch select:` and then extending
`VALID_TOOLS` in that script: a deliberate, reviewable act. No agent may list
`Agent`: a subagent that lists it can spawn subagents of its own, and a
subagent definition ignores an `Agent(type)` list, so any agent holding
`Agent` could spawn any type.

## Review sequence

Under the `supervised` option the run engine runs the reviews: one per story,
then one whole-implementation anti-seam pass by `flow:code-quality-reviewer` after
the last. `loom flow conformance` first maps the story's diff onto the plan:
which blocks landed as written, which didn't, and which changed lines no block
covers. `flow:code-quality-reviewer` then does a combined pass on every
story: the plan's code, quality and the seam. A mechanical story's brief adds
how to read a move diff, and a brief story's that the plan holds none of its
code ([story forms](#story-forms)). Each fix round's re-review, a story's or
the final round's, goes to `flow:story-reviewer` (Opus @ high): it confirms
each finding is fixed and reviews the fix's own lines. Until 2026-11-20 a story
the plan review vouched for got a narrower first review from it instead.
Fixes go to a fresh `flow:intermediate-dev` briefed with the findings, never back
to the developer that built the story: a resumed developer re-reads its whole
context on every request. Re-reviews go to `flow:story-reviewer`, with the fix's
range and the findings; what is still Critical or Important after one goes to
the manager. The sequence below is for the other options.

1. `flow:spec-reviewer` first — the cheaper pass, and there is no point grading
   the craftsmanship of the wrong feature. Hand it the same plan line range,
   the developer's report, **and the `BASE_SHA..HEAD_SHA` range** (real shas,
   not "the last commit"): its prompt scopes the diff to the commits named in
   the dispatch, so a dispatch without shas leaves it guessing from `git log`.
   Tell it explicitly not to trust the report.
2. `flow:code-quality-reviewer` only after spec compliance passes. It needs a
   `BASE_SHA..HEAD_SHA` range; give it real shas, not "the last commit".
3. Both are read-only. They report; the developer fixes; re-dispatch the
   reviewer to confirm. Reviewers hold no memory of a prior pass, so a
   re-review dispatch must re-supply the range and the prior findings.

**Review depth is keyed to the change's stakes, never the session's model.**
A defect merged from a cheap session costs exactly what one merged from an
expensive session costs, so a cheap session's dispatch gets the same pinned
reviewer tiers. Vary depth by *skipping*, not downgrading: a weakened review
still emits a green checkmark that downstream reports will trust at full
strength.

- Trivial tooling or docs changes: skip the review sequence; the controller
  reads its own diff.
- Medium-stakes mechanical work: `flow:spec-reviewer` alone may suffice; say so in
  the dispatch record.
- Substantial changes: the full sequence, whatever the session's model.
- A genuinely low-stakes one-off may pass an explicit `model` override on the
  Agent call, a visible per-dispatch act. The Agent call takes `effort` too,
  but never lower a reviewer's effort with it: that is the downgrade this
  section rules out.

**Escalate on observed signal; never downgrade.** The stakes tier sets a
*floor*, chosen before the diff exists. Review difficulty is a property of the
diff, so what the controller learns during execution is worth more than its
up-front estimate. Any of these fires → step **up** one rung (skip →
`flow:spec-reviewer` alone → full sequence → whole-implementation anti-seam pass),
never down:

- the developer reported `DONE_WITH_CONCERNS` rather than `DONE`;
- the diff holds one of the profile's landmine markers: each marks a shape
  that compiles and passes a naive suite;
- outside the `supervised` option only: `flow:spec-reviewer` found issues, so its
  judgment on this task is already suspect, and so is its craftsmanship.

Escalating is *un-skipping*, which is why it needs no effort override: the
lever is which agents run, and adding one is visible in the dispatch record.
It also corrects an anti-correlation in the floor. A task whose up-front
estimate reads "mechanical" is exactly what goes to `flow:junior-dev`, so a floor
set purely by prediction applies the thinnest review to the output of the
cheapest developer, which is where a vacuous test is likeliest to survive.

## The doc pass

After a story's review and fix rounds and its PLAN-lines question,
`flow:doc-writer` (Sonnet @ high) brings the docs into line with the story as
it landed. The plan's own doc edits are predictions written before the code
existed: a fix round can overtake them, and what the plan left out stays out.
The doc writer reads the story's diff, its plan section, its developer's
deviations and the Critical and Important findings its fix rounds took. It
fixes the docs the change made false and adds those the repo would expect for
what the story added, leaving a doc a later story's **Files** line names to
that story; writes a lesson where the repo's CLAUDE.md says lessons go, when a
fixed finding shows a trap no doc captures, and skips it when unsure; updates
a diagram the change made false and creates none; and where the code
contradicts the spec or the plan it documents nothing and reports a `FINDING:`
line, which joins the Minors kept for the final round.

It never touches code, generated files or the owner's memory. When it committed,
`loom flow conf docs-check --base <the head before it> --head <HEAD>` lists
the paths it changed that aren't doc paths (the profile's `[docs] paths`,
`*.md` by default, less its `generated`), and the story gates run again. Its
commits get no review of their own, like any docs-only change; the final
anti-seam review reads every doc the run changed.

## The verifier runs gates check-only

`flow:verifier` (Haiku @ high) runs the gates through `loom flow gates` — per
story `start --story <the story's commits>`, after the last story
`start --final` — and reports the table `loom flow gates wait` prints, each
step PASS, FAIL, FAIL (killed), FAIL (infra), VACUOUS or SKIPPED. Dispatch it
in the background to keep build logs out of the controller's context while
the compile wall-clock burns. Profile gates are check-only by definition: a
formatter appears in its check form, and drift is a FAIL for a developer to
apply. `start` queues the gates in loom's work queue as a chain, each job
after the one before, so the chain keeps its place in line and runs one gate
at a time. A story's chain stops at its first FAIL; after a final gate fails,
`wait` queues the gates after it again, so every final gate runs and one pass
shows every failing CI job. The verdicts are the tool's: it reads each job's
own exit, runs the profile's vacuous check on each output, and calls a step a
signal ended FAIL (killed), an infra failure, and one whose log says a port
was already in use FAIL (infra), since no fix frees a port another process
holds. A gate the profile writes as a table with `locks` takes those locks in
the work queue, so it never runs beside another job naming one. Never run the verifier while a
developer builds in the same worktree: both drive heavy builds.

`loom flow gates wait` waits at most 170 seconds a call, so the verifier waits
inside its turn ([why](#an-agent-waits-inside-its-turn)). The run's record is
in the state directory (`<state>/gates/<run>.json`): a verifier dispatched
after another was made to hand back finishes the run with
`loom flow gates wait <run>`, and `loom flow gates cancel <run>` ends one a
story abandons.

## The run engine (`/flow:run`)

`/flow:run <plan>` runs a drafted plan, or one written by hand that
`loom flow check-plan` passes. `loom flow run start` queues an engine, a Go
process running as a `run` job, that takes every mechanical step itself:

- it dispatches each developer, fixer, reviewer, doc writer and
  premise-check as a headless agent job (`loom flow agent`), with briefs it
  writes from the plan and the profile's blocks;
- it routes a story by its tier, its review column and the conformance
  markers;
- it runs the profile's services and the gates itself, so no
  `flow:verifier` is dispatched;
- it reads a review's `FINDING:`, `PLAN:` and `VERDICT:` lines and a doc
  writer's `DOC:`, `LESSON:` and `FINDING:` lines, which the headless
  preamble asks for;
- it writes the run's record.

It asks a typed question for every judgement: a NEEDS_CONTEXT, an
intermediate's BLOCKED, a design finding, a premise's DESIGN verdict, findings
a fix round left open, a second gate failure, a failed agent, a doc pass that
changed what isn't a doc, a tree that moved. Every one of those but the last
goes to `flow:manager` first, a headless agent run: its system prompt is the
spec as it stood at the run's base commit (`prefix.md`, passed as
`--append-system-prompt-file`, the same bytes in every call so the prompt
cache holds), its brief the spec's `## Answers` and the question, and its
report is `ANSWER:` (with `AMEND:`, the text the spec should keep) or
`OWNER:` (with `READING:` and `RECOMMEND:`). The engine appends each
amendment, and each owner's answer to a question the manager is asked first,
to `## Answers` and commits the spec by pathspec. The manager may edit the
plan, the one file its guard lets it write (`LOOM_FLOW_PLAN`); a plan that
fails check-plan or changes the story list goes back to it once, then to the
owner. A tree that moved, a lane, a commit a hook refused, a `stop`, a lane
track's question, any question of a run with no spec, a usage-limit whose reset
is unknown or the one the last limit named, and a question the manager hands
over park the run as a card (every one but the last at once, with no manager
call), which the owner answers from the PWA's flow board, the TUI's overlay or
`loom flow run answer RUN --from owner [--key KEY] < answer`; `--key` refuses
an answer to any question but the one its sender saw. No session waits on the
run: `/flow:run` starts it and ends. The daemon resumes a lost engine once per
loss (`loom flow run resume RUN --auto`; the engine clears the mark of that
resume on its first save after a step ends), and a loss of the resumed engine
before that is a card too. The record counts the answers by source, and its
in-repo copy, when the profile names a directory, is committed by pathspec when
the run ends or is cancelled. A failed agent's question takes a decision, which
its retry's brief carries. A plan the manager edits moves the stories' line
ranges for the later briefs; a run can't add, remove or reorder its stories.
`start` refuses a `claude_permission_mode` other than `auto` or
`bypassPermissions`, in which headless agents can't write.

The engine replays. Each step has a fixed name (`<run>-s3-dev2`) and a
memoized result in `<state>/runs/<run>.json`, so an engine lost mid-run
carries on, through `loom flow run resume`, without submitting a step twice.
Stories run in plan order; a declared pair's second story develops in a
lane beside its first ([parallel pairs](#parallel-pairs)), and a question
from either parks the run while the other's agent works on. The tree check
takes commits that touch only the spec and the plan, as `answer` does. A
gate run that leaves only files the profile's `generated` globs match
changed (a test that rewrites a stale bindings file) gets them committed by
the engine, hooks skipped, and noted in the record; a failed one then runs
once more before a fixer, since the stale copy may have been all it failed
on. Any other change a gate run leaves parks the next step as a tree that
moved.
Pausing the session that started the run spares the run's jobs; killing it ends the run. Agents run with `--max-turns` from their
definitions, since `--agent` ignores `maxTurns`.

### Parallel pairs

A plan may let `/flow:run` overlap two stories: `**Parallel:** 3+4, 7+8`,
one line before the first story. In each pair the second story's developer
runs in a lane, a worktree the engine makes at the first story's base under
`<global dir>/flow/lanes/`, while the first story runs whole in the session's
worktree. When the first is done, the engine picks the lane's commits onto
HEAD and runs the second from its gates on, as any story. Pairs may chain
(`3+4, 4+5`); one lane runs at a time.

The design session declares a pair only when the second story uses nothing
the first creates (no type, function, file or flag the first story's
**Interfaces** exposes) and builds from a fresh checkout: a lane has no
untracked files. `loom flow check-plan` fails a pair that isn't adjacent,
shares a file or holds an exclusive build in both stories, and the skeleton
review checks the contract for what the first story exposes that the second
uses. A lane left
dirty, or whose commits don't apply, parks the run at once as a `lane`
question for the owner (the manager is not asked): `retry` after fixing it by
hand, `redo` to build the story again in the run's worktree, or `stop`. A
lane is removed only once its commits are on the
branch.

## The draft engine (`/flow:draft`)

`/flow:draft <plan>` starts a draft of a skeleton the design session committed,
and ends. `loom flow draft start` queues an engine, a Go process running as a
`run` job, that does what the skill's manager session did by hand: it forks one
`flow:drafter` per story and a `flow:skeleton-reviewer` for the question round,
asks `flow:manager` to settle the contract, resumes each drafter in waves by
`Drafts after:`, joins and checks the plan, runs the premise checks and the
risk reviews, writes each story's findings and runs the fix round, the wave and
the re-checks, then prices the draft, writes the Design stage line
and commits the plan. Every judgement is a question, as the run engine's are:
the manager answers it from the spec when it can (the plan file it may edit is
the skeleton), and what only the owner can answer parks the draft as a card the
owner answers from the PWA's flow board, the TUI's overlay or
`loom flow draft answer DRAFT --from owner [--key KEY] < answer`. A manager's
question gets two attempts a round and five rounds; the fifth round's card takes
only `stop`, or `continue` once the owner has edited the skeleton by hand. The
plan file is modified until the commit, so the tree is checked clean only at
`start`, and `continue` on a tree that moved looks at every path but the plan.

The draft's state is `<state>/drafts/<draft>.json`, its engine holds
`<state>/drafts/drafts.lock` for its life, and its jobs carry `LOOM_FLOW_RUN`
like a run's, so a pause of the session spares them. One engine works in a
worktree: `start` of a run or a draft refuses while any run or draft hasn't
ended. A drafts directory that holds files is moved aside to
`<dir>.<draft>` when an ended draft of the plan names it, and refused
otherwise: an older `/flow:draft`'s drafts are finished by hand or removed,
never adopted. The daemon resumes a lost engine once per loss
(`loom flow draft resume DRAFT --auto`); `loom flow draft cancel` stops the
engine and every agent run in flight and leaves the drafts and the plan file
as they are. `loom flow draft show` prints the rows and, once the draft has
ended, its summary.

## The developers' git guard and turn caps

The `flow:habits` skill's git rules are backed by a hook. Claude ignores
`hooks` in a plugin agent, so the guard is loom's: every Claude session loom
launches with flow runs `loom flow guard` before each Bash, Write and Edit
call, and for the agents `lib/guarded-agents.txt` lists it runs
`lib/git_guard.py` on the call (`--drafter` for the drafter, `--manager` for the
manager). It exits 2, which
blocks the call and hands the agent the reason,
when a command is `git reset`, `rebase`, `stash`, `clean`, `checkout`,
`switch`, `restore` or `push`; a commit with `--amend`, `-a` or no
`-- <paths>`; or an add of `-A`, `-u`, `.` or a directory. Heredoc commit
messages are skipped. A guard that can't run (no flow root, no `python3`, a
crash) blocks a guarded agent's call too, and `loom flow conf doctor` checks
the guard before a run. Its tests run in `flow/lib/test.sh`.

The `flow:drafter`'s frontmatter runs the same guard with `--drafter`, on Bash,
Write and Edit: only read-only git gets through, and Write and Edit only under
the drafts directory flowconf names for the worktree (the profile's
`paths.drafts`, `.flow/drafts` by default). A write whose directory can't be
told, outside a worktree or under a profile flowconf refuses, is blocked. A
Bash redirect could still write anywhere; the drafter's definition forbids it.

The `flow:manager`, the run engine's judge, runs under `--manager`: its Bash
calls are held to the same read-only git, and its Write and Edit only to the
file the environment variable `LOOM_FLOW_PLAN` names (the plan being run),
symlinks resolved, and to nothing when the variable is unset or empty. Anything
else it changed, a Bash redirect included, the engine finds in the worktree
afterwards.

The guard is a session-level hook loom writes into each launch's settings,
not an agent's frontmatter hook, so it runs in any folder, workspace trust or
not.

`maxTurns` caps each developer: 120 for `flow:junior-dev`, 250 for
`flow:intermediate-dev`, 400 for `flow:senior-dev`. These are first guesses. At the cap
the agent stops with `TURN_CAP`, and the engine resumes an intermediate once,
or moves a junior story to `flow:intermediate-dev`.
`flow/lib/check-agents.sh` fails a definition that edits files without a cap,
or that `lib/guarded-agents.txt` doesn't list.

## The developers share one preloaded skill

`flow:junior-dev`, `flow:intermediate-dev` and `flow:senior-dev` take their binding habits
from `the flow:habits skill`, which each lists under
`skills:`: how to work from the plan (its code is the spec, every deviation is
listed, a decision outside the lane is asked) and the repo habits (the
prefix, the shared index, report delivery). Claude Code injects a preloaded
skill's full text at startup, so the habits cost no tool call and can't be
skipped the way a "read this doc first" pointer can. Each body keeps only its
lane: which decisions are its own. Edit the habits in the skill, once. If the
preload ever fails, each body tells its agent to Read the skill file before
anything else.

The harness skips a preloaded skill that is missing or sets
`disable-model-invocation: true` with only a debug-log warning, so
`flow/lib/check-agents.sh` fails both. The skill's description sits in every
session's skill listing — Claude Code has no preload-only setting — so it says
not to invoke it directly, and `user-invocable: false` keeps it out of the `/`
menu.

## Test an edited definition from a later turn

An edited agent definition reaches dispatches from the next user turn, not
the turn that made the edit, so `flow/lib/check-agents.sh` is the only check an
edit gets in that turn. To see what an agent actually starts with, dispatch it
from a later turn with a no-tools probe that asks it to quote a line only the
new version has. A session runs the copy of the plugin its launch was given,
so an edit in loom's `flow/` reaches it only once a build with the edit
relaunches it.

## Every agent chooses its prompt-cache lifetime

Claude Code gives a subagent's requests a five-minute prompt cache, even on a
subscription; only the main conversation gets an hour by default. When an
agent pauses longer than that — `flow:verifier` sitting through a gate, or
an agent waiting on the owner's answer — its next request processes its whole
context again at the full input price. Every definition therefore chooses
`experimental.cacheTtl`, and `flow/lib/check-agents.sh` fails one that sets
nothing, so the choice stays explicit. The hour has a price: a one-hour cache
write costs twice the base input rate, against 1.25 times for five minutes, so
an agent that never pauses for five minutes pays more for nothing. `flow:glance`,
`flow:recon`, `flow:premise-check`, `flow:story-reviewer`, `flow:code-quality-reviewer`,
`flow:intermediate-dev`, `flow:spec-reviewer`, `flow:drafter` and `flow:doc-writer` set `5m`;
`flow:senior-dev`, `flow:verifier`, `flow:junior-dev` and `flow:manager` set `1h`. The cost of `5m` is a cold
resume: an agent resumed after five minutes idle writes its whole context
again, which a `flow:drafter` seldom pays, since every fix job goes to a fresh
one, except when a NEEDS_CONTEXT answer waits on the owner.
`/flow:retro` measures both from the run records, and loom's `flow/PROVENANCE.md`
records each change to a lifetime.

Claude Code ignores `1h` while the subscription is drawing on usage credits,
and the `subagentPromptCacheTtl` setting (or
`CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL`) overrides every definition at once.

## A command that outlives its timeout wakes its agent later

A Bash call that runs past its timeout (two minutes unless the call sets one,
ten at most) isn't killed. Claude Code moves it to the background ("Command
did not complete within its 120s timeout and was moved to the background")
and wakes the agent when it ends, even after the agent has reported. That wake
re-reads the agent's whole context, and writes it all again if the cache has
expired. So every agent searches only the repo and its dependency sources
(for Cargo, `cargo metadata --format-version 1 --offline`, run with the
profile's prefix, gives each dependency's `manifest_path`), gives a long build
a timeout it fits in, and doesn't report while anything it started is still
running.

## An agent waits inside its turn

Claude Code makes an agent hand back when its turn ends with none of its own
agents running and no background command of its own ("[handback-send-enforce]
Your report has not been delivered"), and an agent that has ended its turn to
wait for a background command counts as not running. A dispatcher whose only
agent out is a verifier waiting that way is made to hand back mid-run.

So the verifier and the developers wait in bounded foreground calls: the
verifier through `loom flow gates wait`, a developer through `loom flow wait`
for any step that can take more than a few minutes.
`start <name> -- <command>` queues the command in loom's work queue and prints
its job ID, and `wait <name>`, a foreground call that blocks for at most 170
seconds inside a 600000 ms Bash timeout, prints `done <name> exit <status>`
when the job ends, `running <name>: job <N> …` with where it stands when it
should be called again, or `lost <name>: …` for a job that ended without an
exit of its own. Each call copies what the job's output gained to
`<state>/agent-wait/<name>.log`, and `wait --job <N>` follows a job queued any
other way. That also keeps a step alive past the Bash tool's ten-minute
ceiling. The wait stays under three minutes because Claude Code 2.1.316 moves
a background subagent's foreground Bash call to the background once it has
run 180 seconds, a cap set on Anthropic's side: in the 2026-11-03 retro's runs
it moved 717 waits of 540 seconds, and each moved wait left a process that
later woke its agent with a notification.

Every step is a job, never a process beside the queue: on 2026-11-05, 103 of
one repo's 169 steps ran detached on cores and memory the queue counted as
free, and their compiles landed in the shared sccache server, outside every
job. `start` refuses a poll, `sleep` or a shell loop around `sleep`, since a
queued poll holds a claim doing nothing (six did that day): wait on the step
it watches. It refuses a `loom …` command too, which is already a job to wait
on with `--job <N>`.

## Effort is inherited when unpinned

An agent definition with no `effort:` key inherits the **session's** effort, not
a cheap default. A mechanical agent dispatched from an xhigh session runs at
xhigh, quietly erasing the cost saving that justified routing to it. Every
definition pins effort explicitly; keep it that way when adding another.
`flow/lib/check-agents.sh` reports the live number of definitions on every run, so
don't write a count of the roster in prose.
