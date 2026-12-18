"""Exercise artifact corruption and accidental source disclosure boundaries."""
import contextlib
import io
import json
from pathlib import Path
import shutil
import tempfile
import unittest
from unittest.mock import patch

import verify
from verify import HERE, verify_bundle, host_key


class BundleBoundaryTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name) / "bundle"
        shutil.copytree(HERE / "bundle", self.root)

    def test_unsupported_host_keeps_integrity_checks(self):
        with patch("verify.platform.system", return_value="Windows"), patch("verify.platform.machine", return_value="amd64"):
            self.assertIsNone(host_key())
            self.assertEqual(verify_bundle(self.root)["product"], "energyplan")

    def test_darwin_host_is_executable_when_bundled(self):
        with patch("verify.platform.system", return_value="Darwin"), patch("verify.platform.machine", return_value="arm64"):
            self.assertEqual(host_key(), "darwin-arm64")

    def test_valid_bundle(self):
        self.assertEqual(verify_bundle(self.root)["product"], "energyplan")

    def test_handshake_must_be_the_ftw_build(self):
        manifest = {"version": "0.10.0"}
        shake = {"protocol_version": 1, "forecast_protocol_version": 1, "version": "0.10.0"}
        verify.check_handshake(shake, manifest)  # a worker before the FTW build names none
        verify.check_handshake({**shake, "build": "ftw"}, manifest)
        with self.assertRaisesRegex(ValueError, "not the FTW build"):
            verify.check_handshake({**shake, "build": "internal"}, manifest)
        with self.assertRaisesRegex(ValueError, "pinned version"):
            verify.check_handshake({**shake, "version": "0.9.0", "build": "ftw"}, manifest)

    def test_platform_package_rejects_extra_platforms(self):
        with self.assertRaisesRegex(ValueError, "only its target platform"):
            verify_bundle(self.root, target="linux-arm64")

    def test_platform_package_rejects_unknown_target(self):
        with self.assertRaisesRegex(ValueError, "only its target platform"):
            verify_bundle(self.root, target="linux-riscv64")

    def test_linux_only_bundle(self):
        darwin = self.root / "ftw-solver-darwin-arm64"
        if darwin.exists():
            darwin.unlink()
        manifest = self.root / "manifest.json"
        data = json.loads(manifest.read_text())
        data["artifacts"].pop("darwin-arm64", None)
        data["files"].pop("ftw-solver-darwin-arm64", None)
        manifest.write_text(json.dumps(data))
        self.assertEqual(verify_bundle(self.root)["product"], "energyplan")

    def test_linux_only_bundle_skips_execution_on_darwin_host(self):
        self.test_linux_only_bundle()
        out = io.StringIO()
        with patch("verify.platform.system", return_value="Darwin"), \
                patch("verify.platform.machine", return_value="arm64"), \
                patch("verify.HERE", self.root.parent), patch("verify.check_public_tree"), \
                patch("verify.subprocess.run") as run, patch("sys.argv", ["verify.py"]), \
                contextlib.redirect_stdout(out):
            verify.main()
        run.assert_not_called()
        self.assertIn("execution skipped", out.getvalue())
        out = io.StringIO()
        with patch("verify.platform.system", return_value="Darwin"), \
                patch("verify.platform.machine", return_value="arm64"), \
                patch("verify.HERE", self.root.parent), patch("verify.check_public_tree"), \
                patch("sys.argv", ["verify.py", "--host-binary"]), contextlib.redirect_stdout(out):
            verify.main()
        self.assertEqual(out.getvalue(), "")

    def test_missing_required_linux_platform(self):
        (self.root / "ftw-solver-linux-amd64").unlink()
        manifest = self.root / "manifest.json"
        data = json.loads(manifest.read_text())
        del data["artifacts"]["linux-amd64"]
        del data["files"]["ftw-solver-linux-amd64"]
        manifest.write_text(json.dumps(data))
        with self.assertRaisesRegex(ValueError, "required platform"):
            verify_bundle(self.root)

    def test_modified_executable(self):
        file = self.root / "ftw-solver-linux-arm64"
        data = bytearray(file.read_bytes()); data[-1] ^= 1; file.write_bytes(data)
        with self.assertRaisesRegex(ValueError, "checksum mismatch"):
            verify_bundle(self.root)

    def test_unlisted_source(self):
        (self.root / "kernel.rs").write_text("private source")
        with self.assertRaisesRegex(ValueError, "Unlisted files"):
            verify_bundle(self.root)

    def test_added_source_in_manifest(self):
        manifest = self.root / "manifest.json"
        data = json.loads(manifest.read_text()); data["files"]["kernel.rs"] = {}
        manifest.write_text(json.dumps(data))
        with self.assertRaisesRegex(ValueError, "Unexpected or missing"):
            verify_bundle(self.root)

    def test_symlink_cannot_replace_binary(self):
        file = self.root / "ftw-solver-linux-arm64"
        file.unlink(); file.symlink_to(HERE / "bundle/ftw-solver-linux-arm64")
        with self.assertRaisesRegex(ValueError, "unsafe artifact"):
            verify_bundle(self.root)

    def test_missing_notice(self):
        (self.root / "LICENSE.txt").unlink()
        with self.assertRaisesRegex(ValueError, "Missing"):
            verify_bundle(self.root)


if __name__ == "__main__":
    unittest.main()
