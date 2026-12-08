import importlib.util
import unittest
from pathlib import Path


spec = importlib.util.spec_from_file_location(
    "verify_community_configuration", Path(__file__).with_name("verify-community-configuration.py")
)
verifier = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verifier)


class VerifierTests(unittest.TestCase):
    def test_requires_exact_released_source(self):
        tag = "v0.182.0-beta.1"
        revision = "a" * 40
        receipt = {
            "schema": 1, "tag": tag, "commit": revision, "channel": "beta",
            "sha256": {"amd64": "b" * 64, "arm64": "c" * 64},
        }
        verifier.released_source(receipt, tag, revision)
        for changes in (
            {"tag": "v0.182.0-beta.2"}, {"commit": "d" * 40},
            {"channel": "stable"}, {"sha256": {"amd64": "b" * 64}},
        ):
            with self.subTest(changes=changes):
                with self.assertRaises(verifier.VerificationError):
                    verifier.released_source(dict(receipt, **changes), tag, revision)

    def test_requires_each_expected_typed_result(self):
        result = {"troubleshooting": {"charger_connections": [{"status": "missing"}]}}
        self.assertEqual(verifier.binding(result, "missing"), "missing")
        with self.assertRaises(verifier.VerificationError):
            verifier.binding(result, "configured")
        for invalid in (
            {},
            {"troubleshooting": {"charger_connections": []}},
            {"troubleshooting": {"charger_connections": [{"status": "configured"}, {"status": "missing"}]}},
        ):
            with self.subTest(invalid=invalid):
                with self.assertRaises(verifier.VerificationError):
                    verifier.binding(invalid, "configured")


if __name__ == "__main__":
    unittest.main()
