from __future__ import annotations

import argparse
import contextlib
import importlib.util
import io
import json
import os
import sys
import tempfile
import unittest
import urllib.error
import urllib.request
from pathlib import Path
from unittest import mock

MODULE_PATH = Path(__file__).resolve().parent / "checkin.py"
SPEC = importlib.util.spec_from_file_location("musopia_checkin", MODULE_PATH)
assert SPEC is not None and SPEC.loader is not None
checkin = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = checkin
SPEC.loader.exec_module(checkin)


SUCCESS_HTML = """<!doctype html>
<html><head><title>音乐乌托邦 :: 签到 - Powered by NexusPHP</title></head>
<body>
<h2 align="left">签到成功</h2>
<p>这是您的第 <b>10</b> 次签到，已连续签到 <b>1</b> 天，本次签到获得 <b>10</b> 个魔力值。
点击白色背景的圆点进行补签。你目前拥有补签卡 <b>0</b> 张。
<span style="float:right">今日签到排名：<b>1385</b> / <b>1397</b></span></p>
</body></html>
"""

ALREADY_HTML = """<!doctype html>
<html><head><title>音乐乌托邦 :: 签到 - Powered by NexusPHP</title></head>
<body><h2>您今天已经签到过了</h2><p>已连续签到 <b>3</b> 天</p></body></html>
"""

LOGIN_HTML = """<!doctype html>
<html><head><title>音乐乌托邦 :: 登录 - Powered by NexusPHP</title></head>
<body>
<form id="login-form" method="post" action="takelogin.php">
  <input type="text" name="username">
  <input type="password" name="password">
  <input type="text" name="imagestring">
  <input type="hidden" name="imagehash" value="fake">
</form>
<p>未登录! 错误: 该页面必须在登录后才能访问</p>
</body></html>
"""


class CookieParsingTests(unittest.TestCase):
    def test_parses_browser_cookie_header(self) -> None:
        cookies = checkin.parse_cookie_header(
            "Cookie: c_secure_pass=fake-token%3D%3D; PHPSESSID=abc=123"
        )
        self.assertEqual(
            cookies,
            [("c_secure_pass", "fake-token%3D%3D"), ("PHPSESSID", "abc=123")],
        )

    def test_parses_env_line(self) -> None:
        cookies = checkin.parse_cookie_header(
            "MUSOPIA_COOKIE='c_secure_pass=fake; PHPSESSID=xyz'\n"
        )
        self.assertEqual(
            cookies, [("c_secure_pass", "fake"), ("PHPSESSID", "xyz")]
        )

    def test_strips_bom_zero_width_and_quotes(self) -> None:
        cookies = checkin.parse_cookie_header(
            "\ufeff'c_secure_pass=fake;\u200bPHPSESSID=xyz\u2060'"
        )
        self.assertEqual(
            cookies, [("c_secure_pass", "fake"), ("PHPSESSID", "xyz")]
        )

    def test_ignores_empty_parts(self) -> None:
        self.assertEqual(checkin.parse_cookie_header(" ; a=1;; "), [("a", "1")])
        self.assertEqual(checkin.parse_cookie_header(""), [])

    def test_normalizes_cookie_header(self) -> None:
        self.assertEqual(
            checkin.cookie_header([("c_secure_pass", "fake"), ("PHPSESSID", "xyz")]),
            "c_secure_pass=fake; PHPSESSID=xyz",
        )


class LoadCookieTests(unittest.TestCase):
    def test_cookie_file_wins_over_environment(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "musopia.cookie"
            path.write_text(
                "Cookie: c_secure_pass=from-file; PHPSESSID=xyz\n", encoding="utf-8"
            )
            args = argparse.Namespace(cookie_file=str(path))
            with mock.patch.dict(
                os.environ, {"MUSOPIA_COOKIE": "c_secure_pass=from-env"}, clear=True
            ):
                cookie = checkin.load_cookie(args)
        self.assertEqual(cookie, "c_secure_pass=from-file; PHPSESSID=xyz")

    def test_environment_cookie_is_normalized(self) -> None:
        args = argparse.Namespace(cookie_file=None)
        with mock.patch.dict(
            os.environ,
            {"MUSOPIA_COOKIE": "MUSOPIA_COOKIE='c_secure_pass=abc; PHPSESSID=xyz'"},
            clear=True,
        ):
            cookie = checkin.load_cookie(args)
        self.assertEqual(cookie, "c_secure_pass=abc; PHPSESSID=xyz")

    def test_environment_cookie_file(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "musopia.cookie"
            path.write_text("c_secure_pass=file-cookie\n", encoding="utf-8")
            args = argparse.Namespace(cookie_file=None)
            with mock.patch.dict(
                os.environ, {"MUSOPIA_COOKIE_FILE": str(path)}, clear=True
            ):
                cookie = checkin.load_cookie(args)
        self.assertEqual(cookie, "c_secure_pass=file-cookie")

    def test_missing_cookie_raises_config_error(self) -> None:
        args = argparse.Namespace(cookie_file=None)
        with mock.patch.dict(os.environ, {}, clear=True):
            with self.assertRaises(checkin.ConfigError):
                checkin.load_cookie(args)

    def test_invalid_cookie_raises_config_error(self) -> None:
        args = argparse.Namespace(cookie_file=None)
        with mock.patch.dict(
            os.environ, {"MUSOPIA_COOKIE": "not-a-cookie"}, clear=True
        ):
            with self.assertRaises(checkin.ConfigError):
                checkin.load_cookie(args)


class ConfigTests(unittest.TestCase):
    def _args(self) -> argparse.Namespace:
        return argparse.Namespace(timeout=1.0, dry_run=False, cookie_file=None)

    def test_default_user_agent(self) -> None:
        with mock.patch.dict(os.environ, {}, clear=True):
            self.assertIn("Chrome", checkin.user_agent())

    def test_environment_user_agent(self) -> None:
        with mock.patch.dict(
            os.environ, {"MUSOPIA_USER_AGENT": "CustomBrowser/1.0"}, clear=True
        ):
            self.assertEqual(checkin.user_agent(), "CustomBrowser/1.0")

    def test_rejects_non_finite_timeout(self) -> None:
        args = self._args()
        args.timeout = float("nan")
        with self.assertRaises(checkin.ConfigError):
            checkin.validate_config(args)

    def test_rejects_newline_user_agent(self) -> None:
        args = self._args()
        with mock.patch.dict(
            os.environ, {"MUSOPIA_USER_AGENT": "browser\nInjected: 1"}, clear=True
        ):
            with self.assertRaises(checkin.ConfigError):
                checkin.validate_config(args)


class ClassifyResponseTests(unittest.TestCase):
    def test_success_with_reward_and_streak(self) -> None:
        result = checkin.classify_response(200, {}, SUCCESS_HTML)
        self.assertEqual(result.status, "success")
        self.assertEqual(result.exit_code(), 0)
        self.assertEqual(result.streak, 1)
        self.assertEqual(result.gain, 10)
        self.assertIn("第 10 次", result.message)
        self.assertIn("10 个魔力值", result.message)
        self.assertNotIn("fake-token", result.message)

    def test_already_checked_in(self) -> None:
        result = checkin.classify_response(200, {}, ALREADY_HTML)
        self.assertEqual(result.status, "already")
        self.assertEqual(result.exit_code(), 0)
        self.assertEqual(result.streak, 3)

    def test_login_page_is_cookie_invalid(self) -> None:
        result = checkin.classify_response(200, {}, LOGIN_HTML)
        self.assertEqual(result.status, "cookie_invalid")
        self.assertEqual(result.exit_code(), 2)

    def test_cloudflare_header_is_blocked(self) -> None:
        result = checkin.classify_response(
            403,
            {"cf-mitigated": "challenge"},
            "<html><title>Just a moment...</title></html>",
        )
        self.assertEqual(result.status, "blocked")
        self.assertEqual(result.exit_code(), 3)

    def test_cloudflare_html_is_blocked(self) -> None:
        result = checkin.classify_response(
            403, {}, "<html><title>Just a moment...</title><body>challenge-platform</body></html>"
        )
        self.assertEqual(result.status, "blocked")

    def test_image_captcha_page_is_blocked(self) -> None:
        html = (
            "<html><title>音乐乌托邦 :: 签到</title><body>"
            "<form method='post' action='attendance.php'>"
            "<input name='imagehash' value='abc'>"
            "<input name='imagestring'>"
            "<img src='image.php?action=regimage'>"
            "</form></body></html>"
        )
        result = checkin.classify_response(200, {}, html)
        self.assertEqual(result.status, "blocked")
        self.assertEqual(result.exit_code(), 3)

    def test_turnstile_page_is_blocked(self) -> None:
        html = (
            "<html><title>音乐乌托邦 :: 签到</title><body>"
            "<div class='cf-turnstile'></div></body></html>"
        )
        result = checkin.classify_response(200, {}, html)
        self.assertEqual(result.status, "blocked")

    def test_server_error_is_retryable(self) -> None:
        result = checkin.classify_response(502, {}, "<html>bad gateway</html>")
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)

    def test_not_found_is_error(self) -> None:
        result = checkin.classify_response(404, {}, "<html>not found</html>")
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)

    def test_unknown_page_is_error_with_title(self) -> None:
        result = checkin.classify_response(
            200, {}, "<html><title>音乐乌托邦 :: 公告</title><body>维护中</body></html>"
        )
        self.assertEqual(result.status, "error")
        self.assertIn("公告", result.message)


class RedirectAndErrorTests(unittest.TestCase):
    def test_refuses_redirects(self) -> None:
        handler = checkin.NoRedirectHandler()
        request = urllib.request.Request(checkin.ATTENDANCE_URL)
        with self.assertRaises(urllib.error.HTTPError):
            handler.redirect_request(
                request, None, 302, "Found", {}, "https://evil.example/"
            )

    def test_login_redirect_is_cookie_invalid(self) -> None:
        result = checkin.classify_fetch_error(
            checkin.FetchError(
                "HTTP 302",
                status=302,
                headers={
                    "location": "https://www.musopia.vip/login.php?returnto=attendance.php"
                },
            )
        )
        self.assertEqual(result.status, "cookie_invalid")
        self.assertEqual(result.exit_code(), 2)

    def test_cross_origin_redirect_is_error(self) -> None:
        result = checkin.classify_fetch_error(
            checkin.FetchError(
                "HTTP 302",
                status=302,
                headers={"location": "https://evil.example/login.php"},
            )
        )
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)

    def test_http_401_is_cookie_invalid(self) -> None:
        result = checkin.classify_fetch_error(
            checkin.FetchError("HTTP 401", status=401, body="")
        )
        self.assertEqual(result.status, "cookie_invalid")

    def test_http_500_is_error(self) -> None:
        result = checkin.classify_fetch_error(
            checkin.FetchError("HTTP 500", status=500, body="<html>oops</html>")
        )
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)


class CheckinFlowTests(unittest.TestCase):
    def _args(self, *, dry_run: bool = False) -> argparse.Namespace:
        return argparse.Namespace(timeout=1.0, dry_run=dry_run, cookie_file=None)

    def test_success_flow(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="c_secure_pass=fake"),
            mock.patch.object(
                checkin, "fetch", return_value=(200, {}, SUCCESS_HTML)
            ) as fetch,
            mock.patch.dict(
                os.environ,
                {"MUSOPIA_USER_AGENT": "Mozilla/5.0 TestBrowser"},
                clear=True,
            ),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "success")
        self.assertEqual(result.exit_code(), 0)
        fetch.assert_called_once_with("c_secure_pass=fake", 1.0, "Mozilla/5.0 TestBrowser")

    def test_dry_run_does_not_send_request(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="c_secure_pass=fake"),
            mock.patch.object(checkin, "fetch") as fetch,
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args(dry_run=True))
        self.assertEqual(result.status, "would_checkin")
        self.assertEqual(result.exit_code(), 0)
        fetch.assert_not_called()

    def test_missing_cookie_is_config_error(self) -> None:
        with (
            mock.patch.object(
                checkin, "load_cookie", side_effect=checkin.ConfigError("missing")
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "config_error")
        self.assertEqual(result.exit_code(), 2)

    def test_network_error_is_retryable(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="c_secure_pass=fake"),
            mock.patch.object(
                checkin, "fetch", side_effect=checkin.FetchError("网络错误：timed out")
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)

    def test_login_redirect_flow(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="c_secure_pass=fake"),
            mock.patch.object(
                checkin,
                "fetch",
                side_effect=checkin.FetchError(
                    "HTTP 302",
                    status=302,
                    headers={
                        "location": "https://www.musopia.vip/login.php?returnto=attendance.php"
                    },
                ),
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "cookie_invalid")
        self.assertEqual(result.exit_code(), 2)

    def test_login_page_flow(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="c_secure_pass=fake"),
            mock.patch.object(checkin, "fetch", return_value=(200, {}, LOGIN_HTML)),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "cookie_invalid")


class ErrorRedactionTests(unittest.TestCase):
    def test_fetch_error_does_not_include_cookie(self) -> None:
        args = argparse.Namespace(timeout=1.0, dry_run=False, cookie_file=None)
        with (
            mock.patch.object(
                checkin, "load_cookie", return_value="c_secure_pass=super-secret-cookie"
            ),
            mock.patch.object(
                checkin,
                "fetch",
                side_effect=checkin.FetchError("网络错误：connection refused"),
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(args)
        self.assertNotIn("super-secret-cookie", result.message)


class MainTests(unittest.TestCase):
    def test_json_output_and_exit_code(self) -> None:
        stdout = io.StringIO()
        with (
            mock.patch.object(
                checkin, "checkin", return_value=checkin.result("success", "ok")
            ),
            contextlib.redirect_stdout(stdout),
        ):
            code = checkin.main(["--json"])
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(stdout.getvalue())["status"], "success")

    def test_dry_run_does_not_call_checkin_network(self) -> None:
        stdout = io.StringIO()
        with (
            mock.patch.object(checkin, "load_cookie", return_value="c_secure_pass=fake"),
            mock.patch.object(checkin, "fetch") as fetch,
            mock.patch.dict(os.environ, {}, clear=True),
            contextlib.redirect_stdout(stdout),
        ):
            code = checkin.main(["--json", "--dry-run"])
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(stdout.getvalue())["status"], "would_checkin")
        fetch.assert_not_called()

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
        self.assertEqual(checkin.result("would_checkin", "ok").exit_code(), 0)
        self.assertEqual(checkin.result("cookie_invalid", "bad").exit_code(), 2)
        self.assertEqual(checkin.result("config_error", "bad").exit_code(), 2)
        self.assertEqual(checkin.result("blocked", "bad").exit_code(), 3)
        self.assertEqual(checkin.result("error", "bad").exit_code(), 1)


if __name__ == "__main__":
    unittest.main()
