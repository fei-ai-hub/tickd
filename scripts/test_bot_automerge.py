import copy
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import bot_automerge


REPO = "fei-ai-hub/tickd"
BOT = "fei-ai-hub-review-bot[bot]"
SHA = "a" * 40
MAIN_SHA = "b" * 40


def make_pr(**overrides):
    pr = {
        "number": 42,
        "title": "docs: update guide",
        "draft": False,
        "user": {"login": BOT},
        "labels": [{"name": "automerge"}],
        "base": {
            "ref": "main",
            "repo": {"full_name": REPO},
            "sha": MAIN_SHA,
        },
        "head": {
            "ref": "bot/docs-update",
            "repo": {"full_name": REPO},
            "sha": SHA,
        },
    }
    for key, value in overrides.items():
        if key == "labels":
            pr["labels"] = value
        elif key == "user_login":
            pr["user"]["login"] = value
        elif key == "base_ref":
            pr["base"]["ref"] = value
        elif key == "base_repo":
            pr["base"]["repo"]["full_name"] = value
        elif key == "head_ref":
            pr["head"]["ref"] = value
        elif key == "head_repo":
            pr["head"]["repo"]["full_name"] = value
        else:
            pr[key] = value
    return pr


def make_run(**overrides):
    run = {
        "id": 100,
        "path": ".github/workflows/ci.yml",
        "event": "push",
        "head_sha": MAIN_SHA,
        "head_branch": "main",
        "status": "completed",
        "conclusion": "success",
        "created_at": "2026-12-24T00:00:00Z",
    }
    run.update(overrides)
    return run


def make_jobs(*names, status="completed", conclusion="success"):
    return [
        {"name": name, "status": status, "conclusion": conclusion}
        for name in names
    ]


class StaticPrTest(unittest.TestCase):
    def test_bot_pr_is_eligible(self):
        decision, reason = bot_automerge.evaluate_static_pr(
            make_pr(), BOT, REPO, "main", ["README.md"]
        )
        self.assertEqual(decision, "eligible")
        self.assertEqual(reason, "eligible")

    def test_human_pr_is_ignored(self):
        decision, _ = bot_automerge.evaluate_static_pr(
            make_pr(user_login="wangdali2233"), BOT, REPO, "main", []
        )
        self.assertEqual(decision, "ignore")

    def test_bot_login_check_is_case_insensitive(self):
        decision, _ = bot_automerge.evaluate_static_pr(
            make_pr(user_login=BOT.upper()), BOT, REPO, "main", []
        )
        self.assertEqual(decision, "eligible")

    def test_draft_pr_is_ignored(self):
        decision, _ = bot_automerge.evaluate_static_pr(
            make_pr(draft=True), BOT, REPO, "main", []
        )
        self.assertEqual(decision, "ignore")

    def test_missing_automerge_label_is_eligible(self):
        decision, reason = bot_automerge.evaluate_static_pr(
            make_pr(labels=[]), BOT, REPO, "main", []
        )
        self.assertEqual(decision, "eligible")
        self.assertEqual(reason, "eligible")

    def test_existing_automerge_label_does_not_change_eligibility(self):
        decision, _ = bot_automerge.evaluate_static_pr(
            make_pr(labels=[{"name": "automerge"}]),
            BOT,
            REPO,
            "main",
            [],
        )
        self.assertEqual(decision, "eligible")

    def test_manual_label_is_ignored(self):
        decision, _ = bot_automerge.evaluate_static_pr(
            make_pr(labels=[{"name": "automerge"}, {"name": "needs-human-approval"}]),
            BOT,
            REPO,
            "main",
            [],
        )
        self.assertEqual(decision, "ignore")

    def test_release_pr_is_ignored(self):
        cases = [
            make_pr(labels=[{"name": "automerge"}, {"name": "release"}]),
            make_pr(head_ref="release/v0.12.0"),
            make_pr(title="chore(release): v0.12.0"),
        ]
        for pr in cases:
            with self.subTest(pr=pr):
                decision, reason = bot_automerge.evaluate_static_pr(
                    pr, BOT, REPO, "main", []
                )
                self.assertEqual(decision, "ignore")
                self.assertIn("release", reason)

    def test_wrong_base_or_fork_is_ignored(self):
        cases = [
            make_pr(base_ref="develop"),
            make_pr(base_repo="other/tickd"),
            make_pr(head_repo="fork/tickd"),
            make_pr(head_repo="other/tickd"),
        ]
        for pr in cases:
            with self.subTest(pr=pr):
                decision, _ = bot_automerge.evaluate_static_pr(
                    pr, BOT, REPO, "main", []
                )
                self.assertEqual(decision, "ignore")

    def test_sensitive_paths_require_manual_approval(self):
        for path in (
            ".github/workflows/ci.yml",
            ".github/actions/test/action.yml",
            "scripts/bot_automerge.py",
            "scripts/verify_release_ci.py",
        ):
            with self.subTest(path=path):
                decision, reason = bot_automerge.evaluate_static_pr(
                    make_pr(), BOT, REPO, "main", ["README.md", path]
                )
                self.assertEqual(decision, "manual")
                self.assertIn(path, reason)

    def test_non_sensitive_paths_remain_eligible(self):
        decision, _ = bot_automerge.evaluate_static_pr(
            make_pr(),
            BOT,
            REPO,
            "main",
            ["README.md", "docs/design.md", "web/app.js"],
        )
        self.assertEqual(decision, "eligible")

    def test_sensitive_files_sorted_unique(self):
        result = bot_automerge.sensitive_files(
            ["README.md", "scripts/bot_automerge.py", "scripts/bot_automerge.py"]
        )
        self.assertEqual(result, ["scripts/bot_automerge.py"])


class CiEvaluationTest(unittest.TestCase):
    def test_select_ci_run_filters_and_picks_latest(self):
        older = make_run(id=1, created_at="2026-12-24T00:00:00Z")
        newer = make_run(id=2, created_at="2026-12-24T00:05:00Z")
        wrong_event = make_run(id=3, event="pull_request")
        wrong_path = make_run(id=4, path=".github/workflows/other.yml")
        wrong_branch = make_run(id=5, head_branch="feature")
        wrong_sha = make_run(id=6, head_sha="c" * 40)
        runs = [older, newer, wrong_event, wrong_path, wrong_branch, wrong_sha]
        selected = bot_automerge.select_ci_run(runs, "push", MAIN_SHA, branch="main")
        self.assertEqual(selected["id"], 2)
        self.assertIsNone(bot_automerge.select_ci_run([], "push", MAIN_SHA))

    def test_evaluate_ci_run_success_requires_required_jobs(self):
        run = make_run()
        status, _ = bot_automerge.evaluate_ci_run(
            run, make_jobs("test", "ui-e2e", "lint")
        )
        self.assertEqual(status, "success")
        status, reason = bot_automerge.evaluate_ci_run(run, make_jobs("test"))
        self.assertEqual(status, "failed")
        self.assertIn("ui-e2e", reason)

    def test_evaluate_ci_run_pending_and_failure(self):
        status, _ = bot_automerge.evaluate_ci_run(
            make_run(status="in_progress", conclusion=None), []
        )
        self.assertEqual(status, "pending")
        status, _ = bot_automerge.evaluate_ci_run(
            make_run(conclusion="failure"), make_jobs("test", "ui-e2e")
        )
        self.assertEqual(status, "failed")
        status, _ = bot_automerge.evaluate_ci_run(
            make_run(conclusion="success"),
            make_jobs("test", "ui-e2e", status="in_progress", conclusion=None),
        )
        self.assertEqual(status, "failed")

    def test_evaluate_ci_run_rejects_skipped_job(self):
        status, reason = bot_automerge.evaluate_ci_run(
            make_run(),
            make_jobs("test", "ui-e2e", status="completed", conclusion="skipped"),
        )
        self.assertEqual(status, "failed")
        self.assertIn("test", reason)

    def test_evaluate_main_ci(self):
        status, _ = bot_automerge.evaluate_main_ci(
            MAIN_SHA, make_run(), make_jobs("test", "ui-e2e")
        )
        self.assertEqual(status, "ok")
        status, _ = bot_automerge.evaluate_main_ci(
            MAIN_SHA, make_run(status="queued", conclusion=None), []
        )
        self.assertEqual(status, "pending")
        status, _ = bot_automerge.evaluate_main_ci(MAIN_SHA, None, [])
        self.assertEqual(status, "manual")
        status, _ = bot_automerge.evaluate_main_ci(
            MAIN_SHA, make_run(conclusion="failure"), make_jobs("test", "ui-e2e")
        )
        self.assertEqual(status, "manual")
        status, _ = bot_automerge.evaluate_main_ci(
            MAIN_SHA, make_run(conclusion="success"), make_jobs("test")
        )
        self.assertEqual(status, "manual")

    def test_is_behind(self):
        self.assertTrue(bot_automerge.is_behind({"behind_by": 1}))
        self.assertFalse(bot_automerge.is_behind({"behind_by": 0}))
        self.assertFalse(bot_automerge.is_behind({}))
        self.assertFalse(bot_automerge.is_behind(None))

    def test_manual_comment_body_contains_marker_and_reason(self):
        body = bot_automerge.manual_comment_body("main CI failed")
        self.assertIn(bot_automerge.MANUAL_COMMENT_MARKER, body)
        self.assertIn("main CI failed", body)

    def test_label_names_handles_missing_and_invalid(self):
        self.assertEqual(bot_automerge.label_names({}), set())
        self.assertEqual(
            bot_automerge.label_names({"labels": [{"name": "a"}, "bad", {}]}),
            {"a"},
        )


if __name__ == "__main__":
    unittest.main()
