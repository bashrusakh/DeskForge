"""Synthetic checks for organization visual base SHA resolution and metadata."""
import importlib.util
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from admin_ui_visual_base import (
    UNKNOWN_SHA,
    base_report_metadata,
    base_sha_from_dist,
    resolve_base_sha,
)

TESTS = Path(__file__).resolve().parent
ROOT = TESTS.parent
LEGACY_BASE_SHA = "5360b95562c4edc4d3a1c4bd73e1e019305ed575"


def git(repo, *args):
    env = dict(os.environ, GIT_AUTHOR_NAME="DeskForge Test",
               GIT_AUTHOR_EMAIL="deskforge-test@example.invalid",
               GIT_COMMITTER_NAME="DeskForge Test",
               GIT_COMMITTER_EMAIL="deskforge-test@example.invalid",
               GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    return subprocess.run(["git", "-C", str(repo), *args], check=True,
                          capture_output=True, text=True, env=env).stdout.strip()


def init_repo(path):
    path.mkdir(parents=True)
    git(path, "init", "-q")
    git(path, "commit", "--allow-empty", "-q", "-m", "init")
    return git(path, "rev-parse", "HEAD")


def make_dist(base):
    dist = base / "admin-ui" / "dist"
    dist.mkdir(parents=True, exist_ok=True)
    (dist / "index.html").write_text("<!doctype html>", encoding="utf-8")
    return dist


class BaseShaResolutionTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="deskforge-visual-base-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def test_outside_worktree_without_override_is_unknown(self):
        dist = make_dist(self.root / "bundle")
        self.assertIsNone(base_sha_from_dist(str(dist)))
        self.assertEqual(resolve_base_sha(str(dist)), UNKNOWN_SHA)
        self.assertEqual(resolve_base_sha(str(dist), ""), UNKNOWN_SHA)
        self.assertEqual(resolve_base_sha(str(dist), "  \n"), UNKNOWN_SHA)

    def test_outside_worktree_uses_explicit_override(self):
        dist = make_dist(self.root / "bundle")
        self.assertEqual(resolve_base_sha(str(dist), "abc123"), "abc123")
        self.assertEqual(resolve_base_sha(str(dist), "  abc123\n"), "abc123")

    def test_temp_git_repo_reports_head(self):
        repo = self.root / "repo"
        head = init_repo(repo)
        dist = make_dist(repo)
        self.assertEqual(resolve_base_sha(str(dist)), head)

    def test_override_takes_precedence_over_git_worktree(self):
        repo = self.root / "repo"
        init_repo(repo)
        dist = make_dist(repo)
        self.assertEqual(resolve_base_sha(str(dist), "abc123"), "abc123")

    def test_linked_worktree_reports_worktree_head(self):
        repo = self.root / "repo"
        repo.mkdir()
        git(repo, "init", "-q")
        git(repo, "commit", "--allow-empty", "-q", "-m", "base")
        base_sha = git(repo, "rev-parse", "HEAD")
        git(repo, "commit", "--allow-empty", "-q", "-m", "head")
        head_sha = git(repo, "rev-parse", "HEAD")
        self.assertNotEqual(base_sha, head_sha)
        worktree = self.root / "base-worktree"
        git(repo, "worktree", "add", "-q", "--detach", str(worktree), base_sha)
        self.assertTrue((worktree / ".git").is_file())
        dist = make_dist(worktree)
        self.assertEqual(resolve_base_sha(str(dist)), base_sha)


class BaseReportMetadataTest(unittest.TestCase):
    def test_unknown_sha_is_reported_without_legacy_hash(self):
        metadata = base_report_metadata(UNKNOWN_SHA, "/bundle/admin-ui/dist", False)
        self.assertEqual(metadata["base"]["sha"], UNKNOWN_SHA)
        self.assertEqual(metadata["base"]["dist"], "/bundle/admin-ui/dist")
        self.assertFalse(metadata["base"]["has_organizations_menu"])
        self.assertIn("PR base bundle unknown (pre-stage-6", metadata["base"]["bundle"])
        diffs = {item["id"]: item["description"]
                 for item in metadata["intentional_differences"]}
        self.assertIn("(unknown)", diffs["organizations-menu-section-flag-on"])
        self.assertIn("(unknown)", diffs["stage6-feature-surfaces-head-only"])
        self.assertIn("Base bundle unknown predates", metadata["base_limitation"])
        serialized = json.dumps(metadata)
        self.assertNotIn(LEGACY_BASE_SHA, serialized)
        self.assertNotIn("5360b955", serialized)

    def test_explicit_sha_appears_in_base_and_summary_text(self):
        sha = "0f1e2d3c4b5a69788796a5b4c3d2e1f001234567"
        metadata = base_report_metadata(sha, "/bundle/admin-ui/dist", True)
        self.assertEqual(metadata["base"]["sha"], sha)
        self.assertTrue(metadata["base"]["has_organizations_menu"])
        self.assertIn(f"PR base bundle {sha} (includes", metadata["base"]["bundle"])
        diffs = {item["id"]: item["description"]
                 for item in metadata["intentional_differences"]}
        self.assertNotIn("organizations-menu-section-flag-on", diffs)
        self.assertIn(f"The base bundle ({sha}) already includes",
                      diffs["stage6-feature-surfaces-head-only"])
        self.assertIn(f"Base bundle {sha} already includes",
                      metadata["base_limitation"])
        self.assertIn("identical menu routes", metadata["flagon_shell_invariant"])

    def test_pre_stage6_classification_is_unchanged(self):
        metadata = base_report_metadata("abc123", "/bundle/admin-ui/dist", False)
        diffs = {item["id"]: item["description"]
                 for item in metadata["intentional_differences"]}
        self.assertIn("no Organizations management UI", metadata["base"]["bundle"])
        self.assertIn("The base bundle (abc123) has the organization portal section only",
                      diffs["organizations-menu-section-flag-on"])
        self.assertIn("The base bundle (abc123) predates stage-6 surfaces",
                      diffs["stage6-feature-surfaces-head-only"])
        self.assertIn("flag-on head adds only the Organizations menu route",
                      metadata["flagon_shell_invariant"])
        self.assertEqual(metadata["base_limitation"],
                         "Base bundle abc123 predates the Organizations management UI: base/head "
                         "comparisons cover shared flag-off global consumers, flag-on global admin "
                         "shell/sidebar, admin MyInfo/MFA warning and login page; stage-6 feature "
                         "surfaces are head-only.")

    def test_missing_base_dist_reports_not_captured(self):
        sha = resolve_base_sha(None)
        metadata = base_report_metadata(sha, None, None)
        self.assertEqual(metadata["base"]["sha"], UNKNOWN_SHA)
        self.assertIsNone(metadata["base"]["dist"])
        self.assertIsNone(metadata["base"]["has_organizations_menu"])
        self.assertEqual(
            metadata["base"]["bundle"],
            "not captured (DESKFORGE_VISUAL_BASE_DIST is not set; no base/head comparison)")
        diffs = [item["id"] for item in metadata["intentional_differences"]]
        self.assertEqual(diffs,
                         ["stage6-feature-surfaces-head-only", "flag-off-shared-unchanged"])
        self.assertIn("No base bundle was compared", metadata["base_limitation"])
        self.assertIn("base/head shell comparison not run",
                      metadata["flagon_shell_invariant"])


@unittest.skipUnless(importlib.util.find_spec("playwright"),
                     "Playwright is required to import the organization visual script")
class VisualScriptIntegrationTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="deskforge-visual-script-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def run_script(self, dist_path, override=None):
        env = dict(os.environ)
        env.pop("DESKFORGE_VISUAL_BASE_DIST", None)
        env.pop("DESKFORGE_VISUAL_BASE_SHA", None)
        env["DESKFORGE_TEST_URL"] = "http://127.0.0.1:9"
        if dist_path is not None:
            env["DESKFORGE_VISUAL_BASE_DIST"] = str(dist_path)
        if override is not None:
            env["DESKFORGE_VISUAL_BASE_SHA"] = override
        env["PYTHONPATH"] = os.pathsep.join(
            item for item in [str(TESTS), env.get("PYTHONPATH")] if item)
        script = (
            "import json, admin_ui_org_visual as m\n"
            "print(json.dumps({"
            "'sha': m.BASE_SHA, 'dist': m.BASE_DIST, "
            "'metadata': m.base_report_metadata(m.BASE_SHA, m.BASE_DIST, False)}))\n"
        )
        result = subprocess.run([sys.executable, "-c", script], cwd=ROOT, env=env,
                                check=True, capture_output=True, text=True)
        return json.loads(result.stdout)

    def test_outside_git_reports_unknown_or_override(self):
        dist = make_dist(self.root / "bundle")
        unknown = self.run_script(dist)
        self.assertEqual(unknown["sha"], UNKNOWN_SHA)
        self.assertEqual(unknown["metadata"]["base"]["sha"], UNKNOWN_SHA)
        self.assertNotIn(LEGACY_BASE_SHA, json.dumps(unknown["metadata"]))
        override = self.run_script(dist, "cafebabe1234")
        self.assertEqual(override["sha"], "cafebabe1234")
        self.assertEqual(override["metadata"]["base"]["sha"], "cafebabe1234")
        self.assertIn("cafebabe1234", override["metadata"]["base"]["bundle"])

    def test_temp_git_repo_reports_head(self):
        repo = self.root / "repo"
        head = init_repo(repo)
        dist = make_dist(repo)
        result = self.run_script(dist)
        self.assertEqual(result["sha"], head)
        self.assertEqual(result["metadata"]["base"]["sha"], head)

    def test_linked_worktree_reports_base_head(self):
        repo = self.root / "repo"
        repo.mkdir()
        git(repo, "init", "-q")
        git(repo, "commit", "--allow-empty", "-q", "-m", "base")
        base_sha = git(repo, "rev-parse", "HEAD")
        git(repo, "commit", "--allow-empty", "-q", "-m", "head")
        worktree = self.root / "base-worktree"
        git(repo, "worktree", "add", "-q", "--detach", str(worktree), base_sha)
        dist = make_dist(worktree)
        result = self.run_script(dist)
        self.assertEqual(result["sha"], base_sha)
        self.assertEqual(result["metadata"]["base"]["sha"], base_sha)


if __name__ == "__main__":
    unittest.main()
