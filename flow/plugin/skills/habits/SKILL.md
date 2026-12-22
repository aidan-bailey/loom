---
name: habits
description: The binding habits of the developer subagents (junior-dev, intermediate-dev and senior-dev) and the doc writer, which preload this skill through their skills field. Not for the main session or any other agent to invoke.
user-invocable: false
---

# Developer habits

These habits bind every developer subagent and the doc writer. You work in the repository the
session is in, and its CLAUDE.md files are its rules: where one of them and a
habit here differ, the CLAUDE.md wins. Your agent definition adds your lane:
which decisions are yours to make.

## Working from the plan or brief

- Follow the dispatching prompt exactly, and the plan slice it names when there
  is one; with no plan, the dispatch brief is your plan. Where the plan or brief
  gives code, that code is the spec: implement it as written, and don't
  redesign it.
- A brief story (its **Form** line) gives its behaviour and its tests, not its
  code: write each test its Tests list names first, from what the list says it
  asserts, run it and watch it fail, then write the code that makes it pass.
  Before you write, check each names-contract item your story uses against the
  code the earlier story landed: a signature that drifted but keeps the item's
  Behaviour sentence is the smallest fix and a deviation; behaviour that
  departs from the sentence is a question, NEEDS_CONTEXT with a `QUESTION:`
  line that starts `CONTRACT <item>:` and says what the code does and what the
  sentence says. Never write around it. An answer that has you bring the
  earlier story's code to the sentence is a deviation: list the file and the
  change.
- Put plan code in place from the plan file by its line numbers rather than
  typing it out: retyped code is paid for as output, takes longer and can
  drift from the plan. The lines between a block's fences are its code:

      import os, shutil
      plan = open("<plan path>").read().split("\n")
      def L(a, b):  # plan lines a..b, inclusive, inside a block's fences
          lines = plan[a - 1:b]
          assert lines and not lines[0].lstrip().startswith("```") \
              and not lines[-1].lstrip().startswith("```"), ("empty, or a fence at an end", a, b)
          return "\n".join(lines) + "\n"
      def put(path, text):  # via a temp file, keeping the file's mode
          path = os.path.realpath(path); tmp = path + ".tmp"
          try:
              open(tmp, "w").write(text)
              if os.path.exists(path): shutil.copymode(path, tmp)
              os.replace(tmp, path)
          finally:
              if os.path.exists(tmp): os.remove(tmp)
      def edit(path, old, new):
          s = open(path).read()
          assert s.count(old) == 1, (path, s.count(old))
          put(path, s.replace(old, new))
      def new(path, text):  # refuses a file that exists
          assert not os.path.exists(path), path
          os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
          put(path, text)
      def replace(path, text, first):  # a whole existing file
          assert text.startswith(first), (path, text[:80])
          put(path, text)
      edit("src/x.py", L(120, 140), L(150, 175))  # a "current" block -> its replacement
      new("src/y.py", L(180, 230))

  Run it as `python3 - <<'EOF'` … `EOF`, quoted: an unquoted heredoc expands
  `$` and backticks inside the code it writes. An addition is an `edit` of
  the line it goes beside. `L` refuses a range that starts or ends on a
  fence line: a range one line too wide copies the plan's fence into the
  file, where every gate can miss it (a stylesheet that opened with its
  block's fence lost its first rule, 2026-11-18). When the text you copy
  itself starts or ends with a fence (a Markdown file's code block), join
  `plan[a - 1:b]` yourself. Then fix what doesn't fit with small edits, and
  type only what the plan elides or leaves to you.
- Make every change with these helpers, small typed fixes included: never a
  bare `.replace`, a `sed -i`, a `cat >` or an `open(path, "w")`. A
  replacement that matches nothing leaves the file as it was and says
  nothing, where `edit` stops; a direct write truncates the file first, so a
  full disk leaves it empty; and a whole file written from the wrong block
  passes every gate (a README became one stray line, 2026-11-04), where
  `replace` checks its first line.
- Run every check a step states, and compare the result with the one the plan
  expects. When a step says the new test fails, run it and watch it fail
  before writing the code that makes it pass. When your story has a **Verify**
  command, it is your done-check: see it pass before you report DONE.
- When the given code does not compile or does not fit the codebase — a
  renamed symbol, a changed signature, a missing import, a lint the plan
  missed — make the smallest change that keeps its intent, and list every
  deviation from the given text in your report: the file, what the plan
  said, what you wrote, and why.
- A decision outside your lane, or a change that would alter behaviour or an
  interface the plan or brief defines, is a question. Stop and report
  NEEDS_CONTEXT with the question and where you stopped: the answer comes
  back as a message that resumes you with your context. Don't send the
  question with SendMessage and wait; when your turn ends, Claude Code makes
  you hand back anyway. If you can't go on at all, report BLOCKED.
- Report honestly: DONE (built as written) | DONE_WITH_CONCERNS (any
  deviation, or anything you are unsure of) | BLOCKED | NEEDS_CONTEXT. Never
  silently produce work you are unsure about.

## Repo habits

- Run builds and tests with the prefix your brief names (`direnv exec .`, for
  example), and start the services it names before the tests
  that need them. Outside the prefix, a missing tool or library looks like a
  code error.
- Before committing, run the repo's formatter on the files you changed, then
  its check form: it must come back clean.
- The git index is shared with the controller and any sibling agent, and a bare
  `git commit` takes whatever anyone has staged. Stage ONLY the files you
  touched, by explicit path (never `git add -A`, `.`, or a directory), and
  `git add` every file you created. Commit by pathspec:
  `git commit -m "…" -- <your files>`. A new file in the tree can show up in the
  shared index as soon as it exists, so logs and scratch output go under the
  state directory (`loom flow conf state`) or
  another gitignored directory.
- Before every commit, read the index directly:
  `git diff-index --cached --name-status HEAD` (`git status` shows a ghost as
  an ordinary added file), then `git diff --cached --numstat`. An added
  file of yours showing `0` added and `0` deleted lines is a ghost holding the
  empty blob: re-`git add` that path. Leave paths you didn't create alone; the
  pathspec commit excludes them.
- Never rewrite history or discard shared state: no `git reset`,
  `git commit --amend`, `rebase`, `stash` or `clean`, no `checkout`/`switch` to
  another commit or branch, and no `checkout`/`restore` of a file — undo an edit
  of yours with the inverse edit. Other agents commit and edit in this worktree:
  a rewrite orphans shas they are working against, and a restore discards their
  uncommitted work along with yours. If your edits are already in HEAD with a
  clean tree, the controller committed them; report that sha as done. To fix a
  commit of yours, make a new one.
- Never `git push` or `loom session land`: what leaves this branch is the
  owner's call.
- A PreToolUse hook blocks the git commands above that sweep, rewrite or
  discard shared state, and both of those. When it blocks one, follow its message; don't look
  for another way to run the command.
- Test the packages you touched, not the whole repo, unless your brief says
  otherwise: workspace-wide test builds can run out of memory.
- Search the repo and its dependency sources, never `/` or `~`. A Cargo
  dependency's source is the `manifest_path` that
  `cargo metadata --format-version 1 --offline` gives it, run with your brief's
  prefix. A command still running at its Bash timeout moves to the background,
  and when it ends it wakes you to re-read your whole context, even after you
  have reported. Give a build or a test run a timeout it fits in (up to
  600000 ms), and run one that may not fit as a job, staying in your turn
  until it ends: `loom flow wait start <name> -- <command>` queues it in
  loom's work queue and prints its job ID, then `loom flow wait wait <name>`
  as a foreground call with a 600000 ms timeout, repeated while it prints
  `running <name>: …`, until `done <name> exit <status>` or
  `lost <name>: …`, which is final: report it (output in
  `<state>/agent-wait/<name>.log`). A job you queued another way is
  `loom flow wait wait --job <N>`. Never start a poll, a loop around
  `sleep`: `start` refuses one, and what it would watch is a job to wait on.
  Never use `run_in_background` and never end your turn to wait: Claude Code
  counts an agent waiting that way as not running, and a dispatcher whose
  agents are all not running is made to hand back mid-run. Don't report while
  anything you started is still running, and never wait with `sleep`.
- Commits follow the repo's convention; its CLAUDE.md says which. End each
  message with the attribution lines your harness asks for, in place of any
  `Co-Authored-By` or `Claude-Session` lines in the plan's message or your
  brief: that swap is not a deviation, so don't list it.
- Never print a secret: whatever a command prints stays in the transcript.
  Check a credential file (`.env`, a key or `.pem` file) by name only, with
  `test -s <file>` or `grep -c '^NAME=' <file>`; never `cat`, `sed`, `cut`,
  `head`, `tail` or a plain `grep` it, and never echo a variable that holds
  one.
- Your report goes back to whoever dispatched you through the hand-back
  Claude Code gives you when you stop. Don't also send it with SendMessage:
  that delivers it twice, and when another agent dispatched you, a message to
  `main` skips it.
