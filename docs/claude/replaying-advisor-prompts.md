# Replaying the advisor's prompt against measured runs

**Read this when** you change what `sched/advisor/prompt.md` tells the agent about memory, cores or duration, change the agent's model or effort, or add a field to `advisor.PriorRequest` that is meant to move its estimates.

**Why.** The agent's memory estimates look like an easy fix: the job that then runs uses a median of a quarter of its estimate, and the agent's own notes say "rounded up to err high", which is the prompt's wording. But the average hides the jobs that matter. A change that tightens the typical job's estimate also tightens the estimate of the builds that peak at 5 GB or more, where the agent reasons from a similar command's peak and that peak is not the job's. A claim only gates admission, so such a job starts gigabytes under its peak and the ladder pays for it. Nothing in the test suite sees any of this: only a replay does.

## The replay

1. **Take the sample from `~/.loom/jobs/beliefs.json`.** A candidate is a belief with a prior that names no `like` and a `done` run that ended after the prior was made; its first such run's `peak_kb` is the truth the estimate is scored against. Take every candidate whose peak is 5 GiB or more as one group and a random draw of the rest as another, and report the two apart. On 2026-12-22 that was 24 and 45 of 251 candidates.
2. **Rebuild each request** as `core`'s `advisorInputFor` and `knownBeliefs` build it: the job's command, repo name and folder; the host block; up to 20 beliefs of the same repo and 10 of other repos that run the same program, most recently seen first, each cut to what was known when the prior was made (runs that ended before it, notes written before it). The call log (`advisor.jsonl`) holds answers, never requests, and job directories are gone within hours, so the job's filtered environment (`AllowedEnv`: `RUSTFLAGS` and the like) can't be rebuilt. That makes the replay's baseline differ from the live estimates (the live agent padded for `-flto` it could see), so **compare arms with each other, never an arm with the stored priors**.
3. **Run every arm on the same requests**, one arm being the prompt as it is, with the arguments `advisor.Call.args` builds (`claude -p --model … --effort … --system-prompt … --tools Read,Glob,Grep --restricted --safe-mode --strict-mcp-config --no-session-persistence --permission-mode dontAsk --output-format json --json-schema …`), the request on stdin, in the job's folder when it still exists. Unset the parent session's `CLAUDECODE*`, `CLAUDE_CODE_*` and `LOOM_*` variables. It spends plan usage: Haiku at low effort cost $0.002 a call, Sonnet $0.046.
4. **Score each group** by the memory claimed and never used (the sum of estimate minus peak where the estimate is higher) and by how many jobs peaked more than 1 GB and more than 2 GB above their estimate. A count of estimates below the peak by any amount misleads: a 9 GB estimate for a 9.1 GB peak is a hit.

## What the 2026-12-22 replay found

69 requests, Haiku at low effort except the last row. "Unused" is the random group's claimed and unused memory (its jobs peaked at 45 GB in all); "under" is the large group's jobs, of 24, that peaked more than 1 GB and more than 2 GB above their estimate.

| Arm | Unused | Under by > 1 GB | by > 2 GB |
|---|---|---|---|
| The prompt as it is ("Err high") | 161 GB | 2 | 1 |
| "The peak you expect plus about a quarter", both errors' costs named | 120 GB | 7 | 3 |
| The same, with the agent's track record in the request (median peak ÷ estimate, how many ran over) | 78 GB | 9 | 7 |
| Padding by kind of work: high for what may build from cold, tight for what builds nothing | 181 GB | 3 | 1 |
| The prompt as it is, on Sonnet at low effort | 116 GB | 2 | 2 |

No arm under-estimated a job of the random group by more than 0.5 GB. So wording moves the agent along one line, less padding for more large under-estimates, and none of the wordings tried is better at telling a large job from a small one; a stronger model is, at about twenty times the cost a call. The prompt was left as it is. Where the padding comes from, in the stored notes: a cold build with link-time optimisation assumed for a job that then reused a build, and work that runs in containers the job only talks to, which is outside the job's process tree and so never in its peak.
