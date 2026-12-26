#!/usr/bin/env python3
"""Verify repository version declarations match a stable release tag.

Run against the commit the release tag points to. Any mismatch aborts release
and image publication so the tagged source, docs and build defaults stay
consistent with the image tag.
"""

import argparse
import re
import sys
from pathlib import Path

STABLE_VERSION_RE = re.compile(r"^v(\d+\.\d+\.\d+)$")

CHECKS = [
    ("README.md", "当前版本：`{bare}`"),
    ("README.md", "镜像在 `compose.yaml` 中固定为 `ghcr.io/fei-ai-hub/tickd:{version}`"),
    ("README.md", "docker pull ghcr.io/fei-ai-hub/tickd:{version}"),
    ("AGENTS.md", "- 版本：`{version}`（应用版本 `{bare}`）。"),
    ("Dockerfile", "ARG VERSION={bare}"),
    ("Makefile", "VERSION ?= {bare}"),
    ("compose.yaml", "image: ghcr.io/fei-ai-hub/tickd:{version}"),
    ("compose.dev.yaml", "image: tickd:{bare}"),
    ("compose.dev.yaml", 'VERSION: "{bare}"'),
    ("docs/design.md", "| 状态 | {version} 已实现 |"),
    ("docs/design.md", "| 版本 | {version} |"),
    ("docs/design.md", "image: ghcr.io/fei-ai-hub/tickd:{version}"),
]


def main():
    parser = argparse.ArgumentParser(description="Check release version declarations")
    parser.add_argument("--version", required=True, help="release tag, e.g. v0.6.1")
    parser.add_argument("--root", default=".", help="repository root")
    args = parser.parse_args()

    match = STABLE_VERSION_RE.match(args.version)
    if not match:
        print(
            f"version must be a stable semver tag vMAJOR.MINOR.PATCH: {args.version!r}",
            file=sys.stderr,
        )
        return 1
    bare = match.group(1)

    root = Path(args.root)
    errors = []
    for relative_path, template in CHECKS:
        expected = template.format(version=args.version, bare=bare)
        path = root / relative_path
        if not path.is_file():
            errors.append(f"{relative_path}: file not found")
            continue
        content = path.read_text(encoding="utf-8")
        if expected not in content:
            errors.append(f"{relative_path}: missing expected text: {expected}")
    if errors:
        print(
            f"release version check failed for {args.version}:",
            file=sys.stderr,
        )
        for error in errors:
            print(f"  - {error}", file=sys.stderr)
        return 1
    print(f"release version check passed for {args.version} ({len(CHECKS)} declarations)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
