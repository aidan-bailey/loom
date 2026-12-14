# Uncommitted-only diff mode Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `GET /api/v1/sessions/{id}/diff?against=head` answers the worktree, untracked files included, against the session branch's head; without the parameter it answers as today.

**Architecture:** A `git.DiffAgainst` value travels from the route's query through `Core.ReadDiff`, `Instance.ReadPatch` and `GitWorktree.ReviewPatch`, which diffs the worktree on the probe's private index against either the base commit or the exact tip it read first. `git.Patch` and the route's answer gain `against`.

**Tech Stack:** Go, git CLI, loom's generated rpc wire and web API.

**Spec:** `docs/superpowers/specs/2026-12-14-uncommitted-diff-mode-design.md`

## Global Constraints

- `against` is `base` (the default, when absent or empty) or `head`; any other value is 400.
- Head mode diffs against the SHA `BranchTip` returned, never `HEAD`; head mode needs no base commit.
- `base` in the answer is the session's base commit in both modes.
- The limits stay `SplitPatch`'s: 1 MiB of lines, 5,000 lines a file, 2,000 bytes a line, and the `omitted` mark.
- `rpc.Protocol` stays 3 (an optional field is compatible, `core/rpc/rpc.go`).
- Every diff command runs through `prepareProbe` and `runGitCore` on the private index (`session/git/CLAUDE.md`).
- Never edit `core/rpc/methods_gen.go`, `docs/specs/protocol.md`, `docs/specs/web-api.md`, `gen.ts` or `internal/web/api.fields` by hand: `go generate ./core/rpc`, `go test ./core/rpc -run TestProtocolReference -update`, `go generate ./internal/web`.
- Heavy commands (`go test`, `go vet`, `go generate` that compiles) run through `loom job run`/`loom job submit`.

## Review Focus

- The agent commits between the head read and the diff: the new commit's files show in the patch, on top of the `head` reported (Task 1, `TestReviewPatch_HeadModeDiffsAgainstTheTipItRead`).
- Untracked and staged-but-uncommitted files in head mode show as added or modified (Task 1, `TestPatch_HeadModeIsWhatIsNotCommitted`).
- A worktree with nothing uncommitted in head mode answers `files: []`, never null (Task 2, `TestAPI_DiffAgainstHeadIsWhatIsNotCommitted`'s clean case).
- A misspelt `against` (`HEAD`, `tip`) is 400 and reaches no model (Task 2, `TestAPI_DiffAgainstAnythingElseIs400`).
- An old client with no `against` gets today's answer plus `"against": "base"` (Task 2, the updated `TestAPI_DiffIsTheWorktreesPatch`).

---

### Task 1: Diff against the head, from git to core

**Files:**
- Modify: `session/git/patch.go` (the type, `Patch.Against`, `ReviewPatch`)
- Modify: `session/patch.go` (`ReadPatch`)
- Modify: `core/iface.go:114`, `core/loop_core.go:124`, `core/reads.go:142-162`
- Regenerate: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`
- Modify (callers): `internal/web/reads.go:317` (pass `""` for now), `internal/web/integration_test.go:1018`, `core/requests_test.go:501-516`, `core/reads_test.go:172`
- Test: `session/git/patch_test.go`, `session/patch_test.go`, `core/reads_test.go`

**Interfaces:**
- Produces:
  - `type DiffAgainst string` in `session/git`, with `AgainstBase DiffAgainst = "base"` and `AgainstHead DiffAgainst = "head"`; `""` reads as `AgainstBase`.
  - `git.Patch.Against DiffAgainst`, always `AgainstBase` or `AgainstHead` once read.
  - `func (g *GitWorktree) ReviewPatch(against DiffAgainst) (head, text string, err error)`; an unknown `against` is an error `against %q: want base or head`, before any git runs.
  - `func (i *Instance) ReadPatch(against git.DiffAgainst) (git.Patch, error)`.
  - `Core.ReadDiff(id InstanceID, against git.DiffAgainst, req ReqID)`.
- `GitWorktree.Patch()` keeps its signature and meaning (against the base); both it and head mode go through one unexported helper taking the commit to diff against.

- [ ] **Step 1: Write the failing git tests** in `session/git/patch_test.go`:
  - `TestPatch_HeadModeIsWhatIsNotCommitted`: repo from `patchRepo` with `a.txt`, `b.txt`; commit a change to `a.txt`; then stage a change to `b.txt` (`git add`), leave an unstaged change to `a.txt`, and write untracked `new.txt`. `ReviewPatch(AgainstHead)` → head equals `revParse(…, "refs/heads/main")`; split files are exactly `a.txt` (M, the unstaged line only: `Added == 1`), `b.txt` (M), `new.txt` (A). `ReviewPatch(AgainstBase)` on the same tree still holds `a.txt` with both the committed and the unstaged lines (`Added == 2`).
  - `TestReviewPatch_HeadModeDiffsAgainstTheTipItRead`: as `TestReviewPatch_ReadsTheTipBeforeTheDiff` with `committingRunner`, calling `ReviewPatch(AgainstHead)`: head equals `base`, and `late.txt` is in the split patch with `Status == StatusAdded`.
  - `TestReviewPatch_HeadModeNeedsNoBase`: a worktree built with base `""`, one uncommitted change: `ReviewPatch(AgainstHead)` succeeds with that file.
  - `TestReviewPatch_RefusesAnUnknownAgainst`: `ReviewPatch("tip")` errors `against "tip": want base or head`.
  - Update `TestReviewPatch_ReadsTheTipBeforeTheDiff` and `TestReviewPatch_IsTheBranchsTipAndThePatch` to call `ReviewPatch(AgainstBase)`.

- [ ] **Step 2: Run them to verify they fail to compile**

Run: `loom job run -d "git patch tests" -- go test ./session/git -run 'TestPatch_|TestReviewPatch_'` (with `CGO_ENABLED=0` in the env)
Expected: FAIL, `undefined: AgainstHead`.

- [ ] **Step 3: Implement the type, `Patch.Against` and `ReviewPatch(against)` in `session/git/patch.go`**, updating the doc comments on `Patch` and `ReviewPatch` to say head mode diffs against the tip it read.

- [ ] **Step 4: Thread it up:** `Instance.ReadPatch(against)` sets `Against` (normalised) beside `Base` and `Head`; `Core.ReadDiff(id, against, req)` in `core/iface.go` (extend the reads' comment: `Diff (Instance.ReadPatch, against the base commit or the branch's head)`), `core/loop_core.go`, `core/reads.go` (`readDiffJob(inst, against)`); then `go generate ./core/rpc` and `go test ./core/rpc -run TestProtocolReference -update`. Callers pass `""` (web, for now) or `git.AgainstBase`.

- [ ] **Step 5: Write the session and core tests:**
  - `session/patch_test.go` `TestReadPatch_AgainstHeadKeepsTheBaseAndSaysWhichItIs`: `patchRepo`, commit, then change `a.txt` again: `ReadPatch(git.AgainstHead)` → `Base == base`, `Head == gitHead`, `Against == git.AgainstHead`, one file with `Added == 1`. Existing `ReadPatch()` calls become `ReadPatch("")` and assert `Against == git.AgainstBase` in `TestReadPatch_LeavesTheCachedDiffAlone`.
  - `core/reads_test.go` `TestReadDiff_RepliesWithTheWorktreesPatch` passes `""` and asserts `Diff.Against == git.AgainstBase`; add `TestReadDiff_AgainstHeadRepliesWithWhatIsNotCommitted` using `worktreeInst` (which leaves `f` modified, uncommitted, as `x\ntwo\n`): commit `f` in the tree, write it as `x\ntwo\nthree\n`, then `ReadDiff(id, git.AgainstHead, 4)` replies with `Diff.Against == git.AgainstHead`, `Diff.Base == base`, `Diff.Head` the tree's tip, and one file `f` with `Added == 1`, `Removed == 0`.

- [ ] **Step 6: Run the packages**

Run: `loom job run -d "diff mode task 1" -- go test ./session/git ./session ./core/... ./internal/web` (CGO_ENABLED=0)
Expected: PASS.

- [ ] **Step 7: Commit** `[ADEVT-1162] feat(git,core,rpc): read a session's diff against its branch's head`.

### Task 2: The route's `against`

**Files:**
- Modify: `internal/web/reads.go` (`patchJSON.Against`, `diffParams`, `readDiff`), `internal/web/unions.go:128` (`diffAgainst`), `internal/web/routes.go:348` (the type parameter and the doc)
- Regenerate: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields` (`go generate ./internal/web`)
- Test: `internal/web/reads_test.go`, `internal/web/routes_test.go:781`

**Interfaces:**
- Consumes: `git.DiffAgainst`, `git.AgainstBase`, `git.AgainstHead`, `Core.ReadDiff(id, against, req)`, `git.Patch.Against` (Task 1).
- Produces: `type diffAgainst string` (union `DiffAgainst`: `"base"`, `"head"`, `""`); `type diffParams struct { Against diffAgainst \`query:"against"\` }`; `patchJSON.Against diffAgainst \`json:"against"\`` between `head` and `files`.

- [ ] **Step 1: Write the failing route tests** in `internal/web/reads_test.go`:
  - `TestAPI_DiffIsTheWorktreesPatch`: the JSON gains `"against": "base"`.
  - `TestAPI_DiffAgainstHeadIsWhatIsNotCommitted`: from `apiOnBranch` (committed `landed.txt`), write an untracked `wip.txt` in the session's worktree; `…/diff?against=head` → `against == "head"`, `head == tip`, `base` the base commit, files exactly `wip.txt` (`A`); `?against=base` holds both `landed.txt` and `wip.txt`. A second session from `apiOnBranch` with nothing uncommitted answers `"files": []` for `?against=head` (check the raw body, not only the decoded slice).
  - `TestAPI_DiffAgainstAnythingElseIs400`: for `HEAD`, `tip`, `Base`: status 400, `apiErrorOf` is `against "<v>": want base or head`, and `env.loop.JobsForTest()` is empty.
  - `routes_test.go:781`: the diff row's query type becomes `reflect.TypeFor[diffParams]()`.

- [ ] **Step 2: Run them to verify they fail**

Run: `loom job run -d "web diff tests" -- go test ./internal/web -run 'TestAPI_Diff|TestRoutes_TheReadRoutes'` (CGO_ENABLED=0)
Expected: FAIL (no `against` in the answer; the 400 cases answer 200).

- [ ] **Step 3: Implement:** `readDiff(c *call, p diffParams)` refuses an unknown value with `&statusError{http.StatusBadRequest, …}` before `c.readSession()`'s read is sent, maps `""`/`base`/`head` to `git.DiffAgainst`, and `patchOf` copies `Against`. Add `diffAgainst` to `unions()`. Route doc in `routes.go`:

  "The session's worktree diff: `{base, head, against, files}`. `against` is `base` (the default) for the worktree against the session's base commit, committed and uncommitted together, or `head` for only what is not committed, untracked files included, against the commit `head` names; any other value is 400. `base` is the session's base commit in both, and `head` the full SHA of the session branch's tip, read before the diff. A loom whose answer has no `against` ignored the parameter and diffed against the base. A file is `{path, old_path, status, binary, added, removed, hunks, omitted}`. A diff keeps at most 1 MiB of lines, 5,000 lines a file and 2,000 bytes a line; `omitted` is `lines` or `budget` when a file's hunks were dropped."

  Then `go generate ./internal/web`.

- [ ] **Step 4: Run the gates**

Run: `loom job run -d "diff mode gates" -- sh -c 'CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go vet ./...'`, then `loom job run -d "diff mode race" -- sh -c 'CC=clang CGO_ENABLED=1 go test -race ./session/... ./core/... ./internal/web/...'`; `gofmt -l` on the changed files.
Expected: PASS, no gofmt output.

- [ ] **Step 5: Commit** `[ADEVT-1162] feat(web): GET …/diff?against=head answers only what is not committed`.
