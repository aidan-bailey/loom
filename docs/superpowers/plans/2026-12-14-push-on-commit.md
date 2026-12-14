# Push on commit Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In a workspace with `push_on_commit` on, the daemon pushes each session's new commits to origin within seconds. The session object reports what was pushed and the last error, and `push` pushes the current head on demand, the same way, from every client.

**Architecture:** `git.PushBranch` runs one plain, exact-SHA push. `core` keeps a push state per session on the loop. After each health tick it starts at most four background push jobs, one per session at a time, with backoff on failure. `Core.Push` joins the same pusher as push now. The state reaches `InstanceView.Push`, the web layer's `session.push` and the push route's answer.

**Tech Stack:** Go (CGO off), testify, real git repos with a bare `origin` in temp dirs. The phone app's source is TypeScript, rebuilt with pnpm into `internal/web/dist`.

**Spec:** `docs/superpowers/specs/2026-12-14-push-on-commit-design.md`

## Global Constraints

- Commit messages start with `[ADEVT-1161]` and use conventional types and scopes (`feat(git)`, `feat(core)`, `feat(web)`, `docs(…)`), ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Stage by path only.
- Every git subprocess goes through `internalexec.GitCommand`.
- The push command is exactly `push --porcelain origin <sha>:refs/heads/<branch>`.
  - It never uses `--force`, `--no-verify` or `gh`, and never runs a bare `git push`.
  - Its environment adds `GIT_TERMINAL_PROMPT=0`.
  - Its timeout is `gitNetworkTimeout` (30 s), and it sets `cmd.WaitDelay`.
- The workspace's base branch is never pushed. A base that can't be resolved refuses the push (fail closed).
- The backoff is 30 s, doubling per consecutive failure, capped at 30 min. A different head retries at once. At most 4 automatic pushes are in flight model-wide.
- `push_on_commit` lives in the workspace's own `config.json`, and nil means off.
- Web JSON changes only by adding fields. `gen.ts`, `api.fields`, `docs/specs/web-api.md` and `docs/specs/protocol.md` are regenerated, never edited.
- The Lua API's `wt:push` (`GitWorktree.PushChanges`) is unchanged.
- Heavy commands (`go test`, `go vet`, `pnpm run build`/`check`) run through `loom job run`/`loom job submit`, never directly.

## Review Focus

1. **A branch whose upstream is `origin/main`.** A bare `git push` would update main. The exact refspec must push to `refs/heads/<branch>`, and the upstream must be moved to `origin/<branch>`. Pinned in Task 1.
2. **A remote URL that carries a token** (`https://x-access-token:…@github.com/…`). The error in the session object must not carry it. Pinned in Task 1.
3. **The first tick after a daemon restart**, when origin already has the head. The no-op push succeeds, sets `push.head` and records no error. Pinned in Task 3.
4. **A session killed or unloaded while its push is in flight.** The delivery must not panic, must still answer a waiting push-now, and must drop the state. Pinned in Task 3.
5. **The setting turned off while a session is backing off.** No automatic push follows, and push now still pushes. Pinned in Task 3.

---

### Task 1: `git.PushBranch`

**Files:**
- Create: `session/git/push.go`
- Modify: `session/git/prepare_branch.go` (extract the base check), `session/git/worktree_git.go` (`boundOutput` → `boundTo`)
- Test: `session/git/push_test.go`

**Interfaces:**
- Produces:
  - `type Pushed struct { Branch, Head string }`: `Head` is the full SHA pushed. On a failure after the tip was read it still names that tip, and it is `""` when the tip couldn't be read.
  - `func PushBranch(repoPath, branch, base string, runner CommandRunner) (Pushed, error)`: `base` is the workspace's configured `base_branch` (`""` auto-detects).
  - `func isBaseBranch(repoPath, branch, base string, r CommandRunner) (bool, error)`, shared with `PrepareBranch`.

- [ ] **Step 1: Write the failing tests** in `session/git/push_test.go`. Use a fixture `pushRepo(t) (clone, origin string)` built from `newClone(t, "main")` plus `git worktree add -b feat <tree>` and one commit on `feat`.
  - `TestPushBranch_PushesTheExactTipToOriginsBranch`: `PushBranch(clone, "feat", "", nil)` returns `Pushed{Branch: "feat", Head: revParse(clone, "refs/heads/feat")}`. `git -C origin rev-parse refs/heads/feat` equals it, and origin's `main` is unchanged.
  - `TestPushBranch_SetsTheUpstreamAndMovesOneTrackingMain`: first `git branch --set-upstream-to=origin/main feat`. After the push, `git config branch.feat.remote` is `origin` and `branch.feat.merge` is `refs/heads/feat`, and origin's `main` is unchanged.
  - `TestPushBranch_AnUpToDatePushSucceeds`: push twice, and the second call returns nil with the same `Head`.
  - `TestPushBranch_ANonFastForwardIsAnErrorAndOriginKeepsItsTip`: push, then `git commit --amend -m x` in the tree. The push errors, `Pushed.Head` is the amended tip, and origin's `feat` is still the first tip.
  - `TestPushBranch_NeverPushesTheBaseBranch`: `PushBranch(clone, "main", "", nil)` errors with `branch main is the workspace's base branch; loom never pushes it`, and origin is unchanged. With `base` `"nope"` it errors with a message starting `can't tell the workspace's base branch: `.
  - `TestPushBranch_TheErrorCarriesNoCredentialFromTheURL`: `git remote set-url origin https://user:s3cret@127.0.0.1:1/x.git`. The error contains neither `s3cret` nor `user:`, and is at most 1024 bytes plus the `push feat: ` prefix.
  - `TestPushBranch_RunsWithNoPromptAndAWaitDelay`: a recording `CommandRunner` (`CombinedOutput` records the `*exec.Cmd` and returns an error). The push command's `Env` contains `GIT_TERMINAL_PROMPT=0`, `WaitDelay > 0`, and its args end with `push --porcelain origin <sha>:refs/heads/feat`.
  - `TestPushBranch_ATimedOutPushReturnsWhileAChildHoldsThePipe`:
    - set `gitPushTimeout = 300ms` and `gitPushWaitDelay = 300ms`, restored with `t.Cleanup`;
    - install a `pre-push` hook `#!/bin/sh\nsleep 30 &\nsleep 30\n` (mode 0755);
    - the push errors with `errors.Is(err, ErrTimeout)` within 5 s.
- [ ] **Step 2: Run them to see them fail.** Run `loom job run -d "git push tests" -- sh -c 'CGO_ENABLED=0 go test ./session/git -run TestPushBranch -count=1'`. Expected: FAIL, `undefined: PushBranch`.
- [ ] **Step 3: Implement.**
  - **The base check.** Extract `isBaseBranch` from `PrepareBranch`'s check (`ResolveBaseCommit`, `baseName != "HEAD" && strings.TrimPrefix(baseName, "origin/") == branch`), and have `PrepareBranch` call it, keeping its refusal texts.
  - **Bounding.** Add `func boundTo(out string, n int) string`, with `boundOutput` as `boundTo(out, maxFailureOutput)`.
  - **`PushBranch`, in order:**
    1. Refuse `repoPath == ""`.
    2. Check the base with `isBaseBranch`. An error becomes `fmt.Errorf("can't tell the workspace's base branch: %w", err)`; a match becomes `fmt.Errorf("branch %s is the workspace's base branch; loom never pushes it", branch)`.
    3. Read the tip: `rev-parse --verify refs/heads/<branch>^{commit}` through `runGitOutput`.
    4. Push with `internalexec.GitCommand(ctx, repoPath, "push", "--porcelain", "origin", tip+":refs/heads/"+branch)`. Its env gets `GIT_TERMINAL_PROMPT=0` appended, and it sets `WaitDelay = gitPushWaitDelay` (`var gitPushWaitDelay = 5 * time.Second`). The context times out at `var gitPushTimeout = gitNetworkTimeout`, and it runs through `r.CombinedOutput`.
    5. **On timeout:** `fmt.Errorf("push %s: git did not answer in %s: %w", branch, gitPushTimeout, ErrTimeout)`.
    6. **On failure:** `fmt.Errorf("push %s: %s", branch, boundTo(redactURLs(strings.TrimSpace(out)), 1024))`, logging the full output at `log.For("git").Warn("push.failed", …)`.
    7. **On success:** if `config --get branch.<b>.remote` isn't `origin`, or `branch.<b>.merge` isn't `refs/heads/<b>`, set both with `config`. A failure there is logged, not returned.
  - **Redaction.** `func redactURLs(s string) string` strips userinfo with `regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@]+@`)`, replacing it with `${1}`.
- [ ] **Step 4: Run Task 1's tests and the package.** Run `loom job run -d "session/git tests" -- sh -c 'CGO_ENABLED=0 go test ./session/git -count=1'`. Expected: PASS, including `TestPrepareBranch…`.
- [ ] **Step 5: Commit** `session/git/push.go session/git/push_test.go session/git/prepare_branch.go session/git/worktree_git.go` with the message `[ADEVT-1161] feat(git): push a branch's exact tip to origin, never the base`.

### Task 2: The `push_on_commit` setting and its Settings row

**Files:**
- Modify: `config/settings.go`, `config/config.go` (the locked getter beside `GetBaseBranch`), `ui/overlay/settingsOverlay.go`
- Test: `config/settings_test.go`, `ui/overlay/settingsOverlay_test.go`

**Interfaces:**
- Produces:
  - `Settings.PushOnCommit *bool` (`json:"push_on_commit,omitempty"`);
  - `func (s Settings) PushOnCommitEnabled() bool` (nil is false);
  - `func (c *Config) GetPushOnCommit() bool` (under the read lock).

- [ ] **Step 1: Write the failing tests.**
  - In `config/settings_test.go`, extend `TestSettings_CloneSharesNothing` with `PushOnCommit`: setting it on the clone leaves the original's nil.
  - Add `TestSettings_PushOnCommitIsOffUntilSet`: nil, `false` and `true` read false, false and true through both getters. A `config.json` holding `"push_on_commit": true` loads as true, and `DefaultConfig()` marshals with no `push_on_commit` key.
  - In `ui/overlay/settingsOverlay_test.go`, add `TestSettingsOverlay_PushOnCommitTogglesTheWorkspacesSetting`:
    - the row labelled `Push on Commit` shows `off`;
    - Enter on it reports `changed == true`, shows `on`, and makes `cfg.GetPushOnCommit()` true;
    - a second Enter turns it off.
- [ ] **Step 2: Run them to see them fail.** Run `loom job run -d "config+overlay tests" -- sh -c 'CGO_ENABLED=0 go test ./config ./ui/overlay -count=1'`. Expected: FAIL to compile on `PushOnCommit`.
- [ ] **Step 3: Implement.**
  - Add the field with a doc comment: it is stored in the workspace's own `config.json` and nil is off, like `Watch`.
  - Add both getters, and `out.PushOnCommit = clonePtr(s.PushOnCommit)` in `Clone`.
  - In the overlay, insert `settingsFieldPushOnCommit` right after `settingsFieldBaseBranch`, labelled `Push on Commit`, with the value `on` or `off`. `activateRow` flips it with `s.cfg.Mutate(func(c *config.Config) { v := !c.PushOnCommitEnabled(); c.PushOnCommit = &v })` and returns `false, true`, as Theme does.
  - Fix any overlay test that counts rows by position.
- [ ] **Step 4: Run the tests and the app suite** (it drives the overlay). Run `loom job run -d "config/overlay/app tests" -- sh -c 'CGO_ENABLED=0 go test ./config ./ui/... ./app -count=1'`. Expected: PASS.
- [ ] **Step 5: Commit** `config/settings.go config/config.go config/settings_test.go ui/overlay/settingsOverlay.go ui/overlay/settingsOverlay_test.go` with the message `[ADEVT-1161] feat(config,ui): a workspace setting to push on commit, off by default`.

### Task 3: The pusher in core, and push now

**Files:**
- Create: `core/push.go`, `core/push_test.go`
- Modify:
  - `core/model.go`: the fields; `Deliver` keeps `case pushResult`.
  - `core/tick.go`: `deliverHealth` ends with `m.maybePush()`.
  - `core/requests.go`: `Push`, and drop `pushResult` from `outcome`.
  - `core/github.go`: remove `pushInst`, `pushResult` and `deliverPush`.
  - `core/view.go`: `PushView`, `InstanceView.Push`.
  - `core/views.go`: `viewOf` sets `v.Push`.
  - `core/events.go`, `core/events_json.go`: `Reply.Pushed`.
  - `core/README.md`.
- Modify tests: `core/requests_test.go` (the `pushInst` terminal case and `TestPush_RepliesWithTheJobsError`) and `core/github_test.go` (`TestPush_ErrorPathReportsTheError`, `TestDeliverPush_…`), moved to the new shapes.
- Regenerate: `docs/specs/protocol.md` with `go test ./core/rpc -run TestProtocolReference -update`.

**Interfaces:**
- Consumes: `git.PushBranch`, `git.Pushed` (Task 1); `(*config.Config).GetPushOnCommit` (Task 2).
- Produces:
  - `type PushView struct { Auto bool; Head string; At time.Time; Err string; ErrAt time.Time }`, and the field `InstanceView.Push PushView`.
  - `Reply.Pushed git.Pushed`, in `replyJSON` and both its conversions.
  - `Core.Push(id, req)` keeps its signature; its `Reply` carries `Pushed`, or `Err`.
  - The internal pieces:
    - `type pushState` with `auto`, `inFlight`, `manual`, `head`, `at`, `err`, `errAt`, `failedOn`, `failures`, `retryAt`, `wanted bool`, `waiting []ReqID`;
    - `Model.pushes map[*session.Instance]*pushState`;
    - `Model.pushClock func() time.Time` (nil is `time.Now`);
    - `const maxAutoPushes = 4`;
    - `func pushBackoff(failures int) time.Duration` (30 s · 2^(n−1), at most 30 min);
    - `type pushResult struct { inst *session.Instance; id InstanceID; pushed git.Pushed; err error; manual bool; reqs []ReqID }`.

- [ ] **Step 1: Write the failing tests** in `core/push_test.go`.
  - **The fixture** `pushRig(t, on bool) (m *Model, inst *session.Instance, id InstanceID, origin, tree string)`:
    - `gitRepo(t)` with `git init --bare` as `origin` (`remote add origin`, and `push origin main`);
    - a Running instance on branch `b-x` built like `landInst`, with one commit;
    - its workspace from `storedWorkspace` with `ws.cfg.Mutate` setting `PushOnCommit` to `on`, and `ws.ctx.RepoPath` set to the repo.
  - **A helper** `tick(m)` that calls `inst.UpdateHead()` for the rig's instances and then `m.Deliver(HealthResult{})`.
  - **The tests:**
    - `TestPush_OffByDefaultQueuesNothing`: with `on == false`, `tick` queues no job, and `viewOf(inst).Push` is `PushView{Auto: false}`.
    - `TestPush_ANewCommitReachesOrigin`: `tick` and run the jobs. Origin's `refs/heads/b-x` is the tip, and `Push` has `Auto: true`, `Head == tip`, `!At.IsZero()` and `Err == ""`. No `Notice` is emitted.
    - `TestPush_AHeadOriginHasAlreadyIsAPushThatSucceeds`: push `b-x` to origin by hand, then build a fresh model over the same instance. `tick` and run: `Push.Head == tip` and `Err == ""`. This is the daemon restart case (Review Focus 3).
    - `TestPush_OneAtATimeAndAHeadThatMovedIsPushedAtTheDelivery`:
      - `tick`, and hold the job;
      - commit again and `tick`: no second job;
      - deliver the first job's result: one new job is queued without a tick;
      - run it: origin has the new tip.
    - `TestPush_AFailureBacksOffAndANewHeadRetriesAtOnce`:
      - `git remote set-url origin /nonexistent`, then `tick` and run: `Push.Err != ""`, `ErrAt` is set, and `Head == ""`;
      - `tick` again: no job;
      - set `m.pushClock` 31 s on and `tick`: one job;
      - run it, which fails and backs off 60 s;
      - commit a new head and `tick`: one job at once.
    - `TestPush_TheBaseBranchIsNeverPushed`: an instance whose branch is `main`, with a new commit on main. `tick` and run: `Push.Err` contains `is the workspace's base branch`, and origin's `main` is unchanged.
    - `TestPush_ABranchAtItsBaseCommitIsNotPushed`: an instance with no commit of its own; `tick` queues no job.
    - `TestPush_APausedSessionsCommitsArePushedOnce`: a Paused instance with an unpushed commit, whose head the tick reads once. One job; run it, and the next `tick` queues none.
    - `TestPush_AtMostFourAutomaticPushesAtOnce`: six instances in one workspace, each with a commit. The first `tick` queues 4 jobs. Delivering one queues one more.
    - `TestPush_PushNowAnswersWithWhatItPushed`: `m.Push(id, 7)` with `on == false`. Run the jobs: one `Reply{Req: 7, ID: id, Pushed: git.Pushed{Branch: "b-x", Head: tip}}` with no `Err`, and origin has the tip.
    - `TestPush_PushNowWaitsForThePushInFlightAndAnswersWithAFreshOne`:
      - `tick` and hold the job;
      - commit again, then `m.Push(id, 7)`: no reply and no job;
      - deliver the held result: one new job, and still no reply;
      - run it: the `Reply` for 7 names the new tip.
    - `TestPush_PushNowIgnoresTheBackoff`: after a failure, restore the URL and call `m.Push(id, 7)`. A job is queued at once, and it succeeds.
    - `TestPush_APushNowFailureIsTheRepliesErrorAndANotice`: with the URL bad, `m.Push(id, 7)` and run. The `Reply.Err` is non-nil, and one `Notice` carries `Req: 7`.
    - `TestPush_TurningTheSettingOffStopsAutomaticPushesNotPushNow`: after a failure, turn it off, move the clock past the backoff and `tick`: no job. `m.Push(id, 7)` still queues one (Review Focus 5).
    - `TestPush_ARemovedSessionsInFlightPushAnswersAndDropsItsState`:
      - `tick` and hold the job, then `m.Push(id, 7)`;
      - remove the instance (`removeEverywhere`) and deliver the result: no panic, and no new job;
      - `m.pushes` holds no entry for it after the next `tick`;
      - when the held job ran a push now, its `Reply` still arrives (Review Focus 4).
  - **Moved tests:**
    - `TestPush_ATerminalIsRefused`, in place of the old `pushInst(term)` case, stays in `TestRequests_RefuseWhatTheTUIRefuses`, unchanged.
    - The unstarted-session case: `m.Push` on an instance with no worktree replies with `Err` `push: <title> has no worktree`, without queuing a job.
- [ ] **Step 2: Run them to see them fail.** Run `loom job run -d "core push tests" -- sh -c 'CGO_ENABLED=0 go test ./core -run "TestPush|TestDeliverPush|TestRequests" -count=1'`. Expected: FAIL to compile on `PushView`, `pushClock` and `Reply.Pushed`.
- [ ] **Step 3: Implement `core/push.go`.**
  - **`maybePush()`**, on the loop:
    - Walk `m.Loaded()`. For each workspace, read `ws.cfg.GetPushOnCommit()` (a nil cfg is off) and `ws.cfg.GetBaseBranch()`.
    - For each instance, make sure it has a state and set its `auto`. Then drop states whose instance no loaded workspace holds.
    - Count the automatic pushes in flight.
    - Start an automatic push for each instance that passes the design's eligibility list, until the count reaches `maxAutoPushes`. The list: started; not a workspace terminal; not Loading, Deleting or Recoverable (Paused is allowed); head known and `!= st.head`; head `!= gw.GetBaseCommitSHA()`; not in flight; and not `(st.err != "" && head == st.failedOn && clock().Before(st.retryAt))`.
  - **`startPush(inst, ws, st, manual)`:**
    - capture `id`, `gw.GetRepoPath()`, `gw.GetBranchName()` and the configured base;
    - move `st.waiting` into the job's `reqs`, and clear `wanted`;
    - set `inFlight` and `manual`;
    - the job returns `pushResult` from `git.PushBranch(repo, branch, base, nil)`;
    - a manual push is spawned with `m.spawn`, an automatic one with `m.spawnBackground`.
  - **`Push(id, req)`:**
    - `admit(opPush, …)`. If the instance has no worktree, reply `Err` `push: <title> has no worktree`.
    - Otherwise append `req` to `waiting` and set `wanted`.
    - If nothing is in flight, `startPush(…, true)`.
  - **`deliverPush(r)`.** First, if the state still exists, clear `inFlight`.
    - **On success:** `head = r.pushed.Head`, `at = clock()`, and clear `err`, `errAt`, `failedOn` and `failures`.
    - **On failure:** `err = r.err.Error()`, `errAt = clock()`, `failedOn = r.pushed.Head`, `failures++`, and `retryAt = clock().Add(pushBackoff(failures))`.
    - **For a manual push,** for each req in `r.reqs`: `m.causedBy(req, func() { m.notifyErr(r.err) })` and `m.reply(req, Reply{ID: r.id, Err: r.err, Pushed: r.pushed})`. Then `ExpediteGitHub()` on success.
    - **For an automatic failure,** log `log.For("core").Info("push.failed", "instance", title, "err", …)` and raise no notice.
    - **Then:** if the state is `wanted` and its instance is still held (`m.holding`), `startPush(…, true)`. Finally `m.maybePush()`.
  - **`pushViewOf(inst) PushView`** reads the state, and returns zero with no state.
  - **Wiring.** `deliverHealth` calls `m.maybePush()` last. `viewOf` sets `v.Push = m.pushViewOf(inst)`.
  - **Cleanup.** Remove the old push code from `core/github.go`, and remove `pushResult` from `outcome`, since push is no longer tracked.
  - **Docs.** Update `core/README.md`: `Push` is push now, the pusher runs on the tick, and the `Reply` field list gains `Pushed`.
- [ ] **Step 4: Regenerate the protocol reference and run the core suites.**
  - Run `loom job run -d "protocol ref" -- sh -c 'CGO_ENABLED=0 go test ./core/rpc -run TestProtocolReference -update -count=1'`.
  - Then run `loom job run -d "core+rpc+app tests" -- sh -c 'CGO_ENABLED=0 go test ./core/... ./app/... -count=1'`.
  - Expected: PASS, including `TestModelView_CloneKeepsEveryField`, `TestCoreIsValueTyped` and `TestCause_…`.
- [ ] **Step 5: Commit** the files above plus `docs/specs/protocol.md`, with the message `[ADEVT-1161] feat(core): push a session's branch when its head moves, and push now`.

### Task 4: The web layer, its texts and its docs

**Files:**
- Modify: `internal/web/fleet.go`, `internal/web/api.go`, `internal/web/routes.go`, `internal/web/README.md`
- Modify: `internal/web/ui/src/commands/session.ts` and its test `session.test.ts`
- Modify: `internal/web/static/js/session.mjs`, two strings only.
  - *My call, against the classic app's leave-alone rule.* Its push sheet would otherwise promise a commit that no longer happens, before a kill that deletes the uncommitted work.
- Regenerate: `internal/web/ui/src/api/gen.ts`, `internal/web/api.fields`, `docs/specs/web-api.md` (`go generate ./internal/web`), and `internal/web/dist` (`pnpm run build` in `internal/web/ui`).
- Test: `internal/web/integration_test.go`, `internal/web/api_test.go`, `internal/web/fleet_test.go`

**Interfaces:**
- Consumes: `core.PushView`, `Reply.Pushed` (Task 3).
- Produces:
  - `type pushJSON struct { Auto bool "auto"; Head string "head"; At string "at"; Error string "error"; ErrorAt string "error_at" }`. Times are RFC 3339 UTC, and `""` when zero.
  - `sessionJSON.Push pushJSON` (`json:"push"`, always present).
  - `type pushedJSON struct { Branch string "branch"; Head string "head"; Notices []noticeJSON "notices" }`.
  - `func (l *Layer) pushSession(c *call, _ struct{}) (pushedJSON, error)`.

- [ ] **Step 1: Write the failing tests.**
  - In `fleet_test.go`, `TestSessionOf_CarriesThePushState`:
    - a view with `Push{Auto: true, Head: "abc", At: t0, Err: "boom", ErrAt: t1}` maps to `pushJSON{true, "abc", t0 RFC 3339, "boom", t1 RFC 3339}`;
    - a zero `PushView` maps to `pushJSON{}`, all `""`.
  - In `integration_test.go`, `TestIntegration_SessionCarriesItsPushState`: an owned session's `GET /api/v1/sessions/{id}` has a `push` object with keys `auto`, `head`, `at`, `error` and `error_at`, and `auto` is `false` for a workspace without the setting.
  - In `api_test.go`, `TestAPI_PushPushesTheTipAndAnswersIt`:
    - use `apiOnBranch` plus a bare origin;
    - `env.async(POST …/push)`, then `env.heldJob()` and `env.finish(job())`;
    - the answer is 200 with `pushedJSON{Branch: "b-live", Head: tip, Notices: []noticeJSON{}}`, and origin's branch is the tip;
    - a session with no `origin` remote answers 409, with the model's text, which starts `push b-live:`.
  - Keep `TestIntegrationListener_ASessionAnotherCallerCreatedIs404OnEveryIDRoute`'s `push` row as it is (404 for another token's session).
  - In `internal/web/ui/src/commands/session.test.ts`, change the three expected strings:
    - push body: `This pushes ${branch}'s commits to origin. It commits nothing.`;
    - both kill bodies end with `Commit first to keep them.`
- [ ] **Step 2: Run them to see them fail.** Run `loom job run -d "web tests" -- sh -c 'CGO_ENABLED=0 go test ./internal/web -run "TestSessionOf|TestIntegration_Session|TestAPI_Push" -count=1'`. Expected: FAIL to compile on `pushJSON`.
- [ ] **Step 3: Implement.**
  - **`sessionOf`** fills `Push`.
  - **`pushSession`** calls `c.request(func(req core.ReqID) { l.client.Push(id, req) })` and answers `pushedJSON{Branch: reply.Pushed.Branch, Head: reply.Pushed.Head, Notices: notes}`.
  - **The route** for `/api/v1/sessions/{id}/push` changes:
    - its handler becomes `l.pushSession`;
    - its doc becomes: "Pushes the session branch's committed tip to `origin` with a plain push of that exact commit, never committing, forcing or opening a browser; refused for the workspace's base branch. `{branch, head, notices}`, `head` the full SHA pushed. A refusal or a failed push is 409 with the model's words. Past N s it is 202 `{"pending": true}` for a phone and 503 for a token.", with N taken from `replyWait`.
  - **`getSession`'s doc** gains: "`push` is `{auto, head, at, error, error_at}`: `auto` whether the session's workspace pushes on commit, `head` the last full SHA pushed since the daemon started (`""` for none) and `at` when, `error` the latest attempt's failure (`""` once a push succeeds) and `error_at` when."
  - **The texts.** Change the TS strings to match the test. In the classic `session.mjs`, change the same two sentences.
  - **`internal/web/README.md`:** the push route's answer and `session.push`.
- [ ] **Step 4: Regenerate and run.**
  - `loom job run -d "go generate web" -- sh -c 'go generate ./internal/web'`.
  - `loom job run -d "web ui build" -- sh -c 'cd internal/web/ui && pnpm run check && pnpm run build && pnpm run dist:check'`.
  - `loom job run -d "web tests" -- sh -c 'CGO_ENABLED=0 go test ./internal/web/... -count=1'`.
  - Expected: PASS, including `TestContract_FieldsOnlyGrow`, `TestContract_GeneratedFilesAreFresh` and `TestDist_FirstLoadIsWithinBudget`.
- [ ] **Step 5: Commit** the sources, tests and regenerated files (`internal/web/dist`, `gen.ts`, `api.fields`, `docs/specs/web-api.md`), with the message `[ADEVT-1161] feat(web): a session's push state, and push now answers what it pushed`.

### Task 5: TUI texts, the agents' context, USAGE, and the whole branch

**Files:**
- Modify: `app/intents.go` (`runSubmitSelected`'s confirmation), `app/help.go` (the `KeySubmit` line)
- Modify: `session/loom_context_worktree.md`
- Modify: `USAGE.md`, `docs/specs/scripting.md` (only if it says `push_selected` commits)

- [ ] **Step 1: The TUI texts.**
  - The confirmation becomes `fmt.Sprintf("[!] Push branch '%s' to origin?", selected.Branch)`.
  - The help line becomes `Push the branch's commits to origin`.
  - Grep `app/` tests for the old strings and update any that pin them.
- [ ] **Step 2: The loom context.**
  - In "Only commits travel", drop the clause from "and when the user pushes it from loom" to "skipping commit hooks)". Keep "Merging this session into another takes its commits alone."
  - Add this bullet after it: "**Pushed commits are final.** In a workspace with push-on-commit on, loom pushes each commit you make to origin within seconds, and it never force-pushes: don't amend, rebase or reset a commit once you've made it."
- [ ] **Step 3: `USAGE.md`.**
  - The `p` key row: "Push the branch's commits to origin (with confirmation)".
  - "Push to Remote": a plain push of the committed tip, with no commit, no `gh` and no browser. The workspace's base branch is never pushed. Point to push on commit.
  - **A new "Push on commit" subsection:**
    - the setting (Settings → Push on Commit, `push_on_commit` in `<repo>/.loom/config.json`, off by default);
    - what it pushes and when: within seconds of a commit, paused sessions once, never the base branch or a branch with no commits of its own;
    - the backoff;
    - the four-at-once cap;
    - that a `pre-push` hook or an SSH passphrase prompt past 30 s fails the push;
    - that a rewritten branch stays an error, because loom never forces;
    - that `kill` keeps origin's copy.
  - **The phone's actions** (around "push commits first"): push pushes commits only, and the kill sheet says to commit first.
  - **The integration section's `push` paragraph:** push now, `{branch, head, notices}`, and `session.push`'s fields, as in the route docs.
  - **The config table:** a row for `push_on_commit` (bool, `false`, in a workspace's own config).
- [ ] **Step 4: Verify the whole branch.**
  - `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')` prints nothing.
  - `loom job run -d "full tests" -- sh -c 'CGO_ENABLED=0 go test -timeout 30m ./...'`: PASS. This includes `TestRepo_ClaudeMDStructure` and `TestLoomContext_NamesRealSessionFlags`.
  - `loom job run -d "vet" -- sh -c 'CGO_ENABLED=0 go vet ./...'`: clean.
  - `loom job run -d "race core+web+git" -- sh -c 'CC=clang CGO_ENABLED=1 go test -race ./core/... ./internal/web/... ./session/git/...'`: PASS.
  - `loom job run -d "windows build" -- sh -c 'GOOS=windows CGO_ENABLED=0 go build ./...'`: builds, since `WaitDelay` and the push env are portable.
  - golangci-lint is skipped, as the root `CLAUDE.md` allows. Say so in the summary.
- [ ] **Step 5: Commit** `app/intents.go app/help.go session/loom_context_worktree.md USAGE.md` (plus `docs/specs/scripting.md` if changed), with the message `[ADEVT-1161] docs(app,session): push pushes commits only; agents know pushed commits are final`.
