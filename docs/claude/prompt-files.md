# System-prompt files on a Claude launch

**Symptom:** a session runs without loom's context, or without its instructions, and nothing says so; or a second `--append-system-prompt-file` you added "works" in a test that only checks the command line.

**Cause:** Claude Code reads only the **last** `--append-system-prompt-file` on its command line and drops the earlier ones without a word (checked on 2.1.345 with `claude -p` and a marker word per file). A file that does not exist stops it at once: `Error: Append system prompt file not found: <path>`. An inline `--append-system-prompt` beside one file did coexist, but loom does not build on it: the text would cross tmux's shell as one argument.

**Rule:** loom adds exactly one `--append-system-prompt-file` to a launch. Text from a second source is composed into that one file, never given a flag of its own.

## How it is built

- Every launch's program goes through `Instance.launchProgram` (`session/subagent_hooks.go`).
- A session without instructions gets loom's context file for its config dir (`loomContextProgram`, `session/loom_context.go`), when the workspace has the switch on.
- A session with instructions (`InstanceData.Instructions`, set by a create that carried `instructions`) gets `instructionsProgram` (`session/instructions.go`) instead: it writes `<configDir>/instructions/<name>.prompt.md` from loom's context (when on) and `<name>.md`, and points the one flag at it. It composes at every real launch, so a loom upgrade or a change of the switch reaches the session at its next launch.
- It fails closed: when the text cannot be read or the prompt written, the prompt file is removed and the flag still names it, so Claude refuses to start. A session never runs without its instructions.

## When Claude reads the file

Claude Code records the system prompt once per conversation and sends that record on every later request and on every `--resume`, even when the relaunch names a file with different text, until the conversation is compacted (`--system-prompt-snapshot`, on by default; checked live on 2.1.345). So:

- a resume after a pause or a crash runs on the prompt of the conversation's first request, whatever the file holds now;
- a compaction renders the prompt again from the flag of the launch that is running, which is where a recomposed file (a loom upgrade's context, a changed switch) takes effect;
- a new conversation (no `--resume`) reads the file at once.

A session's instructions therefore hold across a compaction because they are in the system prompt, and across a resume both through the record and through the file loom composes for that launch.

## Traps

- **A changed file does not show at the next resume.** To see a recomposed prompt in a live check, compact the conversation first (above).

- **A user's own `--append-system-prompt-file` in a workspace's program displaces loom's context**, since loom inserts its flag right after the command and the user's comes later. Known and left alone for the context. For instructions it is not: a create refuses them for such a program (`session.HasPromptFileFlag`), `launch-defaults` answers `instructions: false`, and a session whose program gained the flag later gets loom's flag last, so the instructions win and the program's own file is dropped (logged as `instructions.displaces_program_prompt_file`).
- **Asserting on the command line proves nothing about what Claude read.** To check a change here, ask a launched Claude for a marker word from each source.
- **Subagents do not read the appended prompt.** Loom's context reaches them through the `SubagentStart` hook (`subagentBrief`); a session's instructions do not reach them at all, by design.
