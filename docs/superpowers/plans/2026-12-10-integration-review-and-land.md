# Reviewing and Landing a Session over the Integration API — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Weaver, with an integration token, can read a session's diff, flow board and documents and job logs, answer a flow question, push the session's branch, and land it on the local base branch by fast-forward.

**Architecture:** Six existing routes get the route table's `integration` flag. Landing is a new git operation (`GitWorktree.Land` in `session/git`), a new `Core.Land` request that runs it as a job and answers with a `Reply.Landing`, and a new `POST /api/v1/sessions/{id}/land` route flagged for both listeners.

**Tech Stack:** Go (CGO off), git through `internalexec.GitCommand`, testify, the web layer's route table and generators.

**Spec:** `docs/superpowers/specs/2026-12-10-integration-review-and-land-design.md`

## Global Constraints

- Every commit message starts `[ADEVT-526]`, then a conventional type and package scope (`feat(web): …`, `feat(git): …`, `feat(core,rpc): …`, `docs(web): …`), and ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Stage and commit by path (`git add <paths>`, `git commit -- <paths>`); never `git commit -a`, `git add -A` or `git add .`. Scratch files stay outside the worktree.
- Never run loom itself (`./loom`, `go run .`) in a pane. Run builds and tests through the work queue: `loom job run -d "<what>" -- sh -c 'CGO_ENABLED=0 go test …'`.
- git subprocesses only through `internalexec.GitCommand` (in `session/git`, through `runGitCommand`/`runGitStdout`); test code may call `exec.Command("git", …)` as the existing tests do.
- Never edit generated files: `core/rpc/methods_gen.go` (`go generate ./core/rpc`), `docs/specs/protocol.md` (`go test ./core/rpc -run TestProtocolReference -update`), `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields` (`go generate ./internal/web`).
- Adding `Core.Land` does not bump `rpc.Protocol` (adding a method is compatible).
- `core/CLAUDE.md` and `internal/web/CLAUDE.md` are within 40 bytes of their 20,000-byte budget: add no rule to either.
- A route's `doc` is at most 700 bytes (`TestRoutes_EveryRouteHasADoc`).
- Format changed Go files with `gofmt -w <files>`; never `gofmt -w .`.
- Landing pushes nothing, writes no commit, stash, merge commit or reset, and on any refusal leaves both trees and every ref as they were.

## Review Focus

- **Ignored build output in the session's worktree** (`target/`, `node_modules/` under `.gitignore`) must not block a landing: only untracked files git would show count. Test: `TestLand_IgnoredFilesInTheSessionDoNotBlock` (Task 2).
- **Untracked files in the main checkout** that the landing does not touch must not block it, and one the landing would overwrite must be refused with the file and `main` unchanged. Test: `TestLand_UntrackedFilesInTheBaseCheckout` (Task 2).
- **A session that never committed** must be refused (`the branch has no commits to land`), never answered `already: true` as if it had landed. Test: `TestLand_RefusesABranchWithNoCommitsOfItsOwn` (Task 2).
- **A retry after main moved past a landed branch** (Weaver's 503, then a retry once something else landed) must answer `already: true` with main's current tip and change nothing. Test: `TestLand_AlreadyLandedAnswersWithoutChange` (Task 2).
- **A configured base branch that exists only on origin** must be refused, never fall through to a local `main`. Test: `TestLand_RefusesABaseOnlyOnOrigin` (Task 2).

---

### Task 1: The six routes on the integration listener

**Files:**
- Modify: `internal/web/routes.go` (the entries for `…/diff`, `…/jobs/{job}/log`, `…/flow`, `…/flow/doc`, `…/flow/answer`, `…/push`)
- Modify: `internal/web/routes_test.go` (`TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingMutatingElse`)
- Modify: `internal/web/integration_test.go` (`TestIntegrationMux_MountsOnlyTheFlaggedRoutesBehindTheBearer`, `TestIntegrationListener_ASessionAnotherCallerCreatedIs404OnEveryIDRoute`)
- Modify: `docs/claude/web-layer.md` ("Flagging a route" bullet), `USAGE.md` (Integration API section), `internal/web/README.md` (the file-table rows for `reads.go`, `jobs.go`, `flow.go`, `api.go`), `internal/web/CLAUDE.md` and the spec (the test's new name only)

**Interfaces:**
- Consumes: nothing new.
- Produces: the six routes served by `integrationMux`; Task 4 adds land to the same tests and docs.

- [ ] **Step 1: Update the tests to the new flagged set**

In `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingMutatingElse`, add to `want`: `"POST /api/v1/sessions/{id}/flow/answer"`, `"POST /api/v1/sessions/{id}/push"`; add to `readOnly`: `"GET /api/v1/sessions/{id}/diff"`, `"GET /api/v1/sessions/{id}/flow"`, `"GET /api/v1/sessions/{id}/flow/doc"`, `"GET /api/v1/sessions/{id}/jobs/{job}/log"`. Rename the test to `TestRoutes_TheIntegrationFlagIsOnWeaversRoutesAndNothingElse` (it now holds mutating routes by decision) and replace the old name in place in `docs/claude/web-layer.md`, `internal/web/CLAUDE.md` (net −8 bytes, so its budget holds) and `docs/superpowers/specs/2026-12-10-integration-review-and-land-design.md`; older plans keep the old name as records of their time.

In `TestIntegrationMux_MountsOnlyTheFlaggedRoutesBehindTheBearer`, replace `{http.MethodGet, "/api/v1/sessions/1/diff"}` in the 404 list with `{http.MethodPost, "/api/v1/sessions/1/flow/resume"}` and `{http.MethodGet, "/api/v1/flows"}`, and add `"{job}", "1"` to the `strings.NewReplacer`.

In `TestIntegrationListener_ASessionAnotherCallerCreatedIs404OnEveryIDRoute`, add to `routes`:

```go
{http.MethodGet, "diff", ""},
{http.MethodGet, "flow?plan=p.md", ""},
{http.MethodGet, "flow/doc?plan=p.md&doc=spec", ""},
{http.MethodPost, "flow/answer", `{"run":"r","key":"k","answer":"a"}`},
{http.MethodGet, "jobs/1/log", ""},
{http.MethodPost, "push", ""},
```

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "web integration tests (red)" -- sh -c 'CGO_ENABLED=0 go test ./internal/web -run "TestRoutes_TheIntegrationFlag|TestIntegrationMux_|TestIntegrationListener_ASessionAnotherCaller" -count=1'`
Expected: FAIL — the flagged-set test reports the six as not flagged; the ownership test gets 404 for `mine` on the new suffixes.

- [ ] **Step 3: Set `integration: true` on the six entries in `Layer.routes()`**

Nothing else about the entries changes.

- [ ] **Step 4: Run them to see them pass**

Same command. Expected: PASS.

- [ ] **Step 5: Rewrite the docs**

`docs/claude/web-layer.md`, the "Flagging a route" bullet: replace "flag only one that is safe for a caller that is not the owner at the phone, and never a merge, diff, terminal, flow, job or device route" with "flag only one that is safe for a caller that is not the owner at the phone, and one that changes a repository or a session's work only by the owner's decision (push, ADEVT-526). Merge, terminal, device and job-control routes, `GET /api/v1/flows` (it lists every session's flows and has no `CreatedBy` filter), and flow resume and discuss stay off", and the test's new name.

`USAGE.md`, Integration API: "fourteen routes" becomes "twenty routes", the list gains `GET /api/v1/sessions/{id}/diff`, `/flow` and `/flow/doc`, `GET /api/v1/sessions/{id}/jobs/{job}/log`, `POST /api/v1/sessions/{id}/flow/answer` and `POST /api/v1/sessions/{id}/push`, and a new bullet:

```markdown
- **Review and push.** A session's jobs (with their IDs) and its flows (with their `plan` paths) are on `GET /api/v1/sessions/{id}`; read a job's log, a flow's board or one of its documents with those. `push` commits every uncommitted change as `[loom] update from '<title>' on <time>` (hooks skipped), pushes the branch, and opens the branch's page in a browser on loom's host, as a push from the phone does.
```

`internal/web/README.md`: in the rows for the files holding the diff, job log, flow and push handlers, say the route is on the integration listener, as the `chats.go` row does.

- [ ] **Step 6: Run the package and the docs lint**

Run: `loom job run -d "web package + claudemd" -- sh -c 'CGO_ENABLED=0 go test ./internal/web/... ./tools/claudemd/... -count=1 && go run ./tools/claudemd'`
Expected: PASS, and the lint reports no error.

- [ ] **Step 7: Commit**

```bash
git add internal/web/routes.go internal/web/routes_test.go internal/web/integration_test.go docs/claude/web-layer.md USAGE.md internal/web/README.md internal/web/CLAUDE.md docs/superpowers/specs/2026-12-10-integration-review-and-land-design.md
git commit -m "[ADEVT-526] feat(web): serve a session's diff, flow, job logs and push on the integration listener" -- internal/web/routes.go internal/web/routes_test.go internal/web/integration_test.go docs/claude/web-layer.md USAGE.md internal/web/README.md internal/web/CLAUDE.md docs/superpowers/specs/2026-12-10-integration-review-and-land-design.md
```

---

### Task 2: `GitWorktree.Land`

**Files:**
- Create: `session/git/land.go`
- Create: `session/git/land_test.go`
- Modify: `session/git/CLAUDE.md` (one rule, under "Branches and sidecars"), `session/README.md` (the `git` section: one fact line)

**Interfaces:**
- Consumes: `ResolveBaseCommit(repoPath, configured string, runner CommandRunner) (sha, name string, err error)` and `resolveRef` (`session/git/base.go`); `config.LoadConfigFrom(g.configDir).GetBaseBranch()` as `resolveNewBase` uses it; `g.runGitStdout`, `g.runGitCommand`; `g.GetRepoName()`, `g.baseCommitSHA`, `g.branchName`, `g.worktreePath`, `g.repoPath`.
- Produces (Task 3 uses these exactly):

```go
// Landing is what Land did: Base is the base branch's name, Head its tip
// after landing (a full SHA), Already whether the branch was on it before.
type Landing struct {
	Base    string
	Head    string
	Already bool
}

func (g *GitWorktree) Land() (Landing, error)
```

- [ ] **Step 1: Write the failing tests in `session/git/land_test.go`**

Fixture `landFixture(t) (g *GitWorktree, repo, tree string)`: `repo := newRepo(t, "main")` (main checked out there, one commit, identity set); `base := revParse(t, repo, "HEAD")`; `tree := filepath.Join(t.TempDir(), "tree")`; `runGit(t, repo, "worktree", "add", "-b", "s", tree)`; `commitFile(t, tree, "a.txt", "a")`; `g := NewGitWorktreeFromStorage(repo, tree, "s", "s", base, false, t.TempDir())`. A helper `unchanged(t, repo, mainBefore)` asserts `revParse(t, repo, "refs/heads/main") == mainBefore`.

Tests, each asserting exactly these:

- `TestLand_FastForwardsTheCheckedOutBase`: `got, err := g.Land()`; no error; `got == Landing{Base: "main", Head: revParse(t, tree, "HEAD")}`; `revParse(t, repo, "refs/heads/main") == got.Head`; `a.txt` exists in `repo` with body `a`; `git -C repo status --porcelain` is empty.
- `TestLand_MovesTheRefWhenTheBaseIsCheckedOutNowhere`: `runGit(t, repo, "checkout", "-q", "--detach")` first; `Land` succeeds; `refs/heads/main` is the tree's tip; `revParse(t, repo, "HEAD")` is still the old base; `a.txt` absent from `repo`.
- `TestLand_RefusesUncommittedWorkInTheSessionAndChangesNothing`: write untracked `b.txt` in `tree` → `ErrorContains "the worktree has 1 uncommitted file: commit or push them first"`; then also modify `a.txt` → `"the worktree has 2 uncommitted files: commit or push them first"`; `main` unchanged; both files still as written in `tree`.
- `TestLand_IgnoredFilesInTheSessionDoNotBlock`: commit `.gitignore` with `build/` in `tree`, write `build/out`; `Land` succeeds.
- `TestLand_RefusesWhenTheBaseMoved`: `commitFile(t, repo, "m.txt", "m")`; `Land` → `ErrorContains "the branch is behind main: merge main into the session first"`; `main` unchanged (at the `m.txt` commit); `tree`'s HEAD unchanged.
- `TestLand_RefusesADirtyBaseCheckout`: rewrite `README.md` in `repo` → `ErrorContains "main is checked out at "` and `ErrorContains " with uncommitted changes"` (git may print the path with symlinks resolved, so the path itself is not asserted); `main` unchanged; `README.md` still has the new body.
- `TestLand_UntrackedFilesInTheBaseCheckout`: write untracked `other.txt` in `repo`; `Land` succeeds. Then a fresh fixture with untracked `a.txt` (body `mine`) in `repo` → error `ErrorContains "fast-forward main at "`; `main` unchanged; `repo/a.txt` still `mine`.
- `TestLand_AlreadyLandedAnswersWithoutChange`: `Land` twice; the second is `Landing{Base: "main", Head: tip, Already: true}`; then `commitFile(t, repo, "n.txt", "n")` and `Land` again → `Already: true`, `Head == revParse(t, repo, "refs/heads/main")` (the new commit), and `main` unchanged by the call.
- `TestLand_RefusesABranchWithNoCommitsOfItsOwn`: a fixture whose tree has no commit of its own → `ErrorContains "the branch has no commits to land"`; `main` unchanged.
- `TestLand_RefusesABaseOnlyOnOrigin`: `repo := newClone(t, "main", "release")` (release only on origin), `user.email`/`user.name` set in the clone's config (a CI runner has no git identity), a worktree of it with a commit, `writeConfig(t, configDir, `{"base_branch":"release"}`)` for the `configDir` passed to `NewGitWorktreeFromStorage` → `ErrorContains "has no local base branch to land on"`; `localBranchExists(t, repo, "release")` is false.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "git land tests (red)" -- sh -c 'CGO_ENABLED=0 go test ./session/git -run TestLand_ -count=1'`
Expected: FAIL to build — `g.Land undefined`.

- [ ] **Step 3: Implement `Landing` and `(g *GitWorktree) Land() (Landing, error)` in `session/git/land.go`**

The spec's sequence, in this order, refusing with these texts (`%s` filled as shown):

1. `sha, name, err := ResolveBaseCommit(g.repoPath, config.LoadConfigFrom(g.configDir).GetBaseBranch(), g.runner)`; an error is returned wrapped (`resolve the base branch: %w`); a `name` of `HEAD` or with an `origin/` prefix is `"%s has no local base branch to land on"` (`g.GetRepoName()`).
2. `git status --porcelain` in `g.worktreePath` (stdout, `runGitStdout`); N non-empty lines → `"the worktree has %d uncommitted file(s): commit or push them first"`, `file` for 1, `files` otherwise.
3. The session tip: `rev-parse --verify refs/heads/<g.branchName>^{commit}`; the base tip is `sha` from step 1. If `g.baseCommitSHA != ""` and the tip equals it → `"the branch has no commits to land"`.
4. Tip equals base tip, or `merge-base --is-ancestor <tip> <base tip>` exits 0 → `Landing{Base: name, Head: <base tip>, Already: true}`, nil.
5. `merge-base --is-ancestor <base tip> <tip>`: exit 1 → `"the branch is behind %s: merge %s into the session first"`; any other failure is returned wrapped. Tell exit 1 apart with `errors.As(err, &exitErr)` (`*exec.ExitError`) and `exitErr.ExitCode() == 1`, never by git's message.
6. `git worktree list --porcelain` from `g.repoPath`; the entry whose `branch` line is `refs/heads/<name>`:
   - found at `path`: `git status --porcelain --untracked-files=no` there; any line → `"%s is checked out at %s with uncommitted changes"` (`name`, `path`); else `git merge --ff-only <tip>` there, a failure → `"fast-forward %s at %s: %w"`.
   - none: `git update-ref refs/heads/<name> <tip> <base tip>` from `g.repoPath`, a failure → `"move %s: %w"`.
7. Return `Landing{Base: name, Head: <tip>}`.

- [ ] **Step 4: Run them to see them pass**

Same command. Expected: PASS.

- [ ] **Step 5: Write the rule and the fact**

`session/git/CLAUDE.md`, under "Branches and sidecars":

```markdown
- **Land (`GitWorktree.Land`) only by fast-forward, after both trees pass their checks, and change nothing on a refusal: no commit, stash, merge commit or reset in either tree.** A landing that wrote on its way to a refusal loses or half-applies the agent's or the owner's work, silently. **Enforced** by `TestLand_RefusesUncommittedWorkInTheSessionAndChangesNothing`, `TestLand_RefusesWhenTheBaseMoved` and `TestLand_RefusesADirtyBaseCheckout`.
```

`session/README.md`, `git` section: one line saying `Land` fast-forwards the configured (or detected) local base branch to the session branch's tip, where the base is checked out or as a compare-and-swap ref update where it is not, and refuses a dirty session tree, a dirty base checkout, a base that moved, a branch with no commits and a base only on origin.

- [ ] **Step 6: Run the package, the race detector and the lint**

Run: `loom job run -d "session/git + race + claudemd" -- sh -c 'CGO_ENABLED=0 go test ./session/git/... -count=1 && CC=clang CGO_ENABLED=1 go test -race ./session/git -run TestLand_ -count=1 && go run ./tools/claudemd'`
Expected: PASS; no lint error.

- [ ] **Step 7: Commit**

```bash
git add session/git/land.go session/git/land_test.go session/git/CLAUDE.md session/README.md
git commit -m "[ADEVT-526] feat(git): land a session branch on the local base branch by fast-forward" -- session/git/land.go session/git/land_test.go session/git/CLAUDE.md session/README.md
```

---

### Task 3: The `Core.Land` request

**Files:**
- Modify: `core/iface.go` (declare `Land` after `Push`), `core/requests.go` (`opLand`, `precondition`, `(m *Model) Land`, `outcome`, `deliverTracked`), `core/model.go` (`Deliver` case), `core/events.go` (`Reply.Landing`), `core/events_json.go` (`replyJSON.Landing`, both directions), `core/loop_core.go` (forwarder)
- Create: `core/land.go` (`landResult`, `(m *Model) landInst`, `(m *Model) deliverLand`), `core/land_test.go`
- Modify: `core/requests_test.go` (`TestRequests_RefuseWhatTheTUIRefuses`)
- Regenerate: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`

**Interfaces:**
- Consumes: `git.Landing`, `(*git.GitWorktree).Land() (git.Landing, error)` (Task 2).
- Produces (Task 4 uses these exactly):

```go
// core/iface.go, in the instances block after Push (a request: no rpc comment):
Land(id InstanceID, req ReqID)

// core/events.go, on Reply:
// Landing is Land's answer: the base branch, its tip after landing and
// whether the branch was already on it; zero on every other reply and on a
// refusal.
Landing git.Landing
```

- [ ] **Step 1: Write the failing tests**

`core/land_test.go`, fixture `landInst(t, repo, title string) (*session.Instance, string)`: worktree `filepath.Join(t.TempDir(), title)` on branch `b-<title>` from `repo := gitRepo(t)`, base = `main`'s SHA, one commit (`runGit` with its identity env) of `l.txt` in the tree, `session.FromInstanceData` as `worktreeInst` does (`Status: session.Paused`, `Worktree.BaseCommitSHA: base`) then `TransitionTo(session.Running)`; returns the instance and the tree's tip.

- `TestLand_RepliesWithTheLanding`: `m.Land(id, 7)`; `rs := replies(run(m, m.Drain()))`; one Reply, `Req 7`, `ID id`, no `Err`, `Landing == git.Landing{Base: "main", Head: tip}`; `main` in `repo` is `tip`.
- `TestLand_ARefusalRepliesAndIsANotice`: an untracked file in the tree; the Reply's `Err` is `"land <title>: the worktree has 1 uncommitted file: commit or push them first"` and its `Landing` is zero; the drained events hold a `Notice` with the same text (mirror `TestDeliverPush_SuccessExpeditesGitHubAndAnErrorIsANotice`).
- `TestDeliverLand_ASuccessIsNoNotice`: `m.Deliver(landResult{landing: git.Landing{Base: "main", Head: "x"}})` drains no event.

`core/requests_test.go`, append to `TestRequests_RefuseWhatTheTUIRefuses` (the land route has no TUI key; its gate is the diff read's):

```go
{"land a terminal", func(f fixture) { f.m.Land(f.id["term"], 1) }, "land term: not allowed on a workspace terminal"},
{"land a loading session", func(f fixture) { f.m.Land(f.id["loading"], 1) }, "land loading: the session is busy (Loading)"},
{"land a deleting session", func(f fixture) { f.m.Land(f.id["deleting"], 1) }, "land deleting: the session is busy (Deleting)"},
{"land a paused session", func(f fixture) { f.m.Land(f.id["paused"], 1) }, "land paused: the session is not running (Paused)"},
{"land a recoverable session", func(f fixture) { f.m.Land(f.id["orphan"], 1) }, "land orphan: the session is not running (Recoverable)"},
{"land an unstarted session", func(f fixture) { f.m.Land(f.id["new"], 1) }, "land new: the session has not started"},
```

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "core land tests (red)" -- sh -c 'CGO_ENABLED=0 go test ./core -run "TestLand_|TestDeliverLand_|TestRequests_RefuseWhatTheTUIRefuses" -count=1'`
Expected: FAIL to build — `m.Land undefined`.

- [ ] **Step 3: Implement the request, following `docs/claude/adding-a-core-method.md`**

- `opLand requestOp = "land"` beside `opPush`; `precondition` shares the diff read's case: `case opReadDiff, opLand:`.
- `func (m *Model) Land(id InstanceID, req ReqID)` beside `Push`: `admit(opLand, …)`, then `m.spawn(m.track(req, id, m.landInst(inst)))`.
- `core/land.go`: `type landResult struct { landing git.Landing; err error }`; `landInst(inst *session.Instance) Job` mirrors `pushInst` (`GetGitWorktree` error returned; a nil worktree is `"land: %s has no worktree"`), calls `Land()`, and wraps a failure as `fmt.Errorf("land %s: %w", inst.Title, err)`; `deliverLand(r landResult)` calls `m.notifyErr(r.err)` on a failure and does nothing on a success.
- `outcome`: `case landResult: return r.err, nil`. `deliverTracked`: `case landResult: r.Landing = res.landing`. `Deliver`: `case landResult: m.deliverLand(msg)`.
- `Reply.Landing` and `replyJSON.Landing` (both `MarshalJSON` and `UnmarshalJSON`).
- The `Loop` forwarder in `core/loop_core.go`, calling only `Land`.
- `go generate ./core/rpc`, then `go test ./core/rpc -run TestProtocolReference -update`.

- [ ] **Step 4: Run them, the wire's and the loop's tests to see them pass**

Run: `loom job run -d "core + rpc" -- sh -c 'CGO_ENABLED=0 go test ./core/... -count=1'`
Expected: PASS, including `TestWire_EveryFieldSurvives`, `TestGenerated_IsFresh`, `TestMethods_CoverCore`, `TestProtocolReference`, `TestLoopForwardsEachMethodToItsNamesake`.

- [ ] **Step 5: Commit**

```bash
git add core/iface.go core/requests.go core/model.go core/events.go core/events_json.go core/loop_core.go core/land.go core/land_test.go core/requests_test.go core/rpc/methods_gen.go docs/specs/protocol.md
git commit -m "[ADEVT-526] feat(core,rpc): a Land request that lands a session on its local base branch" -- core/iface.go core/requests.go core/model.go core/events.go core/events_json.go core/loop_core.go core/land.go core/land_test.go core/requests_test.go core/rpc/methods_gen.go docs/specs/protocol.md
```

---

### Task 4: `POST /api/v1/sessions/{id}/land` on both listeners

**Files:**
- Modify: `internal/web/api.go` (`landedJSON`, `(l *Layer) landSession`), `internal/web/routes.go` (the entry after push)
- Modify: `internal/web/routes_test.go` (`TestRoutes_TheTableHoldsExactlyTheRoutesOfTheAPI`, `TestRoutes_TheActionRoutesAreOnTheTable`, the flagged-set test), `internal/web/integration_test.go` (the ownership test), `internal/web/api_test.go` (a new test)
- Regenerate: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`
- Modify: `e2e/web_test.go` (`TestE2E_Web_SessionLifecycleOverHTTP`), `docs/claude/web-layer.md`, `USAGE.md`, `internal/web/README.md`

**Interfaces:**
- Consumes: `core.Core.Land(id InstanceID, req ReqID)`, `core.Reply.Landing` (`git.Landing{Base, Head, Already}`) (Task 3); `c.session()`, `c.request(send) ([]noticeJSON, core.Reply, error)`.
- Produces:

```go
// landedJSON is a land's answer: the base branch, its tip after landing and
// whether the branch was already on it, with the request's notices.
type landedJSON struct {
	Base    string       `json:"base"`
	Head    string       `json:"head"`
	Already bool         `json:"already"`
	Notices []noticeJSON `json:"notices"`
}

func (l *Layer) landSession(c *call, _ struct{}) (landedJSON, error)
```

- [ ] **Step 1: Write the failing tests**

- `TestRoutes_TheTableHoldsExactlyTheRoutesOfTheAPI`: add `"POST /api/v1/sessions/{id}/land land"`.
- `TestRoutes_TheActionRoutesAreOnTheTable`: add `{http.MethodPost, "/api/v1/sessions/{id}/land", "land", http.StatusOK, nil, nil, reflect.TypeFor[landedJSON]()}`.
- The flagged-set test: add `"POST /api/v1/sessions/{id}/land"` to `want`.
- The ownership test: add `{http.MethodPost, "land", ""}`.
- `internal/web/api_test.go`, `TestAPI_LandFastForwardsTheBaseAndAnswersItsTip`: a fixture `apiOnBranch(t, title) (inst *session.Instance, repo, tip string)` built like `apiWithWorktree` but with the worktree on a new branch `b-<title>` in a separate dir and one commit there, `BaseCommitSHA` the init commit. `ch := env.async(http.MethodPost, path, nil)`, `job := env.heldJob()`, `env.finish(job())`, `got := env.answer(ch)`: status 200; the body decoded into `landedJSON` is `Base "main"`, `Head tip`, `Already false`, no notices; `main` in `repo` is `tip`; the log holds `loggedAction{device: "phone", name: "land", session: <id>, result: "200 ok"}`. Then the same request again answers 200 with `"already":true`.
- `TestAPI_ALandTheModelRefusesIs409WithItsText`: the same fixture with an untracked file in the tree → 409, `apiErrorOf` is `"land <title>: the worktree has 1 uncommitted file: commit or push them first"`.

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "web land tests (red)" -- sh -c 'CGO_ENABLED=0 go test ./internal/web -run "TestRoutes_|TestAPI_.*Land|TestIntegrationListener_ASessionAnotherCaller" -count=1'`
Expected: FAIL to build — `landedJSON undefined`.

- [ ] **Step 3: Implement `landedJSON`, `landSession` and the table entry**

`landSession`: `c.session()`, then `c.request(func(req core.ReqID) { l.client.Land(id, req) })`, answering the Reply's `Landing` and the notices. Entry after push: `typed(l, spec{method: http.MethodPost, path: "/api/v1/sessions/{id}/land", integration: true, log: "land", client: "land", ok: http.StatusOK, doc: …}, l.landSession)` with this exact doc:

```go
"Fast-forwards the workspace's base branch (the one sessions are cut from) to the session branch's tip in the local repository, pushing nothing: `{base, head, already, notices}`, `already` when the branch was on it before. Every refusal is the model's 409 with its words: uncommitted or untracked files in the session's worktree, a branch with no commits, a base that moved since the session branched (merge it into the session first), a base checked out with uncommitted changes, or no local base branch. Past " + strconv.Itoa(int(replyWait/time.Second)) + " s it is 202 `{\"pending\": true}` for a phone and 503 for a token."
```

Then `go generate ./internal/web`.

- [ ] **Step 4: Run them to see them pass**

Run: `loom job run -d "web package" -- sh -c 'CGO_ENABLED=0 go test ./internal/web/... -count=1'`
Expected: PASS, including `TestContract_GeneratedFilesAreFresh` and `TestRoutes_EveryRouteHasADoc`.

- [ ] **Step 5: Add land to the lifecycle e2e**

In `TestE2E_Web_SessionLifecycleOverHTTP`, after "the fake agent came up" and before the pause: read the session's `worktree` from `GET /api/v1/sessions/<id>`; write `landed.txt` there and commit everything in that tree (`git -C <worktree> add -A`, `commit -m landed`, with `GIT_AUTHOR_*`/`GIT_COMMITTER_*` env); `POST <path>land` → 200, body `base` is `main`, `already` false, and `head` equals `git -C sb.RepoDir() rev-parse refs/heads/main`.

Run: `loom job run -d "e2e web lifecycle" -- sh -c 'CGO_ENABLED=0 go test -tags e2e ./e2e -run TestE2E_Web_SessionLifecycleOverHTTP -count=1'`
Expected: PASS.

- [ ] **Step 6: The docs**

- `docs/claude/web-layer.md`, "Flagging a route": "(push, ADEVT-526)" becomes "(push and land, ADEVT-526)".
- `USAGE.md`, Integration API: "twenty routes" becomes "twenty-one routes", the list gains `POST /api/v1/sessions/{id}/land`, and a bullet:

```markdown
- **Land.** `POST /api/v1/sessions/{id}/land` fast-forwards the workspace's base branch (the one sessions are cut from) to the session's branch in the local repository, where it is checked out or, if nowhere, by moving the ref. Nothing is pushed. It answers `{base, head, already, notices}`, and a repeat answers `already: true`. It refuses, changing nothing, uncommitted or untracked files in the session's worktree, a branch with no commits, a base that moved since the session branched (merge it into the session first), a base checked out with uncommitted changes, and a base that exists only on origin.
```

- `internal/web/README.md`: the `api.go` row names the land handler and that it is on the integration listener.

- [ ] **Step 7: The whole suite, vet, format and lint**

Run: `loom job run -d "full suite + vet + claudemd" -- sh -c 'CGO_ENABLED=0 go test -timeout 30m ./... && CGO_ENABLED=0 go vet ./... && go run ./tools/claudemd'`
Then `gofmt -l $(git diff --name-only main -- '*.go')` prints nothing.
Expected: PASS everywhere. golangci-lint is skipped locally (CI's pinned v1 runs it).

- [ ] **Step 8: Commit**

```bash
git add internal/web/api.go internal/web/routes.go internal/web/routes_test.go internal/web/integration_test.go internal/web/api_test.go internal/web/ui/src/api/gen.ts docs/specs/web-api.md internal/web/api.fields e2e/web_test.go docs/claude/web-layer.md USAGE.md internal/web/README.md
git commit -m "[ADEVT-526] feat(web): land a session on its local base branch from the phone or the integration listener" -- internal/web/api.go internal/web/routes.go internal/web/routes_test.go internal/web/integration_test.go internal/web/api_test.go internal/web/ui/src/api/gen.ts docs/specs/web-api.md internal/web/api.fields e2e/web_test.go docs/claude/web-layer.md USAGE.md internal/web/README.md
```
