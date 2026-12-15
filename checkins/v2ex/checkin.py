#!/usr/bin/env python3
"""V2EX 每日登录奖励签到。

只依赖 Python 3 标准库。凭据优先级：
  1. --cookie-file
  2. V2EX_COOKIE
  3. V2EX_COOKIE_FILE

退出码：
  0 成功或今日已领取
  1 网络/页面/服务端错误（可重试）
  2 配置错误或 Cookie 失效
  3 每日奖励暂不可领取（可能还没到刷新时间）
"""

from __future__ import annotations

import argparse
import http.cookiejar
import json
import math
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import asdict, dataclass
from datetime import datetime, timezone
from pathlib import Path

BASE_URL = "https://www.v2ex.com"
DAILY_PATH = "/mission/daily"
REDEEM_PATH = "/mission/daily/redeem"
USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) "
    "Chrome/131.0.0.0 Safari/537.36"
)

REDEEM_PATTERN = re.compile(
    r"(?:https?://(?:www\.)?v2ex\.com)?(/mission/daily/redeem\?once=[A-Za-z0-9_-]+)"
)
ONCLICK_PATTERN = re.compile(
    r"location\.href\s*=\s*['\"](/mission/daily/redeem\?once=[A-Za-z0-9_-]+)"
)
STREAK_PATTERN = re.compile(r"已连续登录\s*(\d+)\s*天")
CLAIMED_MARKERS = (
    "每日登录奖励已领取",
    "今日登录奖励已领取",
    "今天已经领取",
    "不能重复领取",
)
LOGIN_MARKERS = (
    "需要先登录",
    "请先登录",
    "v2ex › sign in",
    "v2ex › sign up",
)


@dataclass
class CheckinResult:
    status: str
    message: str
    streak: int | None = None
    http_status: int | None = None
    checked_at: str = ""

    def to_dict(self) -> dict[str, object]:
        return asdict(self)

    def exit_code(self) -> int:
        if self.status in ("success", "already", "would_redeem"):
            return 0
        if self.status == "not_available":
            return 3
        if self.status in ("cookie_invalid", "config_error"):
            return 2
        return 1


class ConfigError(Exception):
    pass


class FetchError(Exception):
    def __init__(
        self,
        message: str,
        *,
        status: int | None = None,
        url: str | None = None,
        body: str = "",
    ) -> None:
        super().__init__(message)
        self.status = status
        self.url = url
        self.body = body


def parse_cookie_header(raw: str) -> list[tuple[str, str]]:
    """把浏览器复制的 Cookie 请求头解析成 name/value 对。"""
    text = raw.strip()
    if not text:
        return []
    if text.lower().startswith("cookie:"):
        text = text[7:].strip()
    if text.lower().startswith("export "):
        text = text[7:].strip()
    if text.startswith("V2EX_COOKIE="):
        text = text.split("=", 1)[1].strip()
    if len(text) >= 2 and text[0] == text[-1] and text[0] in "'\"":
        text = text[1:-1].strip()
    text = " ".join(text.replace("\r", "\n").splitlines())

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


def make_opener(cookies: list[tuple[str, str]]) -> urllib.request.OpenerDirector:
    jar = http.cookiejar.CookieJar()
    for name, value in cookies:
        jar.set_cookie(
            http.cookiejar.Cookie(
                version=0,
                name=name,
                value=value,
                port=None,
                port_specified=False,
                domain=".v2ex.com",
                domain_specified=True,
                domain_initial_dot=True,
                path="/",
                path_specified=True,
                secure=True,
                expires=None,
                discard=True,
                comment=None,
                comment_url=None,
                rest={"HttpOnly": None},
                rfc2109=False,
            )
        )
    return urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))


def fetch(
    opener: urllib.request.OpenerDirector,
    url: str,
    timeout: float,
    *,
    referer: str | None = None,
) -> tuple[int, str, str]:
    headers = {
        "User-Agent": USER_AGENT,
        "Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
        "Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8",
        "Accept-Encoding": "identity",
        "Cache-Control": "no-cache",
        "Pragma": "no-cache",
    }
    if referer:
        headers["Referer"] = referer
    request = urllib.request.Request(url, headers=headers)
    try:
        with opener.open(request, timeout=timeout) as response:
            body = response.read().decode("utf-8", "replace")
            return response.status, response.geturl(), body
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", "replace")
        raise FetchError(
            f"HTTP {exc.code}", status=exc.code, url=exc.geturl(), body=body
        ) from exc
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise FetchError(f"网络错误：{exc}") from exc


def is_login_page(url: str, html: str) -> bool:
    path = urllib.parse.urlparse(url).path.rstrip("/")
    if path in ("/signin", "/signup"):
        return True
    lower = html.lower()
    return any(marker.lower() in lower for marker in LOGIN_MARKERS)


def is_claimed(html: str) -> bool:
    return any(marker in html for marker in CLAIMED_MARKERS)


def extract_redeem_url(html: str) -> str | None:
    match = REDEEM_PATTERN.search(html)
    if not match:
        match = ONCLICK_PATTERN.search(html)
    if not match:
        return None
    candidate = match.group(1)
    parsed = urllib.parse.urlparse(candidate)
    if parsed.path != REDEEM_PATH or not parsed.query.startswith("once="):
        return None
    return urllib.parse.urljoin(BASE_URL, candidate)


def parse_streak(html: str) -> int | None:
    match = STREAK_PATTERN.search(html)
    return int(match.group(1)) if match else None


def load_cookies(args: argparse.Namespace) -> list[tuple[str, str]]:
    raw = ""
    source = ""
    if args.cookie_file:
        source = args.cookie_file
        try:
            raw = Path(args.cookie_file).read_text(encoding="utf-8")
        except OSError as exc:
            raise ConfigError(f"无法读取 Cookie 文件 {args.cookie_file}: {exc}") from exc
    elif os.environ.get("V2EX_COOKIE"):
        source = "V2EX_COOKIE"
        raw = os.environ["V2EX_COOKIE"]
    elif os.environ.get("V2EX_COOKIE_FILE"):
        source = os.environ["V2EX_COOKIE_FILE"]
        try:
            raw = Path(source).read_text(encoding="utf-8")
        except OSError as exc:
            raise ConfigError(f"无法读取 Cookie 文件 {source}: {exc}") from exc
    else:
        raise ConfigError("缺少 V2EX_COOKIE、V2EX_COOKIE_FILE 或 --cookie-file")

    cookies = parse_cookie_header(raw)
    if not cookies:
        raise ConfigError(f"没有从 {source} 解析到有效 Cookie")
    return cookies


def result(
    status: str,
    message: str,
    *,
    streak: int | None = None,
    http_status: int | None = None,
) -> CheckinResult:
    return CheckinResult(
        status=status,
        message=message,
        streak=streak,
        http_status=http_status,
        checked_at=datetime.now(timezone.utc).isoformat(),
    )


def checkin(args: argparse.Namespace) -> CheckinResult:
    try:
        cookies = load_cookies(args)
    except ConfigError as exc:
        return result("config_error", str(exc))

    opener = make_opener(cookies)
    daily_url = urllib.parse.urljoin(BASE_URL, DAILY_PATH)

    try:
        status, final_url, html = fetch(opener, daily_url, args.timeout)
    except FetchError as exc:
        if exc.status in (401, 403):
            return result("cookie_invalid", f"V2EX 返回 {exc.status}，Cookie 可能失效", http_status=exc.status)
        return result("error", str(exc), http_status=exc.status)

    if is_login_page(final_url, html):
        return result("cookie_invalid", "Cookie 已失效，需要重新登录 V2EX", http_status=status)

    streak = parse_streak(html)
    if is_claimed(html):
        return result("already", "今日登录奖励已领取", streak=streak, http_status=status)

    redeem_url = extract_redeem_url(html)
    if not redeem_url:
        if "领取" in html:
            return result("not_available", "页面没有领取入口，可能尚未到每日奖励刷新时间", streak=streak, http_status=status)
        return result("unknown", "未找到领取入口，也未识别到已领取状态", streak=streak, http_status=status)

    if args.dry_run:
        return result("would_redeem", "已找到领取入口，dry-run 不执行领取", streak=streak, http_status=status)

    try:
        redeem_status, redeem_final_url, redeem_html = fetch(
            opener, redeem_url, args.timeout, referer=daily_url
        )
    except FetchError as exc:
        if exc.status in (401, 403):
            return result("cookie_invalid", f"领取请求返回 {exc.status}，Cookie 可能失效", http_status=exc.status)
        return result("error", f"领取请求失败：{exc}", http_status=exc.status)

    if is_login_page(redeem_final_url, redeem_html):
        return result("cookie_invalid", "领取请求跳转到登录页，Cookie 已失效", http_status=redeem_status)

    try:
        verify_status, verify_url, verify_html = fetch(opener, daily_url, args.timeout)
    except FetchError as exc:
        if exc.status in (401, 403):
            return result("cookie_invalid", f"复核签到状态返回 {exc.status}", http_status=exc.status)
        return result("error", f"领取已发送，但复核失败：{exc}", http_status=redeem_status)

    if is_login_page(verify_url, verify_html):
        return result("cookie_invalid", "复核时跳转到登录页，Cookie 已失效", http_status=verify_status)

    verify_streak = parse_streak(verify_html)
    if is_claimed(verify_html):
        return result("success", "签到成功，今日登录奖励已领取", streak=verify_streak, http_status=verify_status)

    if is_claimed(redeem_html) or "领取成功" in redeem_html:
        return result(
            "success",
            "领取请求已返回成功，页面复核暂未刷新",
            streak=verify_streak,
            http_status=redeem_status,
        )

    return result("error", "领取请求已发送，但未确认到已领取状态", streak=verify_streak, http_status=verify_status)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="V2EX 每日登录奖励签到")
    parser.add_argument("--cookie-file", help="包含浏览器原始 Cookie 请求头的文件")
    parser.add_argument("--timeout", type=float, default=30.0, help="HTTP 超时秒数")
    parser.add_argument("--dry-run", action="store_true", help="只检查并解析，不执行领取")
    parser.add_argument("--json", action="store_true", help="输出 JSON")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not math.isfinite(args.timeout) or args.timeout <= 0:
        result_value = result("config_error", "--timeout 必须是大于 0 的有限数字")
    else:
        result_value = checkin(args)

    if args.json:
        print(json.dumps(result_value.to_dict(), ensure_ascii=False, sort_keys=True))
    else:
        suffix = f"（连续登录 {result_value.streak} 天）" if result_value.streak is not None else ""
        print(f"v2ex: {result_value.status}: {result_value.message}{suffix}")

    return result_value.exit_code()


if __name__ == "__main__":
    sys.exit(main())
