from __future__ import annotations

import argparse
import contextlib
import importlib.util
import io
import json
import sys
import unittest
from pathlib import Path
from unittest import mock

MODULE_PATH = Path(__file__).resolve().parent / "checkin.py"
SPEC = importlib.util.spec_from_file_location("v2ex_checkin", MODULE_PATH)
assert SPEC is not None and SPEC.loader is not None
checkin = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = checkin
SPEC.loader.exec_module(checkin)


class CookieParsingTests(unittest.TestCase):
    def test_parses_browser_cookie_header(self) -> None:
        cookies = checkin.parse_cookie_header(
            "Cookie: A2=abc123; PB3_SESSION=def=ghi; V2EX_LANG=zhcn"
        )
        self.assertEqual(
            cookies,
            [("A2", "abc123"), ("PB3_SESSION", "def=ghi"), ("V2EX_LANG", "zhcn")],
        )

    def test_parses_env_file_line(self) -> None:
        cookies = checkin.parse_cookie_header("V2EX_COOKIE='A2=abc; PB3_SESSION=xyz'\n")
        self.assertEqual(cookies, [("A2", "abc"), ("PB3_SESSION", "xyz")])

    def test_ignores_empty_parts(self) -> None:
        self.assertEqual(checkin.parse_cookie_header(" ; A2=abc;; "), [("A2", "abc")])
        self.assertEqual(checkin.parse_cookie_header(""), [])


class PageParsingTests(unittest.TestCase):
    def test_extracts_link_redeem_url(self) -> None:
        html = '<a href="/mission/daily/redeem?once=123456">领取 8 铜币</a>'
        self.assertEqual(
            checkin.extract_redeem_url(html),
            "https://www.v2ex.com/mission/daily/redeem?once=123456",
        )

    def test_extracts_onclick_redeem_url(self) -> None:
        html = (
            '<a class="super normal button" '
            "onclick=\"location.href = '/mission/daily/redeem?once=abc-def'\">"
            "领取</a>"
        )
        self.assertEqual(
            checkin.extract_redeem_url(html),
            "https://www.v2ex.com/mission/daily/redeem?once=abc-def",
        )

    def test_rejects_unrelated_once_url(self) -> None:
        self.assertIsNone(
            checkin.extract_redeem_url('<a href="/mission/other?once=1">x</a>')
        )

    def test_detects_claimed_page(self) -> None:
        self.assertTrue(
            checkin.is_claimed("<div>每日登录奖励已领取</div>")
        )
        self.assertFalse(checkin.is_claimed("<div>领取每日登录奖励</div>"))

    def test_detects_login_redirect(self) -> None:
        self.assertTrue(
            checkin.is_login_page(
                "https://www.v2ex.com/signin?next=/mission/daily", ""
            )
        )
        self.assertTrue(
            checkin.is_login_page(
                "https://www.v2ex.com/mission/daily", "<title>V2EX › Sign In</title>"
            )
        )
        self.assertFalse(
            checkin.is_login_page(
                "https://www.v2ex.com/mission/daily", "<div>每日登录奖励已领取</div>"
            )
        )

    def test_parses_streak(self) -> None:
        self.assertEqual(checkin.parse_streak("<div>已连续登录 123 天</div>"), 123)
        self.assertIsNone(checkin.parse_streak("<div>暂无连续登录</div>"))


class CheckinFlowTests(unittest.TestCase):
    def _args(self, *, dry_run: bool = False) -> argparse.Namespace:
        return argparse.Namespace(cookie_file=None, timeout=1.0, dry_run=dry_run)

    def test_already_claimed(self) -> None:
        html = "<div>每日登录奖励已领取，已连续登录 12 天</div>"
        with (
            mock.patch.object(checkin, "load_cookies", return_value=[("A2", "x")]),
            mock.patch.object(checkin, "make_opener", return_value=None),
            mock.patch.object(checkin, "fetch", return_value=(200, checkin.BASE_URL + checkin.DAILY_PATH, html)),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "already")
        self.assertEqual(result.streak, 12)
        self.assertEqual(result.exit_code(), 0)

    def test_redeems_and_verifies(self) -> None:
        daily_calls = 0
        requested: list[str] = []

        def fake_fetch(_opener, url, _timeout, referer=None):
            nonlocal daily_calls
            requested.append(url)
            if "/mission/daily/redeem" in url:
                return 200, url, "<div>每日登录奖励已领取</div>"
            daily_calls += 1
            if daily_calls == 1:
                return 200, url, '<a href="/mission/daily/redeem?once=42">领取 8 铜币</a>'
            return 200, url, "<div>每日登录奖励已领取，已连续登录 5 天</div>"

        with (
            mock.patch.object(checkin, "load_cookies", return_value=[("A2", "x")]),
            mock.patch.object(checkin, "make_opener", return_value=None),
            mock.patch.object(checkin, "fetch", side_effect=fake_fetch),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "success")
        self.assertEqual(result.streak, 5)
        self.assertEqual(result.exit_code(), 0)
        self.assertTrue(any("/mission/daily/redeem?once=42" in url for url in requested))

    def test_dry_run_does_not_redeem(self) -> None:
        requested: list[str] = []

        def fake_fetch(_opener, url, _timeout, referer=None):
            requested.append(url)
            return 200, url, '<a href="/mission/daily/redeem?once=42">领取</a>'

        with (
            mock.patch.object(checkin, "load_cookies", return_value=[("A2", "x")]),
            mock.patch.object(checkin, "make_opener", return_value=None),
            mock.patch.object(checkin, "fetch", side_effect=fake_fetch),
        ):
            result = checkin.checkin(self._args(dry_run=True))
        self.assertEqual(result.status, "would_redeem")
        self.assertEqual(result.exit_code(), 0)
        self.assertEqual(requested, [checkin.BASE_URL + checkin.DAILY_PATH])

    def test_invalid_cookie(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookies", return_value=[("A2", "x")]),
            mock.patch.object(checkin, "make_opener", return_value=None),
            mock.patch.object(
                checkin,
                "fetch",
                return_value=(200, checkin.BASE_URL + "/signin?next=/mission/daily", ""),
            ),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "cookie_invalid")
        self.assertEqual(result.exit_code(), 2)

    def test_not_available(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookies", return_value=[("A2", "x")]),
            mock.patch.object(checkin, "make_opener", return_value=None),
            mock.patch.object(
                checkin,
                "fetch",
                return_value=(200, checkin.BASE_URL + checkin.DAILY_PATH, "<div>领取每日登录奖励</div>"),
            ),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "not_available")
        self.assertEqual(result.exit_code(), 3)


class MainTests(unittest.TestCase):
    def test_nan_timeout(self) -> None:
        stdout = io.StringIO()
        with (
            mock.patch.object(checkin, "checkin") as run,
            contextlib.redirect_stdout(stdout),
        ):
            code = checkin.main(["--timeout", "nan", "--json"])
        self.assertEqual(code, 2)
        self.assertEqual(json.loads(stdout.getvalue())["status"], "config_error")
        run.assert_not_called()


class ResultTests(unittest.TestCase):
    def test_exit_codes(self) -> None:
        self.assertEqual(checkin.result("success", "ok").exit_code(), 0)
        self.assertEqual(checkin.result("already", "ok").exit_code(), 0)
        self.assertEqual(checkin.result("cookie_invalid", "bad").exit_code(), 2)
        self.assertEqual(checkin.result("config_error", "bad").exit_code(), 2)
        self.assertEqual(checkin.result("not_available", "later").exit_code(), 3)
        self.assertEqual(checkin.result("error", "retry").exit_code(), 1)


if __name__ == "__main__":
    unittest.main()
