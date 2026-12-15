#!/usr/bin/env python3
"""NodeSeek 每日签到。

只依赖 Python 3 标准库。凭据优先级：
  1. --cookie-file
  2. NODESEEK_COOKIE
  3. NODESEEK_COOKIE_FILE

NodeSeek 由 Cloudflare 防护，服务端直连可能被判定为 high risk action 或返回
挑战页。脚本会把这种情况明确报告为 blocked，不会误报签到成功。

退出码：
  0 签到成功或今日已签到
  1 网络/接口错误（可重试）
  2 配置错误或 Cookie 失效
  3 Cloudflare/风控拦截，需要浏览器验证或更换出口
"""

from __future__ import annotations

import argparse
import json
import math
import os
import sys
import urllib.error
import urllib.request
from dataclasses import asdict, dataclass
from datetime import datetime, timezone
from pathlib import Path

BASE_URL = "https://www.nodeseek.com"
ATTENDANCE_PATH = "/api/attendance"
DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) "
    "Chrome/134.0.0.0 Safari/537.36"
)
CLAIMED_MARKERS = (
    "已完成签到",
    "今天已完成签到",
    "请勿重复",
    "已经签到",
    "已签到",
)
LOGIN_MARKERS = (
    "请先登录",
    "未登录",
    "登录已失效",
    "user not found",
    "unauthorized",
    "not logged in",
)
CF_CHALLENGE_MARKERS = (
    "just a moment",
    "cf-mitigated",
    "challenge-platform",
    "cf-chl",
)
BLOCKED_MESSAGE_MARKERS = (
    "high risk action",
    "人机验证",
    "turnstile",
    "cloudflare",
)
ZERO_WIDTH_CHARS = "\ufeff\u200b\u200c\u200d\u2060"


@dataclass
class CheckinResult:
    status: str
    message: str
    gain: int | None = None
    current: int | None = None
    http_status: int | None = None
    checked_at: str = ""

    def to_dict(self) -> dict[str, object]:
        return asdict(self)

    def exit_code(self) -> int:
        if self.status in ("success", "already", "would_checkin"):
            return 0
        if self.status in ("cookie_invalid", "config_error"):
            return 2
        if self.status == "blocked":
            return 3
        return 1


class ConfigError(Exception):
    pass


class FetchError(Exception):
    def __init__(
        self,
        message: str,
        *,
        status: int | None = None,
        body: str = "",
        headers: dict[str, str] | None = None,
    ) -> None:
        super().__init__(message)
        self.status = status
        self.body = body
        self.headers = headers or {}


class NoRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Refuse redirects so a manually supplied Cookie is never forwarded."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise urllib.error.HTTPError(
            req.full_url, code, "redirect refused", headers, fp
        )


def clean_cookie_text(raw: str) -> str:
    """去掉 BOM、零宽字符、换行和常见复制包裹。"""
    text = raw
    for char in ZERO_WIDTH_CHARS:
        text = text.replace(char, "")
    text = text.strip()
    if text.lower().startswith("cookie:"):
        text = text[7:].strip()
    if text.lower().startswith("export "):
        text = text[7:].strip()
    if text.startswith("NODESEEK_COOKIE="):
        text = text.split("=", 1)[1].strip()
    if len(text) >= 2 and text[0] == text[-1] and text[0] in "'\"":
        text = text[1:-1].strip()
    return " ".join(text.replace("\r", "\n").splitlines()).strip()


def parse_cookie_header(raw: str) -> list[tuple[str, str]]:
    """把浏览器复制的 Cookie 请求头解析成 name/value 对。"""
    text = clean_cookie_text(raw)
    if not text:
        return []

    cookies: list[tuple[str, str]] = []
    for part in text.split(";"):
        name, sep, value = part.strip().partition("=")
        name = name.strip()
        value = value.strip()
        if not sep or not name:
            continue
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "'\"":
            value = value[1:-1]
        cookies.append((name, value))
    return cookies


def cookie_header(cookies: list[tuple[str, str]]) -> str:
    return "; ".join(f"{name}={value}" for name, value in cookies)


def load_cookie(args: argparse.Namespace) -> str:
    raw = ""
    source = ""
    if args.cookie_file:
        source = args.cookie_file
        try:
            raw = Path(args.cookie_file).read_text(encoding="utf-8")
        except OSError as exc:
            raise ConfigError(f"无法读取 Cookie 文件 {args.cookie_file}: {exc}") from exc
    elif os.environ.get("NODESEEK_COOKIE"):
        source = "NODESEEK_COOKIE"
        raw = os.environ["NODESEEK_COOKIE"]
    elif os.environ.get("NODESEEK_COOKIE_FILE"):
        source = os.environ["NODESEEK_COOKIE_FILE"]
        try:
            raw = Path(source).read_text(encoding="utf-8")
        except OSError as exc:
            raise ConfigError(f"无法读取 Cookie 文件 {source}: {exc}") from exc
    else:
        raise ConfigError("缺少 NODESEEK_COOKIE、NODESEEK_COOKIE_FILE 或 --cookie-file")

    cookies = parse_cookie_header(raw)
    if not cookies:
        raise ConfigError(f"没有从 {source} 解析到有效 Cookie")
    return cookie_header(cookies)


def random_reward(args: argparse.Namespace) -> bool:
    """默认随机奖励；--fixed 或 NODESEEK_RANDOM=false 使用固定奖励。"""
    if getattr(args, "fixed", False):
        return False
    value = os.environ.get("NODESEEK_RANDOM", "").strip().lower()
    return value not in ("0", "false", "no", "off")


def user_agent() -> str:
    return os.environ.get("NODESEEK_USER_AGENT", "").strip() or DEFAULT_USER_AGENT


def validate_config(args: argparse.Namespace) -> None:
    if not math.isfinite(args.timeout) or args.timeout <= 0:
        raise ConfigError("--timeout 必须是大于 0 的有限数字")
    agent = user_agent()
    if "\r" in agent or "\n" in agent:
        raise ConfigError("NODESEEK_USER_AGENT 不能包含换行")


def fetch(
    cookie: str, timeout: float, *, randomize: bool
) -> tuple[int, dict[str, str], str]:
    headers = {
        "User-Agent": user_agent(),
        "Accept": "application/json, text/plain, */*",
        "Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8",
        "Accept-Encoding": "identity",
        "Content-Type": "application/json",
        "Origin": BASE_URL,
        "Referer": BASE_URL + "/board",
        "Sec-CH-UA": '"Chromium";v="134", "Not:A-Brand";v="24", "Google Chrome";v="134"',
        "Sec-CH-UA-Mobile": "?0",
        "Sec-CH-UA-Platform": '"Windows"',
        "Sec-Fetch-Dest": "empty",
        "Sec-Fetch-Mode": "cors",
        "Sec-Fetch-Site": "same-origin",
        "Cookie": cookie,
    }
    target = f"{BASE_URL}{ATTENDANCE_PATH}?random={'true' if randomize else 'false'}"
    request = urllib.request.Request(target, data=b"{}", method="POST", headers=headers)
    opener = urllib.request.build_opener(NoRedirectHandler)
    try:
        with opener.open(request, timeout=timeout) as response:
            body = response.read().decode("utf-8", "replace")
            return (
                response.status,
                {key.lower(): value for key, value in response.headers.items()},
                body,
            )
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", "replace")
        raise FetchError(
            f"HTTP {exc.code}",
            status=exc.code,
            body=body,
            headers={key.lower(): value for key, value in exc.headers.items()}
            if exc.headers
            else {},
        ) from exc
    except ValueError as exc:
        raise FetchError(f"请求配置无效：{exc}") from exc
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise FetchError(f"网络错误：{exc}") from exc


def is_cloudflare_challenge(
    status: int | None, headers: dict[str, str], body: str
) -> bool:
    if headers.get("cf-mitigated", "").lower() == "challenge":
        return True
    if status not in (403, 503):
        return False
    lower = body[:4000].lower()
    return any(marker in lower for marker in CF_CHALLENGE_MARKERS)


def as_int(value: object) -> int | None:
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value
    if isinstance(value, str):
        text = value.strip()
        if text.isdigit():
            return int(text)
    return None


def result(
    status: str,
    message: str,
    *,
    gain: int | None = None,
    current: int | None = None,
    http_status: int | None = None,
) -> CheckinResult:
    return CheckinResult(
        status=status,
        message=message,
        gain=gain,
        current=current,
        http_status=http_status,
        checked_at=datetime.now(timezone.utc).isoformat(),
    )


def classify_response(
    status: int, headers: dict[str, str], body: str
) -> CheckinResult:
    if is_cloudflare_challenge(status, headers, body):
        return result(
            "blocked",
            "NodeSeek 返回 Cloudflare 挑战页；需要浏览器验证或更换出口",
            http_status=status,
        )

    try:
        data = json.loads(body)
    except json.JSONDecodeError:
        if status in (401, 403):
            return result(
                "cookie_invalid",
                f"NodeSeek 返回 HTTP {status}，Cookie 可能失效",
                http_status=status,
            )
        if status >= 400:
            return result(
                "error", f"NodeSeek 返回 HTTP {status}", http_status=status
            )
        return result("error", "NodeSeek 返回非 JSON 响应", http_status=status)

    if not isinstance(data, dict):
        return result("error", "NodeSeek 返回格式异常", http_status=status)

    message = str(data.get("message") or "").strip()
    lower = message.lower()
    gain = as_int(data.get("gain"))
    current = as_int(data.get("current"))

    if data.get("success") is True:
        return result(
            "success",
            message or "签到成功",
            gain=gain,
            current=current,
            http_status=status,
        )
    if any(marker in message for marker in CLAIMED_MARKERS):
        return result(
            "already",
            message or "今日已签到",
            gain=gain,
            current=current,
            http_status=status,
        )
    if any(marker in lower for marker in BLOCKED_MESSAGE_MARKERS):
        return result(
            "blocked",
            message or "NodeSeek 风控拦截",
            http_status=status,
        )
    if any(marker in lower for marker in LOGIN_MARKERS):
        return result(
            "cookie_invalid",
            message or "Cookie 已失效",
            http_status=status,
        )
    if status == 404:
        return result(
            "cookie_invalid",
            message or "Cookie 已失效",
            http_status=status,
        )
    if status >= 400:
        return result(
            "error",
            message or f"NodeSeek 返回 HTTP {status}",
            http_status=status,
        )
    return result("error", message or "签到失败", http_status=status)


def checkin(args: argparse.Namespace) -> CheckinResult:
    try:
        validate_config(args)
        cookie = load_cookie(args)
    except ConfigError as exc:
        return result("config_error", str(exc))

    if args.dry_run:
        return result("would_checkin", "Cookie 已配置；dry-run 不发送签到请求")

    try:
        status, headers, body = fetch(
            cookie, args.timeout, randomize=random_reward(args)
        )
    except FetchError as exc:
        if exc.status is not None:
            return classify_response(exc.status, exc.headers, exc.body)
        return result("error", str(exc), http_status=exc.status)
    return classify_response(status, headers, body)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="NodeSeek 每日签到")
    parser.add_argument("--cookie-file", help="包含浏览器原始 Cookie 请求头的文件")
    parser.add_argument("--timeout", type=float, default=30.0, help="HTTP 超时秒数")
    parser.add_argument(
        "--fixed", action="store_true", help="使用固定 5 鸡腿，而不是随机奖励"
    )
    parser.add_argument("--dry-run", action="store_true", help="只检查配置，不发送签到请求")
    parser.add_argument("--json", action="store_true", help="输出 JSON")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not math.isfinite(args.timeout) or args.timeout <= 0:
        value = result("config_error", "--timeout 必须是大于 0 的有限数字")
    else:
        value = checkin(args)

    if args.json:
        print(json.dumps(value.to_dict(), ensure_ascii=False, sort_keys=True))
    else:
        suffix = ""
        if value.gain is not None:
            suffix += f"（获得 {value.gain} 鸡腿）"
        if value.current is not None:
            suffix += f"（当前 {value.current} 鸡腿）"
        print(f"nodeseek: {value.status}: {value.message}{suffix}")
    return value.exit_code()


if __name__ == "__main__":
    sys.exit(main())
