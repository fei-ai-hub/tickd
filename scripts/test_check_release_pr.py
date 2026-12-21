import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_release_pr


REPO = "fei-ai-hub/tickd"


def release_pr_event(**overrides):
    event = {
        "repository": {"full_name": REPO},
        "pull_request": {
            "number": 42,
            "title": "chore(release): v0.10.0",
            "merged": False,
            "merge_commit_sha": None,
            "labels": [{"name": "release"}],
            "head": {
                "ref": "release/v0.10.0",
                "repo": {"full_name": REPO},
            },
            "base": {
                "ref": "main",
                "repo": {"full_name": REPO},
            },
        },
    }
    for path, value in overrides.items():
        current = event
        parts = path.split("__")
        for part in parts[:-1]:
            current = current.setdefault(part, {})
        current[parts[-1]] = value
    return event


def api_release_pr(**overrides):
    pr = json.loads(json.dumps(release_pr_event()["pull_request"]))
    pr["merged"] = None
    pr["merged_at"] = "2026-12-21T11:12:16Z"
    for path, value in overrides.items():
        current = pr
        parts = path.split("__")
        for part in parts[:-1]:
            current = current.setdefault(part, {})
        current[parts[-1]] = value
    return pr


class CheckReleasePrTest(unittest.TestCase):
    def test_open_release_pr_passes(self):
        version, merge_sha = check_release_pr.validate_release_pr(release_pr_event())
        self.assertEqual(version, "v0.10.0")
        self.assertIsNone(merge_sha)

    def test_merged_release_pr_requires_merged_true(self):
        with self.assertRaisesRegex(ValueError, "not merged"):
            check_release_pr.validate_release_pr(
                release_pr_event(), require_merged=True
            )

    def test_merged_release_pr_returns_version_when_merge_field_present(self):
        sha = "a" * 40
        version, merge_sha = check_release_pr.validate_release_pr(
            release_pr_event(pull_request__merged=True, pull_request__merge_commit_sha=sha),
            require_merged=True,
        )
        self.assertEqual(version, "v0.10.0")
        self.assertEqual(merge_sha, sha)

    def test_merged_release_pr_allows_missing_legacy_merge_sha(self):
        version, merge_sha = check_release_pr.validate_release_pr(
            release_pr_event(pull_request__merged=True),
            require_merged=True,
        )
        self.assertEqual(version, "v0.10.0")
        self.assertIsNone(merge_sha)

    def test_requires_release_label(self):
        with self.assertRaisesRegex(ValueError, "release label"):
            check_release_pr.validate_release_pr(
                release_pr_event(pull_request__labels=[{"name": "documentation"}])
            )

    def test_requires_release_branch(self):
        with self.assertRaisesRegex(ValueError, "release/vX.Y.Z"):
            check_release_pr.validate_release_pr(
                release_pr_event(
                    pull_request__head__ref="feature/v0.10.0",
                    pull_request__title="chore(release): v0.10.0",
                )
            )

    def test_rejects_prerelease_and_short_versions(self):
        for branch in ("release/v0.10.0-rc.1", "release/v0.10"):
            with self.subTest(branch=branch):
                with self.assertRaisesRegex(ValueError, "release/vX.Y.Z"):
                    check_release_pr.validate_release_pr(
                        release_pr_event(
                            pull_request__head__ref=branch,
                            pull_request__title="chore(release): v0.10.0-rc.1",
                        )
                    )

    def test_requires_matching_release_title(self):
        with self.assertRaisesRegex(ValueError, "title"):
            check_release_pr.validate_release_pr(
                release_pr_event(pull_request__title="Release v0.10.0")
            )

    def test_requires_main_base_and_same_repository(self):
        cases = [
            ("base branch", {"pull_request__base__ref": "develop"}),
            ("base repository", {"pull_request__base__repo__full_name": "other/tickd"}),
            ("head repository", {"pull_request__head__repo__full_name": "fork/tickd"}),
            ("head repository", {"pull_request__head__repo": None}),
        ]
        for expected, overrides in cases:
            with self.subTest(overrides=overrides):
                with self.assertRaisesRegex(ValueError, expected):
                    check_release_pr.validate_release_pr(release_pr_event(**overrides))

    def test_branch_and_title_versions_must_match(self):
        with self.assertRaisesRegex(ValueError, "title"):
            check_release_pr.validate_release_pr(
                release_pr_event(
                    pull_request__head__ref="release/v0.10.0",
                    pull_request__title="chore(release): v0.11.0",
                )
            )

    def test_rejects_merged_event_without_require_merged(self):
        with self.assertRaisesRegex(ValueError, "before the PR is merged"):
            check_release_pr.validate_release_pr(
                release_pr_event(pull_request__merged=True)
            )

    def test_rejects_non_string_or_malformed_merge_sha(self):
        for value in (123, "", "abc123", "A" * 40, ["a" * 40]):
            with self.subTest(value=value):
                with self.assertRaisesRegex(ValueError, "merge_commit_sha"):
                    check_release_pr.validate_release_pr(
                        release_pr_event(pull_request__merge_commit_sha=value)
                    )

    def test_commit_pulls_resolves_single_merged_pr(self):
        event = check_release_pr.event_from_commit_pulls(
            REPO, [api_release_pr()], base_branch="main"
        )
        version, _ = check_release_pr.validate_release_pr(event, require_merged=True)
        self.assertEqual(version, "v0.10.0")

    def test_commit_pulls_rejects_unmerged_or_ambiguous_candidates(self):
        cases = [
            ("empty", []),
            ("unmerged", [api_release_pr(merged_at=None)]),
            ("wrong base", [api_release_pr(base__repo__full_name="other/tickd")]),
            ("wrong head", [api_release_pr(head__repo__full_name="fork/tickd")]),
            ("ambiguous", [api_release_pr(), api_release_pr(number=43)]),
        ]
        for name, pulls in cases:
            with self.subTest(name=name):
                with self.assertRaisesRegex(ValueError, "exactly one merged pull request"):
                    check_release_pr.event_from_commit_pulls(REPO, pulls)

    def test_cli_commit_pulls_mode(self):
        script = Path(__file__).with_name("check_release_pr.py")
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            pulls_path = tmp_path / "pulls.json"
            version_path = tmp_path / "version.txt"
            pulls_path.write_text(json.dumps([api_release_pr()]), encoding="utf-8")
            passed = subprocess.run(
                [
                    sys.executable,
                    str(script),
                    "--commit-pulls",
                    str(pulls_path),
                    "--repository",
                    REPO,
                    "--require-merged",
                    "--output-version",
                    str(version_path),
                ],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(passed.returncode, 0, passed.stderr)
            self.assertEqual(version_path.read_text(encoding="utf-8"), "v0.10.0\n")

    def test_rejects_malformed_labels_or_pr(self):
        for event in (
            {},
            release_pr_event(pull_request__labels=["release"]),
            release_pr_event(pull_request__labels=[]),
            release_pr_event(pull_request=None),
        ):
            with self.subTest(event=event):
                with self.assertRaises(ValueError):
                    check_release_pr.validate_release_pr(event)

    def test_cli_writes_version_and_reports_errors(self):
        script = Path(__file__).with_name("check_release_pr.py")
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            event_path = tmp_path / "event.json"
            version_path = tmp_path / "version.txt"
            event_path.write_text(json.dumps(release_pr_event()), encoding="utf-8")
            passed = subprocess.run(
                [
                    sys.executable,
                    str(script),
                    "--event",
                    str(event_path),
                    "--output-version",
                    str(version_path),
                ],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(passed.returncode, 0, passed.stderr)
            self.assertEqual(version_path.read_text(encoding="utf-8"), "v0.10.0\n")
            self.assertIn("v0.10.0", passed.stdout)

            event_path.write_text(
                json.dumps(release_pr_event(pull_request__labels=[])), encoding="utf-8"
            )
            failed = subprocess.run(
                [sys.executable, str(script), "--event", str(event_path)],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(failed.returncode, 1)
            self.assertIn("release label", failed.stderr)


if __name__ == "__main__":
    unittest.main()
