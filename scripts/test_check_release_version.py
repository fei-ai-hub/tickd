import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from test_bump_version import make_fixture

SCRIPTS_DIR = Path(__file__).resolve().parent
CHECK_SCRIPT = SCRIPTS_DIR / "check_release_version.py"


def run_check(root: Path, version: str):
    return subprocess.run(
        [
            sys.executable,
            str(CHECK_SCRIPT),
            "--version",
            version,
            "--root",
            str(root),
        ],
        capture_output=True,
        text=True,
        check=False,
    )


class CheckReleaseVersionTest(unittest.TestCase):
    def test_passes_and_checks_readme_pull_and_design_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            make_fixture(root)
            result = run_check(root, "v0.9.0")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("(12 declarations)", result.stdout)

            readme = root / "README.md"
            original_readme = readme.read_text(encoding="utf-8")
            readme.write_text(
                original_readme.replace(
                    "docker pull ghcr.io/fei-ai-hub/tickd:v0.9.0", "docker pull"
                ),
                encoding="utf-8",
            )
            result = run_check(root, "v0.9.0")
            self.assertEqual(result.returncode, 1)
            self.assertIn("README.md", result.stderr)
            self.assertIn("docker pull", result.stderr)
            readme.write_text(original_readme, encoding="utf-8")

            design = root / "docs" / "design.md"
            original_design = design.read_text(encoding="utf-8")
            design.write_text(
                original_design.replace("| 状态 | v0.9.0 已实现 |", "| 状态 | v0.8.0 已实现 |"),
                encoding="utf-8",
            )
            result = run_check(root, "v0.9.0")
            self.assertEqual(result.returncode, 1)
            self.assertIn("docs/design.md", result.stderr)
            self.assertIn("| 状态 |", result.stderr)
            design.write_text(original_design, encoding="utf-8")

            self.assertEqual(run_check(root, "v0.9.0").returncode, 0)


if __name__ == "__main__":
    unittest.main()
