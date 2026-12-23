# Handling a Report That Isn't DONE

Part of superpowers:subagent-driven-development.

**DONE_WITH_CONCERNS:** The implementer completed the work but flagged doubts. Read the concerns before proceeding. If the concerns are about correctness or scope, address them before review. If they're observations (e.g., "this file is getting large"), note them and proceed to review.

**Only waiting for a job:** An implementer that reports only that it waits for a job has not reported. Don't review its work, and don't dispatch in its place: its job's message wakes it, and it reports again. If you are a subagent yourself, wait for that job in your own turn, with `loom job wait N --for 170`, again for as long as it says that the job hasn't ended. If the job's message comes to you instead, or the job has ended and the implementer stays silent, send it the result with SendMessage, to the last agent ID the ledger records for the task.

**No status:** If the report says only that nothing has changed, a job's message woke the implementer after it had reported: its last report stands, so go on from that. Otherwise ask it for its status with SendMessage, to the last agent ID the ledger records for the task, and don't review its work before it answers.

**NEEDS_CONTEXT:** The implementer needs information that wasn't provided. Provide the missing context and re-dispatch.

**BLOCKED:** The implementer cannot complete the task. Assess the blocker:
1. If it's a context problem, provide more context and re-dispatch with the same model
2. If the task requires more reasoning, re-dispatch with a more capable model
3. If the task is too large, break it into smaller pieces
4. If the plan itself is wrong, rule on the correction, ledger it, and re-dispatch with the ruling carried in the dispatch

**Never** ignore an escalation or force the same model to retry without changes. If the implementer said it's stuck, something needs to change.
