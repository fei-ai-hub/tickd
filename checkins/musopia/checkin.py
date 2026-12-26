#!/usr/bin/env python3
"""Musopia（音乐乌托邦）每日签到。

只依赖 Python 3 标准库。凭据优先级：
  1. --cookie-file
  2. MUSOPIA_COOKIE
  3. MUSOPIA_COOKIE_FILE

Musopia 使用 NexusPHP，GET /attendance.php 本身就会触发当日签到；因此
--dry-run 只校验 Cookie 和配置，不会请求签到页。

退出码：
  0 签到成功或今日已签到
  1 网络/页面/服务端错误（可重试）
  2 配置错误或 Cookie 失效
  3 验证码、Cloudflare/风控拦截，需要人工处理
"""

from __future__ import annotations

import argparse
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
from html.parser import HTMLParser
from pathlib import Path

BASE_URL = "https://www.musopia.vip"
ATTENDANCE_URL = BASE_URL + "/attendance.php"
DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) "
    "Chrome/134.0.0.0 Safari/537.36"
)

ZERO_WIDTH_CHARS = "\ufeff\u200b\u200c\u200d\u2060"

ALREADY_MARKERS = (
    "您今天已经签到过了",
    "今天已经签到过",
    "今日已签到",
    "今天已经签到",
    "已经签到过",
    "已完成签到",
)
SUCCESS_MARKERS = (
    "签到成功",
    "本次签到获得",
    "签到获得",
)
LOGIN_MARKERS = (
    "未登录",
    "请先登录",
    "该页面必须在登录后才能访问",
    "登录已失效",
    "需要登录",
    "not logged in",
    "please login",
)
NOT_AVAILABLE_MARKERS = (
    "签到已关闭",
    "签到暂未开放",
    "未到签到时间",
)

CHECKIN_COUNT_PATTERN = re.compile(r"第\s*(\d+)\s*次签到")
STREAK_PATTERN = re.compile(r"连续签到\s*(\d+)\s*天")
GAIN_PATTERN = re.compile(r"签到获得\s*(\d+)\s*个?\s*魔力值")

BLOCKED_MARKERS = (
    "cf-turnstile",
    "g-recaptcha",
    "h-captcha",
    "recaptcha",
    "turnstile",
    "imagehash",
    "imagestring",
    "image.php?action=regimage",
    "验证码",
    "人机验证",
    "图片代码无效",
    "请完成安全验证",
    "雷池",
)
CLOUDFLARE_MARKERS = (
    "just a moment",
    "challenge-platform",
    "cf-chl",
    "attention required! | cloudflare",
)


@dataclass
class CheckinResult:
    status: str
    message: str
    streak: int | None = None
    gain: int | None = None
    checkin_count: int | None = None
    http_status: int | None = None
    checked_at: str = ""

    def to_dict(self) -> dict[str, object]:
        return asdict(self)

    def exit_code(self) -> int:
        if self.status in ("success", "already", "would_checkin"):
            return 0
        if self.status in ("cookie_invalid", "config_error"):
            return 2
        if self.status in ("blocked", "not_available"):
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
        headers: dict[str, str] | None = None,
        body: str = "",
    ) -> None:
        super().__init__(message)
        self.status = status
        self.headers = headers or {}
        self.body = body


class NoRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Refuse redirects so a manually supplied Cookie is never forwarded."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise urllib.error.HTTPError(
            req.full_url, code, "redirect refused", headers, fp
        )


class _PageTextParser(HTMLParser):
    def __init__(self) -> None:
        super().__init__(convert_charrefs=True)
        self._skip = 0
        self._in_title = False
        self.title_parts: list[str] = []
        self.parts: list[str] = []

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        tag = tag.lower()
        if tag in ("script", "style", "noscript"):
            self._skip += 1
        elif tag == "title":
            self._in_title = True
        elif tag in ("br", "p", "div", "tr", "li", "h1", "h2", "h3", "td", "th"):
            self.parts.append(" ")

    def handle_endtag(self, tag: str) -> None:
        tag = tag.lower()
        if tag in ("script", "style", "noscript") and self._skip > 0:
            self._skip -= 1
        elif tag == "title":
            self._in_title = False
        elif tag in ("p", "div", "tr", "li", "h1", "h2", "h3", "td", "th"):
            self.parts.append(" ")

    def handle_data(self, data: str) -> None:
        if self._in_title:
            self.title_parts.append(data)
        if self._skip == 0:
            self.parts.append(data)


def extract_page_text(html: str) -> tuple[str, str]:
    parser = _PageTextParser()
    try:
        parser.feed(html)
        parser.close()
    except Exception:
        pass
    title = " ".join("".join(parser.title_parts).split())
    text = " ".join("".join(parser.parts).split())
    return title, text


def normalize_headers(headers: dict[str, str] | None) -> dict[str, str]:
    if not headers:
        return {}
    return {str(key).lower(): str(value) for key, value in headers.items()}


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
    if text.startswith("MUSOPIA_COOKIE="):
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
            raw = Path(args.cookie_file).read_text(encoding="utf-8-sig")
        except OSError as exc:
            raise ConfigError(f"无法读取 Cookie 文件 {args.cookie_file}: {exc}") from exc
    elif os.environ.get("MUSOPIA_COOKIE"):
        source = "MUSOPIA_COOKIE"
        raw = os.environ["MUSOPIA_COOKIE"]
    elif os.environ.get("MUSOPIA_COOKIE_FILE"):
        source = os.environ["MUSOPIA_COOKIE_FILE"]
        try:
            raw = Path(source).read_text(encoding="utf-8-sig")
        except OSError as exc:
            raise ConfigError(f"无法读取 Cookie 文件 {source}: {exc}") from exc
    else:
        raise ConfigError("缺少 MUSOPIA_COOKIE、MUSOPIA_COOKIE_FILE 或 --cookie-file")

    cookies = parse_cookie_header(raw)
    if not cookies:
        raise ConfigError(f"没有从 {source} 解析到有效 Cookie")
    return cookie_header(cookies)


def user_agent() -> str:
    raw = os.environ.get("MUSOPIA_USER_AGENT", "")
    if any(ord(char) < 32 or ord(char) == 127 for char in raw):
        raise ConfigError("MUSOPIA_USER_AGENT 不能包含换行或控制字符")
    return raw.strip() or DEFAULT_USER_AGENT


def validate_config(args: argparse.Namespace) -> None:
    if not math.isfinite(args.timeout) or args.timeout <= 0:
        raise ConfigError("--timeout 必须是大于 0 的有限数字")
    user_agent()


def result(
    status: str,
    message: str,
    *,
    streak: int | None = None,
    gain: int | None = None,
    checkin_count: int | None = None,
    http_status: int | None = None,
) -> CheckinResult:
    return CheckinResult(
        status=status,
        message=message,
        streak=streak,
        gain=gain,
        checkin_count=checkin_count,
        http_status=http_status,
        checked_at=datetime.now(timezone.utc).isoformat(),
    )


def fetch(cookie: str, timeout: float, agent: str) -> tuple[int, dict[str, str], str]:
    headers = {
        "User-Agent": agent,
        "Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
        "Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8",
        "Accept-Encoding": "identity",
        "Cache-Control": "no-cache",
        "Pragma": "no-cache",
        "Referer": BASE_URL + "/index.php",
        "Cookie": cookie,
    }
    request = urllib.request.Request(ATTENDANCE_URL, headers=headers, method="GET")
    opener = urllib.request.build_opener(NoRedirectHandler)
    try:
        with opener.open(request, timeout=timeout) as response:
            body = response.read().decode("utf-8", "replace")
            return (
                response.status,
                normalize_headers(dict(response.headers.items())),
                body,
            )
    except urllib.error.HTTPError as exc:
        try:
            body = exc.read().decode("utf-8", "replace")
        except Exception:
            body = ""
        raise FetchError(
            f"HTTP {exc.code}",
            status=exc.code,
            headers=normalize_headers(dict(exc.headers.items())) if exc.headers else {},
            body=body,
        ) from exc
    except ValueError as exc:
        raise FetchError(f"请求配置无效：{exc}") from exc
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise FetchError(f"网络错误：{exc}") from exc


def is_cloudflare_challenge(
    status: int | None, headers: dict[str, str], body: str
) -> bool:
    if headers.get("cf-mitigated", "").strip():
        return True
    lower = body[:12000].lower()
    if not any(marker in lower for marker in CLOUDFLARE_MARKERS):
        return False
    return status in (None, 403, 429, 503) or "just a moment" in lower


def is_login_page(title: str, text: str, body: str) -> bool:
    lower_title = title.lower()
    if "登录" in title or "login" in lower_title or "sign in" in lower_title:
        return True
    lower_text = text.lower()
    if any(marker in lower_text for marker in LOGIN_MARKERS):
        return True
    lower_body = body[:12000].lower()
    return (
        "takelogin.php" in lower_body
        or 'id="login-form"' in lower_body
        or "id='login-form'" in lower_body
    )


def requires_human_verification(body: str) -> bool:
    lower = body[:12000].lower()
    return any(marker in lower for marker in BLOCKED_MARKERS)


def parse_int(pattern: re.Pattern[str], text: str) -> int | None:
    match = pattern.search(text)
    if not match:
        return None
    try:
        return int(match.group(1))
    except ValueError:
        return None


def classify_response(
    status: int, headers: dict[str, str], body: str
) -> CheckinResult:
    normalized_headers = normalize_headers(headers)
    title, text = extract_page_text(body)

    if is_cloudflare_challenge(status, normalized_headers, body):
        return result(
            "blocked",
            "Musopia 返回 Cloudflare 挑战页；需要浏览器验证或更换出口",
            http_status=status,
        )

    if status >= 400:
        if status == 401:
            return result(
                "cookie_invalid",
                "Musopia 返回 HTTP 401，Cookie 可能失效",
                http_status=status,
            )
        if status in (403, 429):
            return result(
                "blocked",
                f"Musopia 返回 HTTP {status}，请求被站点风控拦截",
                http_status=status,
            )
        return result("error", f"Musopia 返回 HTTP {status}", http_status=status)

    if is_login_page(title, text, body):
        return result(
            "cookie_invalid",
            "Cookie 已失效，需要重新登录音乐乌托邦",
            http_status=status,
        )

    if requires_human_verification(body):
        return result(
            "blocked",
            "签到页要求验证码或人机验证，请在浏览器中手动签到",
            http_status=status,
        )

    checkin_count = parse_int(CHECKIN_COUNT_PATTERN, text)
    streak = parse_int(STREAK_PATTERN, text)
    gain = parse_int(GAIN_PATTERN, text)

    if any(marker in text for marker in ALREADY_MARKERS):
        message = "今日已签到"
        if streak is not None:
            message += f"，已连续签到 {streak} 天"
        return result(
            "already",
            message,
            streak=streak,
            checkin_count=checkin_count,
            http_status=status,
        )

    if any(marker in text for marker in SUCCESS_MARKERS):
        parts: list[str] = []
        if checkin_count is not None:
            parts.append(f"这是您的第 {checkin_count} 次签到")
        if streak is not None:
            parts.append(f"已连续签到 {streak} 天")
        if gain is not None:
            parts.append(f"本次签到获得 {gain} 个魔力值")
        message = "签到成功"
        if parts:
            message += "：" + "，".join(parts)
        return result(
            "success",
            message,
            streak=streak,
            gain=gain,
            checkin_count=checkin_count,
            http_status=status,
        )

    if any(marker in text for marker in NOT_AVAILABLE_MARKERS):
        return result(
            "not_available",
            "站点当前未开放签到",
            http_status=status,
        )

    page_label = title[:80] if title else "未知页面"
    return result(
        "error",
        f"未识别到签到结果（页面：{page_label}），页面结构可能变化",
        http_status=status,
    )


def classify_fetch_error(exc: FetchError) -> CheckinResult:
    headers = normalize_headers(exc.headers)
    status = exc.status

    if status in (301, 302, 303, 307, 308):
        location = headers.get("location", "").strip()
        if not location:
            return result(
                "error",
                f"HTTP {status} 重定向缺少 Location",
                http_status=status,
            )
        target = urllib.parse.urljoin(ATTENDANCE_URL, location)
        parsed = urllib.parse.urlparse(target)
        base = urllib.parse.urlparse(BASE_URL)
        if parsed.scheme != base.scheme or parsed.netloc != base.netloc:
            return result(
                "error",
                "签到页重定向到站外地址，已拒绝携带 Cookie 跟随",
                http_status=status,
            )
        path = parsed.path.lower().rstrip("/")
        if path in ("/login.php", "/login"):
            return result(
                "cookie_invalid",
                "访问签到页被重定向到登录页，Cookie 已失效",
                http_status=status,
            )
        return result(
            "error",
            f"HTTP {status} 重定向到未预期地址",
            http_status=status,
        )

    if is_cloudflare_challenge(status, headers, exc.body):
        return result(
            "blocked",
            "Musopia 返回 Cloudflare 挑战页；需要浏览器验证或更换出口",
            http_status=status,
        )

    if status == 401:
        return result(
            "cookie_invalid",
            "Musopia 返回 HTTP 401，Cookie 可能失效",
            http_status=status,
        )
    if status in (403, 429):
        return result(
            "blocked",
            f"Musopia 返回 HTTP {status}，请求被站点风控拦截",
            http_status=status,
        )
    return result("error", str(exc), http_status=status)


def checkin(args: argparse.Namespace) -> CheckinResult:
    try:
        validate_config(args)
        cookie = load_cookie(args)
        agent = user_agent()
    except ConfigError as exc:
        return result("config_error", str(exc))

    if args.dry_run:
        return result(
            "would_checkin",
            "配置有效；dry-run 不请求 Musopia 签到页，实际运行将 GET attendance.php",
        )

    try:
        status, headers, body = fetch(cookie, args.timeout, agent)
    except FetchError as exc:
        return classify_fetch_error(exc)

    return classify_response(status, headers, body)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Musopia（音乐乌托邦）每日签到")
    parser.add_argument("--cookie-file", help="包含浏览器原始 Cookie 请求头的文件")
    parser.add_argument("--timeout", type=float, default=30.0, help="HTTP 超时秒数")
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="只校验配置，不请求签到页（GET 签到页会实际签到）",
    )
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
        suffix = (
            f"（连续签到 {result_value.streak} 天）"
            if result_value.streak is not None
            else ""
        )
        print(f"musopia: {result_value.status}: {result_value.message}{suffix}")

    return result_value.exit_code()


if __name__ == "__main__":
    sys.exit(main())
