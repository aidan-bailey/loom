# Cards you can decide from, and talk through

Date: 2026-12-02. Branch `aidanb/manager-draft-card-questions`. Designed with the owner in a brainstorm the same day. Feedback n77 (from the "enforced flow" session) is folded in.

## Problem

When a run or a draft parks a question for the owner, the card (the PWA's flow board, the TUI's `A` overlay) shows the manager's one-line question, "the spec says", one recommendation, the paths, a button per word and, for some kinds, a text field. Two things are wrong with it:

1. **Too little to decide from.** The owner gets a short summary and a choice of words such as accept or stop. The card neither says what happened nor offers fixes, and a typed answer is final: it goes straight to the engine, with no way to ask the manager anything, push back on its recommendation, or try a different fix on it.
2. **The owner can't tell what a word does.** Feedback n77 is a case of both. The draft of `2026-11-30-flow-pipeline-part-3` parked on its triage card after the manager's settlement was rejected twice over a line format (`FIX: Story 2:` where the parser wanted `FIX: 2:`; the parser has been lenient since `ad878e4b`). `Judge.giveUp` (`internal/flowcore/judge.go`) put the parse error in Reading, the manager's triage answer (not a fix for the failure) in Recommend, and the rejected diff in Paths. The card offered "a decision, continue or stop". The owner had to work out that `continue` would end the triage with no contract decisions (the fixers would settle every cross-story finding on their own), then type the redo answer by hand.

The owner also didn't know the TUI answers cards (`A`, `script/defaults.lua`); nothing on screen says so.

The pipeline spec (`2026-11-25-flow-pipeline-design.md`, Out of scope) deferred "a 'discuss in a session' button on a card … only if owner questions turn out to need a conversation". They do.

## Goals

- A card says what happened and offers fixes, each one tap to send, with what each costs and the manager's pick.
- Every word on a card says what it would do to this question.
- When the manager's work failed only on format, the card offers a ready redo answer (n77).
- The owner can talk a question through with the manager from the card, on the PWA and in the TUI, and the conversation ends in an answer sent to that question.
- The TUI's card overlay is easy to find.

## Non-goals

- Streaming a reply as it is written. A reply shows whole when the turn ends; the agent runs already emit `stream-json`, so a later change can stream.
- Discussing the pipeline's gate cards (part 3, not built) or the `engine-lost` card, which have no question to discuss.
- A push notification for a reply.
- Changing the manager's pins (model, effort, turns, `cacheTtl`): they are the owner's.

## Anti-goals

- **A discussion that changes the run behind the owner's back.** A discussion turn edits nothing and answers nothing. Only the owner's tap or typed answer reaches the engine, through the same `answer` command as today.
- **A discussion that starts from nothing.** It must reuse the manager's session, with its reasoning about the question, and the same spec prefix bytes, so the cache serves the spec whenever it is still warm. A turn after the manager's one-hour cache has expired writes the prefix and the conversation again once, roughly $0.20–0.50 at Opus 5.5's one-hour write price (`flow/lib/prices.toml`); the card neither warns nor refuses (my call).
- **A second writer of the run's state file**, which would race the engine and `answer`.

## Approaches

The owner picked **A**.

- **A. Chat on the card.** Each owner message is one headless turn of the manager's own session: the resume path agent runs already have (`--resume`, with the spec in the cached `--append-system-prompt-file`, `internal/cli/flow_agent_exec.go`), the same guard, account and cost records. Replies show in the card, a thread on the PWA and in the `A` overlay; an answer the manager proposes becomes a button. One way of working on both screens, with no tmux pane to manage. Costs: no streaming; each reply comes whole after the turn, roughly 10–60 seconds.
- **B. A real Claude in a pane.** Discuss opens an interactive `claude --resume` of the manager in the worktree. Full Claude interface and live output, but the phone would mean typing into the PWA terminal, the pane needs a lifecycle, permission prompts appear, costs fall outside the run's records, and the manager would have to send the answer itself (an agent answering as the owner).
- **C. Hand the question to the design session.** It has the richest context, but the pipeline pauses it during a run (part 3), its long conversation is re-read every turn (the cost the pipeline exists to avoid), and it lacks the manager's reasoning about the card.

## Design

### §1 What a card shows

A question's card gains, beside what it has today:

- **Context**: what happened and why the engine stopped, from the manager's `CONTEXT:` line (§2). Shown first, above the question.
- **Options**: the fixes the manager offers, from its `OPTION:` lines (§2), each an answer in the question's form with what it does and costs. Each is a button that sends that answer. The one `RECOMMEND:` names is marked.
- **What each word does**: one line under each word's button, from a table the engine owns (§3), not from the manager, which can misstate the engine's behaviour.
- **The thread** of a discussion (§5), when there is one.

Today's Reading stays ("the spec says"). Recommend stays for a card whose manager gave no options.

### §2 The manager's hand-over

An `OWNER:` report gains two kinds of line. As today, each value is one physical line.

    OWNER: <the question, for the owner to read cold>
    CONTEXT: <what was being done, what went wrong, what the answer decides; a few sentences>
    READING: <what the spec says on it>
    OPTION: <an answer, in the form the question takes> — <what it does and what it costs>
    OPTION: …
    RECOMMEND: <the option it would pick, or the answer it would give>
    STATUS: DONE

The definition (`flow/plugin/agents/manager.md`) asks for two or three options where there are real alternatives, each written to stand alone (a later reader of `## Answers` needs nothing else), and never `stop`, which the card's own button covers. `OPTION:` and `CONTEXT:` lines are optional to the parser: a report without them reads as today. An option whose answer fails the question's check is dropped from the card and kept in the step's report. The check is the one the engine's answer path applies to that question: `Judge.Answers` (the draft's `CheckDraftAnswer`, else `CheckAnswer`), and a draft's fifth round takes only `stop` or `continue`.

`flowcore.Question` gains the context and the options, set where `Ask`, `Reading` and `Recommend` are set today (the judge's hand-over and `giveUp`).

The manager's briefs (`flowrun.ManagerBrief`, the draft's briefs in `internal/flowdraft/briefs.go`) name the new lines in their report instructions.

### §3 What each word does

Each engine keeps a table: for each kind it asks and each word that kind takes, one line saying what that word does to the question. For example, the draft's triage `continue`: "ends the triage as the skeleton stands: no cross-story decisions are made, and each fixer settles its own findings". The lines are written from what each engine's code does; a test fails when a word a kind takes (`takes`, `answerKinds` in `internal/flowcore/answers.go`) has no line.

When the judge gave up on a question whose manager left a settlement or an edit behind (§4), the card adds a line under `continue` saying that it drops that work.

### §4 The ready redo (n77)

When the judge gives up after the second attempt and the failure is one of form, the engine writes a ready answer and puts it first among the options. Failures of form:

- a report line that doesn't read (`ParseVerdict`'s error);
- an `ANSWER:` the question's check refuses;
- a plan edit that fails `check-plan`, or changes the story list.

The answer reads: "Redo: keep your settlement from `<step>` (its report `<report path>`), re-apply `<saved diff>`, and fix: `<the failure>`." It names the rejected step's report, which holds its `SETTLED:`, `FIX:`, `SPLIT:` and `WAVE:` lines, and the diff the engine saved, and is sent as owner text. The next round's manager reads both files the answer names (its definition lets it read any file a brief or an answer names), so it re-reads its own settlement rather than relying on the text. The engine records the redo in `## Answers` as it records any owner answer, paths included: later manager calls of the same draft read them while the files exist (my call).

A failure of form is told from the others by the attempt itself: the judge gave up on an attempt whose report read (it has an answer or a hand-over), so its problem is a refused answer or a failed check, never a run that did not finish. The problem memo is unchanged.

A run that did not finish, or a report with neither an answer nor a hand-over, is not a failure of form and gets no redo.

The redo works where an owner's text goes back to the manager: the draft's rounds (`decide`, `internal/flowdraft/decide.go`), whose next round's manager call applies the owner's text. In the run engine an owner's text goes to the developer, not the manager; there the card offers the manager's own failed answer as an option when the question's check accepts it, and Discuss covers the rest (my call).

### §5 Discussion

A **Discuss** action on every question card of a run or draft that has a spec opens a thread with the manager. A run with no spec has no manager prefix, and its cards offer no Discuss (my call).

- **Whose session.** The first turn continues the session of the last manager step that handled the question (the second attempt, when there was one). A question no manager saw (`lane`, `tree-moved`, `commit-failed`, `usage-limit`, and any kind outside the host's `Managed`) starts a fresh manager run whose system prompt holds the same spec prefix, so the spec is still read from the cache when it is warm. Each later turn continues the previous turn's session.
- **A turn is an agent run of its own.** It has its own name (built from the question's key and the turn's number, as `MgrStep` builds a step's) and its own record, and is started with the earlier run's session id, `--resume`, and the spec prefix (`agentCommand` already passes both). This is a new way to start an agent run: today's `agent answer` resumes only a run parked at a question or its turn cap. The manager step whose session it continues is left untouched, since the engine replays its memoized record (my call).
- **A turn.** The owner's message is the turn's prompt, prefixed with a short frame saying the owner is discussing the question with it. The manager replies in prose. When it would propose an answer it ends with `OPTION:` lines in §2's form, which become buttons under that reply, checked as §2 checks a card's options.
- **No edits, no answers.** A discussion turn's job carries no `LOOM_FLOW_PLAN`, so the guard refuses every Write and Edit; its git is held to the read-only commands, as the manager's is. Nothing a turn says reaches the engine: only an answer the owner sends does, through `answer --key` as today.
- **The definition.** `manager.md` gains a section on discussion: talk plainly and briefly, read code to check a claim, never edit, write every option to stand alone, and never offer `stop`.
- **Where the thread lives.** In the engine's state beside the open question, keyed by the question's key, not in the `Question` fields the engine rebuilds when it parks: a re-park, a replay or a resume of the same question keeps the thread. When the question is answered, the answer's record keeps its thread.
- **Nobody writes a reply.** The state holds only the owner's entries: the text and the turn's agent run name. A manager reply is read from that run's own report when the run ends, wherever a card is built (the board, the flow summary, `show`). A turn is running while its run has no report. So a daemon restart, or a client that went away, loses nothing, and the state file gains no new writer (my call).
- **The command.** `loom flow run discuss <run> --key <key>` and `loom flow draft discuss <draft> --key <key>`, the message on stdin. Like `answer`, it refuses when the open question is another one, and it writes the state file only under the run's lock. It records the owner's entry, queues the turn's agent job through the work queue, and returns; it does not wait for the reply.
- **One turn at a time.** A message sent while a turn runs is refused with "the manager is still replying". An owner's answer while a turn runs is taken, and cancels the turn's job; a cancelled turn shows no reply (my call).
- **Core.** `Core` gains `DiscussFlow(id, run, key, text)`, which runs the command in the session's worktree as `AnswerFlow` runs `answer`, through the same lookups and refusals (`core/flow_cards.go`). Its Reply comes once the message is recorded and the turn queued, well inside `flowActTimeout`. The reply reaches the clients through the session's flow summary, which refreshes when the turn's job ends. Adding a method bumps no protocol version. The generated `core/rpc/methods_gen.go` and `docs/specs/protocol.md` are regenerated, never edited.
- **Costs.** Each turn is an agent run in `Common.Agents`, priced in the manager's row. The run's and the draft's record count the questions discussed and the turns.

### §6 The clients

- **The PWA** (`internal/web/ui/src/panels/flow/FlowBody.tsx`): the card shows Context, the options as buttons, each word's line, the thread, and a text field with two sends, **Ask** (to the manager) and **Answer with this** (today's typed answer). While a turn runs the card says the manager is replying, and Ask is disabled.
- **The TUI** (`ui/overlay/flowCardOverlay.go`, `app/state_flow_card.go`): the same content, with the thread scrolling. The overlay keeps its copy of the question as it opened, so what the owner is reading can't change under them, but it takes the thread and the "replying" state from each refresh of the same card key, so a reply appears without reopening it. Options and words are picked by key. In the text field, Enter asks the manager; sending the text as the answer takes a separate key the overlay names. An accidental question costs a turn, but an accidental answer can't be taken back, so Enter asks (my call).
- **Finding `A`.** The menu bar shows `A answer flow` while the selected session has a card.
- **The wire.** The card (`core.FlowCard`, `flowQuestionJSON` in `internal/web/flow.go`, the TS types generated from it) carries Context, options, word lines and the thread. The per-session flow summary must stay small: when a thread is long, the summary carries its latest entries, and the board's read (`ReadFlow`) carries it whole (the builder sets the bound).

## Constraints

- Repo rules hold: tmux only through `tmux.Command`, git and gh through `internalexec`, the TUI holds no model object, no test touches the real `~/.loom`, generated files are regenerated.
- The run's state file has one writer at a time: the engine, `answer` and `discuss`, each under the run's lock.
- `manager.md`'s pins stay as they are; only its body changes.
- Part 3 of the pipeline (on `aidanb/enforced-flow`) edits the same packages (`internal/flowcore`, `internal/flowdraft`, `core/flow_cards.go`, the board) and adds gate cards. The owner decided (2026-12-02) to plan this work now, from main; part 3's draft may be restarted on top of it. This work covers the kinds main has today; part 3's own kinds get their word lines in part 3.

## Left to the builder

- The frame text of a discussion turn, and the exact wording of each word's line.
- The TUI overlay's layout and keys, within §6.
- The thread's bound in the per-session summary.
- How an answer cancels a running turn's job.

## Tests

- The parser: `CONTEXT:` and `OPTION:` read; a report without them reads as today; an option the question's check refuses is dropped.
- The redo: offered for each failure of form, and not for a run that did not finish or a report with neither an answer nor a hand-over; draft only.
- The word table: every word of every kind, in both engines, has a line.
- `discuss`, both sides of each guard: refuses on another question's key and accepts its own; refuses while a turn runs and accepts after; an answer during a turn cancels it and the card shows no reply; a turn's job carries no `LOOM_FLOW_PLAN`; a run with no spec offers no Discuss.
- A discussion's first turn continues the session of the question's last manager step and leaves that step's record unchanged; one the manager never saw starts a run with the same prefix bytes; a later turn continues the previous turn.
- The thread survives a re-park and a replay of the same question, and a reply that ended while no client watched shows on the next card built.
- `Core.DiscussFlow`'s refusals mirror `AnswerFlow`'s.
- Web tests for the card's options, word lines, thread and two sends; TUI overlay tests for the same; the `A` hint shown only for a session with a card.
- `bash flow/lib/test.sh` for the definition's changes.
