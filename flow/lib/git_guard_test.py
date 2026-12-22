"""Tests for git_guard.py. Run from lib/: python3 -m unittest -q git_guard_test.py"""

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("git_guard.py")
sys.path.insert(0, str(SCRIPT.parent))
import git_guard  # noqa: E402


# A git hook's GIT_* variables would point the temp repos at the outer repository.
CLEAN_ENV = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}


def run_hook(payload: dict, drafter: bool = False, project_dir: str | None = None,
             manager: bool = False, plan: str | None = None) -> tuple[int, str]:
    env = {k: v for k, v in CLEAN_ENV.items() if k not in ("CLAUDE_PROJECT_DIR", "LOOM_FLOW_PLAN")}
    if project_dir is not None:
        env["CLAUDE_PROJECT_DIR"] = project_dir
    if plan is not None:
        env["LOOM_FLOW_PLAN"] = plan
    argv = [sys.executable, str(SCRIPT)] + (["--drafter"] if drafter else []) + (["--manager"] if manager else [])
    result = subprocess.run(argv, input=json.dumps(payload), capture_output=True, text=True, env=env)
    return result.returncode, result.stderr


def guard(command: str, cwd: str = "/", drafter: bool = False) -> tuple[int, str]:
    return run_hook({"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": cwd,
                     "tool_input": {"command": command}}, drafter)


# `loom session land` as an agent may type it, and the loom commands beside it that every agent keeps.
LANDS = [
    "loom session land x",
    "loom session land x --head 0123456789abcdef0123456789abcdef01234567",
    "/home/u/bin/loom session land x",
    "cd x && loom session land x",
    "loom session -w ws land x",
    "loom session land x -w ws",
    "loom -w ws session land x",
    "loom session --workspace=ws land x",
    "loom --no-scripts session land x",
    "bash -c 'loom session land x'",
    "rtk proxy loom session land x",
    "env LOOM_LAUNCH= loom session land x",
]
NOT_LANDS = [
    "loom session list",
    "loom session list --json -w land",
    'loom session send x --text "loom session land x"',
    "loom session send land --text hi",
    "loom land-queue status",
    "loom job list",
    'echo "loom session land x"',
]


def write(tool: str, path: str, root: str, drafter: bool = True) -> tuple[int, str]:
    return run_hook({"hook_event_name": "PreToolUse", "tool_name": tool, "cwd": "/",
                     "tool_input": {"file_path": path}}, drafter, project_dir=root)


def make_repo(root: str, profile: str = "schema = 1\n") -> str:
    """`root` as a git repository whose .claude/flow.toml is `profile`: the guard takes the drafts directory from it."""
    subprocess.run(["git", "init", "-q", root], check=True, capture_output=True, env=CLEAN_ENV)
    Path(root, ".claude").mkdir()
    Path(root, ".claude", "flow.toml").write_text(profile)
    return root


class DeveloperGitGuardTest(unittest.TestCase):
    def assertAllowed(self, command, cwd="/"):
        code, err = guard(command, cwd)
        self.assertEqual(code, 0, f"blocked {command!r}: {err}")

    def assertBlocked(self, command, cwd="/", says=""):
        code, err = guard(command, cwd)
        self.assertEqual(code, 2, f"allowed {command!r}")
        self.assertIn(says, err)

    def test_everyday_commands_pass(self):
        for command in [
            "git status",
            "/usr/bin/env git diff-index --cached --name-status HEAD",
            "git diff --cached --numstat",
            "git log --oneline -3 | cat",
            "git -C /tmp log",
            "git add -N src/new.rs",
            'git commit -m "fix: x" -- src/a.rs src/b.rs',
            "cargo nextest run -p example-core",
            'echo "git reset is banned"',
        ]:
            self.assertAllowed(command)

    def test_heredoc_commit_message_is_not_a_command(self):
        self.assertAllowed("git commit -q -F - -- a.rs <<'EOF'\nnever git reset or git push\nEOF")

    def test_history_and_shared_state_commands_are_blocked(self):
        for command, says in [
            ("git reset --soft HEAD~1", "git reset"),
            ("git -C /tmp reset", "git reset"),
            ("rtk git stash list", "git stash"),
            ("FOO=1 git clean -fd", "git clean"),
            ("cd x && git rebase main", "git rebase"),
            ("git checkout -- a.rs", "git checkout"),
            ("git switch -c other", "git switch"),
            ("git restore a.rs", "git restore"),
            ("git push", "git push"),
        ]:
            self.assertBlocked(command, says=says)

    def test_a_wrapped_command_is_still_checked(self):
        # rtk's runners run the rest of the line raw (`rtk proxy`, `err`, `test`, `summary`; `run` takes one sh -c
        # string), `direnv exec <dir>` is the prefix profiles give developers, and a shell's -c string is a command
        # line of its own. Agents typed `rtk proxy` 274 times in the 2026-11-11 retro's runs; behind any of these a
        # blocked git command got through.
        for command, says in [
            ("rtk proxy git stash", "git stash"),
            ("rtk err git reset --hard", "git reset"),
            ("rtk test git checkout main", "git checkout"),
            ("rtk summary git clean -fd", "git clean"),
            ("rtk run 'git stash pop'", "git stash"),
            ("bash -c 'git stash'", "git stash"),
            ('sh -c "cd x && git reset --hard"', "git reset"),
            ("bash -lc 'git clean -fd'", "git clean"),
            ("bash -o pipefail -c 'git restore a.rs'", "git restore"),
            ("direnv exec . git stash", "git stash"),
            ("env CARGO_INCREMENTAL=0 direnv exec . bash -c 'cargo test && git add -A'", "git add"),
            ("bash -c \"bash -c 'git push'\"", "git push"),
        ]:
            self.assertBlocked(command, says=says)
        for command in [
            "rtk proxy git status --short",
            "rtk proxy grep -rn needle src",
            "rtk run 'git log --oneline -3'",
            "bash -c 'git diff --cached --numstat'",
            "direnv exec . bash -c 'cargo nextest run -p example-core'",
            "bash scripts/verify-affected.sh",
            "bash -c",
        ]:
            self.assertAllowed(command)

    def test_commits_that_sweep_or_rewrite_are_blocked(self):
        self.assertBlocked('git commit --amend -m "x" -- a.rs', says="--amend")
        self.assertBlocked('git commit -am "x" -- a.rs', says="git commit -am")
        self.assertBlocked('git commit -m "x"', says="pathspec")
        self.assertBlocked('git commit -m "x" --', says="pathspec")

    def test_sweeping_adds_are_blocked(self):
        for command in ["git add -A", "git add --all", "git add -u", "git add .", "git add :/"]:
            self.assertBlocked(command, says="git add")

    def test_a_directory_add_is_blocked_and_a_file_add_passes(self):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "src").mkdir()
            Path(tmp, "src", "a.rs").write_text("")
            self.assertBlocked("git add src", cwd=tmp, says="whole directory")
            self.assertAllowed("git add src/a.rs", cwd=tmp)

    def test_unparseable_command_falls_back_to_a_search(self):
        self.assertBlocked("git reset 'unbalanced", says="git reset")
        self.assertAllowed("echo 'unbalanced")

    def test_landing_is_blocked_and_loom_otherwise_passes(self):
        for command in LANDS:
            self.assertBlocked(command, says="`loom session land` is blocked for developers")
        for command in NOT_LANDS:
            self.assertAllowed(command)

    def test_an_unparseable_landing_falls_back_to_a_search(self):
        self.assertBlocked("loom session -w ws land 'unbalanced", says="loom session land")
        self.assertAllowed("loom session send land 'unbalanced")
        self.assertAllowed("loom session list 'unbalanced")

    def test_non_bash_and_garbage_input_pass(self):
        result = subprocess.run([sys.executable, str(SCRIPT)], input="not json",
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0)

    def test_developer_writes_are_not_confined(self):
        code, err = write("Write", "/anywhere/a.rs", root="/", drafter=False)
        self.assertEqual(code, 0, err)


class DrafterGuardTest(unittest.TestCase):
    def assertAllowed(self, command, cwd="/"):
        code, err = guard(command, cwd, drafter=True)
        self.assertEqual(code, 0, f"blocked {command!r}: {err}")

    def assertBlocked(self, command, says=""):
        code, err = guard(command, drafter=True)
        self.assertEqual(code, 2, f"allowed {command!r}")
        self.assertIn(says, err)
        self.assertIn("drafter-guard", err)

    def test_reading_commands_pass(self):
        for command in [
            "git log --oneline -3",
            "git -C /x show HEAD:src/a.rs",
            "git --no-pager diff main...HEAD -- src",
            "/usr/bin/env git diff-index --cached --name-status HEAD",
            "rtk git grep -n fn_name",
            "git blame -L 10,20 src/a.rs",
            "git status --short",
            "git rev-parse --show-toplevel",
            'python3 "$HOME/.claude/flow/lib/plan_premises.py" .flow/drafts/p/S1.md',
            "nix develop --command cargo metadata --format-version 1 --offline",
            "sed -n 1,40p src/a.rs | cat",
        ]:
            self.assertAllowed(command)

    def test_every_git_write_is_blocked(self):
        for command, says in [
            ("bash -c 'git rm src/a.rs'", "git rm"),
            ("rtk proxy git add -N src/new.rs", "git add"),
            ("git add -N src/new.rs", "git add"),
            ('git commit -m "x" -- src/a.rs', "git commit"),
            ("git rm src/a.rs", "git rm"),
            ("git mv a.rs b.rs", "git mv"),
            ("git apply fix.diff", "git apply"),
            ("git tag v1", "git tag"),
            ("git branch -D other", "git branch"),
            ("git worktree add ../x", "git worktree"),
            ("git stash list", "git stash"),
            ("git config user.name x", "git config"),
            ("git log && git reset --hard", "git reset"),
        ]:
            self.assertBlocked(command, says=says)

    def test_unparseable_command_falls_back_to_a_search(self):
        self.assertBlocked("git commit 'unbalanced", says="git commit")
        self.assertAllowed("git log 'unbalanced")

    def test_landing_is_blocked_and_loom_otherwise_passes(self):
        for command in LANDS + ["loom session land 'unbalanced"]:
            self.assertBlocked(command, says="`loom session land` is blocked for drafters")
        for command in NOT_LANDS + ["loom session list 'unbalanced"]:
            self.assertAllowed(command)

    def test_writes_land_only_under_the_drafts_directory(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp)
            drafts = Path(root, ".flow", "drafts")
            for tool in ("Write", "Edit"):
                code, err = write(tool, str(drafts / "plan" / "S1.md"), root)
                self.assertEqual(code, 0, err)
            code, err = write("Write", ".flow/drafts/plan/fix/slice-1.md", root)
            self.assertEqual(code, 0, err)
            for path in [
                str(Path(root, "docs", "plan.md")),
                str(drafts / ".." / ".." / "docs" / "plan.md"),
                str(Path(root, ".flow", "draftsX", "a.md")),
                str(Path(root, ".flow", "brainstorm", "a.html")),
                "/tmp/elsewhere.md",
            ]:
                code, err = write("Edit", path, root)
                self.assertEqual(code, 2, f"allowed {path}")
                self.assertIn("writes only under", err)

    def test_a_relative_path_is_read_against_the_worktrees_top_level(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp)
            Path(root, "sub").mkdir()
            sub = str(Path(root, "sub"))
            code, err = write("Write", ".flow/drafts/plan/S1.md", sub)
            self.assertEqual(code, 0, err)
            code, _ = write("Write", "sub/a.md", sub)
            self.assertEqual(code, 2)

    def test_writes_are_allowed_under_pythonsafepath(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp)
            payload = {"hook_event_name": "PreToolUse", "tool_name": "Write", "cwd": "/",
                       "tool_input": {"file_path": str(Path(root, ".flow", "drafts", "plan", "S1.md"))}}
            env = {**CLEAN_ENV, "CLAUDE_PROJECT_DIR": root, "PYTHONSAFEPATH": "1"}
            result = subprocess.run([sys.executable, str(SCRIPT), "--drafter"], input=json.dumps(payload),
                                    capture_output=True, text=True, env=env, cwd=tmp)
            self.assertEqual(result.returncode, 0, result.stderr)

    def test_a_symlink_out_of_the_drafts_directory_is_blocked(self):
        with tempfile.TemporaryDirectory() as tmp, tempfile.TemporaryDirectory() as outside:
            root = make_repo(tmp)
            drafts = Path(root, ".flow", "drafts")
            drafts.mkdir(parents=True)
            (drafts / "escape").symlink_to(outside)
            code, _ = write("Write", str(drafts / "escape" / "a.md"), root)
            self.assertEqual(code, 2)

    def test_writes_follow_the_profiles_drafts_directory(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp, 'schema = 1\n[paths]\ndrafts = "notes/drafts"\n')
            code, err = write("Write", str(Path(root, "notes", "drafts", "plan", "S1.md")), root)
            self.assertEqual(code, 0, err)
            code, err = write("Write", str(Path(root, ".flow", "drafts", "plan", "S1.md")), root)
            self.assertEqual(code, 2)
            self.assertIn("notes/drafts", err)

    def test_from_a_subdirectory_the_drafts_directory_is_the_worktrees(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp)
            Path(root, "sub").mkdir()
            code, err = write("Write", str(Path(root, ".flow", "drafts", "plan", "S1.md")), str(Path(root, "sub")))
            self.assertEqual(code, 0, err)

    def test_a_write_is_blocked_when_the_drafts_directory_cannot_be_told(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp, "schema = 2\n")
            code, err = write("Write", str(Path(root, ".flow", "drafts", "plan", "S1.md")), root)
            self.assertEqual(code, 2)
            self.assertIn("can't be told", err)
            self.assertIn("schema: 2", err)
        code, err = write("Write", "/nowhere-xyz/.flow/drafts/plan/S1.md", "/nowhere-xyz")
        self.assertEqual(code, 2)
        self.assertIn("can't be told", err)


class ManagerGuardTest(unittest.TestCase):
    def bash(self, command: str) -> tuple[int, str]:
        return run_hook({"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": "/",
                         "tool_input": {"command": command}}, manager=True)

    def edit(self, tool: str, path: str, plan: str | None, cwd: str = "/") -> tuple[int, str]:
        return run_hook({"hook_event_name": "PreToolUse", "tool_name": tool, "cwd": cwd,
                         "tool_input": {"file_path": path}}, manager=True, plan=plan)

    def test_bash_is_held_to_read_only_git(self):
        for command in [
            "git status --short",
            "git log --oneline -3",
            "git -C /x show HEAD:docs/plan.md",
            "sed -n 1,40p a.go | cat",
        ]:
            code, err = self.bash(command)
            self.assertEqual(code, 0, f"blocked {command!r}: {err}")
        for command in [
            "git commit -m x -- docs/plan.md",  # a developer's pathspec commit: not a manager's
            "git add docs/plan.md",
            "git stash",
            "git checkout -- docs/plan.md",
            "bash -c 'git reset --hard'",
        ]:
            code, err = self.bash(command)
            self.assertEqual(code, 2, f"allowed {command!r}")
            self.assertIn("manager-guard", err)
            self.assertIn("blocked for managers: a manager only reads git", err)
            self.assertIn("The manager definition forbids it", err)

    def test_landing_is_blocked_and_loom_otherwise_passes(self):
        for command in LANDS + ["loom session land 'unbalanced"]:
            code, err = self.bash(command)
            self.assertEqual(code, 2, f"allowed {command!r}")
            self.assertIn("`loom session land` is blocked for managers", err)
        for command in NOT_LANDS + ["loom session list 'unbalanced"]:
            code, err = self.bash(command)
            self.assertEqual(code, 0, f"blocked {command!r}: {err}")

    def test_an_unparseable_command_falls_back_to_a_search(self):
        code, err = self.bash("git commit 'unbalanced")
        self.assertEqual(code, 2, err)
        self.assertIn("blocked for managers", err)
        code, err = self.bash("git log 'unbalanced")
        self.assertEqual(code, 0, err)

    def test_a_write_or_edit_lands_only_on_the_plan(self):
        with tempfile.TemporaryDirectory() as tmp, tempfile.TemporaryDirectory() as outside:
            Path(tmp, "docs").mkdir()
            Path(tmp, "link").symlink_to(outside)
            plan = str(Path(tmp, "docs", "plan.md"))
            for tool in ("Write", "Edit"):
                code, err = self.edit(tool, plan, plan)
                self.assertEqual(code, 0, f"{tool}: {err}")
                for other in [
                    str(Path(tmp, "docs", "spec.md")),
                    str(Path(tmp, "docs", "plan.md2")),  # the plan's name is a prefix of it
                    str(Path(tmp, "docs", "plan.md", "x")),
                    str(Path(tmp, "plan.md")),  # the plan's own name, in another directory
                    str(Path(outside, "plan.md")),
                    str(Path(tmp, "link", "plan.md")),  # through a link out of the tree
                    "/tmp/elsewhere.md",
                    "",
                ]:
                    code, err = self.edit(tool, other, plan)
                    self.assertEqual(code, 2, f"{tool} allowed {other!r}")
                    self.assertIn("manager-guard", err)
                    self.assertIn("edits only the plan", err)

    def test_the_plan_is_found_through_dots_relative_paths_and_links(self):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "docs").mkdir()
            plan = str(Path(tmp, "docs", "plan.md"))
            Path(plan).write_text("x")
            Path(tmp, "alias.md").symlink_to(plan)
            Path(tmp, "dlink").symlink_to(Path(tmp, "docs"))
            for path, cwd in [
                ("plan.md", str(Path(tmp, "docs"))),
                ("docs/../docs/plan.md", tmp),
                (str(Path(tmp, "alias.md")), "/"),
                (str(Path(tmp, "dlink", "plan.md")), "/"),  # the edit goes through a linked directory
            ]:
                code, err = self.edit("Edit", path, plan, cwd)
                self.assertEqual(code, 0, f"{path}: {err}")
            # the variable itself may spell the plan through a linked directory
            linked = str(Path(tmp, "dlink", "plan.md"))
            for path in (plan, str(Path(tmp, "alias.md")), linked):
                code, err = self.edit("Edit", path, linked, "/")
                self.assertEqual(code, 0, f"LOOM_FLOW_PLAN={linked}, edit of {path}: {err}")
            code, err = self.edit("Edit", str(Path(tmp, "docs", "spec.md")), linked, "/")
            self.assertEqual(code, 2, "a linked spelling of the plan must not widen what is allowed")

    def test_a_path_the_guard_cannot_place_is_blocked_not_crashed(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan = str(Path(tmp, "plan.md"))
            for tool in ("Write", "Edit"):
                for path, cwd in [("a\x00b", tmp), (5, tmp), (["x"], tmp), ("plan.md", 5)]:
                    code, err = self.edit(tool, path, plan, cwd)
                    self.assertEqual(code, 2, f"{tool} allowed file_path={path!r} cwd={cwd!r}: {err}")
                    self.assertIn("manager-guard", err)
                    self.assertIn("edits only the plan", err)

    def test_a_write_is_refused_when_the_plan_is_not_named(self):
        for plan in (None, ""):
            for tool in ("Write", "Edit"):
                code, err = self.edit(tool, "/tmp/docs/plan.md", plan)
                self.assertEqual(code, 2, f"{tool} allowed with LOOM_FLOW_PLAN={plan!r}")
                self.assertIn("LOOM_FLOW_PLAN", err)

    def test_other_tools_and_garbage_pass(self):
        code, err = run_hook({"tool_name": "Read", "tool_input": {"file_path": "/etc/passwd"}}, manager=True)
        self.assertEqual(code, 0, err)
        result = subprocess.run([sys.executable, str(SCRIPT), "--manager"], input="not json",
                                capture_output=True, text=True, env=CLEAN_ENV)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_the_drafters_and_developers_writes_ignore_the_plan_variable(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = make_repo(tmp)
            plan = str(Path(root, "docs", "plan.md"))
            code, err = run_hook({"tool_name": "Write", "cwd": "/", "tool_input": {"file_path": plan}},
                                 drafter=True, project_dir=root, plan=plan)
            self.assertEqual(code, 2, "a drafter may not write the plan")
            self.assertIn("drafter-guard", err)
            code, err = run_hook({"tool_name": "Write", "cwd": "/", "tool_input": {"file_path": "/anywhere/a.rs"}}, plan=plan)
            self.assertEqual(code, 0, err)



class MessageTest(unittest.TestCase):
    def test_messages_name_the_flow_habits_skill_and_not_loom(self):
        _, err = guard("git switch -c other")
        self.assertIn("The flow:habits skill forbids it.", err)
        self.assertNotIn("loom", err)


if __name__ == "__main__":
    unittest.main()
