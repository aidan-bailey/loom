# Resuming From an Existing Ledger

Part of superpowers:subagent-driven-development. This plan's workspace
already has a ledger at `<workspace>/progress.md`.

If the ledger's first line names your plan file, tasks with a `Task <N>:
complete` line are DONE — do not re-dispatch them; resume at the first
task without one. A task whose last line is a fix round is mid-loop:
resume the loop at the next round. A task whose last line is its
implementer's ID may not have reported: read its report file and `git log`
before you dispatch it again. When that line ends in a round
(`Task <N>: implementer <ID> (round <R>)`), the task is mid-loop at that
round: go on with the loop there, instead of dispatching the task again. A
ledger whose first line names a different plan file — or a stray ledger at
the old flat path `.superpowers/sdd/progress.md` — is another plan's
progress: leave it in place and start your own, fresh.

The ledger is your recovery map: the commits it names exist in git even
when your context no longer remembers creating them. After compaction,
trust the ledger and `git log` over your own recollection.
