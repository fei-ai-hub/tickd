#!/usr/bin/env python3
"""Update all current version declarations for a stable tickd release."""

import argparse
import re
import subprocess
import sys
from pathlib import Path

STABLE_VERSION_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
CURRENT_VERSION_RE = re.compile(r"(?m)^VERSION \?= (\d+)\.(\d+)\.(\d+)$")

ALLOWED_FILES = (
    "README.md",
    "AGENTS.md",
    "Dockerfile",
    "Makefile",
    "compose.yaml",
    "compose.dev.yaml",
    "docs/design.md",
)


def replace_exactly_one(content, pattern, replacement, label):
    matches = list(re.finditer(pattern, content))
    if len(matches) != 1:
        raise ValueError(
            f"{label}: expected exactly one declaration, found {len(matches)}"
        )
    match = matches[0]
    return content[: match.start()] + replacement + content[match.end() :]


def transform_file(relative_path, content, version, bare):
    if relative_path == "README.md":
        content = replace_exactly_one(
            content,
            r"当前版本：`\d+\.\d+\.\d+`",
            f"当前版本：`{bare}`",
            "README current version",
        )
        content = replace_exactly_one(
            content,
            r"镜像在 `compose\.yaml` 中固定为 `ghcr\.io/fei-ai-hub/tickd:v\d+\.\d+\.\d+`",
            f"镜像在 `compose.yaml` 中固定为 `ghcr.io/fei-ai-hub/tickd:{version}`",
            "README compose image version",
        )
        content = replace_exactly_one(
            content,
            r"docker pull ghcr\.io/fei-ai-hub/tickd:v\d+\.\d+\.\d+",
            f"docker pull ghcr.io/fei-ai-hub/tickd:{version}",
            "README docker pull example",
        )
    elif relative_path == "AGENTS.md":
        content = replace_exactly_one(
            content,
            r"- 版本：`v\d+\.\d+\.\d+`（应用版本 `\d+\.\d+\.\d+`）",
            f"- 版本：`{version}`（应用版本 `{bare}`）",
            "AGENTS version",
        )
    elif relative_path == "Dockerfile":
        content = replace_exactly_one(
            content,
            r"(?m)^ARG VERSION=\d+\.\d+\.\d+$",
            f"ARG VERSION={bare}",
            "Dockerfile ARG VERSION",
        )
    elif relative_path == "Makefile":
        content = replace_exactly_one(
            content,
            r"(?m)^VERSION \?= \d+\.\d+\.\d+$",
            f"VERSION ?= {bare}",
            "Makefile VERSION",
        )
    elif relative_path == "compose.yaml":
        content = replace_exactly_one(
            content,
            r"image: ghcr\.io/fei-ai-hub/tickd:v\d+\.\d+\.\d+",
            f"image: ghcr.io/fei-ai-hub/tickd:{version}",
            "compose image",
        )
    elif relative_path == "compose.dev.yaml":
        content = replace_exactly_one(
            content,
            r"image: tickd:\d+\.\d+\.\d+",
            f"image: tickd:{bare}",
            "compose.dev image",
        )
        content = replace_exactly_one(
            content,
            r'VERSION: "\d+\.\d+\.\d+"',
            f'VERSION: "{bare}"',
            "compose.dev VERSION",
        )
    elif relative_path == "docs/design.md":
        content = replace_exactly_one(
            content,
            r"\| 状态 \| v\d+\.\d+\.\d+ 已实现 \|",
            f"| 状态 | {version} 已实现 |",
            "design status",
        )
        content = replace_exactly_one(
            content,
            r"\| 版本 \| v\d+\.\d+\.\d+ \|",
            f"| 版本 | {version} |",
            "design version",
        )
        content = replace_exactly_one(
            content,
            r"image: ghcr\.io/fei-ai-hub/tickd:v\d+\.\d+\.\d+",
            f"image: ghcr.io/fei-ai-hub/tickd:{version}",
            "design compose image",
        )
    else:
        raise ValueError(f"unsupported version declaration file: {relative_path}")
    return content


def bump_version(root, version):
    match = STABLE_VERSION_RE.fullmatch(version)
    if not match:
        raise ValueError("version must be a stable semver tag vMAJOR.MINOR.PATCH")
    target_tuple = tuple(int(part) for part in match.groups())
    bare = version[1:]

    root = Path(root)
    makefile_path = root / "Makefile"
    try:
        makefile_content = makefile_path.read_text(encoding="utf-8")
    except OSError as exc:
        raise ValueError(f"read Makefile: {exc}") from exc
    current_matches = CURRENT_VERSION_RE.findall(makefile_content)
    if len(current_matches) != 1:
        raise ValueError(
            "Makefile: expected exactly one VERSION declaration, "
            f"found {len(current_matches)}"
        )
    current_tuple = tuple(int(part) for part in current_matches[0])
    current_label = "v" + ".".join(current_matches[0])
    if target_tuple <= current_tuple:
        raise ValueError(
            f"target version {version} must be greater than current version {current_label}"
        )

    original_contents = {}
    new_contents = {}
    for relative_path in ALLOWED_FILES:
        path = root / relative_path
        try:
            content = path.read_text(encoding="utf-8")
        except OSError as exc:
            raise ValueError(f"{relative_path}: read failed: {exc}") from exc
        original_contents[path] = content
        new_contents[path] = transform_file(relative_path, content, version, bare)

    changed = [
        relative_path
        for relative_path in ALLOWED_FILES
        if new_contents[root / relative_path] != original_contents[root / relative_path]
    ]
    if not changed:
        raise ValueError("no version declarations changed")

    written = []
    try:
        for relative_path in changed:
            path = root / relative_path
            path.write_text(new_contents[path], encoding="utf-8")
            written.append(path)
        validator = root / "scripts" / "check_release_version.py"
        result = subprocess.run(
            [
                sys.executable,
                str(validator),
                "--version",
                version,
                "--root",
                str(root),
            ],
            capture_output=True,
            text=True,
            check=False,
        )
        if result.returncode != 0:
            detail = (result.stderr or result.stdout).strip()
            raise ValueError(detail or "check_release_version.py failed")
    except Exception:
        for path in written:
            path.write_text(original_contents[path], encoding="utf-8")
        raise

    print(f"updated version {current_label} -> {version}")
    for relative_path in changed:
        print(f"  {relative_path}")
    return changed


def main():
    parser = argparse.ArgumentParser(description="Update current release version declarations")
    parser.add_argument("--version", required=True, help="target stable version, e.g. v0.10.0")
    parser.add_argument("--root", default=".", help="repository root")
    args = parser.parse_args()
    try:
        bump_version(args.root, args.version)
    except ValueError as exc:
        print(f"bump version failed: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
