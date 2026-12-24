# The Flow Stub Plan

**Goal:** Write the greeting file the flow stub's test looks for.

**Architecture:** One file, `flowstub/hello.txt`, holding one line.

**Tech Stack:** A text file.

**Spec:** `docs/spec.md`

**Budget:** draft $5; run $10 (estimate 2026-11-30)

## Global Constraints

None.

## Review Focus

None.

## Names contract

- The greeting file holds the line hello from the flow stub.

## Stories

- **Story 1** — Write the greeting file.

  Writes the greeting file the stub's story is about.

  - **Developer:** junior-dev
  - **Files:** `flowstub/hello.txt`
  - **Interfaces:** none
  - **Verify:** `test -f flowstub/hello.txt`
  - **Review:** light
  - **Form:** brief
  - **Reading:** `docs/spec.md`

<!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->
