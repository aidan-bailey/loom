# Flow's steering moves into loom's superpowers

**Date:** 2026-12-02. **Size:** a small change (every decision below was made
in the conversation; the work is mostly moving text). **Builds on:**
`docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md`.

## Intent

Flow steers superpowers' design skills from two places that load whether or
not a design is under way: the flow fragment of the loom context
(`session/loom_context_flow.md`, in every turn's system prompt and every
subagent's brief) and the 76 KB dispatch guide, which the design session must
go and read. Loom now ships its own copy of superpowers, loaded exactly when
flow is on, so the steering moves into the skills it steers and loads only
when they run.

## Goals, non-goals, anti-goals

- Goals: brainstorming and writing-plans carry flow's steering at the step it
  applies to; the design session reads a small guide of its own instead of
  sections of `dispatch.md`; the flow fragment keeps only what is general to
  flow; one builder check agent.
- Non-goals: no change to what flow does (Supervised's steps, the skeleton
  format, story forms, `check-plan`, the engines); no change to the other
  skills; no rewording of upstream text outside the lines this adds.
- Anti-goals: Supervised offered in a repo with no flow profile; the design
  session's procedure written in two places; the fragment growing.

## Constraints

- Every SKILL.md fits Claude Code's compaction re-attach (20,000 characters;
  brainstorming is at 15,474, writing-plans at 10,634), so the procedure goes
  in a guide the skill reads on use, not in the skill.
- `flow/superpowers/` changes only mechanically, each change listed in
  `flow/superpowers/UPSTREAM.md`.
- `${CLAUDE_PLUGIN_ROOT}` is substituted only in a SKILL.md body; `loom flow
  path FILE` prints a file of this session's flow plugin and refuses one
  outside it.
- `loom flow` outside a session writes the flow plugin without superpowers
  (`flow.WriteTools`), so nothing in `flow/plugin/` may depend on a file in
  `flow/superpowers/`. Loom's copy depending on flow is safe: it loads only
  beside flow.
- Agent pins are the owner's: `cacheTtl: 5m` on `superpowers:builder-check`
  is the owner's instruction of 2026-12-02.

## Approaches

- A. Move the design-session procedure into the superpowers copy
  (`writing-plans/references/supervised.md`). Loads on use, but flow's
  guide and `check-plan`'s formats would depend on the superpowers copy,
  which `loom flow` outside a session doesn't write.
- B. Point the skills at sections of `dispatch.md`. Smallest change, but the
  design session still searches a 76 KB file.
- **C. Split within flow, then point (the owner's pick).** The design
  session's sections leave `dispatch.md` for a guide of their own in
  `flow/plugin/docs/`; the skills point at it. Small read on use, flow keeps
  its formats beside the code that checks them, the copy stays thin.

## Decisions

1. **`flow/plugin/docs/design-session.md`** (new) takes, from `dispatch.md`:
   the execution choice (the offer, the size-based recommendation, why the
   design stage and the run start from fresh sessions, the design session's
   four Supervised steps), "The skeleton", "Story forms", "Epics",
   "Dispatching during a brainstorm" and "The builder check".
   `dispatch.md` keeps the plan shape a `/flow:run` plan needs, the tiers,
   the draft and run engines, drafting onward and the roster, and its links
   into the moved sections point at the new file.
2. **brainstorming** gains, unconditionally (flow's agents always load with
   loom's copy): mid-design lookups go to `flow:recon` (a premise the design
   rests on) or `flow:glance` (a lookup), never Explore and never a
   developer; a spike stays in the scratchpad, uncommitted, and a plan is
   drafted from the spec, never from the spike.
3. **writing-plans** gains a flow branch, taken only where `loom flow conf
   status` names a profile and the repo's CLAUDE.md defines no supervised
   option of its own: it asks for the approach before it writes anything,
   offering **Supervised** beside Subagent-driven and Native (Supervised's
   description as the fragment words it today), recommending Native for a
   small change and Supervised for a project. On Supervised it reads
   `design-session.md` (`loom flow path docs/design-session.md`) and follows
   it instead of writing a plan; a small change first gets the full design
   and its builder check. Elsewhere writing-plans is unchanged.
4. **One builder check.** `superpowers:builder-check` stays and gains
   `cacheTtl: 5m`; `flow/plugin/agents/builder-check.md` is deleted, with its
   PROVENANCE section and row, its routing-table row and the agent counts
   (16 → 15 in `flow/README.md` and `flow/CLAUDE.md`). `agent_costs.py`
   prices both `superpowers:builder-check` and `flow:builder-check` as the
   builder check, so past design sessions still count.
5. **The flow fragment** keeps: the flow plugin and its pinned agents, that
   `/flow:*` commands are the owner's to type, that `/flow:run` also runs a
   hand-written plan `check-plan` passes, and the dispatch guide's path. The
   builder check, Supervised, skeleton, Form, estimate, epic and spike text
   leaves it.
6. **Guards and docs.** `TestLoomContext_TheFlowFragmentNamesTheApproaches`
   is rewritten for what the fragment keeps and pins that the moved steering
   is gone; a superpowers test pins writing-plans' Supervised, `loom flow
   conf status` and `design-session.md`, brainstorming's `flow:recon` and
   `flow:glance`, and the builder check's cache pin; `agent_costs_test.py`
   covers the new name; `UPSTREAM.md` lists the change as specialisation 12;
   `docs/claude/updating-superpowers.md`'s table points at the new homes.

## Left to the builder

The exact wording of the added lines and where they sit in each skill;
where the seams fall when sentences straddle a moved section; the new
tests' names.
