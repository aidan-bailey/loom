## The agent flow

Loom ships the agent flow as the `flow` plugin: the skills `/flow:init` and `/flow:retro`, and its pinned agents, dispatched as `flow:<name>` (`flow:verifier`, `flow:intermediate-dev`, …). Loom's own copy of superpowers loads beside it and carries flow's design steps where they apply.

- **A supervised plan goes to the owner.** A design session hands it over with `loom flow submit <plan>` and ends its turn; `loom flow approve`, `send-back`, `start` and `cancel` are the owner's gates and refuse inside a session.
- **A plan written by hand** that `loom flow check-plan` passes runs with `loom flow run start <plan>`.
- **`/flow:init` and `/flow:retro` are the owner's to type:** asked to run one, say so, and never read its SKILL.md to follow it yourself.
- **Flow's guides** are files in this session's copy of the plugin: `loom flow path docs/dispatch.md` prints the dispatch guide's path.
