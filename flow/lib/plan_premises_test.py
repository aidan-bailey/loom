"""Tests for plan_premises.py. Run from lib/: python3 -m unittest -q plan_premises_test.py"""

import os
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("plan_premises.py")
# A git hook's GIT_* variables would point the temp repos at the outer repository.
CLEAN_ENV = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}

LIB_RS = textwrap.dedent(
    """\
    pub mod a;
    pub mod b;

    pub fn existing() -> u32 {
        1
    }

    #[cfg(test)]
    mod tests {
        const T0: u64 = 5;
        #[test]
        fn it_works() {}
    }
    """
)

FENCE = "```"

PLAN = textwrap.dedent(
    f"""\
    # Plan

    **Spec:** `docs/README.md`

    ## Story 1: Store

    - **Developer:** junior-dev
    - **Files:** `crate/src/lib.rs`, `crate/src/new.rs`
    - **Interfaces:** none
    - **Verify:** `cargo test`

    ### Task 1.1: Do things

    **Files:**
    - Modify: `crate/src/lib.rs:4-6`, `:40` (past the end)
    - Create: `crate/src/new.rs`, `crate/src/a.rs`
    - Test: `crate/src/gone.rs`

    In `crate/src/lib.rs`, current:

    {FENCE}rust
    pub fn existing() -> u32 {{
        1
    }}
    {FENCE}

    Replace with:

    {FENCE}rust
    pub fn existing() -> u32 {{
        2
    }}

    pub fn existing_too() -> u32 {{
        3
    }}
    {FENCE}

    In `crate/src/lib.rs`'s test module, append:

    {FENCE}rust
        const T0: u64 = 5;
    {FENCE}

    Current (lines 2-3):

    {FENCE}rust
    pub mod a;
    ...
    pub fn existing() -> u32 {{
    {FENCE}

    In `crate/src/lib.rs`, current:

    {FENCE}rust
    pub fn vanished() {{}}
    {FENCE}

    In `docs/README.md`, current fragment:

    {FENCE}markdown
    the fourteen tools fragment
    {FENCE}

    Prose names `crate/src/new.rs`, `src/a.rs:2`, `crate/src/missing.rs`, `registry-1.0.0/src/x.rs` and `target/debug/x.rs`.

    ## Story 2: Later

    - **Developer:** junior-dev
    - **Files:** `crate/src/new.rs`
    - **Interfaces:** none
    - **Verify:** `cargo test`

    ### Task 2.1: Uses Story 1's text

    In `crate/src/lib.rs`, current:

    {FENCE}rust
    pub fn existing_too() -> u32 {{
        3
    }}
    {FENCE}
    """
)


class PlanPremisesTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        files = {
            "crate/src/lib.rs": LIB_RS,
            "crate/src/a.rs": "pub fn a() {}\npub fn b() {}\n",
            "docs/README.md": "# Readme\nOne long line with the fourteen tools fragment inside it.\n",
            "Cargo.toml": "[workspace]\n",
            ".gitignore": "target/\nbuild/\n",
        }
        for path, text in files.items():
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            (self.root / path).write_text(text)
        self.git("init", "-q")
        self.git("add", "-A")
        self.git("-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
        self.plan = self.root / "docs" / "plan.md"
        self.plan.write_text(PLAN)

    def tearDown(self):
        self.tmp.cleanup()

    def git(self, *args):
        subprocess.run(["git", "-C", str(self.root), *args], check=True, capture_output=True, env=CLEAN_ENV)

    def run_script(self, *args):
        # No test reads the real home store: FLOW_HOME points at a directory with no profiles.
        env = {**CLEAN_ENV, "FLOW_HOME": str(self.root / "flow-home")}
        result = subprocess.run(
            [sys.executable, str(SCRIPT), str(self.plan), *args], capture_output=True, text=True, env=env
        )
        return result.returncode, result.stdout

    def test_flags_each_kind_of_broken_premise(self):
        code, out = self.run_script()
        self.assertEqual(code, 1, out)
        self.assertIn("lines    `crate/src/lib.rs:40` but crate/src/lib.rs has 13 lines", out)
        self.assertIn("exists   `crate/src/a.rs` is to be created but already exists", out)
        self.assertIn("missing  `crate/src/gone.rs` does not exist", out)
        self.assertIn("defined  adds `T0` (:10), already defined in crate/src/lib.rs", out)
        self.assertIn("current  block starting `pub fn vanished() {}` is not in crate/src/lib.rs", out)
        self.assertIn("missing  `crate/src/missing.rs` does not exist", out)
        self.assertIn("Story 1 (plan:5): ", out)
        self.assertIn("6 flagged", out)

    def test_a_tracked_name_that_isnt_utf8_is_read(self):
        # With core.quotePath off git prints the name's own bytes: a strict decode of them would end the run.
        (self.root / os.fsdecode(b"docs/caf\xe9.txt")).write_text("x\n")
        self.git("add", "-A")
        self.git("-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "a Latin-1 name")
        self.git("config", "core.quotePath", "false")
        self.plan.write_text("# Plan\n\nIt reads `docs/README.md`.\n")
        for args in ((), ("--rev", "HEAD")):
            code, out = self.run_script(*args)
            self.assertEqual(code, 0, (args, out))
            self.assertIn("0 of 1 premises flagged", out, args)

    def test_a_plan_that_isnt_utf8_is_a_usage_error(self):
        self.plan.write_bytes(b"# Plan caf\xe9\n")
        self.assertEqual(self.run_script(), (2, ""))

    def test_premises_that_hold_are_not_flagged(self):
        _, out = self.run_script()
        flags = "\n".join(line for line in out.splitlines() if line.startswith("  plan:"))
        # The replaced function, the new one beside it, the elided block, the prose
        # fragment, a planned file, a suffix path and an outside path all hold.
        for quiet in ("existing_too", "pub mod a", "fourteen", "crate/src/new.rs", "`src/a.rs:2`", "registry-1.0.0", "target/"):
            self.assertNotIn(quiet, flags, quiet)
        self.assertIn("1 current blocks away from the lines the plan names", out)
        self.assertIn("1 prose paths outside the repo's directories", out)

    def test_current_text_an_earlier_step_adds_is_not_flagged(self):
        code, out = self.run_script("--stories", "2")
        self.assertEqual(code, 0, out)
        self.assertIn("Story 2 (plan:", out)
        self.assertNotIn("Story 1", out)
        self.assertIn("1 quoting text an earlier step adds", out)

    def test_a_current_block_that_holds_a_fence_is_matched_whole(self):
        inner = f"# Guide\n\n{FENCE}sh\nmake\n{FENCE}\n\n## Story 9: quoted\nThe end.\n"
        (self.root / "docs" / "guide.md").write_text(inner)
        plan = PLAN + f"\nIn `docs/guide.md`, current:\n\n````markdown\n{inner}````\n"
        self.plan.write_text(plan)
        code, out = self.run_script("--stories", "2")
        self.assertEqual(code, 0, out)
        self.assertNotIn("Story 9", out)
        # The whole block is compared, not the part above its first inner fence.
        self.plan.write_text(plan.replace("The end.", "Another end."))
        code, out = self.run_script("--stories", "2")
        self.assertEqual(code, 1, out)
        self.assertIn("current  block starting `# Guide` is not in docs/guide.md", out)

    def test_rev_reads_the_tree_at_a_commit(self):
        # Lengthen the file in the working tree only: line 40 exists there, not at HEAD.
        (self.root / "crate/src/lib.rs").write_text(LIB_RS + "\n" * 40)
        _, working = self.run_script("--stories", "1")
        _, at_head = self.run_script("--stories", "1", "--rev", "HEAD")
        self.assertNotIn("`crate/src/lib.rs:40`", working)
        self.assertIn("`crate/src/lib.rs:40`", at_head)

    def test_a_file_under_a_directory_git_ignores_is_never_flagged(self):
        # The fixture's .gitignore names build/ and not out/: each repo's ignore rules decide,
        # not a list of build directories in the script.
        files = "\n- Modify: `build/gen.rs`\n- Modify: `out/gen.rs`\n"
        heading = "### Task 2.1: Uses Story 1's text\n"
        self.plan.write_text(PLAN.replace(heading, heading + files))
        _, out = self.run_script("--stories", "2")
        self.assertNotIn("build/gen.rs", out)
        self.assertIn("missing  `out/gen.rs` does not exist", out)

    def test_a_current_block_whose_intro_names_an_ignored_root_falls_back_to_the_task_file(self):
        # `target/` is build output: the intro's path is no premise, so the block is looked up in the
        # task's own file, where it is.
        self.plan.write_text(textwrap.dedent(
            f"""\
            # Plan

            ## Story 1: One

            - **Developer:** junior-dev
            - **Files:** `crate/src/lib.rs`
            - **Interfaces:** none
            - **Verify:** `cargo test`

            ### Task 1.1: Look

            - Modify: `crate/src/lib.rs`

            In `target/debug/gen.rs`, current:

            {FENCE}rust
            pub fn existing() -> u32 {{
                1
            }}
            {FENCE}
            """
        ))
        code, out = self.run_script()
        self.assertEqual(code, 0, out)
        self.assertNotIn("target/", out)

    def test_a_directory_with_tracked_files_is_not_ignored_whatever_its_rules_say_of_the_rest(self):
        # `docs/*` with `!docs/plans/` ignores everything in docs/ but the plans: the probe on
        # `docs/x` alone would call the whole directory build output.
        (self.root / ".gitignore").write_text("target/\nbuild/\ndocs/*\n!docs/plans/\n")
        (self.root / "docs/plans").mkdir()
        (self.root / "docs/plans/a.md").write_text("# A\n")
        self.git("add", "-A")
        self.git("-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "plans")
        heading = "### Task 2.1: Uses Story 1's text\n"
        self.plan.write_text(PLAN.replace(heading, heading + "\n- Modify: `docs/plans/gone.md`\n"))
        _, out = self.run_script("--stories", "2")
        self.assertIn("missing  `docs/plans/gone.md` does not exist", out)

    def test_an_underscore_item_is_no_name(self):
        (self.root / "crate/src/lib.rs").write_text("const _: () = assert!(true);\nconst LIMIT: u32 = 1;\n")
        (self.root / "app").mkdir()
        (self.root / "app/io.go").write_text("package app\n\nvar _ io.Writer = (*T)(nil)\n")
        self.plan.write_text(textwrap.dedent(
            f"""\
            # Plan

            ## Story 1: Asserts

            - **Developer:** junior-dev
            - **Files:** `crate/src/lib.rs`, `app/io.go`
            - **Interfaces:** none
            - **Verify:** `cargo test`

            ### Task 1.1: The assertions

            In `crate/src/lib.rs`, append:

            {FENCE}rust
            const _: () = assert!(LIMIT > 0);
            pub const LIMIT: u32 = 5;
            {FENCE}

            In `app/io.go`, append:

            {FENCE}go
            var _ io.Reader = (*T)(nil)
            {FENCE}
            """
        ))
        code, out = self.run_script()
        self.assertEqual(code, 1, out)
        self.assertIn("defined  adds `LIMIT` (:2), already defined in crate/src/lib.rs", out)
        self.assertNotIn("`_`", out)

    def test_a_missing_plan_is_a_usage_error(self):
        self.plan.unlink()
        code, _ = self.run_script()
        self.assertEqual(code, 2)


GENERATED_PLAN = textwrap.dedent(
    f"""\
    # Plan

    **Spec:** `docs/README.md`

    ## Story 1: Charts

    - **Developer:** intermediate-dev
    - **Files:** `crate/src/chart.rs`, `crate/src/lib.rs`
    - **Interfaces:** none
    - **Verify:** `cargo test`

    ### Task 1.1: The chart's wire types

    **Files:**
    - Create: `crate/src/chart.rs`
    - Modify: `crate/src/lib.rs`

    Create `crate/src/chart.rs`:

    {FENCE}rust
    pub struct ChartFrame {{
        pub bars: u32,
    }}

    pub struct ChartNote {{
        pub text: String,
    }}
    {FENCE}

    In `crate/src/lib.rs`, current:

    {FENCE}rust
    pub struct Legend {{}}
    {FENCE}

    Replace with:

    {FENCE}rust
    pub struct Legend {{
        pub entries: u32,
    }}
    {FENCE}
    """
)


GO_FRAME = "type ChartFrame struct {\n"


class GeneratedClashTest(PlanPremisesTest):
    """A type a step adds whose name a generated file (the profile's `generated` globs) already declares."""

    def setUp(self):
        super().setUp()
        (self.root / "crate/src/lib.rs").write_text("pub struct Legend {}\n")
        (self.root / "app").mkdir()
        (self.root / "app/bindings.ts").write_text(
            "// generated\nexport type ChartFrame = { bars: number };\nexport type Legend = { entries: number };\n"
        )
        self.git("add", "-A")
        self.git("-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "bindings")
        self.plan.write_text(GENERATED_PLAN)

    def profile(self, text):
        (self.root / ".claude").mkdir(exist_ok=True)
        (self.root / ".claude/flow.toml").write_text(text)

    def test_a_new_type_a_generated_file_declares_is_flagged(self):
        self.profile('schema = 1\ngenerated = ["app/bindings.ts"]\n')
        code, out = self.run_script()
        self.assertEqual(code, 1, out)
        self.assertIn("generated adds `ChartFrame` (app/bindings.ts:2), already declared in a generated file", out)
        # ChartNote is new everywhere, and Legend replaces the type the generated file was written from.
        self.assertNotIn("ChartNote", out)
        self.assertNotIn("`Legend`", out)

    def test_without_generated_globs_nothing_is_flagged(self):
        self.profile("schema = 1\n")
        _, out = self.run_script()
        self.assertNotIn("generated", out)

    def test_the_tree_at_a_commit_is_read(self):
        self.profile('schema = 1\ngenerated = ["app/bindings.ts"]\n')
        (self.root / "app/bindings.ts").write_text("// generated\n")
        _, at_head = self.run_script("--rev", "HEAD")
        self.assertIn("adds `ChartFrame`", at_head)

    def test_a_binary_file_under_a_generated_glob_is_read_at_a_commit_as_in_the_working_tree(self):
        # A vendored image under a generated glob: not UTF-8, so a strict decode of `git show` dies.
        self.profile('schema = 1\ngenerated = ["app/**"]\n')
        (self.root / "app/logo.jpg").write_bytes(b"\xff\xd8\xff\xe0\x00\x10JFIF\x90\x00")
        self.git("add", "-A")
        self.git("-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "logo")
        for args in ((), ("--rev", "HEAD")):
            code, out = self.run_script(*args)
            self.assertEqual(code, 1, (args, out))
            self.assertIn("generated adds `ChartFrame` (app/bindings.ts:2)", out, args)

    def generate(self, files, globs=("gen/**",)):
        """Write generated files and point the profile's `generated` globs at them."""
        self.profile(f"schema = 1\ngenerated = {list(globs)!r}\n")
        for path, text in files.items():
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            (self.root / path).write_text(text)

    def plan_creating(self, path, fence, code):
        """A plan of one step that creates `path` from a block fenced with `fence`."""
        self.plan.write_text(textwrap.dedent(
            f"""\
            # Plan

            ## Story 1: Charts

            - **Developer:** intermediate-dev
            - **Files:** `{path}`
            - **Interfaces:** none
            - **Verify:** `true`

            ### Task 1.1: The chart

            **Files:**
            - Create: `{path}`

            Create `{path}`:

            {FENCE}{fence}
            {code}
            {FENCE}
            """
        ))

    def assert_no_clash(self):
        code, out = self.run_script()
        self.assertEqual(code, 0, out)
        self.assertNotIn("generated", out)

    def assert_clash(self, path):
        code, out = self.run_script()
        self.assertEqual(code, 1, out)
        self.assertIn(f"generated adds `ChartFrame` ({path}:1), already declared in a generated file", out)
        return out

    def test_a_typescript_block_is_not_compared_with_generated_go(self):
        self.generate({"gen/types.go": GO_FRAME})
        # Only the fence's first word names the language.
        for fence in ("ts", 'ts title="chart"'):
            self.plan_creating("web/chart.ts", fence, "export interface ChartFrame {}")
            self.assert_no_clash()

    def test_a_rust_block_is_compared_with_every_generated_language(self):
        declarations = {
            "gen/a.ts": "export type ChartFrame = { bars: number };\n",
            "gen/a.py": "class ChartFrame:\n",
            "gen/a.go": GO_FRAME,
        }
        for path, text in declarations.items():
            self.generate({path: text})
            self.assert_clash(path)
            (self.root / path).unlink()

    def test_a_go_file_does_not_hide_the_typescript_one(self):
        self.generate({"gen/a.go": GO_FRAME, "gen/b.ts": "export type ChartFrame = { bars: number };\n"})
        self.plan_creating("web/chart.tsx", "tsx", "export interface ChartFrame {}")
        self.assertNotIn("gen/a.go", self.assert_clash("gen/b.ts"))

    def test_a_block_with_no_fence_word_takes_its_files_language(self):
        self.generate({"gen/types.go": GO_FRAME})
        self.plan_creating("web/chart.ts", "", "export interface ChartFrame {}")
        self.assert_no_clash()

    def test_a_block_of_unknown_language_is_compared_with_everything(self):
        self.generate({"gen/types.go": GO_FRAME})
        self.plan_creating("notes/chart.txt", "", "export interface ChartFrame {}")
        self.assert_clash("gen/types.go")

    def test_a_typescript_fence_word_outranks_the_files_extension(self):
        self.generate({"gen/types.go": GO_FRAME})
        self.plan_creating("notes/chart.txt", "ts", "export interface ChartFrame {}")
        self.assert_no_clash()

    def test_a_rust_fence_word_outranks_the_files_extension(self):
        self.generate({"gen/types.go": GO_FRAME})
        self.plan_creating("web/chart.ts", "rust", "pub struct ChartFrame {}")
        self.assert_clash("gen/types.go")

    def test_third_party_code_is_not_compared(self):
        for path in ("vendor/x/a.go", "third_party/x/a.go", "web/node_modules/x/a.ts"):
            self.generate({path: GO_FRAME}, globs=("vendor/**", "third_party/**", "web/node_modules/**"))
            self.assert_no_clash()
            (self.root / path).unlink()

    def test_a_vendor_dir_below_the_top_level_is_compared(self):
        self.generate({"src/vendor/a.go": GO_FRAME}, globs=("src/**",))
        self.assert_clash("src/vendor/a.go")

    # The inherited fixtures' tests don't apply to this plan.
    test_flags_each_kind_of_broken_premise = None
    test_premises_that_hold_are_not_flagged = None
    test_current_text_an_earlier_step_adds_is_not_flagged = None
    test_rev_reads_the_tree_at_a_commit = None
    test_a_file_under_a_directory_git_ignores_is_never_flagged = None
    test_a_current_block_whose_intro_names_an_ignored_root_falls_back_to_the_task_file = None
    test_a_directory_with_tracked_files_is_not_ignored_whatever_its_rules_say_of_the_rest = None
    test_an_underscore_item_is_no_name = None
    test_a_missing_plan_is_a_usage_error = None


if __name__ == "__main__":
    unittest.main()
