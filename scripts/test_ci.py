"""Regression checks for cross-platform release preparation."""
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]


class CITests(unittest.TestCase):
    def test_windows_checkout_preserves_lf(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            subprocess.run(["git", "init", "-q", directory], check=True)
            (root / ".gitattributes").write_bytes((ROOT / ".gitattributes").read_bytes())
            content = b"package example\n\nfunc Example() {}\n"
            (root / "example.go").write_bytes(content)
            subprocess.run(["git", "-C", directory, "-c", "core.autocrlf=true", "add", "."], check=True, capture_output=True)
            (root / "example.go").unlink()
            subprocess.run(["git", "-C", directory, "-c", "core.autocrlf=true", "checkout-index", "-f", "example.go"], check=True)
            self.assertEqual((root / "example.go").read_bytes(), content)


if __name__ == "__main__":
    unittest.main()
