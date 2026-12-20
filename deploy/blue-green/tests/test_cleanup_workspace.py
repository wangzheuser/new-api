import os
import subprocess
import tempfile
import time
import unittest
from pathlib import Path


GIT_BASH = r"C:\Program Files\Git\bin\bash.exe"
SCRIPT = Path(__file__).resolve().parents[1] / "cleanup-workspace.sh"


def bash_path(path):
    value = Path(path).resolve().as_posix()
    return f"/{value[0].lower()}{value[2:]}" if len(value) > 1 and value[1] == ":" else value


class WorkspaceCleanupTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        (self.root / ".local-tests" / "build-temp").mkdir(parents=True)
        (self.root / ".local-tests" / "build-input").mkdir(parents=True)

    def run_cleanup(self, mode="--dry-run", age=24):
        return subprocess.run(
            [GIT_BASH, bash_path(SCRIPT), "--root", bash_path(self.root), "--min-age-hours", str(age), mode],
            text=True,
            capture_output=True,
            check=False,
        )

    def test_dry_run_only_lists_stale_managed_directories(self):
        stale = self.root / ".deploy-staging-old"
        stale.mkdir()
        recent = self.root / ".local-tests" / "build-temp" / "recent"
        recent.mkdir()
        old = self.root / ".local-tests" / "build-input" / "old"
        old.mkdir()
        old_time = time.time() - 48 * 3600
        os.utime(stale, (old_time, old_time))
        os.utime(old, (old_time, old_time))

        result = self.run_cleanup()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(bash_path(stale), result.stdout)
        self.assertIn(bash_path(old), result.stdout)
        self.assertNotIn(bash_path(recent), result.stdout)
        self.assertTrue(stale.exists())
        self.assertTrue(old.exists())

    def test_execute_preserves_artifacts_and_release_directories(self):
        stale = self.root / ".deploy-staging-old"
        stale.mkdir()
        old = self.root / ".local-tests" / "build-temp" / "old"
        old.mkdir()
        artifact = self.root / "artifacts" / "keep"
        artifact.mkdir(parents=True)
        release = self.root / "release-old"
        release.mkdir()
        old_time = time.time() - 48 * 3600
        for path in (stale, old):
            os.utime(path, (old_time, old_time))

        result = self.run_cleanup("--execute")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(stale.exists())
        self.assertFalse(old.exists())
        self.assertTrue(artifact.exists())
        self.assertTrue(release.exists())


if __name__ == "__main__":
    unittest.main()
