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
SPEC = importlib.util.spec_from_file_location("nodeseek_checkin", MODULE_PATH)
assert SPEC is not None and SPEC.loader is not None
checkin = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = checkin
SPEC.loader.exec_module(checkin)


class CookieParsingTests(unittest.TestCase):
    def test_parses_browser_cookie_header(self) -> None:
        cookies = checkin.parse_cookie_header(
            "Cookie: session=abc123; pjwt=def=ghi; smac=xyz"
        )
        self.assertEqual(
            cookies,
            [("session", "abc123"), ("pjwt", "def=ghi"), ("smac", "xyz")],
        )

    def test_parses_export_line(self) -> None:
        cookies = checkin.parse_cookie_header(
            "export NODESEEK_COOKIE='session=abc; pjwt=xyz'\n"
        )
        self.assertEqual(cookies, [("session", "abc"), ("pjwt", "xyz")])

    def test_strips_bom_and_zero_width_characters(self) -> None:
        cookies = checkin.parse_cookie_header(
            "\ufeffsession=abc;\u200bpjwt=xyz\u2060"
        )
        self.assertEqual(cookies, [("session", "abc"), ("pjwt", "xyz")])

    def test_ignores_empty_parts(self) -> None:
        self.assertEqual(
            checkin.parse_cookie_header(" ; session=abc;; "),
            [("session", "abc")],
        )
        self.assertEqual(checkin.parse_cookie_header(""), [])

    def test_normalizes_cookie_header(self) -> None:
        self.assertEqual(
            checkin.cookie_header([("session", "abc"), ("pjwt", "xyz")]),
            "session=abc; pjwt=xyz",
        )


class LoadCookieTests(unittest.TestCase):
    def test_cookie_file_wins_over_environment(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "nodeseek.cookie"
            path.write_text("Cookie: session=from-file; pjwt=xyz\n", encoding="utf-8")
            args = argparse.Namespace(cookie_file=str(path))
            with mock.patch.dict(
                os.environ, {"NODESEEK_COOKIE": "session=from-env"}, clear=True
            ):
                cookie = checkin.load_cookie(args)
        self.assertEqual(cookie, "session=from-file; pjwt=xyz")

    def test_environment_cookie_is_normalized(self) -> None:
        args = argparse.Namespace(cookie_file=None)
        with mock.patch.dict(
            os.environ,
            {"NODESEEK_COOKIE": "NODESEEK_COOKIE='session=abc; pjwt=xyz'"},
            clear=True,
        ):
            cookie = checkin.load_cookie(args)
        self.assertEqual(cookie, "session=abc; pjwt=xyz")

    def test_missing_cookie_raises_config_error(self) -> None:
        args = argparse.Namespace(cookie_file=None)
        with mock.patch.dict(os.environ, {}, clear=True):
            with self.assertRaises(checkin.ConfigError):
                checkin.load_cookie(args)

    def test_invalid_cookie_raises_config_error(self) -> None:
        args = argparse.Namespace(cookie_file=None)
        with mock.patch.dict(
            os.environ, {"NODESEEK_COOKIE": "not-a-cookie"}, clear=True
        ):
            with self.assertRaises(checkin.ConfigError):
                checkin.load_cookie(args)


class RandomRewardTests(unittest.TestCase):
    def _args(self, *, fixed: bool = False) -> argparse.Namespace:
        return argparse.Namespace(fixed=fixed)

    def test_defaults_to_random(self) -> None:
        with mock.patch.dict(os.environ, {}, clear=True):
            self.assertTrue(checkin.random_reward(self._args()))

    def test_environment_can_disable_random(self) -> None:
        with mock.patch.dict(
            os.environ, {"NODESEEK_RANDOM": "false"}, clear=True
        ):
            self.assertFalse(checkin.random_reward(self._args()))

    def test_fixed_flag_wins(self) -> None:
        with mock.patch.dict(
            os.environ, {"NODESEEK_RANDOM": "true"}, clear=True
        ):
            self.assertFalse(checkin.random_reward(self._args(fixed=True)))


class ClassifyResponseTests(unittest.TestCase):
    def test_success(self) -> None:
        result = checkin.classify_response(
            200,
            {},
            '{"success":true,"message":"签到成功，今天的签到收益是5个鸡腿",'
            '"gain":5,"current":1296}',
        )
        self.assertEqual(result.status, "success")
        self.assertEqual(result.gain, 5)
        self.assertEqual(result.current, 1296)
        self.assertEqual(result.exit_code(), 0)

    def test_success_without_message(self) -> None:
        result = checkin.classify_response(200, {}, '{"success":true}')
        self.assertEqual(result.status, "success")
        self.assertEqual(result.exit_code(), 0)

    def test_already_claimed_on_http_500(self) -> None:
        result = checkin.classify_response(
            500,
            {},
            '{"success":false,"message":"今天已完成签到，请勿重复操作"}',
        )
        self.assertEqual(result.status, "already")
        self.assertEqual(result.exit_code(), 0)

    def test_already_claimed_on_http_200(self) -> None:
        result = checkin.classify_response(
            200, {}, '{"success":false,"message":"已经签到"}'
        )
        self.assertEqual(result.status, "already")

    def test_high_risk_is_blocked(self) -> None:
        result = checkin.classify_response(
            403, {}, '{"success":false,"message":"high risk action"}'
        )
        self.assertEqual(result.status, "blocked")
        self.assertEqual(result.exit_code(), 3)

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
            403, {}, "<html><title>Just a moment...</title></html>"
        )
        self.assertEqual(result.status, "blocked")

    def test_human_verification_message_is_blocked(self) -> None:
        result = checkin.classify_response(
            403,
            {},
            '{"success":false,"message":"Cloudflare人机验证未通过"}',
        )
        self.assertEqual(result.status, "blocked")

    def test_login_required_is_cookie_invalid(self) -> None:
        result = checkin.classify_response(
            403, {}, '{"success":false,"message":"请先登录"}'
        )
        self.assertEqual(result.status, "cookie_invalid")
        self.assertEqual(result.exit_code(), 2)

    def test_user_not_found_is_cookie_invalid(self) -> None:
        result = checkin.classify_response(
            404, {}, '{"success":false,"message":"USER NOT FOUND"}'
        )
        self.assertEqual(result.status, "cookie_invalid")

    def test_server_error_is_retryable(self) -> None:
        result = checkin.classify_response(
            500, {}, '{"success":false,"message":"服务器错误"}'
        )
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)

    def test_non_json_error(self) -> None:
        result = checkin.classify_response(502, {}, "<html>bad gateway</html>")
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)

    def test_non_json_403_is_cookie_invalid(self) -> None:
        result = checkin.classify_response(403, {}, "<html>forbidden</html>")
        self.assertEqual(result.status, "cookie_invalid")

    def test_unexpected_json_shape_is_error(self) -> None:
        result = checkin.classify_response(200, {}, "[]")
        self.assertEqual(result.status, "error")


class RedirectAndConfigTests(unittest.TestCase):
    def test_refuses_redirects(self) -> None:
        handler = checkin.NoRedirectHandler()
        request = urllib.request.Request(checkin.BASE_URL + checkin.ATTENDANCE_PATH)
        with self.assertRaises(urllib.error.HTTPError):
            handler.redirect_request(
                request, None, 302, "Found", {}, "https://evil.example/"
            )

    def test_rejects_non_finite_timeout(self) -> None:
        args = argparse.Namespace(
            timeout=float("nan"), fixed=False, dry_run=False, cookie_file=None
        )
        with mock.patch.dict(os.environ, {}, clear=True):
            with self.assertRaises(checkin.ConfigError):
                checkin.validate_config(args)

    def test_rejects_newline_user_agent(self) -> None:
        args = argparse.Namespace(
            timeout=1.0, fixed=False, dry_run=False, cookie_file=None
        )
        with mock.patch.dict(
            os.environ, {"NODESEEK_USER_AGENT": "browser\nInjected: 1"}, clear=True
        ):
            with self.assertRaises(checkin.ConfigError):
                checkin.validate_config(args)


class CheckinFlowTests(unittest.TestCase):
    def _args(
        self,
        *,
        cookie_file: str | None = None,
        fixed: bool = False,
        dry_run: bool = False,
    ) -> argparse.Namespace:
        return argparse.Namespace(
            cookie_file=cookie_file,
            timeout=1.0,
            fixed=fixed,
            dry_run=dry_run,
        )

    def test_success_uses_random_endpoint(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="session=abc"),
            mock.patch.object(
                checkin,
                "fetch",
                return_value=(
                    200,
                    {},
                    '{"success":true,"message":"签到成功","gain":5}',
                ),
            ) as fetch,
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "success")
        self.assertTrue(fetch.call_args.kwargs["randomize"])

    def test_fixed_uses_fixed_endpoint(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="session=abc"),
            mock.patch.object(
                checkin, "fetch", return_value=(200, {}, '{"success":true}')
            ) as fetch,
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args(fixed=True))
        self.assertEqual(result.status, "success")
        self.assertFalse(fetch.call_args.kwargs["randomize"])

    def test_environment_can_disable_random(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="session=abc"),
            mock.patch.object(
                checkin, "fetch", return_value=(200, {}, '{"success":true}')
            ) as fetch,
            mock.patch.dict(
                os.environ, {"NODESEEK_RANDOM": "false"}, clear=True
            ),
        ):
            checkin.checkin(self._args())
        self.assertFalse(fetch.call_args.kwargs["randomize"])

    def test_dry_run_does_not_send_request(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="session=abc"),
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
                checkin,
                "load_cookie",
                side_effect=checkin.ConfigError("missing"),
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "config_error")
        self.assertEqual(result.exit_code(), 2)

    def test_network_error_is_retryable(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="session=abc"),
            mock.patch.object(
                checkin,
                "fetch",
                side_effect=checkin.FetchError("网络错误：timed out"),
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "error")
        self.assertEqual(result.exit_code(), 1)

    def test_http_error_high_risk_is_blocked(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="session=abc"),
            mock.patch.object(
                checkin,
                "fetch",
                side_effect=checkin.FetchError(
                    "HTTP 403",
                    status=403,
                    body='{"success":false,"message":"high risk action"}',
                ),
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "blocked")
        self.assertEqual(result.exit_code(), 3)

    def test_http_error_already_claimed_is_success_exit(self) -> None:
        with (
            mock.patch.object(checkin, "load_cookie", return_value="session=abc"),
            mock.patch.object(
                checkin,
                "fetch",
                side_effect=checkin.FetchError(
                    "HTTP 500",
                    status=500,
                    body='{"success":false,"message":"今天已完成签到，请勿重复操作"}',
                ),
            ),
            mock.patch.dict(os.environ, {}, clear=True),
        ):
            result = checkin.checkin(self._args())
        self.assertEqual(result.status, "already")
        self.assertEqual(result.exit_code(), 0)


class MainTests(unittest.TestCase):
    def test_json_output(self) -> None:
        value = checkin.result("success", "签到成功", gain=5, current=100)
        stdout = io.StringIO()
        with (
            mock.patch.object(checkin, "checkin", return_value=value),
            contextlib.redirect_stdout(stdout),
        ):
            code = checkin.main(["--json"])
        payload = json.loads(stdout.getvalue())
        self.assertEqual(code, 0)
        self.assertEqual(payload["status"], "success")
        self.assertEqual(payload["gain"], 5)
        self.assertEqual(payload["current"], 100)

    def test_invalid_timeout(self) -> None:
        stdout = io.StringIO()
        with (
            mock.patch.object(checkin, "checkin") as run,
            contextlib.redirect_stdout(stdout),
        ):
            code = checkin.main(["--timeout", "0", "--json"])
        self.assertEqual(code, 2)
        self.assertEqual(json.loads(stdout.getvalue())["status"], "config_error")
        run.assert_not_called()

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
        self.assertEqual(checkin.result("blocked", "blocked").exit_code(), 3)
        self.assertEqual(checkin.result("error", "retry").exit_code(), 1)


if __name__ == "__main__":
    unittest.main()
