"""Verify the permission helper without running any proposed command."""

import json
from pathlib import Path
import subprocess
import tempfile
import unittest


HELPER = Path(__file__).resolve().with_name("codex-permissions.sh")
ACTION_PREFIXES = {
    "test": ("codex-go-test.sh",),
    "lint": ("codex-go-lint.sh",),
    "generate": ("codex-make.sh", "generate"),
    "manifests": ("codex-make.sh", "manifests"),
    "push": ("codex-safe-git.sh", "push"),
    "cherry-pick": ("codex-safe-git.sh", "cherry-pick"),
}


class PermissionHelperTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.wrappers = self.root / 'scripts "quoted" \\ $(touch expanded)'
        self.wrappers.mkdir()
        for wrapper in {"codex-validation-common.sh", *(p[0] for p in ACTION_PREFIXES.values())}:
            path = self.wrappers / wrapper
            path.write_text("#!/usr/bin/env bash\ntouch executed\nexit 99\n")
            path.chmod(0o755)

    def call_helper(self, *arguments):
        result = subprocess.run(
            [str(HELPER), *arguments], cwd=self.root, capture_output=True, text=True, check=False
        )
        self.assertFalse((self.root / "executed").exists(), "helper executed wrapper code")
        self.assertFalse((self.root / "expanded").exists(), "helper evaluated path as shell code")
        return result

    def test_proposals_are_exact_and_read_only(self):
        for action, (wrapper, *arguments) in ACTION_PREFIXES.items():
            with self.subTest(action=action):
                result = self.call_helper(action, "--wrapper-dir", str(self.wrappers))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(
                    json.loads(result.stdout.splitlines()[0]),
                    {"prefix_rule": [str(self.wrappers / wrapper), *arguments]},
                )

    def test_rejects_arguments_outside_the_catalog(self):
        for arguments in (
            (),
            ("bash",),
            ("push", "--force"),
            ("test", "./pkg/..."),
            ("test", "--wrapper-dir", "relative"),
            ("list", "push"),
            ("push; touch expanded",),
            ("push", "--wrapper-dir", str(self.wrappers), "main"),
        ):
            with self.subTest(arguments=arguments):
                result = self.call_helper(*arguments)
                self.assertEqual(result.returncode, 2)
                self.assertEqual(result.stdout, "")

    def test_requires_installed_wrappers_and_companions(self):
        missing = self.call_helper("test", "--wrapper-dir", str(self.root))
        self.assertEqual(missing.returncode, 2)
        self.assertIn("executable wrapper", missing.stderr)
        (self.wrappers / "codex-make.sh").chmod(0o644)
        lint = self.call_helper("lint", "--wrapper-dir", str(self.wrappers))
        self.assertEqual(lint.returncode, 2)
        self.assertIn("companion codex-make.sh", lint.stderr)
        (self.wrappers / "codex-validation-common.sh").unlink()
        test = self.call_helper("test", "--wrapper-dir", str(self.wrappers))
        self.assertEqual(test.returncode, 2)
        self.assertIn("companion codex-validation-common.sh", test.stderr)

    def test_rejects_trailing_newline_in_resolved_path(self):
        target = self.root / "wrappers\n"
        clean = self.root / "wrappers"
        target.mkdir()
        clean.mkdir()
        (target / "codex-safe-git.sh").symlink_to(self.wrappers / "codex-safe-git.sh")
        (clean / "codex-safe-git.sh").symlink_to(self.wrappers / "codex-safe-git.sh")
        alias = self.root / "alias"
        alias.symlink_to(target, target_is_directory=True)
        result = self.call_helper("push", "--wrapper-dir", str(alias))
        self.assertEqual(result.returncode, 2)
        self.assertEqual(result.stdout, "")
        self.assertIn("control characters", result.stderr)

    def test_catalog_can_be_read_without_installed_wrappers(self):
        result = self.call_helper("list")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([line.split()[0] for line in result.stdout.splitlines()], list(ACTION_PREFIXES))


if __name__ == "__main__":
    unittest.main()
