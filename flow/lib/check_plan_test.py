"""Tests for check_plan.py. Run from lib/: python3 -m unittest -q check_plan_test.py"""

import json
import os
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import check_plan  # noqa: E402

SCRIPT = Path(__file__).with_name("check_plan.py")
# A git hook's GIT_* variables would point the temp repos at the outer repository.
CLEAN_ENV = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
# A Rust and TypeScript workspace's landmine markers, as realistic fixtures.
MARKERS = (
    "#[tokio::test", "cfg(not(feature", "user_id", "#[tauri::command", "specta", "MigrationTrait",
    ".route(", "to_f64(", "from_f64(", "Cap::", "SessionKey", "WebFetch", "reqwest", "connect_async",
)
PROFILE = (
    "schema = 1\n[build]\nexclusive = [\"cargo\"]\n[landmines]\nmarkers = ["
    + ", ".join(f'"{marker}"' for marker in MARKERS)
    + "]\n"
)

GOOD = textwrap.dedent(
    """\
    # Example plan

    **Spec:** `docs/spec.md`, approved.

    ## Story 1: Store

    - **Developer:** junior-dev
    - **Files:** `a/store.rs`, `a/tests/store.rs`
    - **Interfaces:** exposes `Store::get`
    - **Verify:** `cargo nextest run -p a store`

    ### Task 1.1: Write the store

    ```rust
    ## Story 9: inside a fence, so not a story
    ```

    ## Story 2: UI

    - **Developer:** `intermediate-dev`
    - **Files:** `ui/panel.ts`
    - **Interfaces:** uses `Store::get` from Story 1
    - **Verify:** `pnpm test panel`

    ### Task 2.1: Panel

    ## Story 3: Route

    - **Developer:** intermediate-dev
    - **Files:** `a/route.rs`, `a/store.rs`
    - **Interfaces:** none
    - **Verify:** `cargo nextest run -p a route`

    ### Task 3.1: Route
    """
)


def run(text: str, spec: bool = True, profile: str | None = PROFILE, as_json: bool = False) -> tuple[int, str]:
    with tempfile.TemporaryDirectory() as tmp:
        subprocess.run(["git", "-C", tmp, "init", "-q"], check=True, capture_output=True, env=CLEAN_ENV)
        if profile is not None:
            Path(tmp, ".claude").mkdir()
            Path(tmp, ".claude", "flow.toml").write_text(profile)
        if spec:
            Path(tmp, "docs").mkdir()
            Path(tmp, "docs", "spec.md").write_text("# Spec\n")
        plan = Path(tmp, "plans", "plan.md")
        plan.parent.mkdir()
        plan.write_text(text, encoding="utf-8", errors="surrogateescape")
        # No test reads the real home store: FLOW_HOME points at a directory with no profiles.
        env = {**CLEAN_ENV, "FLOW_HOME": str(Path(tmp, "flow-home"))}
        result = subprocess.run(
            [sys.executable, str(SCRIPT), *(["--json"] if as_json else []), str(plan)],
            capture_output=True, text=True, env=env, cwd=tmp
        )
        return result.returncode, result.stdout


class CheckPlanTest(unittest.TestCase):
    def test_good_plan_passes_and_lists_parallel_safe_pairs(self):
        code, out = run(GOOD)
        self.assertEqual(code, 0, out)
        self.assertIn("3 stories; spec docs/spec.md", out)
        # 1 and 3 share a/store.rs; 1+2 and 2+3 are disjoint with one exclusive build each.
        self.assertIn("at most one exclusive build): 1+2, 2+3", out)

    def test_missing_field_fails(self):
        code, out = run(GOOD.replace("- **Interfaces:** none\n", ""))
        self.assertEqual(code, 1, out)
        self.assertIn("Story 3", out)
        self.assertIn("missing **Interfaces:**", out)

    def test_a_plan_that_isnt_utf8_fails(self):
        for as_json in (False, True):
            code, out = run(GOOD.replace("# Example plan", "# Caf\udce9 plan"), as_json=as_json)
            self.assertEqual(code, 1, out)
            self.assertRegex(out, r"^FAIL \[plan\] .*can't decode byte 0xe9")

    def test_unknown_developer_fails(self):
        code, out = run(GOOD.replace("**Developer:** junior-dev", "**Developer:** staff-dev"))
        self.assertEqual(code, 1, out)
        self.assertIn("'staff-dev'", out)

    def test_a_developer_named_as_its_plugin_agent_passes(self):
        code, out = run(GOOD.replace("**Developer:** junior-dev", "**Developer:** flow:junior-dev"))
        self.assertEqual(code, 0, out)
        code, out = run(GOOD.replace("**Developer:** junior-dev", "**Developer:** flow:staff-dev"))
        self.assertEqual(code, 1, out)
        self.assertIn("'staff-dev'", out)

    def test_senior_dev_passes_with_a_warning(self):
        code, out = run(GOOD.replace("**Developer:** junior-dev", "**Developer:** senior-dev"))
        self.assertEqual(code, 0, out)
        self.assertIn("WARN Story 1: names senior-dev, the last resort", out)

    def test_task_outside_any_story_fails(self):
        code, out = run("### Task 0: orphan\n\n" + GOOD)
        self.assertEqual(code, 1, out)
        self.assertIn("outside any story", out)

    def test_plan_without_stories_fails(self):
        code, out = run("# Plan\n\n**Spec:** `docs/spec.md`\n\n### Task 1: one\n")
        self.assertEqual(code, 1, out)
        self.assertIn('no "## Story" headings', out)

    def test_story_without_tasks_fails(self):
        code, out = run(GOOD.replace("### Task 2.1: Panel\n", ""))
        self.assertEqual(code, 1, out)
        self.assertIn("Story 2", out)
        self.assertIn("no ### task headings", out)

    def test_missing_spec_line_fails(self):
        code, out = run(GOOD.replace("**Spec:** `docs/spec.md`, approved.\n", ""))
        self.assertEqual(code, 1, out)
        self.assertIn("no **Spec:** line", out)

    def test_spec_that_does_not_exist_fails(self):
        code, out = run(GOOD, spec=False)
        self.assertEqual(code, 1, out)
        self.assertIn("docs/spec.md does not exist", out)

    def test_design_line_counts_as_the_spec(self):
        code, out = run(GOOD.replace("**Spec:**", "**Design:**"))
        self.assertEqual(code, 0, out)

    def test_paths_are_compared_after_normalising(self):
        # Story 2 names Story 1's file as ./a/store.rs: the pair must not be parallel-safe.
        code, out = run(GOOD.replace("`ui/panel.ts`", "`./a/store.rs`"))
        self.assertEqual(code, 0, out)
        self.assertNotIn("1+2", out)

    def test_an_old_plan_review_line_passes_with_one_warning(self):
        code, out = run(GOOD)
        self.assertEqual(code, 0, out)
        self.assertNotIn("Plan review", out)
        reviewed = GOOD.replace("approved.\n", "approved.\n\n**Plan review:** 2026-10-14, code-quality-reviewer and recon, every story\n")
        code, out = run(reviewed)
        self.assertEqual(code, 0, out)
        self.assertNotIn("FAIL", out)
        warnings = [line for line in out.splitlines() if line.startswith("WARN")]
        self.assertEqual(len(warnings), 1, out)
        self.assertRegex(
            warnings[0],
            r"^WARN \[lint\] .+plan\.md: line 5: the \*\*Plan review:\*\* line \(from a plan drafted before 2026-11-20\) "
            r"is ignored: the run gives every story the full review$",
        )

    def test_two_building_stories_never_pair(self):
        code, out = run(GOOD.replace("`pnpm test panel`", "`cargo test -p ui`"))
        self.assertEqual(code, 0, out)
        self.assertIn("at most one exclusive build): none", out)

    def test_exclusive_builds_come_from_the_profile(self):
        both = PROFILE.replace('exclusive = ["cargo"]', 'exclusive = ["cargo", "pnpm"]')
        code, out = run(GOOD, profile=both)
        self.assertEqual(code, 0, out)
        self.assertIn("at most one exclusive build): none", out)
        code, out = run(GOOD, profile="schema = 1\n")
        self.assertEqual(code, 0, out)
        self.assertIn("at most one exclusive build): 1+2, 2+3", out)
        self.assertRegex(out, r"Story 1\s+junior-dev\s+2 files\s+no build")

    def test_a_plan_outside_any_repo_finds_the_profile_of_the_repo_it_runs_in(self):
        # The plan has no repo ancestor, so the repo is the one holding the working directory,
        # found from a subdirectory as well as from its top.
        with tempfile.TemporaryDirectory() as repo, tempfile.TemporaryDirectory() as elsewhere:
            subprocess.run(["git", "-C", repo, "init", "-q"], check=True, capture_output=True, env=CLEAN_ENV)
            Path(repo, ".claude").mkdir()
            Path(repo, ".claude", "flow.toml").write_text(PROFILE)
            Path(repo, "docs").mkdir()
            Path(repo, "docs", "spec.md").write_text("# Spec\n")
            Path(repo, "sub").mkdir()
            plan = Path(elsewhere, "plan.md")
            plan.write_text(GOOD)
            env = {**CLEAN_ENV, "FLOW_HOME": str(Path(elsewhere, "flow-home"))}
            result = subprocess.run(
                [sys.executable, str(SCRIPT), str(plan)], capture_output=True, text=True, env=env,
                cwd=Path(repo, "sub"),
            )
            self.assertEqual(result.returncode, 0, result.stdout)
            self.assertIn("3 stories; spec docs/spec.md", result.stdout)

    def test_a_plan_in_another_repo_than_the_working_directory_fails(self):
        # One profile per session: the plan's repo and the cwd's repo must share a main checkout.
        with tempfile.TemporaryDirectory() as plan_repo, tempfile.TemporaryDirectory() as cwd_repo:
            for repo in (plan_repo, cwd_repo):
                subprocess.run(["git", "-C", repo, "init", "-q"], check=True, capture_output=True, env=CLEAN_ENV)
            Path(plan_repo, ".claude").mkdir()
            Path(plan_repo, ".claude", "flow.toml").write_text(PROFILE)
            Path(plan_repo, "docs").mkdir()
            Path(plan_repo, "docs", "spec.md").write_text("# Spec\n")
            plan = Path(plan_repo, "plan.md")
            plan.write_text(GOOD)
            env = {**CLEAN_ENV, "FLOW_HOME": str(Path(cwd_repo, "flow-home"))}
            result = subprocess.run(
                [sys.executable, str(SCRIPT), str(plan)], capture_output=True, text=True, env=env, cwd=cwd_repo
            )
            self.assertEqual(result.returncode, 1, result.stdout)
            self.assertIn("FAIL [repo]", result.stdout)
            self.assertIn(f"FAIL [repo] {plan}: the plan is in {os.path.realpath(plan_repo)} but this session is in {os.path.realpath(cwd_repo)}", result.stdout)
            self.assertIn("keep the plan in the repo it changes", result.stdout)

    def test_a_plan_whose_repo_has_no_profile_fails(self):
        code, out = run(GOOD, profile=None)
        self.assertEqual(code, 1, out)
        self.assertIn("FAIL [profile]", out)
        self.assertIn("no flow profile", out)


FENCE = "`" * 3


def tiered(*stories, review=None):
    """A plan of (id, Review value or None, code) stories, optionally with a Plan review line."""
    lines = ["# Tiered plan", "", "**Spec:** `docs/spec.md`", ""]
    if review is not None:
        lines += [f"**Plan review:** {review}", ""]
    for sid, value, code in stories:
        lines += [
            f"## Story {sid}: Title {sid}",
            "",
            "- **Developer:** junior-dev",
            f"- **Files:** `f{sid}.py`",
            "- **Interfaces:** none",
            f"- **Verify:** `python3 -m unittest -q f{sid}_test.py`",
        ]
        if value is not None:
            lines.append(f"- **Review:** {value}")
        lines += ["", f"### Task {sid}.1: Task", "", FENCE + "rust", *code.split("\n"), FENCE, ""]
    return "\n".join(lines)


def line_of(text, needle):
    """The 1-based line of the first line of `text` that is exactly `needle`."""
    return text.split("\n").index(needle) + 1


class JsonTest(unittest.TestCase):
    """`--json`, which loom flow run reads (flow in loom part 3b)."""

    def test_gives_each_story_its_lines_and_fields(self):
        code, out = run(GOOD.replace("- **Files:** `a/route.rs`, `a/store.rs`", "- **Files:** `a/route.rs`, `a/store.rs`\n- **Review:** light (one route)"), as_json=True)
        self.assertEqual(code, 0, out)
        got = json.loads(out)
        self.assertEqual(got["spec"], "docs/spec.md")
        self.assertNotIn("plan_review", got)
        stories = got["stories"]
        self.assertEqual([s["id"] for s in stories], ["1", "2", "3"])
        lines = GOOD.splitlines()
        self.assertEqual(stories[0]["line"], lines.index("## Story 1: Store") + 1)
        self.assertEqual(stories[0]["end"], lines.index("## Story 2: UI"), "the line before the next story")
        self.assertEqual(stories[2]["end"], len(lines) + 1, "the plan's last line")
        self.assertEqual(stories[1]["developer"], "intermediate-dev", "backticks and flow: trimmed")
        self.assertEqual(stories[2]["tier"], "light")
        self.assertNotIn("review", stories[0], "the run gives every story the full review")
        self.assertEqual(stories[0]["verify"], "`cargo nextest run -p a store`")
        self.assertEqual(stories[1]["interfaces"], "uses `Store::get` from Story 1")
        self.assertEqual(stories[0]["landmines"], [])
        self.assertEqual(stories[0]["files"], ["a/store.rs", "a/tests/store.rs"], "the Files line's paths, sorted")
        self.assertEqual(stories[1]["files"], ["ui/panel.ts"])

    def test_gives_the_header_blocks(self):
        head = ("**Spec:** `docs/spec.md`, approved.\n\n## Global Constraints\n\n- MSRV 1.80.\n\n"
                "## Review Focus\n\n- an empty name → refused (Story 1)\n- a huge id → refused,\n  never wrapped (Story 1)\n\n")
        code, out = run(GOOD.replace("**Spec:** `docs/spec.md`, approved.\n\n", head), as_json=True)
        self.assertEqual(code, 0, out)
        got = json.loads(out)
        self.assertIs(got["constraints"], True)
        self.assertEqual(got["stories"][0]["focus"], ["an empty name → refused", "a huge id → refused, never wrapped"])
        self.assertNotIn("focus", got["stories"][1])

    def test_none_blocks_give_nothing(self):
        head = "**Spec:** `docs/spec.md`, approved.\n\n## Global Constraints\n\nNone.\n\n## Review Focus\n\nNone.\n\n"
        code, out = run(GOOD.replace("**Spec:** `docs/spec.md`, approved.\n\n", head), as_json=True)
        self.assertEqual(code, 0, out)
        got = json.loads(out)
        self.assertNotIn("constraints", got)
        self.assertFalse(any("focus" in s for s in got["stories"]))

    def test_the_marker_ends_the_head(self):
        """A joined plan's head ends at the join marker: a heading after it is no header block."""
        import plan_join
        self.assertTrue(plan_join.MARKER.startswith(check_plan.JOIN_MARKER_START), "the hand-copied prefix matches the join's")
        head = ("**Spec:** `docs/spec.md`, approved.\n\n## Global Constraints\n\nNone.\n\n## Names contract\n\nnone\n\n"
                "## Stories\n\n- **Story 1** — store.\n\n" + plan_join.MARKER + "\n\n"
                "## Review Focus\n\n- not a header line (Story 1)\n\n")
        code, out = run(GOOD.replace("**Spec:** `docs/spec.md`, approved.\n\n", head), as_json=True)
        self.assertEqual(code, 0, out)
        stories = json.loads(out)["stories"]
        self.assertFalse(any("focus" in s for s in stories), "a Review Focus below the marker is generated text, not the head's")

    def test_a_plan_without_the_blocks_gives_todays_object(self):
        code, out = run(GOOD, as_json=True)
        self.assertEqual(code, 0, out)
        got = json.loads(out)
        self.assertEqual(set(got), {"spec", "stories"})
        self.assertFalse(any("focus" in s for s in got["stories"]))

    def test_a_story_ends_before_a_later_h2(self):
        code, out = run(GOOD + "\n## Execution notes\n\nlater\n", as_json=True)
        self.assertEqual(code, 0, out)
        lines = (GOOD + "\n## Execution notes\n\nlater\n").splitlines()
        self.assertEqual(json.loads(out)["stories"][2]["end"], lines.index("## Execution notes"))

    def test_a_failing_plan_prints_its_fail_lines(self):
        code, out = run(GOOD.replace("- **Interfaces:** none\n", ""), as_json=True)
        self.assertEqual(code, 1, out)
        self.assertTrue(out.startswith("FAIL "), out)

    def test_json_takes_one_plan(self):
        result = subprocess.run([sys.executable, str(SCRIPT), "--json"], capture_output=True, text=True)
        self.assertEqual(result.returncode, 2)


    def test_a_part_line_is_passed_on_and_absent_without_one(self):
        code, out = run(GOOD.replace("**Spec:** `docs/spec.md`, approved.", "**Spec:** `docs/spec.md`, approved.\n**Part:** 2 of 3"), as_json=True)
        self.assertEqual(code, 0, out)
        self.assertEqual(json.loads(out)["part"], [2, 3])
        code, out = run(GOOD, as_json=True)
        self.assertNotIn("part", json.loads(out))

class ReviewLineTest(unittest.TestCase):
    def test_parse_reads_tier_and_reason(self):
        text = tiered(("1", "deep", "x"), ("2", "light (docs only)", "x"), ("3", "light", "x"))
        stories, problems, _ = check_plan.parse(text)
        self.assertEqual(problems, [])
        self.assertEqual([s.tier for s in stories], ["deep", "light", "light"])
        self.assertEqual([s.reason for s in stories], ["", "docs only", ""])

    def test_missing_review_line_means_deep(self):
        stories, _, _ = check_plan.parse(tiered(("1", None, "x")))
        self.assertNotIn("Review", stories[0].fields)
        self.assertEqual(stories[0].tier, "deep")
        self.assertEqual(stories[0].reason, "")
        code, out = run(tiered(("1", None, "user_id")))
        self.assertEqual(code, 0, out)

    def test_field_re_reads_the_required_and_optional_fields_only(self):
        for line in ("- **Review:** light", "- **Developer:** x"):
            self.assertIsNotNone(check_plan.FIELD_RE.match(line), line)
        self.assertIsNone(check_plan.FIELD_RE.match("- **Owner:** x"))

    def test_unparsable_review_value_fails(self):
        for value in ("maybe", "deep (unclosed", "", "deep light"):
            text = tiered(("1", value, "x"))
            code, out = run(text)
            self.assertEqual(code, 1, f"{value!r}: {out}")
            line = line_of(text, "## Story 1: Title 1")
            self.assertIn(
                f"Story 1 (line {line}): **Review:** must be deep or light, optionally with a reason in parentheses",
                out,
            )

    def test_a_nested_parenthesis_stays_in_the_reason(self):
        stories, problems, _ = check_plan.parse(tiered(("1", "light (renames only (no logic))", "x")))
        self.assertEqual(problems, [])
        self.assertEqual((stories[0].tier, stories[0].reason), ("light", "renames only (no logic)"))

    def test_a_review_line_after_the_first_task_is_ignored(self):
        text = tiered(("1", None, "x")).replace("### Task 1.1: Task", "### Task 1.1: Task\n\n- **Review:** light")
        stories, problems, _ = check_plan.parse(text)
        self.assertEqual(problems, [])
        self.assertNotIn("Review", stories[0].fields)
        self.assertEqual(stories[0].tier, "deep")

    def test_unparsable_review_value_counts_as_deep(self):
        stories, _, _ = check_plan.parse(tiered(("1", "maybe", "x")))
        self.assertEqual(stories[0].tier, "deep")
        self.assertEqual(stories[0].reason, "")


class MarkerFloorTest(unittest.TestCase):
    def test_parse_still_returns_the_triple_and_collects_fenced_lines(self):
        result = check_plan.parse(GOOD)
        self.assertEqual(len(result), 3)
        stories, problems, spec = result
        self.assertEqual(problems, [])
        self.assertEqual(spec, "docs/spec.md")
        # Story 1's fence holds one line, a fake heading; the fence lines themselves are not code.
        self.assertEqual(stories[0].code, [(15, "## Story 9: inside a fence, so not a story")])
        self.assertEqual(stories[1].code, [])

    def test_fenced_code_under_a_later_non_story_section_belongs_to_no_story(self):
        text = tiered(("1", None, "alpha")) + "\n## Appendix\n\n" + FENCE + "rust\nuser_id\n" + FENCE + "\n"
        stories, _, _ = check_plan.parse(text)
        self.assertEqual([code for _, code in stories[0].code], ["alpha"])

    def test_code_is_collected_per_story_with_plan_lines(self):
        text = tiered(("1", None, "alpha\nbeta"), ("2", "light", "gamma"))
        stories, _, _ = check_plan.parse(text)
        self.assertEqual(stories[0].code, [(line_of(text, "alpha"), "alpha"), (line_of(text, "beta"), "beta")])
        self.assertEqual(stories[1].code, [(line_of(text, "gamma"), "gamma")])

    def test_markers_in_gives_the_first_line_of_each_marker_in_marker_order(self):
        text = tiered(("1", "light", "reqwest::get(url)\nuser_id one\nuser_id two\n#[tokio::test]"))
        story = check_plan.parse(text)[0][0]
        self.assertEqual(
            check_plan.markers_in(story, MARKERS),
            [
                ("#[tokio::test", line_of(text, "#[tokio::test]")),
                ("user_id", line_of(text, "user_id one")),
                ("reqwest", line_of(text, "reqwest::get(url)")),
            ],
        )
        quiet = check_plan.parse(tiered(("1", "light", "nothing here")))[0][0]
        self.assertEqual(check_plan.markers_in(quiet, MARKERS), [])

    def test_markers_come_from_the_profile(self):
        # user_id is a landmine under PROFILE; under a profile with no markers the same story passes.
        story = tiered(("1", "light", "let owner = user_id;"))
        self.assertEqual(run(story)[0], 1)
        code, out = run(story, profile="schema = 1\n")
        self.assertEqual(code, 0, out)

    def test_the_markers_a_story_holds_are_listed(self):
        code, out = run(tiered(("1", "deep", "let owner = user_id;\n#[tokio::test]")))
        self.assertEqual(code, 0, out)
        self.assertRegex(out, r"Story 1\s+.*deep   landmines: #\[tokio::test, user_id")

    def test_light_story_with_a_marker_fails(self):
        text = tiered(("1", "light", "let owner = user_id;"))
        code, out = run(text)
        self.assertEqual(code, 1, out)
        story_line = line_of(text, "## Story 1: Title 1")
        marker_line = line_of(text, "let owner = user_id;")
        self.assertIn(
            f"Story 1 (line {story_line}): light, but its code has user_id (line {marker_line}): "
            "make it deep, or name the marker in the Review line's reason",
            out,
        )

    def test_a_reason_naming_the_marker_silences_it(self):
        code, out = run(tiered(("1", "light (user_id only in a doc comment)", "let owner = user_id;")))
        self.assertEqual(code, 0, out)

    def test_a_reason_for_one_marker_leaves_the_others(self):
        text = tiered(("1", "light (user_id only in a doc comment)", "let owner = user_id;\nreqwest::get(url)"))
        code, out = run(text)
        self.assertEqual(code, 1, out)
        self.assertIn(f"has reqwest (line {line_of(text, 'reqwest::get(url)')})", out)
        self.assertNotIn("has user_id", out)

    def test_a_deep_story_may_hold_markers(self):
        for value in ("deep", "deep (per-user store)", None):
            code, out = run(tiered(("1", value, "let owner = user_id;")))
            self.assertEqual(code, 0, f"{value!r}: {out}")

    def test_a_marker_outside_a_code_fence_is_ignored(self):
        text = tiered(("1", "light", "plain")).replace("### Task 1.1: Task", "### Task 1.1: user_id prose")
        code, out = run(text)
        self.assertEqual(code, 0, out)


class OldPlanReviewLineTest(unittest.TestCase):
    """A `**Plan review:**` line, which a plan drafted before 2026-11-20 may carry: warned of, never read."""

    # Lines the removed checks failed: a light story listed as deep, a story under no list, a token that is no
    # story id, a light story under a line without tiers, and an id under full: that is no story.
    LINES = (
        "2026-10-15; deep: 1, 2",
        "2026-10-15; deep: 1",
        "2026-10-15; deep: 1; light: 1-3",
        "2026-10-14, code-quality-reviewer and recon, every story",
        "/flow:draft plan review; deep: 1; light: 2; full: 3",
    )

    def test_each_old_line_passes_with_one_warning_and_no_review_column(self):
        for review in self.LINES:
            with self.subTest(review=review):
                text = tiered(("1", "deep", "x"), ("2", "light (docs)", "x"), review=review)
                code, out = run(text)
                self.assertEqual(code, 0, out)
                self.assertNotIn("FAIL", out)
                warnings = [line for line in out.splitlines() if line.startswith("WARN")]
                self.assertEqual(len(warnings), 1, out)
                self.assertIn(
                    f": line {line_of(text, f'**Plan review:** {review}')}: the **Plan review:** line (from a plan "
                    "drafted before 2026-11-20) is ignored: the run gives every story the full review",
                    warnings[0],
                )
                self.assertRegex(out, r"(?m)^  Story 1\s+junior-dev\s+1 files\s+no build\s+deep$")
                self.assertRegex(out, r"(?m)^  Story 2\s+junior-dev\s+1 files\s+no build\s+light$")

    def test_without_a_line_there_is_no_warning_and_no_review_column(self):
        code, out = run(tiered(("1", "deep", "x"), ("2", "light", "x")))
        self.assertEqual(code, 0, out)
        self.assertNotIn("WARN", out)
        self.assertRegex(out, r"(?m)^  Story 1\s+junior-dev\s+1 files\s+no build\s+deep$")
        self.assertRegex(out, r"(?m)^  Story 2\s+junior-dev\s+1 files\s+no build\s+light$")

    def test_json_gives_no_review_for_a_plan_with_an_old_line(self):
        code, out = run(tiered(("1", "deep", "x"), ("2", "light", "x"), review="2026-10-15; deep: 1; light: 2"), as_json=True)
        self.assertEqual(code, 0, out)
        got = json.loads(out)  # no warning on stdout: the engine parses it
        self.assertNotIn("plan_review", got)
        self.assertEqual([("review" in story, story["tier"]) for story in got["stories"]], [(False, "deep"), (False, "light")])

    def test_only_a_line_before_the_first_story_and_outside_a_fence_is_warned_of(self):
        self.assertEqual(check_plan.plan_review_line(tiered(("1", "deep", "x"), review="deep: 1")), 5)
        plain = tiered(("1", "deep", "x"))
        fenced = plain.replace("**Spec:** `docs/spec.md`\n", f"**Spec:** `docs/spec.md`\n\n{FENCE}\n**Plan review:** deep: 1\n{FENCE}\n", 1)
        below = plain.replace("### Task 1.1: Task", "**Plan review:** deep: 1\n\n### Task 1.1: Task")
        for name, text in (("fenced", fenced), ("below the first story", below)):
            with self.subTest(name):
                self.assertNotEqual(text, plain)
                self.assertIsNone(check_plan.plan_review_line(text))
                code, out = run(text)
                self.assertEqual(code, 0, out)
                self.assertNotIn("WARN", out)


if __name__ == "__main__":
    unittest.main()


def paired(line: str) -> str:
    """GOOD with `line` below its Spec line."""
    return GOOD.replace("**Spec:** `docs/spec.md`, approved.\n", f"**Spec:** `docs/spec.md`, approved.\n\n{line}\n")


TESTDATA = Path(__file__).resolve().parent.parent / "testdata"
F3, F4 = "`" * 3, "`" * 4


class FenceTest(unittest.TestCase):
    """One rule for a code fence, which internal/flowcore/fences.go follows too."""

    def test_the_shared_fixture_gives_its_stories(self):
        text = (TESTDATA / "fences.md").read_text(encoding="utf-8")
        want = json.loads((TESTDATA / "fences.json").read_text(encoding="utf-8"))["stories"]
        for name, plan in (("as written", text), ("with CRLF line endings", text.replace("\n", "\r\n"))):
            with self.subTest(name):
                stories, problems, spec = check_plan.parse(plan)
                self.assertEqual([{"id": s.sid, "line": s.line, "tasks": s.tasks} for s in stories], want)
                self.assertEqual(problems, [])
                self.assertEqual(spec, "docs/superpowers/specs/2026-12-22-feedback-batch-1-design.md")

    def test_the_fence_rule(self):
        for name, opener, line, want in (
            ("the same fence", F3, F3, "close"),
            ("a longer one", F3, F4, "close"),
            ("a shorter one", F4, F3, "code"),
            ("the other character", F3, "~~~", "code"),
            ("backticks for tildes", "~~~", F3, "code"),
            ("an info word", F3, F3 + "rust", "code"),
            ("trailing white space", F3, F3 + " \t", "close"),
            ("a non-breaking space", F3, F3 + "\u00a0", "code"),
            ("a carriage return", F3 + "\r", F3 + "\r", "close"),
            ("three columns more", F3, "   " + F3, "close"),
            ("four columns more", F3, "    " + F3, "code"),
            ("a tab more", F3, "\t" + F3, "code"),
            ("three more than an indented opener", "    " + F3, "       " + F3, "close"),
            ("four more than an indented opener", "\t" + F3, "        " + F3, "code"),
            ("less than an indented opener", "\t" + F3, F3, "close"),
        ):
            with self.subTest(name):
                fences = check_plan.Fences()
                self.assertEqual(fences.read(7, opener), "open")
                self.assertEqual(fences.line, 7)
                self.assertEqual(fences.read(8, line), want)
                self.assertEqual(fences.line, None if want == "close" else 7)
        for name, line, want in (
            ("a backtick in the info string", F3 + "a`b", "text"),
            ("a code span", F3 + "x" + F3, "text"),
            ("two backticks", "``", "text"),
            ("a backtick after tildes", "~~~a`b", "open"),
            ("any indent", " \t      " + F3, "open"),
        ):
            with self.subTest(name):
                self.assertEqual(check_plan.Fences().read(1, line), want)

    def test_the_info_word_is_the_openers_first_in_lower_case(self):
        for opener, want in ((F3 + "Rust,ignore title", "rust,ignore"), (F4 + " markdown", "markdown"), ("~~~", "")):
            with self.subTest(opener):
                fences = check_plan.Fences()
                fences.read(1, opener)
                fences.read(2, F3 + "python" if opener != "~~~" else "~~~python")
                self.assertEqual(fences.word, want)

    def test_a_fence_that_never_closes_fails_first(self):
        # A task above every story is a problem parse finds before it reaches the fence.
        text = GOOD.replace("## Story 1", "### Task 0.1: Stray\n\n## Story 1", 1)
        text = text.replace("### Task 2.1: Panel\n", f"### Task 2.1: Panel\n\n{F4}markdown\n{F3}\n")
        at = text.split("\n").index(F4 + "markdown") + 1
        code, out = run(text)
        self.assertEqual(code, 1, out)
        fails = [line for line in out.splitlines() if line.startswith("FAIL [plan] ")]
        self.assertTrue(fails[0].endswith(f"plan.md: line {at}: the code fence opened here never closes"), out)
        self.assertIn("task heading outside any story: ### Task 0.1: Stray", fails[1])

    def test_every_reader_of_the_head_follows_the_rule(self):
        quoted = f"{F4}markdown\n{F3}\n**Budget:** draft $9; run $9 (estimate 2026-01-01)\n**Part:** 9 of 9\n**Parallel:** 8+9\n**Plan review:** 9\n{F3}\n## Story 9: quoted\n{F4}\n"
        real = "**Budget:** draft $1; run $2 (estimate 2026-12-22)\n**Part:** 1 of 2\n**Parallel:** 1+2\n**Plan review:** x\n"
        text = f"{quoted}{F4}markdown\n{F3}\n{F4}\n{real}"
        self.assertEqual(check_plan.budget_line(text), (1.0, 2.0, "2026-12-22"))
        self.assertEqual(check_plan.plan_part(text), (1, 2))
        self.assertEqual(check_plan.declared_pairs(text), ([("1", "2")], []))
        self.assertEqual(check_plan.plan_review_line(text), 16)
        self.assertEqual([line for _, line in check_plan.head_lines(text)], [*real.splitlines(), ""])


class ParallelLineTest(unittest.TestCase):
    """The `**Parallel:**` line (parallel pairs spec §5.1)."""

    def test_a_declared_adjacent_safe_pair_passes(self):
        code, out = run(paired("**Parallel:** 1+2, 2+3"))
        self.assertEqual(code, 0, out)
        self.assertIn("Declared pairs (the second story's developer runs in a lane): 1+2, 2+3", out)

    def test_without_the_line_every_story_runs_in_order(self):
        code, out = run(GOOD)
        self.assertEqual(code, 0, out)
        self.assertIn("Declared pairs (the second story's developer runs in a lane): none, so every story runs in order", out)

    def test_json_marks_each_laned_story(self):
        code, out = run(paired("**Parallel:** 2+3."), as_json=True)
        self.assertEqual(code, 0, out)
        self.assertEqual([s.get("lane", False) for s in json.loads(out)["stories"]], [False, False, True])

    def test_each_failing_entry(self):
        cases = {
            "**Parallel:** 1+3": "Story 3 must be the story right after Story 1",
            "**Parallel:** 2+9": "names Story 9, which the plan doesn't have",
            "**Parallel:** 1-2": "the **Parallel:** entry '1-2' is not two story ids joined by +",
            "**Parallel:** 1+2, 1+2": "the **Parallel:** pair 1+2 is declared twice",
            "**Parallel:** 1+2\n**Parallel:** 2+3": "a second **Parallel:** line",
        }
        for line, want in cases.items():
            with self.subTest(line=line):
                code, out = run(paired(line))
                self.assertEqual(code, 1, out)
                self.assertIn(want, out)

    def test_a_pair_sharing_a_file_fails(self):
        text = paired("**Parallel:** 2+3").replace("- **Files:** `ui/panel.ts`", "- **Files:** `ui/panel.ts`, `a/route.rs`")
        code, out = run(text)
        self.assertEqual(code, 1, out)
        self.assertIn("the **Parallel:** pair 2+3: both stories' **Files** name a/route.rs", out)

    def test_a_pair_that_both_run_an_exclusive_build_fails(self):
        code, out = run(paired("**Parallel:** 2+3").replace("`pnpm test panel`", "`cargo test -p ui`"))
        self.assertEqual(code, 1, out)
        self.assertIn("the **Parallel:** pair 2+3: both stories' **Verify** run an exclusive build", out)

    def test_a_line_below_the_first_story_is_not_read(self):
        code, out = run(GOOD.replace("### Task 3.1: Route", "**Parallel:** 1+3\n\n### Task 3.1: Route"))
        self.assertEqual(code, 0, out)
        self.assertIn("runs in a lane): none", out)


SKELETON_TEXT = textwrap.dedent(
    """\
    # Plan

    **Spec:** `docs/spec.md`

    ## Global Constraints

    None.

    ## Review Focus

    None.

    ## Names contract

    - `pub fn get(id: u32) -> Row` (Story 1).

    ## Stories

    - **Story 1** — store.
      - **Developer:** junior-dev
      - **Files:** `a/store.rs`
      - **Interfaces:** exposes `get`
      - **Verify:** `cargo nextest run -p a store`
      - **Reading:** spec §1

    <!-- plan_join: the stories below are generated from the drafts; edit the drafts, then re-join -->
    """
)


def run_skeleton(text: str, *extra: str, before: tuple[str, ...] = ()) -> tuple[int, str, str]:
    with tempfile.TemporaryDirectory() as tmp:
        subprocess.run(["git", "-C", tmp, "init", "-q"], check=True, capture_output=True, env=CLEAN_ENV)
        Path(tmp, "docs").mkdir()
        Path(tmp, "docs", "spec.md").write_text("# Spec\n")
        plan = Path(tmp, "plan.md")
        plan.write_text(text)
        env = {**CLEAN_ENV, "FLOW_HOME": str(Path(tmp, "flow-home"))}
        result = subprocess.run(
            [sys.executable, str(SCRIPT), "--skeleton", *before, str(plan), *extra], capture_output=True, text=True, env=env, cwd=tmp
        )
        return result.returncode, result.stdout.replace(str(plan), "PLAN"), result.stderr


def run_skeleton_json(text: str, *extra: str) -> tuple[int, str, str]:
    """`--skeleton --json PLAN`: the flag goes before the plan."""
    return run_skeleton(text, *extra, before=("--json",))


class SkeletonCliTest(unittest.TestCase):
    def test_a_good_skeleton_passes_without_a_profile(self):
        code, out, _ = run_skeleton(SKELETON_TEXT)
        self.assertEqual((code, out), (0, "OK: PLAN: skeleton; 1 stories; contract 1 lines\n"))

    def test_each_problem_is_one_fail_line(self):
        code, out, _ = run_skeleton(SKELETON_TEXT.replace("get(id: u32)", "get(id)").replace("  - **Reading:** spec §1\n", ""))
        self.assertEqual(code, 1)
        self.assertEqual(out.splitlines(), [
            "FAIL [skeleton] PLAN: Story 1 entry (line 19): no **Reading:** line: the drafter reads what it names",
            "FAIL [skeleton] PLAN: line 15: `pub fn get(id) -> Row` gives its parameter `id` no type",
        ])

    def test_skeleton_takes_one_plan(self):
        code, _, err = run_skeleton(SKELETON_TEXT, "other.md")
        self.assertEqual(code, 2)
        self.assertIn("usage", err)

    def test_json_prints_one_object_and_exits_0(self):
        code, out, _ = run_skeleton_json(SKELETON_TEXT)
        self.assertEqual(code, 0)
        self.assertEqual(len(out.splitlines()), 1)
        got = json.loads(out)
        self.assertEqual(got["spec"], "docs/spec.md")
        self.assertEqual(got["stories"][0]["id"], "1")
        self.assertEqual(got["stories"][0]["files"], ["a/store.rs"])
        self.assertEqual(got["stories"][0]["tier"], "deep")

    def test_json_failures_print_the_same_fail_lines_as_plain(self):
        text = SKELETON_TEXT.replace("get(id: u32)", "get(id)").replace("  - **Reading:** spec §1\n", "")
        plain = run_skeleton(text)
        self.assertEqual(plain[0], 1)
        self.assertEqual(run_skeleton_json(text)[:2], plain[:2])

    def test_json_takes_exactly_one_plan(self):
        with tempfile.TemporaryDirectory() as tmp:
            result = subprocess.run([sys.executable, str(SCRIPT), "--skeleton", "--json"], capture_output=True, text=True, env=CLEAN_ENV, cwd=tmp)
        self.assertEqual(result.returncode, 2)
        self.assertIn("usage", result.stderr)
        code, _, err = run_skeleton(SKELETON_TEXT, "other.md", before=("--json",))
        self.assertEqual(code, 2)
        self.assertIn("usage", err)


def lint_plan(story_body: str, tracked: dict[str, str] | None = None, form: str | None = None,
              risk: str | None = None) -> list[str]:
    """The lint warnings of a one-story plan that otherwise passes, in a repo holding `tracked`, its Form line `form`
    and, when `risk` is given, its drafter's risk file in the plan's drafts directory."""
    with tempfile.TemporaryDirectory() as tmp:
        if risk is not None:
            Path(tmp, ".flow", "drafts", "plan", "risk").mkdir(parents=True)
            Path(tmp, ".flow", "drafts", "plan", "risk", "S1.md").write_text(risk)
        subprocess.run(["git", "-C", tmp, "init", "-q"], check=True, capture_output=True, env=CLEAN_ENV)
        Path(tmp, "docs").mkdir()
        Path(tmp, "docs", "spec.md").write_text("# Spec\n")
        for name, body in (tracked or {}).items():
            Path(tmp, name).parent.mkdir(parents=True, exist_ok=True)
            Path(tmp, name).write_text(body, encoding="utf-8", errors="surrogateescape")
        subprocess.run(["git", "-C", tmp, "add", "-A"], check=True, capture_output=True, env=CLEAN_ENV)
        text = textwrap.dedent(
            """\
            # Plan

            **Spec:** `docs/spec.md`

            ## Story 1: One

            - **Developer:** intermediate-dev
            - **Files:** `a/lib.rs`
            - **Interfaces:** none
            - **Verify:** `cargo test`

            ### Task 1.1: The work

            """
        ) + textwrap.dedent(story_body)
        if form is not None:
            text = text.replace("- **Verify:** `cargo test`\n", f"- **Verify:** `cargo test`\n- **Form:** {form}\n")
        plan = Path(tmp, "plan.md")
        plan.write_text(text)
        stories, problems, _ = check_plan.check(text, plan, ())
        assert problems == [], problems
        return check_plan.lint_warnings(stories, plan)


class FailsWithoutLintTest(unittest.TestCase):
    TEST = """\
        ```rust
        #[test]
        fn a_refused_mint_keeps_the_token() {}
        ```

        """

    def test_a_test_the_story_writes_passes(self):
        self.assertEqual(lint_plan(self.TEST + "Fails without: `a_refused_mint_keeps_the_token`: the early return.\n"), [])

    def test_a_test_no_code_holds_fails(self):
        problems = lint_plan(self.TEST + "Fails without: `a_refused_mint_keeps_the_tokens`: the early return.\n")
        self.assertEqual(len(problems), 1)
        self.assertIn("a_refused_mint_keeps_the_tokens", problems[0])

    def test_each_of_several_names_is_judged(self):
        problems = lint_plan(self.TEST + "Fails without: `a_refused_mint_keeps_the_token` and `gone_test`: the guard.\n")
        self.assertEqual(len(problems), 1)
        self.assertIn("gone_test", problems[0])
        self.assertNotIn("a_refused_mint_keeps_the_token,", problems[0])

    def test_a_bare_identifier_is_judged(self):
        self.assertEqual(len(lint_plan(self.TEST + "Fails without: renamed_test: the guard.\n")), 1)
        self.assertEqual(lint_plan(self.TEST + "Fails without: a_refused_mint_keeps_the_token: the guard.\n"), [])

    def test_an_existing_test_in_the_tree_passes(self):
        tracked = {"a/tests/old.rs": "#[test]\nfn the_old_guard_still_holds() {}\n"}
        self.assertEqual(lint_plan(self.TEST + "Fails without: `the_old_guard_still_holds`: the guard.\n", tracked), [])

    def test_a_name_written_as_prose_passes(self):
        # A TS test's title, or a description such as "the sweep", can't be told from prose: it isn't judged.
        self.assertEqual(lint_plan(self.TEST + "Fails without: opens the drawer on F1: the help wiring.\n"), [])

    def test_a_ts_title_with_spaces_held_by_the_code_passes(self):
        body = "```ts\nit('opens the drawer: from F1', () => {});\n```\n\nFails without: opens the drawer: from F1: the wiring.\n"
        self.assertEqual(lint_plan(body), [])

    def test_a_line_whose_names_follow_passes(self):
        self.assertEqual(lint_plan(self.TEST + "Fails without:\n\n- `a_refused_mint_keeps_the_token`: the return.\n"), [])

    def test_a_line_inside_a_fence_is_code_not_a_claim(self):
        self.assertEqual(lint_plan("```text\nFails without: `nowhere_test`: x\n```\n"), [])

    BRIEF = """\
        **Tests:**

        - `a_refused_mint_keeps_the_token`: a refused mint leaves the token unspent.
          Fails without: `a_refused_mint_keeps_the_token`: the early return.
        """

    def test_a_brief_storys_tests_list_holds_its_fails_without_names(self):
        self.assertEqual(lint_plan(self.BRIEF, form="brief"), [])

    def test_a_full_storys_prose_does_not_hold_a_fails_without_name(self):
        problems = lint_plan(self.BRIEF)
        self.assertEqual(len(problems), 1)
        self.assertIn("a_refused_mint_keeps_the_token", problems[0])

    SKETCH = """\
        **Sketch:**

        1. Save the old setting, then write the new one.

        **Invariants:** the old setting is back on disk when the write fails.

        **Failure paths:** a failed write restores the old setting and returns the error.
        """

    def test_a_risky_brief_task_without_a_sketch_warns_on_its_heading(self):
        problems = lint_plan("Behaviour.\n", form="brief", risk="- Task 1.1: writes the setting\n")
        self.assertEqual(
            problems,
            ["Story 1: line 13: Task 1.1 is on its drafter's risk list and has no **Sketch:**: "
             "give it a Sketch with its Invariants and Failure paths"],
        )

    def test_a_risky_brief_task_whose_sketch_lacks_failure_paths_warns(self):
        body = self.SKETCH.replace("**Failure paths:**", "Failure paths:")
        problems = lint_plan(body, form="brief", risk="- Task 1.1: writes the setting\n")
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("has no **Failure paths:**", problems[0])

    def test_a_sketched_brief_task_or_one_the_reason_names_draws_no_warning(self):
        self.assertEqual(lint_plan(self.SKETCH, form="brief", risk="- Task 1.1: writes the setting\n"), [])
        self.assertEqual(lint_plan("Behaviour.\n", form="brief (Task 1.1 only reads the setting)",
                                   risk="- Task 1.1: reads the setting\n"), [])
        self.assertEqual(lint_plan("Behaviour.\n", form="brief", risk="none\n"), [])
        self.assertEqual(lint_plan("Behaviour.\n", form="brief"), [], "no drafts, no risk list")
        self.assertEqual(lint_plan("Behaviour.\n", risk="- Task 1.1: writes the setting\n"), [], "full is not judged")

    def test_a_brief_storys_fails_without_line_alone_does_not_hold_its_name(self):
        problems = lint_plan("Fails without: `a_refused_mint_keeps_the_token`: the early return.\n", form="brief")
        self.assertEqual(len(problems), 1)
        self.assertIn("a_refused_mint_keeps_the_token", problems[0])


class PrivateLinkLintTest(unittest.TestCase):
    def test_a_pub_items_link_to_a_private_item_fails(self):
        body = """\
            ```rust
            fn columns_named(id: u32) -> u32 { id }

            /// As [`columns_named`].
            pub fn columns(id: u32) -> u32 { columns_named(id) }
            ```
            """
        problems = lint_plan(body)
        self.assertEqual(len(problems), 1)
        self.assertIn("`pub` columns link to `columns_named`", problems[0])

    def test_an_attribute_between_the_docs_and_the_item_still_counts(self):
        body = """\
            ```rust
            const CAP: usize = 8;

            /// Cut to [CAP].
            #[must_use]
            pub fn cut() -> usize { CAP }
            ```
            """
        self.assertEqual(len(lint_plan(body)), 1)

    def test_a_link_to_a_pub_item_passes(self):
        body = """\
            ```rust
            pub fn columns_named(id: u32) -> u32 { id }

            /// As [`columns_named`].
            pub fn columns(id: u32) -> u32 { columns_named(id) }
            ```
            """
        self.assertEqual(lint_plan(body), [])

    def test_a_private_items_docs_may_link_to_private_items(self):
        body = """\
            ```rust
            fn helper() {}

            /// Calls [`helper`].
            fn caller() { helper() }

            /// Calls [`helper`] too.
            pub(crate) fn crate_caller() { helper() }
            ```
            """
        self.assertEqual(lint_plan(body), [])

    def test_qualified_links_and_methods_are_not_judged(self):
        # A trait impl's methods carry no `pub`, and a path names an item the lint can't resolve.
        body = """\
            ```rust
            impl Default for Page {
                fn default() -> Self { Page }
            }

            /// [`Page::default`] builds one; see also [default].
            pub fn page() -> Page { Page::default() }
            ```
            """
        self.assertEqual(lint_plan(body), [])

    def test_a_pub_item_of_that_name_in_the_tree_passes(self):
        tracked = {"b/src/lib.rs": "pub async fn export() {}\n"}
        body = """\
            ```rust
            pub(super) async fn export() {}

            /// Like [`export`].
            pub async fn export_to_scratch() {}
            ```
            """
        self.assertEqual(lint_plan(body, tracked), [])
        self.assertEqual(len(lint_plan(body)), 1)

    def test_a_tree_that_isnt_utf8_is_read(self):
        # Under LC_ALL=C git matches bytes, so the one after the name is printed with it.
        tracked = {"b/src/lib.rs": "pub fn helper\udce9() {}\n"}
        body = """\
            ```rust
            fn helper() {}

            /// Calls [`helper`].
            pub fn caller() { helper() }
            ```
            """
        with mock.patch.dict(os.environ, {"LC_ALL": "C"}):
            self.assertEqual(lint_plan(body, tracked), [])

    def test_a_blank_line_ends_the_docs(self):
        body = """\
            ```rust
            fn helper() {}

            /// Uses [`helper`].

            pub fn unrelated() {}
            ```
            """
        self.assertEqual(lint_plan(body), [])


class LintCliTest(unittest.TestCase):
    PLAN = GOOD.replace("### Task 1.1: Write the store\n", "### Task 1.1: Write the store\n\nFails without: `gone_test`: the store.\n")

    def test_a_lint_is_a_warning_and_the_plan_still_passes(self):
        code, out = run(self.PLAN)
        self.assertEqual(code, 0, out)
        self.assertIn("WARN [lint] ", out)
        self.assertIn("names gone_test", out)

    def test_json_prints_no_warning(self):
        code, out = run(self.PLAN, as_json=True)
        self.assertEqual(code, 0, out)
        json.loads(out)

    def test_a_failing_plan_prints_its_warnings_after_its_fails(self):
        code, out = run(self.PLAN.replace("- **Verify:** `cargo nextest run -p a store`\n", ""))
        self.assertEqual(code, 1)
        lines = out.splitlines()
        self.assertTrue(lines[0].startswith("FAIL [plan] "), out)
        self.assertTrue(lines[-1].startswith("WARN [lint] "), out)


def formed(*stories, review=None):
    """A plan of (id, Review value or None, Form value or None, [code of each task]) stories."""
    lines = ["# Formed plan", "", "**Spec:** `docs/spec.md`", ""]
    if review is not None:
        lines += [f"**Plan review:** {review}", ""]
    for sid, tier, form, tasks in stories:
        lines += [
            f"## Story {sid}: Title {sid}",
            "",
            "- **Developer:** junior-dev",
            f"- **Files:** `f{sid}.py`",
            "- **Interfaces:** none",
            f"- **Verify:** `python3 -m unittest -q f{sid}_test.py`",
        ]
        if tier is not None:
            lines.append(f"- **Review:** {tier}")
        if form is not None:
            lines.append(f"- **Form:** {form}")
        for k, code in enumerate(tasks, 1):
            lines += ["", f"### Task {sid}.{k}: Task", "", FENCE + "rust", *code.split("\n"), FENCE, ""]
    return "\n".join(lines)


def parsed(text):
    stories, _problems, _spec = check_plan.parse(text)
    return {story.sid: story for story in stories}


class FormTest(unittest.TestCase):
    def test_a_story_without_a_form_line_is_full(self):
        story = parsed(formed(("1", None, None, ["x"])))["1"]
        self.assertEqual((story.form, story.form_reason), ("full", ""))

    def test_a_form_line_gives_the_form_and_its_reason(self):
        stories = parsed(formed(("1", None, "mechanical (moves the limits)", ["x"]), ("2", None, "brief", ["x"])))
        self.assertEqual((stories["1"].form, stories["1"].form_reason), ("mechanical", "moves the limits"))
        self.assertEqual((stories["2"].form, stories["2"].form_reason), ("brief", ""))

    def test_a_bad_form_value_fails(self):
        text = formed(("1", None, "partial", ["x"]))
        code, out = run(text)
        self.assertEqual(code, 1, out)
        self.assertIn(
            f"Story 1 (line {line_of(text, '## Story 1: Title 1')}): **Form:** must be full, mechanical or brief, "
            "optionally with a reason in parentheses",
            out,
        )

    def test_json_gives_each_storys_form(self):
        code, out = run(formed(("1", None, None, ["x"]), ("2", None, "mechanical", ["x"]), ("3", "light", "brief (a flag)", ["x"])), as_json=True)
        self.assertEqual(code, 0, out)
        self.assertEqual([s["form"] for s in json.loads(out)["stories"]], ["full", "mechanical", "brief"])

    def test_an_old_line_listing_a_mechanical_story_under_deep_passes(self):
        # Until 2026-11-20 the check failed a mechanical story the line listed under deep:.
        code, out = run(formed(("1", None, None, ["x"]), ("2", None, "mechanical", ["x"]), review="deep: 1, 2"))
        self.assertEqual(code, 0, out)
        self.assertIn("the **Plan review:** line (from a plan drafted before 2026-11-20) is ignored", out)
        self.assertRegex(out, r"(?m)^  Story 2\s+.*deep   form: mechanical$")

    def test_the_output_names_a_form_other_than_full(self):
        code, out = run(formed(("1", None, None, ["x"]), ("2", None, "brief", ["x"])))
        self.assertEqual(code, 0, out)
        self.assertRegex(out, r"(?m)^  Story 2\s+.*deep   form: brief$")
        self.assertNotRegex(out, r"Story 1\s+.*form:")

    def test_a_mechanical_story_holding_a_marker_fails_unless_its_reason_names_it(self):
        text = formed(("1", None, "mechanical", ["let owner = user_id;"]))
        code, out = run(text)
        self.assertEqual(code, 1, out)
        self.assertIn(
            f"Story 1 (line {line_of(text, '## Story 1: Title 1')}): mechanical, but its code has user_id "
            f"(line {line_of(text, 'let owner = user_id;')}): make it full, or name the marker in the Form line's reason",
            out,
        )
        code, out = run(formed(("1", None, "mechanical (user_id only moves)", ["let owner = user_id;"])))
        self.assertEqual(code, 0, out)
        code, out = run(formed(("1", None, None, ["let owner = user_id;"])))
        self.assertEqual(code, 0, out)


class MechanicalCapTest(unittest.TestCase):
    def estimates(self, text):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        path = Path(tmp.name, "estimates.toml")
        if text is not None:
            path.write_text(text)
        return path

    def test_the_shipped_cap_is_read(self):
        self.assertEqual(check_plan.mechanical_cap(check_plan.ESTIMATES), 40)

    def test_a_mechanical_task_over_the_cap_warns_and_one_at_it_does_not(self):
        cap = self.estimates("[mechanical]\ncode_cap = 3\n")
        stories = list(parsed(formed(("1", None, "mechanical", ["a\nb\nc\nd", "a\nb\nc"]))).values())
        self.assertEqual(
            check_plan.cap_warnings(stories, cap),
            ["Story 1: Task 1.1 has 4 fenced lines, over the mechanical cap of 3: "
             "a mechanical story lists what it moves rather than copying it"],
        )

    def test_the_cap_applies_only_to_mechanical_stories(self):
        cap = self.estimates("[mechanical]\ncode_cap = 3\n")
        stories = list(parsed(formed(("1", None, None, ["a\nb\nc\nd"]), ("2", None, "brief", ["a\nb\nc\nd"]))).values())
        self.assertEqual(check_plan.cap_warnings(stories, cap), [])

    def test_an_unreadable_estimates_file_warns(self):
        mechanical = list(parsed(formed(("1", None, "mechanical", ["a"]))).values())
        for text in (None, "[mechanical\n", "[mechanical]\ncode_cap = \"forty\"\n"):
            path = self.estimates(text)
            warnings = check_plan.cap_warnings(mechanical, path)
            self.assertEqual(len(warnings), 1, (text, warnings))
            self.assertIn(f"{path}", warnings[0])
            self.assertIn("the mechanical cap is unchecked", warnings[0])
        full = list(parsed(formed(("1", None, None, ["a"]))).values())
        self.assertEqual(check_plan.cap_warnings(full, self.estimates(None)), [], "no mechanical story, no read")

    def test_the_lint_runs_with_the_others(self):
        code, out = run(formed(("1", None, "mechanical", ["\n".join(f"line {n}" for n in range(41))])))
        self.assertEqual(code, 0, out)
        self.assertIn("WARN [lint] ", out)
        self.assertIn("Task 1.1 has 41 fenced lines, over the mechanical cap of 40", out)


def brief_plan(sid, *tasks):
    """A plan of one brief story whose tasks hold these prose lines, a fence where a line is FENCE."""
    lines = [
        "# Brief plan", "", "**Spec:** `docs/spec.md`", "",
        f"## Story {sid}: Title {sid}", "",
        "- **Developer:** intermediate-dev",
        f"- **Files:** `f{sid}.py`",
        "- **Interfaces:** none",
        f"- **Verify:** `python3 -m unittest -q f{sid}_test.py`",
        "- **Form:** brief",
    ]
    for k, body in enumerate(tasks, 1):
        lines += ["", f"### Task {sid}.{k}: Task", "", *body]
    return "\n".join(lines)


class BriefCapTest(unittest.TestCase):
    def estimates(self, text):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        path = Path(tmp.name, "estimates.toml")
        if text is not None:
            path.write_text(text)
        return path

    def test_the_shipped_cap_is_read(self):
        self.assertEqual(check_plan.brief_cap(check_plan.ESTIMATES), 250)

    def test_a_brief_story_with_a_fenced_block_warns(self):
        cap = self.estimates("[brief]\nline_cap = 250\n")
        text = brief_plan("1", ["The store keeps the row.", FENCE + "rust", "fn f() {}", FENCE])
        stories = list(parsed(text).values())
        self.assertEqual(
            check_plan.brief_warnings(stories, cap),
            [f"Story 1: line {line_of(text, FENCE + 'rust')}: a brief story holds no fenced code: "
             "give the behaviour and name the tests"],
        )

    def test_a_brief_story_over_the_line_cap_warns_and_one_at_it_does_not(self):
        text = brief_plan("1", ["prose"] * 5)
        story = parsed(text)["1"]
        size = story.end - story.line + 1
        self.assertEqual(check_plan.brief_warnings([story], self.estimates(f"[brief]\nline_cap = {size}\n")), [])
        self.assertEqual(
            check_plan.brief_warnings([story], self.estimates(f"[brief]\nline_cap = {size - 1}\n")),
            [f"Story 1 has {size} lines, over the brief cap of {size - 1}: "
             "a brief story gives behaviour, contract names and tests, not code or doc text"],
        )

    def test_a_full_storys_fences_draw_no_brief_warning(self):
        stories = list(parsed(formed(("1", None, None, ["a\nb"]), ("2", None, "mechanical", ["a"]))).values())
        self.assertEqual(check_plan.brief_warnings(stories, self.estimates("[brief]\nline_cap = 1\n")), [])

    def test_an_unreadable_brief_cap_warns(self):
        brief = list(parsed(brief_plan("1", ["prose"])).values())
        for text in (None, "[brief\n", "[brief]\nline_cap = \"many\"\n", "[brief]\ndraft = 0.25\n"):
            path = self.estimates(text)
            warnings = check_plan.brief_warnings(brief, path)
            self.assertEqual(len(warnings), 1, (text, warnings))
            self.assertIn(f"{path}", warnings[0])
            self.assertIn("the brief cap is unchecked", warnings[0])
        full = list(parsed(formed(("1", None, None, ["a"]))).values())
        self.assertEqual(check_plan.brief_warnings(full, self.estimates(None)), [], "no brief story, no read")

    def test_the_lint_runs_with_the_others(self):
        code, out = run(brief_plan("1", ["prose", FENCE + "rust", "fn f() {}", FENCE]))
        self.assertEqual(code, 0, out)
        self.assertIn("WARN [lint] ", out)
        self.assertIn("a brief story holds no fenced code", out)


class BudgetLineTest(unittest.TestCase):
    def test_budget_line_reads_the_figures(self):
        head = "# Plan\n\n**Spec:** `docs/spec.md`\n**Budget:** draft $1,240; run $95.50 (estimate 2026-11-16)\n\n"
        self.assertEqual(check_plan.budget_line(head + "## Story 1: A\n"), (1240.0, 95.5, "2026-11-16"))
        self.assertIsNone(check_plan.budget_line("# Plan\n\n## Story 1: A\n\n**Budget:** draft $1; run $2 (estimate 2026-11-16)\n"),
                          "a line below the first story is no budget")
        self.assertIsNone(check_plan.budget_line("# Plan\n\n**Budget:** $200\n"))
