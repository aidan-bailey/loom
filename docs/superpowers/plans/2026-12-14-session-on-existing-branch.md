# Start a session on an existing branch: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `POST /api/v1/sessions` takes an optional existing `branch`, local or on origin, checked and refused up front. Every new session on an existing branch is based where that branch leaves the workspace's base, so its diff is the whole branch and `land` accepts it.

**Architecture:** Three layers.
- `session/git` gives a new session on an existing branch the merge-base as its base commit (Task 1).
- A new `session/git` helper, `PrepareBranch`, fetches origin's copy, refuses what can't be started on and fast-forwards a stale local copy (Task 2).
- The web create handler calls the helper, maps its refusals to statuses and passes `NewInstance.Branch` to the model, which already starts sessions on existing branches (Task 3).

**Tech Stack:** Go, git CLI through `internalexec.GitCommand`, testify.

**Spec:** `docs/superpowers/specs/2026-12-14-session-on-existing-branch-design.md`

## Global Constraints

- Every git subprocess goes through `internalexec.GitCommand`: in `session/git`, through `runGitOutput`, `runGitCombined` or a `GitWorktree` runner. Failures are classified by git's English stderr only on such commands.
- The response never carries git's own output (a remote URL can hold a credential). The full error goes to `log.For("git")` or `log.For("web")`.
- The web JSON only grows. Add `branch` to `createBody`, then regenerate `gen.ts`, `docs/specs/web-api.md` and `internal/web/api.fields` with `go generate ./internal/web`. Never edit them by hand.
- Statuses: invalid name or no such branch 400; the base branch, checked out elsewhere, diverged or an unresolvable base 409; a failed fetch 502.
- Heavy commands (tests, `go vet`, `go generate`) run through `loom job run` / `loom job submit`.
- Commits: `[ADEVT-1138]` prefix, conventional type and scope, staged and committed by explicit path. Use `gofmt -l` on the touched files, never `gofmt -w .`.

## Review Focus

1. **A caller sends the remote-tracking name (`origin/feat`) instead of `feat`.** Expect 400 `branch: no such branch locally or on origin`, never a session on a branch called `origin/feat`. Task 3's refusal table carries the case.
2. **A branch deleted on origin, whose stale `refs/remotes/origin/<b>` is still in the clone, with no local copy.** Expect 400 not found, not a session tracking a dead ref. Task 2 test `TestPrepareBranch_AStaleRemoteTrackingRefOfABranchOriginDeletedIsNotFound`.
3. **A repository with no `origin` remote and a local branch.** Expect it to start with no network call. Task 2 test `TestPrepareBranch_WithNoOriginTheLocalBranchIsUsed`.
4. **A fetch that fails against a URL holding a credential.** Expect a 502 whose body doesn't contain the URL. Task 3's refusal table asserts it.
5. **A branch checked out in the repository's own checkout**, not a session's worktree. Expect a 409 naming that path. Task 2 test `TestPrepareBranch_RefusesABranchCheckedOutAnywhere`, covering both kinds of worktree.

---

### Task 1: The base commit of a new session on an existing branch

**Files:**
- Modify: `session/git/worktree.go` (`NewGitWorktreeFromBranchWithRunner`: set `forNewSession: true`)
- Modify: `session/git/worktree_ops.go` (`Setup` passes `newSession` to `setupFromExistingBranch`; the new base)
- Modify: `session/git/land.go` (extract a free `isAncestorIn` for Task 2; the method calls it)
- Test: `session/git/existing_branch_base_test.go` (new)
- Modify: `session/README.md` (the "Base commit" bullet, line 177), `USAGE.md` (lines 508 and 1845)

**Interfaces:**
- Produces: `func (g *GitWorktree) existingBranchBase() (string, error)`. It returns the base commit for a new session's first Setup on an existing branch, run in the worktree after `worktree add`.
- Produces: `func isAncestorIn(repoPath, ancestor, descendant string, r CommandRunner) (bool, error)`. Same answers as `(*GitWorktree).isAncestor`: exit 1 means false; any other failure is an error.
- Produces: `func setupFromExistingBranch(newSession bool) error`, whose signature changes. Every caller in `Setup` passes the `newSession` it took.

- [ ] **Step 1: Write the failing tests** in `session/git/existing_branch_base_test.go`. Each test builds its worktree with `NewGitWorktreeFromBranchWithRunner(repo, branch, "s", t.TempDir(), nil)` and calls `Setup()`.

```go
func TestSetup_ANewSessionOnAnExistingBranchIsBasedWhereItLeavesTheBase(t *testing.T)
// repo := newRepo(t, "main"); fork := revParse(t, repo, "HEAD")
// runGit(t, repo, "branch", "feat"); commit twice on feat (via a scratch `git worktree add`, removed after);
// commitFile on main once more.
// assert.Equal(t, fork, g.GetBaseCommitSHA())   // not feat's tip, not main's tip

func TestSetup_AnOriginOnlyBranchIsBasedWhereItLeavesTheBase(t *testing.T)
// clone := newClone(t, "main", "feat")   // feat only on origin
// assert.Equal(t, revParse(t, clone, "main"), g.GetBaseCommitSHA())
// assert.NotEqual(t, revParse(t, clone, "refs/remotes/origin/feat"), g.GetBaseCommitSHA())

func TestSetup_ABranchWithNoCommonHistoryIsBasedAtItsTip(t *testing.T)
// repo := newRepo(t, "main"); runGit "checkout --orphan lone", commitFile, "checkout main"
// assert.Equal(t, revParse(t, repo, "lone"), g.GetBaseCommitSHA())

func TestSetup_AnExistingBranchWhoseBaseCannotBeResolvedFailsTheStart(t *testing.T)
// writeConfig(t, configDir, `{"base_branch":"nope"}`); Setup()
// require.Error; assert.Contains(err.Error(), `configured base branch "nope" not found`)

func TestSetup_ARebuildOfAnExistingBranchKeepsItsStoredBase(t *testing.T)
// NewGitWorktreeFromStorage(repo, freshPath, "s", "feat", stored, true, configDir); Setup()
// assert.Equal(t, stored, g.GetBaseCommitSHA())   // stored = main's first commit, not the merge-base

func TestLand_LandsASessionStartedOnABranchWithUnmergedCommits(t *testing.T)
// repo main + feat with one commit; NewGitWorktreeFromBranch… Setup(); got, err := g.Land("")
// require.NoError; assert.Equal(t, Landing{Base: "main", Head: revParse(t, repo, "feat")}, got)

func TestCleanup_KeepsTheExistingBranchASessionStartedOn(t *testing.T)
// both a local feat and an origin-only feat (newClone): Setup(); Cleanup()
// assert.True(t, localBranchExists(t, repo, "feat"))
```

- [ ] **Step 2: Run them to verify they fail**

Run: `loom job run -d "ADEVT-1138 task 1 red" -- env CGO_ENABLED=0 go test ./session/git/ -run 'TestSetup_ANewSessionOnAnExisting|TestSetup_AnOriginOnly|TestSetup_ABranchWithNoCommon|TestSetup_AnExistingBranchWhoseBase|TestSetup_ARebuildOfAnExisting|TestLand_LandsASessionStarted|TestCleanup_KeepsTheExistingBranch'`
Expected: the base, land and unresolvable-base tests FAIL. The base is the tip, land says `not cut from main`, and Setup succeeds. The rebuild and cleanup tests may already pass: they pin behaviour that must not change.

- [ ] **Step 3: Implement.**
  - **The mark.** `NewGitWorktreeFromBranchWithRunner` sets `forNewSession: true`. It is only called at a session's first start (`Instance.Start` with `selectedBranch`).
  - **The base.** In `setupFromExistingBranch(newSession)`, a new session replaces `EnsureBaseCommit` with `existingBranchBase()`.
    - `existingBranchBase` reads the worktree's `HEAD` and the base tip from `ResolveBaseCommit(g.repoPath, config.LoadConfigFrom(g.configDir).GetBaseBranch(), g.runner)`, then runs `merge-base <head> <baseTip>`.
    - Exit 0 gives the merge-base. Exit 1 with empty output gives `HEAD`, since the branch shares no history with the base. Anything else, including a `ResolveBaseCommit` error, is an error that names the branch.
  - **Rebuilds.** A rebuild (`newSession` false) keeps `EnsureBaseCommit` as it is.
  - **The helper for Task 2.** Extract `isAncestorIn` from `isAncestor`.

- [ ] **Step 4: Run the tests to verify they pass, then the package**

Run: `loom job run -d "ADEVT-1138 task 1" -- env CGO_ENABLED=0 go test ./session/git/ ./session/`
Expected: PASS. A failing existing test that asserted the tip as an existing branch's base is a behaviour the spec changes: update its expectation and say so in the commit.

- [ ] **Step 5: Docs.**
  - `session/README.md:177`: add one sentence. A new session on an existing branch takes `git merge-base` of the branch and the base as its base commit; a branch with no common history keeps its tip; a rebuild keeps its stored base.
  - `USAGE.md:508`: the diff of a session on an existing branch is everything that branch adds to the base.
  - `USAGE.md:1845`: the base branch setting also sets that diff's baseline and what Land compares.

- [ ] **Step 6: Commit**

```bash
gofmt -l session/git/worktree.go session/git/worktree_ops.go session/git/land.go session/git/existing_branch_base_test.go
git add session/git/worktree.go session/git/worktree_ops.go session/git/land.go session/git/existing_branch_base_test.go session/README.md USAGE.md
git commit -m "[ADEVT-1138] feat(git): base a session on an existing branch where it leaves the base" -- session/git/worktree.go session/git/worktree_ops.go session/git/land.go session/git/existing_branch_base_test.go session/README.md USAGE.md
```

---

### Task 2: `PrepareBranch`, the checks before a session starts on an existing branch

**Files:**
- Create: `session/git/prepare_branch.go`
- Test: `session/git/prepare_branch_test.go`

**Interfaces:**
- Consumes: `isAncestorIn` (Task 1), `FetchBranch`, `ResolveBaseCommit`, `runGitOutput`, `resolveRef`.
- Produces:

```go
// BranchRefusalKind says which check refused a branch.
type BranchRefusalKind int

const (
	BranchInvalid         BranchRefusalKind = iota + 1 // 400
	BranchNotFound                                     // 400
	BranchIsBase                                       // 409
	BranchBaseUnresolved                               // 409
	BranchCheckedOut                                   // 409
	BranchDiverged                                     // 409
	BranchFetchFailed                                  // 502
)

// BranchRefusal is PrepareBranch's refusal: Error() is fit for the caller and
// never holds git's own output.
type BranchRefusal struct {
	Kind BranchRefusalKind
	msg  string
}

func (r *BranchRefusal) Error() string

// PrepareBranch readies branch for a new session in repoPath, whose
// configured base branch is base ("" to detect it): it refuses what a
// session can't start on and fast-forwards a local copy behind origin's. A
// *BranchRefusal is a refusal; any other error is a check that failed.
func PrepareBranch(repoPath, branch, base string, runner CommandRunner) error
```

The messages are exact copy from the spec:

| Kind | `Error()` |
|---|---|
| `BranchInvalid` | `branch: not a valid branch name` |
| `BranchNotFound` | `branch: no such branch locally or on origin` |
| `BranchIsBase` | `branch <b> is the workspace's base branch` |
| `BranchBaseUnresolved` | `branch: the workspace's base branch can't be resolved: <ResolveBaseCommit's error>` |
| `BranchCheckedOut` | `branch <b> is checked out at <path>` |
| `BranchDiverged` | `branch <b> has diverged from origin/<b> (local <sha12>, origin <sha12>)` (`shortSHA`) |
| `BranchFetchFailed` | `branch: the fetch of origin/<b> failed (see serve.log)` |

`ResolveBaseCommit`'s errors are loom's own text, so they can be quoted.

The checks run in this order: local ones first, the network next, then the checked-out check right before the comparison, to keep the window before `update-ref` small.
1. **Name:** a leading `-`, or `check-ref-format refs/heads/<b>` failing → `BranchInvalid`, before any other git command.
2. **Base:** `ResolveBaseCommit(repoPath, base, r)`. An error → `BranchBaseUnresolved`. If the resolved name, with any `origin/` dropped, equals `branch` → `BranchIsBase`. The `HEAD` rung names no branch.
3. **Origin:** origin is present when `git remote` lists `origin`.
   - If present, `FetchBranch`. An error whose text holds `couldn't find remote ref` means origin hasn't got the branch.
   - Any other error is logged (`log.For("git").Warn("prepare_branch.fetch_failed", "branch", b, "err", err)`) and returns `BranchFetchFailed`.
   - When origin hasn't got the branch, or there is no origin, origin's copy is absent, whatever `refs/remotes/origin/<b>` holds.
4. **Local:** `resolveRef(repoPath, "refs/heads/<b>", r)`. Neither copy → `BranchNotFound`.
5. **Checked out:** `worktree list --porcelain`. A block holding `branch refs/heads/<b>` → `BranchCheckedOut` with that block's `worktree` path.
6. **Compare, when both copies exist:**
   - Equal, or origin an ancestor of local: nil.
   - Local an ancestor of origin: `update-ref refs/heads/<b> <origin> <local>`, then nil.
   - Otherwise → `BranchDiverged`.

- [ ] **Step 1: Write the failing tests** in `session/git/prepare_branch_test.go`. Fixtures come from `newRepo`, `newClone` and `pushFromAnotherClone`'s pattern, pushing `feat`.

```go
func TestPrepareBranch_RefusesAnInvalidNameBeforeAnyGit(t *testing.T)
// "-x", "a..b", "": BranchInvalid, with a runner that fails the test if it is called

func TestPrepareBranch_AnOriginOnlyBranchIsFetchedAndLeftForSetupToTrack(t *testing.T)
// newClone(t,"main","feat") then a newer feat pushed from another clone:
// nil; refs/remotes/origin/feat == the pushed tip; no refs/heads/feat yet

func TestPrepareBranch_ALocalCopyBehindOriginIsFastForwarded(t *testing.T)
// local feat at the old tip, origin one commit ahead: nil; refs/heads/feat == origin's tip

func TestPrepareBranch_ALocalCopyAheadOfOriginIsLeftAsItIs(t *testing.T)
// a local commit on feat: nil; refs/heads/feat unchanged

func TestPrepareBranch_RefusesADivergedBranchAndChangesNothing(t *testing.T)
// Kind BranchDiverged; Error() == fmt.Sprintf("branch feat has diverged from origin/feat (local %s, origin %s)", l[:12], o[:12]); refs/heads/feat unchanged

func TestPrepareBranch_RefusesABranchCheckedOutAnywhere(t *testing.T)
// feat in a `git worktree add` tree, and feat checked out in the repo's own checkout:
// Kind BranchCheckedOut; Error() == "branch feat is checked out at " + <that path>

func TestPrepareBranch_RefusesTheBaseBranch(t *testing.T)
// "main" in a clone whose main isn't checked out in a worktree that matters: Kind BranchIsBase;
// and with base "develop" configured, "develop" is refused and "main" is not

func TestPrepareBranch_AnUnresolvableBaseIsRefused(t *testing.T)
// base "nope": Kind BranchBaseUnresolved; Error() contains `configured base branch "nope" not found`

func TestPrepareBranch_AStaleRemoteTrackingRefOfABranchOriginDeletedIsNotFound(t *testing.T)
// newClone(t,"main","feat"); delete feat on origin.git (`git -C origin.git branch -D feat`): Kind BranchNotFound

func TestPrepareBranch_WithNoOriginTheLocalBranchIsUsed(t *testing.T)
// newRepo + local feat, no remote: nil

func TestPrepareBranch_AFailedFetchNamesNoURL(t *testing.T)
// newClone(t,"main","feat"); `git remote set-url origin https://user:s3cret@127.0.0.1:1/x.git`:
// Kind BranchFetchFailed; Error() == "branch: the fetch of origin/feat failed (see serve.log)"; NotContains "s3cret"

func TestPrepareBranch_ANameNowhereIsNotFound(t *testing.T)
// "nope" and "origin/feat" in newClone(t,"main","feat"): Kind BranchNotFound
```

- [ ] **Step 2: Run them to verify they fail**

Run: `loom job run -d "ADEVT-1138 task 2 red" -- env CGO_ENABLED=0 go test ./session/git/ -run TestPrepareBranch`
Expected: a build failure (`undefined: PrepareBranch`).

- [ ] **Step 3: Implement `PrepareBranch` in `session/git/prepare_branch.go`** in the order above, with a one-line doc comment on each exported name.

- [ ] **Step 4: Run them to verify they pass, then the package**

Run: `loom job run -d "ADEVT-1138 task 2" -- env CGO_ENABLED=0 go test ./session/git/ ./internal/exec/`
Expected: PASS. `internal/exec`'s `TestNoRawGitGhExec` covers the new file.

- [ ] **Step 5: Commit**

```bash
gofmt -l session/git/prepare_branch.go session/git/prepare_branch_test.go
git add session/git/prepare_branch.go session/git/prepare_branch_test.go
git commit -m "[ADEVT-1138] feat(git): check, fetch and fast-forward an existing branch before a session starts on it" -- session/git/prepare_branch.go session/git/prepare_branch_test.go
```

---

### Task 3: `branch` on `POST /api/v1/sessions`

**Files:**
- Modify: `internal/web/api.go` (`createBody.Branch`, `createSession`)
- Modify: `internal/web/routes.go:393` (the create route's `doc`)
- Regenerate: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields` (`go generate ./internal/web`)
- Test: `internal/web/api_test.go` (change the `unknown field` case at line 627 from `branch` to `base`; new tests), `internal/web/integration_test.go`
- Modify: `USAGE.md` (the integration API's Create bullet, line 1097)

**Interfaces:**
- Consumes: `git.PrepareBranch`, `*git.BranchRefusal` and its kinds (Task 2), `core.NewInstance.Branch`.
- Produces: `createBody.Branch string` (`json:"branch,omitempty"`).

- [ ] **Step 1: Write the failing tests.**
  - **Fixture.** A helper `gitWorkspace(t, env)` runs `git init -b main`, sets an identity and commits once in the workspace's `RepoPath`. Check that it equals `env.def.Path`. It also gives the clone a bare origin, using `newClone`'s shape, copied as a `web` test helper.

```go
func TestAPI_CreateOnAnExistingBranchHandsTheModelTheBranch(t *testing.T)
// a local feat; env.rb.beforeCreate records the spec; POST {workspace, title: "cont", branch: "feat"}
// 201; spec.Branch == "feat"; spec.BaseRef == ""; and with no branch, spec.Branch == ""

func TestAPI_CreateRefusesABranchItCannotStartOn(t *testing.T)
// table, each asserting status, apiErrorOf == the Task 2 message, and Views unchanged:
// "-x" 400; "nope" 400; "origin/feat" 400; "main" 409; feat checked out by `git worktree add` 409;
// diverged feat 409; origin URL https://user:s3cret@127.0.0.1:1/x.git → 502, and the body NotContains "s3cret"

func TestIntegrationListener_CreatesASessionOnAnExistingBranch(t *testing.T)
// integrationEnv + gitWorkspace, a bearer POST with branch "feat": 201, the session's CreatedBy is the token, spec.Branch == "feat"
```

- [ ] **Step 2: Run them to verify they fail**

Run: `loom job run -d "ADEVT-1138 task 3 red" -- env CGO_ENABLED=0 go test ./internal/web/ -run 'TestAPI_CreateOnAnExistingBranch|TestAPI_CreateRefusesABranch|TestIntegrationListener_CreatesASessionOnAnExistingBranch|TestAPI_CreateRefusesWhatLoomSessionNewRefuses'`
Expected: FAIL with `unknown field "branch"`.

- [ ] **Step 3: Implement.**
  - `createBody` gains `Branch`. In `createSession`, after the `launchOptions` refusal check and before the notice, a non-empty `body.Branch` runs `git.PrepareBranch(ws.RepoPath, body.Branch, ws.Settings.GetBaseBranch(), nil)`.
  - **Mapping refusals.** With `errors.As` to `*git.BranchRefusal`: `BranchInvalid` and `BranchNotFound` → 400; `BranchFetchFailed` → 502; the rest → 409. Each answers with `Error()`.
  - **Any other error** is logged (`log.For("web").Warn("create.branch_check_failed", "err", err)`) and answers a fixed 500, `branch: the check failed (see serve.log)`.
  - `core.NewInstance` gets `Branch: body.Branch`.
  - **The route's `doc`** gains one sentence: an optional `branch` starts the session on that existing branch, local or on origin. Origin's copy is fetched first, and a local copy behind it is fast-forwarded. The doc lists the refusals and their statuses; a session on such a branch keeps it when killed, and its base is where the branch leaves the workspace's base.

- [ ] **Step 4: Regenerate, then run the package**

Run: `loom job run -d "ADEVT-1138 generate" -- go generate ./internal/web`, then `loom job run -d "ADEVT-1138 task 3" -- env CGO_ENABLED=0 go test ./internal/web/`
Expected: PASS, including `TestContract_FieldsOnlyGrow` and `TestContract_GeneratedFilesAreFresh`. `gen.ts` gains `branch?: string` on `CreateBody`.

- [ ] **Step 5: `USAGE.md`, the Create bullet (line 1097).** `branch` names an existing branch, local or on origin, to continue instead of cutting a new one. Origin's copy is fetched first, and a local copy behind it is fast-forwarded. The refusals: 400 for a bad or unknown name; 409 for the base branch, a branch checked out in another worktree or a diverged copy; 502 for a failed fetch. `kill` keeps the branch, and the diff and `land` compare it with the workspace's base.

- [ ] **Step 6: Commit**

```bash
gofmt -l internal/web/api.go internal/web/routes.go internal/web/api_test.go internal/web/integration_test.go
git add internal/web/api.go internal/web/routes.go internal/web/api_test.go internal/web/integration_test.go internal/web/ui/src/api/gen.ts docs/specs/web-api.md internal/web/api.fields USAGE.md
git commit -m "[ADEVT-1138] feat(web): start an API session on an existing branch" -- internal/web/api.go internal/web/routes.go internal/web/api_test.go internal/web/integration_test.go internal/web/ui/src/api/gen.ts docs/specs/web-api.md internal/web/api.fields USAGE.md
```

---

### Final gates

- [ ] `loom job run -d "ADEVT-1138 full" -- env CGO_ENABLED=0 go test -timeout 30m ./...`, which passes, `TestRepo_ClaudeMDStructure` included.
- [ ] `loom job run -d "ADEVT-1138 vet" -- env CGO_ENABLED=0 go vet ./...` is clean. golangci-lint is skipped locally, as CLAUDE.md says.
- [ ] `loom job run -d "ADEVT-1138 race" -- env CC=clang CGO_ENABLED=1 go test -race ./session/git/ ./internal/web/` passes.
- [ ] Whole-branch review by a fresh reviewer, then a summary comment on ADEVT-1138 naming the branch.
