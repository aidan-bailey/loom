# Feedback batch 8: what agents report, and what fixers are told

**Status:** proposed 2026-12-24. **Items:** ADEVT-1908 (a STATUS line with a remark, a final fixer with no checks), ADEVT-1909 (a report with no STATUS line), ADEVT-1910 (Minor findings missing from a fix round), ADEVT-1911 (one issue asked twice). **Builds on:** batch 7, which changes the same step of the run engine.

## Why

Small gaps between what an agent writes and what the engine reads stop a run for a person. The figures come from this host: 1,718 final reports of headless agents in 30 days, and the 97 records of the run engine, with 902 stories.

- **1908.** A fixer ended with `STATUS: DONE_WITH_CONCERNS (the concern is …)`. The engine compares the whole line, so finished work counted as failed. The concern was fair: the brief of the final round says "Run the story's Verify command ()". All 96 such briefs on record have that blank.
- **1909.** A drafter wrote its file and left out the STATUS line. Its report was thrown away, the draft waited for the owner, and a new drafter did the story again. 2 of 1,718 reports had no status. That is rare, and each one stops a run or a draft.
- **1910.** The question about a story's plan problems says how many Minor findings are kept, and people decide on them in their answer: 32 of 76 wanted them fixed at once. But the fixer never gets them, and once it stopped to ask what they were.
- **1911.** A review can find a design issue and a problem in the plan's own code. The engine asks about the first, has it fixed, and then asks about the second, though it is mostly the same matter. 28 of 30 design questions were followed by a second one, and all 28 were answered `accept`.

Four faults sit in the same functions. Without the first three, the change would do harm:

- **`accept` on a design finding doesn't do what its card says.** The card says "the fixers fix only the other findings". The engine sends the fixer all of them.
- **`accept` after a failed re-review loses that review's Minor findings.**
- **A re-reviewer isn't told what was decided,** and raises settled matters again.
- **Two fix rounds of one story can share a question.** The second then gets the first one's answer. An `accept` could so accept a Critical finding that nobody saw. It hasn't happened in the records.

## Goals

- A report that says how the work ended is read, whatever remark follows.
- An agent that forgot its status is asked for it once. Its work isn't done twice.
- One question settles everything a review raised about one matter, and says what it settles.
- A fixer gets every finding that its round is meant to fix, and the checks to run.

## Non-goals

- Guessing a status. A report with none that is asked for in vain fails as today.
- Asking again for an unreadable FINDING line or a missing VERDICT. It happened once, and that cause is fixed.
- Joining the plan problems to the question after a failed re-review. That is 14 stories of 902, and one more form of question.
- Matching a plan problem to a finding by its words. The engine never guesses which belong together.
- An answer that begins with "accept" and goes on. That is ADEVT-1912, in batch 9.
- An agent that a background task wakes after its report. Its short second message replaces the report, and 3 of 10 such reports lost their list of deviations. It goes to the run log.

## Constraints

- No status is added. A failed report stays `failed` in the records, with a mark beside it, so an older build can't take it for a success.
- What a question shows and what its answer covers change only for questions that this build asks first. A run that an older build has already asked keeps that build's text and path.
- `internal/cli/CLAUDE.md` is full. Its rule on the guard changes ("pass every other call" is no longer true for a turn that may only report), so something there has to be shortened. New rules go to `internal/flowcore` and `internal/flowrun`.
- The model, effort, tools and turn limits of the agents don't change. One sentence is added to the re-reviewer's definition (`flow/plugin/agents/story-reviewer.md`).

## ADEVT-1908: a status with a remark, and the final fixer's checks

### The status

A STATUS line is read as one of the four words, with or without a remark:

| Line | Read as |
|---|---|
| `STATUS: DONE_WITH_CONCERNS (the Verify command was blank)` | DONE_WITH_CONCERNS |
| `STATUS: DONE.` | DONE |
| `STATUS: DONE (two tests skipped)`, `STATUS: DONE - not tested on arm` | DONE_WITH_CONCERNS |
| `STATUS: BLOCKED: no database` | BLOCKED |
| `STATUS: DONE except the tests` | none: the remark isn't set off |
| `STATUS: DONE? no`, `STATUS: NOT DONE` | none |
| `STATUS: DONE (was BLOCKED)`, `STATUS: DONE_WITH_CONCERNS (task 4 is NOT DONE)` | none: it names a second status |
| `STATUS: NEEDS_CONTEXT (which one?)` with no QUESTION line | none: a remark isn't taken for the question |

- A remark is set off by a bracket, a colon, a semicolon or a dash with spaces. A comma or a full stop with words after it doesn't set one off (`DONE, except the tests`). Bold and backticks around the word are dropped. A status word counts as a second one only as a whole word in capitals.
- The last STATUS line decides. If it can't be read, an earlier one isn't used.
- A status word alone on a line still counts when there is no STATUS line. With a remark it doesn't: "DONE. All tests pass" is ordinary prose.
- Everything read as "none" is asked about under 1909.

### The final fixer's brief

It names no plan lines and no blank command. In their place it lists the Verify commands of the stories whose files its findings are in, each command once with its stories, and says: run those that cover what you changed, the engine runs the final gates after this round. For a finding in a file of no story it says: run the checks of the code you changed.

In 83 real briefs, 94% of the findings are in a story's files, and a brief gets 1 to 10 commands. The brief for a failed final gate drops its plan lines too. A story's own brief stays as it is, except that a blank Verify prints no sentence.

## ADEVT-1909: ask once for the status

When an agent's job has ended by itself with a report, and the status is missing or unreadable, or NEEDS_CONTEXT has no question, the engine resumes that session once and asks:

> Your report could not be read: *why*. The rest of it is kept, so reply with its status line only. If anything your brief asked for is not done, that is `STATUS: BLOCKED`. Otherwise it is `STATUS: DONE`, `STATUS: DONE_WITH_CONCERNS` or `STATUS: NEEDS_CONTEXT`, whichever is true, with nothing after the word. With NEEDS_CONTEXT, put a line `QUESTION: <your question>` before it. Run no command and change no file.

- **Only the STATUS and QUESTION lines are taken from the reply.** They are added to the first text, and every finding, verdict, answer and deviation still comes from there. A reply that repeats part of the report can so neither drop a finding nor add an approval: a reviewer whose first text has no verdict fails as today. The first text is saved before the agent is asked.
- **Unfinished work is BLOCKED.** Otherwise a reviewer that stopped half way could approve in a turn in which it can check nothing.
- **It can only report.** The guard that already watches every headless agent refuses Bash, Write and Edit in that turn, also when it can't read the call, and when the turn is resumed after a usage limit or an API error. At its turn limit the step fails. Without that, a stray commit would count as the agent's work. For batch 7, which takes commits by the times of an agent's jobs, this turn has no time of its own.
- **It is asked once.** If the second report has no status either, the step fails as today. The question says that the agent was asked again, and links the report.
- **It holds for every agent of both engines,** the manager and forked drafters included. A forked drafter is asked without parking anything.

**Never asked:** an agent that was killed, lost or cancelled, whatever it had written; one at its turn limit, a usage limit or an API error, which have their own paths; one that wrote more than one final message, because a background task woke it and the first may hold the real report; one whose failure somebody has already answered, whatever builds ran in between.

The board shows such an agent as failed only while no better report is there. Today a saved "failed" hides a later success.

A resume costs 1 to 5 cents while the session is still cached, up to about 50 afterwards.

## ADEVT-1911: one question for the design finding and the plan problems

When a story's review has a blocking design finding, its one question lists the design findings and the plan problems of that review, numbered. Its first line gives their numbers ("2 design findings and 3 plan problems"), since the TUI cuts a long text, and then it says what an answer covers:

| Answer | What happens |
|---|---|
| a decision | the fixer gets it with every finding and every plan problem; what the decision leaves as it is, stays |
| `accept` | the design findings and the listed plan problems stay as they are; a fixer gets the other findings. When nothing blocking is left, there is no fix round, and the Minor findings go to the final round |
| `stop` | ends the run, as today |

- The question asks for a word on each number, and tells the manager to name the plan problems when it hands the question to the owner, because the TUI shows only the manager's words.
- The fixer is told that a plan problem which the code already handles needs no change.
- **`accept` here is the owner's alone.** When the manager gives it, the question goes to the owner with the manager's reading, as the manager's `stop` does today. A design finding here is a Critical or Important one, and `accept` now leaves it in the code.
- **The re-reviewer is told the decision,** in every later round of the story, the one for plan problems included. Its brief and its own definition, which today says the opposite of the last two, name three cases:
  - *Decided to be fixed:* check the code against the decision. If it isn't done, it is a finding again, as severe as before.
  - *Left as it is:* no finding, and no plan problem.
  - *Left for the final round:* write it again, as a Minor finding.
- **New plan problems** from a later review are asked about as today. That question quotes what is settled and the answer. A line that repeats a settled one word for word isn't asked again. It is noted.
- `accept` in the final round leaves the design findings out too.
- **Later readers.** The doc pass, the review of the whole plan and the re-reviews of the final round get what the stories' questions about design findings and plan problems settled: the items, and the answer in its own words. They are told to raise one again only when something else in the code makes it worse. An `accept` after a failed re-review is not among them: it leaves severe findings open, and the last review should still speak of them.
- The meaning of `accept` on the card is reworded to match.

## ADEVT-1910: the Minor findings go along

The question about a story's plan problems lists the kept Minor findings. A decision sends them to the same fixer, unless it says which to leave. `accept` leaves them to the final round, as today.

- The fixer's brief says that the decision wins where it leaves a finding open. The re-reviewer writes a finding left for later again, as above, and so it reaches the final round.
- The record notes which Minor findings went with the round. They leave the kept list on the phone's flow page then, and would otherwise vanish from view.
- `accept` after a failed re-review keeps that review's Minor findings for the final round.

**Limit, written down:** a Minor finding that a decision leaves for later reaches the final round only if the re-reviewer writes it again. Today the engine carries it there itself. The note in the record shows what was handed over.

## With them

- **One question for one round.** The fix round that starts from plan problems gets question names of its own.
- **Nothing dropped without a word.** Plan problems in the final reviews, and Minor findings that the last re-review leaves, become notes in the record. Today they vanish.
- **The plan's figures.** `flow/lib/plan_measures.py` counts questions about plan problems by their opening words. It learns the new question, and counts a story once.

## Mixed builds

- **The new form of a question** is saved under the question's name before it is asked first. When an older build has asked it already, the old text and path stay. An answer counts in the new form only when the question that was answered was asked in it: the saved answer holds the text. Without both, an answer could settle items nobody saw, also when an older build ran in between.
- **The new question names** follow the same mark. A story whose plan question an older build asked keeps the shared names, and with them the old fault.
- **An older build that takes over** asks about the plan problems again, or sends Minor findings a second time. In two rare cases it can go on with a fix that its gates didn't run on: when it takes over in the middle of a final round, and when it asks again about plan problems that were settled and the answer starts a fixer. Preventing that would take a new schema number, which refuses every downgrade. It is written down instead.
- **A failed report from an older build** has no mark, so its question stands.

## Approaches considered

**Status with a remark.** (a) *Read it* (chosen). (b) *Tell the agents to write nothing after the word:* 1,716 of 1,718 do so already. (c) *Ask again for every remark:* a turn more, for nothing.

**No status.** (a) *Ask once for the last lines* (chosen). (b) *Ask for the whole report again, or let a reply replace it:* agents drop lines when they repeat themselves, and a dropped finding is an approval. (c) *A status word of its own:* a reader that doesn't know it prints "done". (d) *Take the drafter's file as proof:* a guess.

**Two questions.** (a) *One question for both* (chosen). (b) *Keep two, and quote the first answer in the second:* small, but it still costs a step of the manager, about $0.62, and stops a run that has no spec.

**Minor findings.** (a) *Hand them to the round* (chosen). (b) *Give the fixer the paths of the reports:* the final round would send the same findings again.

## Choices for the owner

1. **`accept` on a design finding.** Proposed: it really leaves the finding as it is, as the card has always said. Such a finding is Critical or Important, so only you can give this answer. When the manager wants to, the question comes to you. Nobody has used it in 47 design questions. The other way is to reword the card, but then one `accept` would skip the plan problems and still have the design finding fixed.
2. **Minor findings with every decision on plan problems.** Proposed: yes, unless the answer names some to leave. Of 76 answers that spoke of them, 32 wanted them fixed at once, 31 left them, 8 split them and 5 are unclear. The other way keeps the final round as their place, and the fixer only learns where to read them.

## Tests

- **Status:** each row of the table, bold and backticks, two STATUS lines with the last one unreadable, a quote inside a sentence, a word alone with a remark.
- **The final brief:** findings in one story, in several, in none; one command shared by two stories; no Verify; a run from before stories had files; no empty brackets and no "0-0" anywhere; a story's brief unchanged.
- **Asking once:** a good second report, a second miss, a refused resume; a reviewer whose first text has a Critical finding and whose reply repeats only its verdict; one with no verdict whose reply approves; a manager whose reply repeats its answer; each kind that is never asked, a killed job with a report among them; BLOCKED for unfinished work, for a reviewer too; the guard in that turn for a guarded and an unguarded agent, and outside it; a usage limit in that turn; a developer with commits; a drafter on a fork beside others; the manager; the board.
- **One question:** a decision, `accept` and `stop`, each with and without plan problems; the manager's `accept`; `accept` with nothing else blocking; two fix rounds, the second still told the decision; the three cases in the brief and in the definition; what the doc pass and the last review are told, and that an `accept` after a failed re-review isn't in it; a new plan problem later, and an exact repeat; the final round; the texts for the manager and for each card.
- **Minor findings:** with a decision, with `accept`, after a failed re-review, for two stories at once.
- **Question names:** the second round's question is new, which fails on today's code.
- **A restart at every save** over a script with all of this. States from an older build: parked, asked of the manager only, answered, in the final round. A newer build, an older one and a newer one again.
- **By hand, once:** a real headless agent, asked for its status in a turn in which it tries a command.

## Order

1908 first, since 1909 changes the same functions. Then 1909. Then 1911, 1910 and the question names in one piece, since all three go by the same mark.

## Left to the builder

Names of fields, memos and functions; the exact texts beyond those above; what is shortened in `internal/cli/CLAUDE.md`; how a line in the final review names what was accepted.
