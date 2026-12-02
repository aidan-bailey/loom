# Cards You Can Decide From, and Talk Through — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Owner cards carry context, fix options, what each word does and a ready redo, and the owner can discuss any question with the manager from the PWA or the TUI.

**Architecture:** The manager's hand-over gains `CONTEXT:` and `OPTION:` lines that the judge (`internal/flowcore`) stores on the parked question, beside an engine-owned table of what each word does. A discussion turn is a new agent run that continues the manager's Claude session (`--resume`, the same spec prefix, no `LOOM_FLOW_PLAN`), started by `loom flow run|draft discuss` and settled by a `loom flow agent follow` job. The state stores only the owner's entries, and flowview reads each reply from the turn's agent record when it builds the card. `Core.DiscussFlow` and a web route reach the command; the PWA card and the TUI overlay show the thread.

**Tech Stack:** Go (cobra CLI, Bubble Tea TUI, testify), TypeScript/React (Vitest) for the PWA, the flow plugin's agent definition (Markdown).

**Spec:** `docs/superpowers/specs/2026-12-02-manager-card-discussion-design.md`

## Global Constraints

- Tests run with `CGO_ENABLED=0`; run builds, tests, `go vet` and `pnpm run check` through `loom job run -d "<what>" -- <cmd>`. `internal/cli` tests need `-timeout 30m`.
- Never edit generated files: `go generate ./core/rpc` (methods_gen.go), `go test ./core/rpc -run TestProtocolReference -update` (protocol.md), `go generate ./internal/web` (gen.ts, web-api.md, api.fields), `pnpm run build` in `internal/web/ui` (the committed `internal/web/dist/`).
- The web JSON only grows: add fields and routes, never rename or remove (`TestContract_FieldsOnlyGrow`).
- `flow/plugin/agents/manager.md`'s frontmatter (model, effort, maxTurns, cacheTtl) stays as it is; only its body changes.
- One writer of a run's or a draft's state file at a time: the engine, `answer` and `discuss`, each under the run's lock (`lockRunState`).
- A discussion turn's agent record has no `Plan`, so its job carries no `LOOM_FLOW_PLAN` and the guard refuses every Write and Edit.
- The TUI holds no model object (`TestTUIHoldsNoModelObject`); `core` imports no UI.
- Format with `gofmt -w $(git ls-files '*.go' | grep -v '^vendor/')`; commit by path, conventional commits scoped by package (`feat(flowcore): …`), ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Limits: `flowcore.DiscussTurns = 12` turns per question; `flowcore.DiscussMax = 4 << 10` bytes per owner message; a reply's text on a card is cut to `flowview.replyMax = 6 << 10` bytes, ending `… (the whole reply: <report path>)`.

## Review Focus

- **A turn that ends on a usage limit or an API error.** The card shows the failure, Ask works again, and the next turn continues the last session that has an id, never the failed one's empty one. Test in Task 2: `TestDiscuss_ATurnThatFailedLeavesTheLastSessionToContinue`.
- **An answer while the turn is still queued, before it starts.** The cancel reaches the queued job, the record ends cancelled, and the card shows no reply. Test in Task 2: `TestAnswer_CancelsAQueuedTurn`.
- **A follower job lost with a daemon restart.** The next `discuss` settles the ended turn before deciding it is still running. Test in Task 2: `TestDiscuss_SettlesAnEndedTurnNobodyFollowed`.
- **The question changes while the TUI overlay is open.** A refresh for another key never puts its thread on the open card. Test in Task 4: `TestFlowCard_ARefreshForAnotherKeyLeavesTheThread`.
- **A reply or hand-over whose OPTION is `stop`, or a word the kind doesn't take.** It is dropped and never becomes a button; a reply that is only OPTION lines shows an empty text with its buttons. Tests in Task 1, `TestJudge_OptionsTheQuestionRefusesAreDropped`, and Task 2, `TestReadReply_OnlyOptions`.

---

### Task 1: The card's content — context, options, word meanings, the ready redo

**Files:**
- Modify: `internal/flowcore/parse.go` (Verdict, ParseVerdict), `internal/flowcore/state.go` (Question), `internal/flowcore/judge.go` (Judge.Redo, verdict, giveUp, options)
- Create: `internal/flowcore/words.go`
- Modify: `internal/flowdraft/engine.go` (the draft's Judge sets `Redo: true`), `internal/flowrun/judge.go` (`ManagerBrief`'s report instructions), `internal/flowdraft/briefs.go` (the draft's report instructions)
- Modify: `flow/plugin/agents/manager.md` (the hand-over's new lines)
- Modify: `internal/flowcore/README.md`
- Test: `internal/flowcore/parse_test.go`, `internal/flowcore/judge_test.go`, `internal/flowcore/answers_test.go`, `internal/flowrun/judge_test.go` (if it pins the brief) and `bash flow/lib/test.sh`

**Interfaces:**
- Produces:
  - `type Option struct { Answer string \`json:"answer"\`; Note string \`json:"note,omitempty"\`; Redo bool \`json:"redo,omitempty"\` }` in `internal/flowcore`
  - `Verdict.Context string`, `Verdict.Options []Option`
  - `func ParseOption(value string) Option`: the answer before the first ` — ` (else ` -- `), the note after it, both trimmed. No separator means all of it is the answer.
  - `Question.Context string \`json:"context,omitempty"\``, `Question.Options []Option \`json:"options,omitempty"\``, `Question.Manager string \`json:"manager,omitempty"\`` (the name of the last manager step that handled the question)
  - `Judge.Redo bool`: an owner's text goes back to the manager (the draft's rounds)
  - `func RedoText(step, report, saved, problem string) string`
  - `func WordMeaning(kind, word string, draft bool) string`

- [ ] **Step 1: Write the failing tests**

```go
func TestParseVerdict_ContextAndOptions(t *testing.T) {
	v, err := ParseVerdict("OWNER: which?\nCONTEXT: S2's check failed on a renamed field.\nREADING: silent\nOPTION: rename it back — keeps the contract; one fixer\nOPTION: keep the new name -- the contract changes\nRECOMMEND: rename it back\nSTATUS: DONE", nil)
	require.NoError(t, err)
	assert.Equal(t, "S2's check failed on a renamed field.", v.Context)
	assert.Equal(t, []Option{{Answer: "rename it back", Note: "keeps the contract; one fixer"}, {Answer: "keep the new name", Note: "the contract changes"}}, v.Options)
}

func TestParseVerdict_AReportWithoutTheNewLinesReadsAsBefore(t *testing.T) // OWNER/READING/RECOMMEND only: Context "", Options nil

func TestParseOption_NoSeparatorIsAllAnswer(t *testing.T) // ParseOption("accept") == Option{Answer: "accept"}

func TestJudge_AHandOverCarriesContextOptionsAndItsStep(t *testing.T) {
	// the fake manager reports OWNER + CONTEXT + two OPTIONs on a design-finding;
	// the parked question has Context, both Options, and Manager == MgrStep(id, "", key, 1)
}

func TestJudge_OptionsTheQuestionRefusesAreDropped(t *testing.T) {
	// OPTION: stop — … and OPTION: retry — … on a design-finding (takes a decision, accept or stop):
	// both are dropped; OPTION: accept — … is kept. On a draft's Last-round question only continue is kept.
}

func TestJudge_GivingUpOnFormOffersARedoFirst(t *testing.T) {
	// a Redo judge (Open, as the draft's): both attempts' Check fails with "FIX: Story 2: the story id doesn't read";
	// the card's Options[0] == Option{Answer: RedoText(step2, report2, saved, problem), Redo: true}
	// and the text contains step2, report2, saved and the problem.
}

func TestJudge_GivingUpOnAnUnfinishedRunOffersNoRedo(t *testing.T) // both attempts report Status "failed": no Option has Redo

func TestJudge_ARunsGiveUpOffersTheManagersAnswerNotARedo(t *testing.T) {
	// a judge without Redo; the answer passes CheckAnswer, the plan edit fails Check twice:
	// Options holds Option{Answer: <the manager's answer>, Note: contains "its plan edit was rejected"} and no Redo option
}

func TestWordMeaning_EveryWordOfEveryKindHasOne(t *testing.T) {
	for kind, t2 := range takes { for _, w := range t2.words { assert.NotEmpty(t, WordMeaning(kind, w, false), kind+" "+w) } }
	for kind, t2 := range answerKinds { for _, w := range t2.words { assert.NotEmpty(t, WordMeaning(kind, w, true), kind+" "+w) } }
	assert.NotEmpty(t, WordMeaning(KindTriage, WordContinue, true)) // the Last round's two words, every draft kind
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "flowcore tests" -- env CGO_ENABLED=0 go test ./internal/flowcore -run 'TestParseVerdict_|TestParseOption_|TestJudge_|TestWordMeaning_'`
Expected: FAIL, because `Option`, `Verdict.Context`, `WordMeaning` and `RedoText` are not defined.

- [ ] **Step 3: Implement**

- `ParseVerdict` reads `CONTEXT:` into `Context` and each `OPTION:` through `ParseOption` into `Options`, in order. Neither line is ever an error.
- The judge's hand-over sets `q.Context`, `q.Options = j.options(*q, v.Options)` and `q.Manager = a.name`, in both `verdict` (when `v.Answer == ""`) and `giveUp`.
- `func (j *Judge) options(q Question, opts []Option) []Option` keeps an option only when its answer is not `stop` and passes `j.Answers` (else `CheckAnswer`). On a `q.Last` question it passes only `continue`.
- `giveUp`: when `j.Redo` and the attempt's report read (`a.v.Answer != "" || a.hand`), it prepends `Option{Answer: RedoText(a.name, a.path, saved, problem), Redo: true}`. When not `j.Redo` and `a.v.Answer` passes the check, it adds `Option{Answer: a.v.Answer, Note: "the manager's answer; its plan edit was rejected: " + problem}`.
- `RedoText` returns `Redo: keep your settlement from <step> (its report <report>), re-apply <saved>, and fix: <problem>`. It leaves out the clause of an empty `report` or `saved`.
- `words.go` holds one table per engine (`runMeanings`, `draftMeanings`, `map[string]map[string]string`) and the Last round's two lines. Write each line from what the engine does with the word: `flowrun`'s answer handling, `flowdraft/decide.go`, `flowdraft/owner.go` and `internal/cli`'s `answer` commands. Examples: the draft's `triage`/`continue`: "ends the triage as the skeleton stands: no cross-story decisions are made, and each fixer settles its own findings"; the run's `gate-failure`/`retry`: "runs the story's gates again as the tree stands".
- The draft engine's `Judge` sets `Redo: true`.
- The report instructions in `ManagerBrief` and the draft's briefs list `CONTEXT:` and `OPTION:` in the hand-over.
- `manager.md`'s Report section shows them. It asks for two or three options where there are real alternatives, each answer in the question's form and written to stand alone, never `stop`, and `RECOMMEND:` naming one.

- [ ] **Step 4: Run the tests, the package suites and the flow plugin's checks**

Run: `loom job run -d "flow engines tests" -- env CGO_ENABLED=0 go test ./internal/flowcore/... ./internal/flowrun/... ./internal/flowdraft/...` and `bash flow/lib/test.sh`
Expected: PASS. Any golden brief, or the fake manager reports the run and draft tests replay, is updated to the new instructions.

- [ ] **Step 5: Commit**

```bash
git add internal/flowcore internal/flowrun internal/flowdraft flow/plugin/agents/manager.md
git commit -m "feat(flowcore,flow): cards carry context, fix options, word meanings and a ready redo" -- internal/flowcore internal/flowrun internal/flowdraft flow/plugin/agents/manager.md
```

---

### Task 2: Discussion — state, the `discuss` and `follow` commands, the thread read

**Files:**
- Create: `internal/flowcore/discuss.go` (Turn, TurnName, limits, briefs, ReadReply)
- Modify: `internal/flowcore/state.go` (`Common.Threads`, `Answer.Thread`, `Common.Answer` moves the thread)
- Create: `internal/cli/flow_discuss.go`; Modify: `internal/cli/flow_run.go`, `internal/cli/flow_draft.go` (register `discuss`; `answer` cancels a running turn), `internal/cli/flow_agent.go` (`follow`)
- Modify: `internal/flowview/find.go` (`Summary.Thread`, `Summary.Discuss`), new `internal/flowview/thread.go`
- Modify: `internal/flowrun/record.go` (the Notes line), `internal/flowdraft/doc.go` (the draft summary's line)
- Modify: `flow/plugin/agents/manager.md` (a Discussion section), `USAGE.md` (the two commands), `internal/flowcore/README.md`, `internal/flowview/README.md`, `internal/cli/README.md`
- Test: `internal/flowcore/discuss_test.go`, `internal/flowcore/answers_test.go`, `internal/cli/flow_discuss_test.go`, `internal/flowview/find_test.go`, `internal/flowrun/record_test.go`

**Interfaces:**
- Consumes: `Question.Manager`, `Option`, `ParseOption` (Task 1)
- Produces:
  - `type Turn struct { Text string \`json:"text"\`; Run string \`json:"run"\` }`; `Common.Threads map[string][]Turn \`json:"threads,omitempty"\``; `Answer.Thread []Turn \`json:"thread,omitempty"\``
  - `const DiscussTurns = 12`; `const DiscussMax = 4 << 10`
  - `func TurnName(id, key string, n int) string`: `<id>-talk-<first 8 hex of sha256(key)>-<n>`
  - `func DiscussBrief(id, plan string, q Question, takes, answers, message string) string` (a fresh turn); `func DiscussPrompt(message string) string` (a turn that continues a session)
  - `func ReadReply(report string) (text string, options []Option)`
  - `type ThreadEntry struct { Owner bool; Text string; Options []flowcore.Option; Replying bool; Failed string; Run string }` in `internal/flowview`; `Summary.Thread []ThreadEntry`; `Summary.Discuss bool`
  - CLI: `loom flow run discuss RUN --key KEY < MESSAGE`, `loom flow draft discuss DRAFT --key KEY < MESSAGE`, `loom flow agent follow ID`

- [ ] **Step 1: Write the failing tests**

```go
// internal/flowcore
func TestCommon_AnswerMovesTheThreadIntoTheRecord(t *testing.T) {
	// st parked on key k with Threads[k] = []Turn{{Text: "why?", Run: "r1"}}; st.Answer("accept", "", FromOwner, "")
	// → st.Answers[last].Thread == that slice, and st.Threads has no k
}
func TestTurnName(t *testing.T) // TurnName("r", "ctx:x:1", 2) == "r-talk-<hash>-2", the hash as MgrStep's
func TestReadReply_ProseAndOptions(t *testing.T) // "It fails because…\n\nOPTION: rename — one fixer" → text "It fails because…", one option
func TestReadReply_OnlyOptions(t *testing.T)     // "OPTION: accept — fine" → text "", one option

// internal/cli (fake daemon, as flow_run_test.go builds one)
func TestDiscuss_RefusesAnotherQuestionsKey(t *testing.T)
func TestDiscuss_RefusesARunWithNoSpec(t *testing.T)
func TestDiscuss_FirstTurnContinuesTheManagersSession(t *testing.T) {
	// q.Manager names a record with Session "s1" and Prefix "p.md": the queued argv holds "--resume s1",
	// "--append-system-prompt-file p.md" and the DiscussPrompt text; the turn's record has no Plan;
	// the job env has no LOOM_FLOW_PLAN; Threads[key] gains the turn; st.Agents gains its name;
	// a follow job "loom flow agent follow <turn>" is queued; the manager step's record is unchanged
}
func TestDiscuss_AQuestionNoManagerSawStartsAFreshRunOnTheSamePrefix(t *testing.T) // prefix bytes == the spec at base
func TestDiscuss_ALaterTurnContinuesThePreviousTurn(t *testing.T)
func TestDiscuss_RefusesWhileATurnRuns(t *testing.T) // "the manager is still replying"
func TestDiscuss_SettlesAnEndedTurnNobodyFollowed(t *testing.T) // the record says running, its job finished: settled, then accepted
func TestDiscuss_ATurnThatFailedLeavesTheLastSessionToContinue(t *testing.T) // last turn USAGE_LIMIT with no session → resumes the one before
func TestDiscuss_RefusesPastTheTurnLimit(t *testing.T)
func TestDiscuss_AFollowerThatCantBeQueuedCancelsTheTurn(t *testing.T) // nothing saved, the agent job cancelled
func TestAnswer_CancelsARunningTurn(t *testing.T) // run and draft: the turn's record ends cancelled
func TestAnswer_CancelsAQueuedTurn(t *testing.T)

// internal/flowview
func TestSummary_ThreadReadsRepliesFromTheTurnsRecords(t *testing.T) {
	// two turns: the first's record DONE with a report → owner entry, manager entry with text and options;
	// the second's record running → owner entry, manager entry Replying; Discuss true
}
func TestSummary_AFailedTurnShowsWhy(t *testing.T)
func TestSummary_ARunWithNoSpecOffersNoDiscuss(t *testing.T)
func TestSummary_AReplysOptionsAreCheckedAsTheQuestionsAnswer(t *testing.T) // stop and a word the kind refuses are dropped
func TestSummary_ALongReplyIsCutWithItsPath(t *testing.T)

// internal/flowrun
func TestRecord_CountsDiscussedQuestions(t *testing.T) // Notes: "Discussed: 1 question, 3 turns."; no line when none (golden unchanged)
```

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "discuss tests" -- env CGO_ENABLED=0 go test -timeout 30m ./internal/flowcore ./internal/flowview ./internal/flowrun ./internal/cli -run 'TestCommon_Answer|TestTurnName|TestReadReply_|TestDiscuss_|TestAnswer_Cancels|TestSummary_|TestRecord_CountsDiscussed'`
Expected: FAIL, because the types and commands are not defined.

- [ ] **Step 3: Implement the flowcore half**

- Add `Turn`, `Threads`, `Answer.Thread` and the limits.
- `Common.Answer` copies `Threads[key]` into the appended `Answer` and deletes the key.
- `DiscussBrief` holds the run or draft id, the plan, the question (kind, story, key, paths, `takes`, text, the manager's ask, context and reading when set), the `## Answers` text, then the owner's message. It says that the manager is discussing this question with the owner, edits nothing, and may end with `OPTION:` lines.
- `DiscussPrompt` is a one-line frame ("The owner replies about the question you are discussing:") followed by the message.
- Both end with "End your reply with `STATUS: DONE` on a line of its own." The agent run's settle (`readResult`, `internal/cli/flow_agent_exec.go`) fails a report with no `STATUS:` line and writes no `report.md`, so a reply without one would show only as a failure. Pin it with `TestDiscussPrompt_AsksForTheStatusLine` and `TestDiscussBrief_AsksForTheStatusLine`.
- `ReadReply` splits off the `OPTION:` lines (through `TagLine` and `ParseOption`) and drops a trailing `STATUS:` line. The rest, trimmed, is the text.

- [ ] **Step 4: Implement the CLI half**

`flow_discuss.go` has one `func (d *client) discuss(out io.Writer, w discussWhere, key, message string) error` behind both commands. `discussWhere` carries the state's load and save for a run or a draft, the agents dir, the flow root, the cwd and a `*runFX` for `writePrefix`. Under `lockRunState`:

1. The question is parked and its key is `--key`, else refuse as `answer` does.
2. `st.Spec != ""`, else refuse with "<id> has no spec, so there is no manager to discuss it with".
3. Fewer than `DiscussTurns` turns.
4. The last turn's record: when it is running and its job has finished, settle it (`settleAgent`); when it is still running, refuse with "the manager is still replying".
5. Choose the session to continue: the newest turn whose record has a `Session`, else `q.Manager`'s record. Resume it with `agentCommand(… DiscussPrompt(message), session, nil, rec.Prefix)`. With neither, `writePrefix(turn)` and `agentArgv(root, managerRole, "", cwd, DiscussBrief(…), nil, prefix)`.
6. `startAgent` with `AgentRecord{ID: TurnName(id, key, n), Role: managerRole, Cwd: cwd, Prefix: prefix}` and no `Plan`.
7. Queue the follower: `flowJob([loom, "flow", "agent", "follow", turn], …, cwd, 0)` through `submitFlowJob`.
8. Append the turn to `Threads[key]` and its name to `st.Agents`, then save.

Any failure from step 6 on cancels what was queued (`cancelAgentRun`, `cancelJobs`), saves nothing and refuses. On success it prints `asked the manager: <turn>, job <n>`.

- `loom flow agent follow ID` is `waitAgent` with a deadline 24 hours out, under `rejoin`. It needs no exit-75 loop.
- Both `answer` commands, after recording the answer and before they return, call `cancelTurn(d, agents, answer.Thread)`, which cancels the last turn's run when its record is still running. A failure is said on stderr and changes nothing about the answer.
- Register `discuss` in `newFlowRunCmd` and `newFlowDraftCmd`.

- [ ] **Step 5: Implement the read half and the counts**

- `thread.go`'s `threadOf(agents string, turns []flowcore.Turn, keep func(flowcore.Option) bool) []ThreadEntry` builds, for each turn, an owner entry and then the manager's entry from the turn's record:
  - running: `Replying`;
  - ended with `report.md`: `ReadReply`, options kept by `keep`, text cut to `replyMax` with the path;
  - otherwise: `Failed` set to the record's `Why`, else its status.
- `keep` is the check the question's answer takes: `CheckDraftAnswer` for a draft and `CheckAnswer` for a run, never `stop`, only `continue` on a `Last` question.
- `summaryOf` sets `Thread` and `Discuss` (`st.Spec != ""` and fewer than `DiscussTurns` turns) beside `OpenQuestion`.
- The run record's Notes add `- Discussed: <n> question(s), <m> turns.` when `n > 0`, counted from `Answers[].Thread`. The draft's summary doc adds the same line.
- `manager.md` gains a `## A discussion` section: talk plainly and briefly, read code to check a claim, never edit, end with `OPTION:` lines when proposing an answer, each written to stand alone, never `stop`, and always close with `STATUS: DONE`.
- Add both commands to `USAGE.md`.

- [ ] **Step 6: Run the tests and the suites**

Run: `loom job run -d "flow suites" -- env CGO_ENABLED=0 go test -timeout 30m ./internal/flowcore/... ./internal/flowview/... ./internal/flowrun/... ./internal/flowdraft/... ./internal/cli/...` and `bash flow/lib/test.sh`
Expected: PASS

- [ ] **Step 7: Commit**

```bash
git commit -m "feat(flowcore,cli,flowview): discuss a parked question with the manager" -- internal/flowcore internal/cli internal/flowview internal/flowrun internal/flowdraft flow/plugin/agents/manager.md USAGE.md
```

---

### Task 3: Core, the wire and the PWA card

**Files:**
- Modify: `core/view.go` (FlowCard, FlowOption, FlowTurn), `core/flow_cards.go` (`flowCardOf`, `DiscussFlow`), the Core interface and `core/loop_core.go`, `core/requests.go` or wherever `opAnswerFlow` is declared
- Generated: `core/rpc/methods_gen.go`, `docs/specs/protocol.md`
- Modify: `internal/web/flow.go` (flowQuestionJSON, new JSON types), `internal/web/routes.go` (the discuss route) and its handler
- Generated: `internal/web/ui/src/api/gen.ts`, `docs/specs/web-api.md`, `internal/web/api.fields`, `internal/web/dist/`
- Modify: `internal/web/ui/src/panels/flow/FlowBody.tsx`
- Modify: `core/README.md`, `internal/web/README.md` if they list the card's fields
- Test: `core/flow_cards_test.go`, `internal/web/flow_test.go`, `internal/web/ui/src/panels/flow/flow.test.tsx`

**Interfaces:**
- Consumes: `Question.Context/Options/Manager`, `WordMeaning` (Task 1); `Summary.Thread/Discuss`, `ThreadEntry`, `DiscussMax` (Task 2)
- Produces:
  - `type FlowOption struct { Answer, Note string; Redo, Recommended bool }`, `type FlowTurn struct { Owner bool; Text string; Options []FlowOption; Replying bool; Failed string }`
  - `FlowCard.Context string; Options []FlowOption; Meanings map[string]string; Thread []FlowTurn; Discuss bool; Replying bool`
  - `func (m *Model) DiscussFlow(id InstanceID, run, key, text string, req ReqID)` and the Core and Loop methods of the same name
  - JSON: `FlowQuestion.context`, `options` (`{answer, note, redo, recommended}`), `meanings`, `thread` (`{owner, text, options, replying, failed}`), `discuss`, `replying`; route `POST /api/v1/sessions/{id}/flow/discuss` `{run, key, text}`, client name `flowDiscuss`

- [ ] **Step 1: Write the failing tests**

```go
func TestFlowCards_ACardCarriesContextOptionsMeaningsAndThread(t *testing.T) {
	// a parked run whose Question has Context, two Options (RECOMMEND names the second) and a thread of one answered turn:
	// card.Context set; Options[1].Recommended; Meanings has a line for every word in card.Words; Thread has 2 entries; Discuss true
}
func TestFlowCards_ARedoMakesContinueSayItDropsTheWork(t *testing.T) // Meanings["continue"] contains "drops"
func TestFlowCards_AnEngineLostCardOffersNoDiscuss(t *testing.T)
func TestDiscussFlow_RunsDiscussWithTheTextOnStdin(t *testing.T) // runFlowAct swapped: args [kind, "discuss", run, "--key=" + key], stdin text
func TestDiscussFlow_RefusesWhatAnswerFlowRefuses(t *testing.T)  // same lookups: not the session's run, no worktree, unadopted launch
func TestDiscussFlow_RefusesATextOverTheLimit(t *testing.T)
```

```go
// internal/web
func TestFlowDiscuss_PostsToTheModel(t *testing.T) // 200 on the model's nil; 409 with its words on a refusal; 400 on a missing field
```

```tsx
// flow.test.tsx
it("shows the context, the options as buttons with the recommended one marked, and each word's meaning")
it("sends an option's answer through flowAnswer when tapped")
it("shows the thread, and a replying turn disables Ask")
it("sends the text through flowDiscuss on Ask and through flowAnswer on Answer with this")
it("offers no Ask when discuss is false")
```

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "core and web tests" -- env CGO_ENABLED=0 go test ./core ./internal/web -run 'TestFlowCards_|TestDiscussFlow_|TestFlowDiscuss_'`
Expected: FAIL, because the fields and the method are not defined.

- [ ] **Step 3: Implement core**

- `flowCardOf` takes the summary's `Thread`/`Discuss` too. It maps the options, marking `Recommended` where an option's answer equals `q.Recommend`.
- It sets `Meanings[w] = flowcore.WordMeaning(kind, w, draft)` for each word, with the Last round's meanings on a `Last` question. When an option is `Redo`, it appends to `Meanings["continue"]`: " This drops the manager's rejected work, which the redo option keeps."
- It maps the thread and sets `Replying` when the last entry is replying.
- `DiscussFlow` mirrors `AnswerFlow` with `opDiscussFlow`, refuses a text over `flowcore.DiscussMax`, and runs `[kind, "discuss", run, "--key=" + key]` with the text on stdin.
- Add the method to the Core interface and `Loop`, then regenerate: `go generate ./core/rpc` and `go test ./core/rpc -run TestProtocolReference -update`. Follow `docs/claude/INDEX.md`'s guide for adding a Core method.

- [ ] **Step 4: Implement the web layer and the card**

- Map the new card fields in `internal/web/flow.go`. Each new string field is a plain `string`, since none takes a fixed set of values.
- Add the route entry beside `flowAnswer`, with its doc in that entry's style.
- `go generate ./internal/web`.
- In `FlowBody.tsx`'s `Question`, show, in order:
  1. Context above the ask;
  2. the options as buttons (a recommended mark, the note under each), sent through `flowAnswer`;
  3. each word's button with its meaning under it;
  4. the thread (owner and manager entries, a reply's option buttons, "replying…", a failure line);
  5. the text field with **Ask** (`flowDiscuss`, disabled while replying or when `discuss` is false) and **Answer with this** (today's send, shown when `free`).
- `pnpm run build` in `internal/web/ui`.

- [ ] **Step 5: Run the tests, the web checks and the generated-file checks**

Run: `loom job run -d "core, rpc, web tests" -- env CGO_ENABLED=0 go test ./core/... ./internal/web/...` and `loom job run -d "pwa check" -- sh -c 'cd internal/web/ui && pnpm run check && pnpm run dist:check'`
Expected: PASS, including `TestGenerated_IsFresh`, `TestProtocolReference`, `TestContract_GeneratedFilesAreFresh` and `TestContract_FieldsOnlyGrow`.

- [ ] **Step 6: Commit**

```bash
git commit -m "feat(core,web): cards carry options, meanings and the discussion; Core.DiscussFlow" -- core docs/specs/protocol.md docs/specs/web-api.md internal/web
```

---

### Task 4: The TUI overlay and the `A` hint

**Files:**
- Modify: `ui/overlay/flowCardOverlay.go`, `app/state_flow_card.go`, the app's view-refresh path (where `m.list` takes a new snapshot) to refresh an open card
- Modify: `keys/keys.go` (`KeyAnswerFlow`), `ui/menu.go` (`addInstanceOptions`)
- Modify: `app/README.md`, `USAGE.md` (the overlay's keys)
- Test: `ui/overlay/flowCardOverlay_test.go`, `app/state_flow_card_test.go`, `ui/menu_test.go` (or wherever menu options are pinned)

**Interfaces:**
- Consumes: `core.FlowCard`'s new fields and `Core.DiscussFlow` (Task 3)
- Produces:
  - `FlowCardView` gains `Context string; Options []core.FlowOption; Meanings map[string]string; Thread []core.FlowTurn; Discuss, Replying bool`
  - `type FlowCardAct int` with `FlowCardNone`, `FlowCardAnswer`, `FlowCardAsk`; `func (o *FlowCardOverlay) HandleKeyPress(msg tea.KeyPressMsg) (closed bool, text string, act FlowCardAct)`
  - `func (o *FlowCardOverlay) SetThread(thread []core.FlowTurn, replying bool)`
  - `keys.KeyAnswerFlow` (`A`, help "answer flow")

- [ ] **Step 1: Write the failing tests**

```go
func TestFlowCardOverlay_OptionsAreNumberedBeforeTheWords(t *testing.T) // 2 options, words [accept stop]: "1" → option 1's answer, "3" → "accept"
func TestFlowCardOverlay_EnterAsksWhenDiscussIsOffered(t *testing.T)    // typed text + Enter → act FlowCardAsk
func TestFlowCardOverlay_TheAnswerKeySendsTheTextAsTheAnswer(t *testing.T) // ctrl+s → act FlowCardAnswer
func TestFlowCardOverlay_EnterAnswersWithoutDiscuss(t *testing.T)       // Discuss false: Enter → FlowCardAnswer, as today
func TestFlowCardOverlay_ReplyingRefusesAnAsk(t *testing.T)             // Replying: Enter does nothing and the hint says the manager is replying
func TestFlowCardOverlay_ShowsContextMeaningsAndThread(t *testing.T)     // Render contains each
func TestFlowCard_AnAskSendsDiscussFlowAndKeepsTheOverlayOpen(t *testing.T)
func TestFlowCard_ARefreshUpdatesTheThreadOfTheSameKey(t *testing.T)
func TestFlowCard_ARefreshForAnotherKeyLeavesTheThread(t *testing.T)
func TestMenu_ShowsAnswerFlowOnlyForASessionWithACard(t *testing.T)     // both sides
```

- [ ] **Step 2: Run them to see them fail**

Run: `loom job run -d "tui tests" -- env CGO_ENABLED=0 go test ./ui/... ./app/... ./keys/... -run 'TestFlowCardOverlay_|TestFlowCard_|TestMenu_ShowsAnswerFlow'`
Expected: FAIL

- [ ] **Step 3: Implement**

- **Render.** Context sits above the ask, the options (numbered 1..n, a mark on the recommended one) before the words (numbered on from n+1), and each word's meaning on its own line under it. The thread scrolls, showing its last entries within the overlay's height, with older entries reached by `pgup`/`pgdown`.
- **Text mode.** Enter returns `FlowCardAsk` when `Discuss` (else `FlowCardAnswer`). `ctrl+s` returns `FlowCardAnswer` when `FreeText`. The hints name both keys.
- **`handleStateFlowCardKey`.** It sends `DiscussFlow` on `FlowCardAsk`. That request's Reply clears the field and keeps the overlay open, showing "asked the manager", or puts the error in the overlay.
- **Refresh.** Wherever the app takes a new model snapshot, `refreshFlowCard()` finds the open card's session by ID (`viewByID`). When `flowCardOf` gives the same run and key, it calls `o.SetThread(c.Thread, c.Replying)`. Any other card leaves the overlay alone.
- **The `A` hint.** Add `KeyAnswerFlow` to `GlobalkeyBindings`; dispatch stays in Lua (`script/defaults.lua`). `addInstanceOptions` appends it to the action group when `m.instance.HasFlowCard()`.

- [ ] **Step 4: Run the tests and the TUI and script suites**

Run: `loom job run -d "tui suites" -- env CGO_ENABLED=0 go test ./ui/... ./app/... ./keys/... ./script/...`
Expected: PASS, including any test that pins the key table against `script/defaults.lua`.

- [ ] **Step 5: Commit**

```bash
git commit -m "feat(app,ui): the card overlay shows options, meanings and the discussion; A in the menu" -- ui app keys USAGE.md
```

---

### Task 5: Whole-branch verification

- [ ] **Step 1: Format and vet**

Run: `gofmt -l $(git ls-files '*.go' | grep -v '^vendor/')`, which must print nothing, and `loom job run -d "vet" -- env CGO_ENABLED=0 go vet ./...`

- [ ] **Step 2: Full suite, race, Windows build, docs lint**

Run: `loom job submit -d "full suite" -- env CGO_ENABLED=0 go test -timeout 30m ./...`, then `--after` it `CC=clang CGO_ENABLED=1 go test -race -timeout 30m ./...`, and `GOOS=windows CGO_ENABLED=0 go build ./...`. Then `go run ./tools/claudemd -v`.
Expected: PASS, with headroom left in every touched CLAUDE.md.

- [ ] **Step 3: e2e for the flow card path**

Run: `loom job run -d "e2e" -- go test -tags e2e ./e2e/...`
Expected: PASS

- [ ] **Step 4: Live check through a dev build**

Through the `loom-dev` skill, park a stub run on a question whose fake manager left options, and check four things in the TUI overlay: the options, the word meanings, an Ask, and the reply appearing without reopening. Screenshot the overlay.
