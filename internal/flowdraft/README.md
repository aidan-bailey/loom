# internal/flowdraft

The draft engine of the flow pipeline's part 2 (spec `docs/superpowers/specs/2026-11-25-flow-pipeline-design.md`, §9 to §14 and the part's settlements P1 to P12). It does what `/flow:draft`'s manager session did by hand: one drafter a story, the skeleton review, the settlement of the names contract, the join and checks, the seams and risk reviews, the fix round and the commit, asking the headless manager each judgement before it parks the draft for the owner. This package so far holds the ground the procedure stands on; `Run` follows.

## The model

- **The state** (`State`) lives at `<state>/drafts/<id>.json`, written whole by `Save` and read by `Load`. It embeds `flowcore.Common` (the id, status, plan, spec, base, memo, open question, answers, phase and notes, with the run state's keys), and adds the drafts directory, the skeleton's part and budget, the stories (`Story`, with a derived `Row`), the findings, the summary and the Design stage line.
- **Findings.** `State.Findings` holds every finding by id: `K<n>` a skeleton finding, `P<n>` a premise row, `M<n>` a seams finding, `R<story>.<n>` a review finding, `F<n>` an amendment's `FIX:` line. `addFinding` is the one allocator and `findingByID` the lookup. A finding's `State` is `open`, `closed`, `fixed`, `unapplied`, `wave` or `accepted`.
