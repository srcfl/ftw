import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("core_repair_issue", Path(__file__).with_name("core-repair-issue.py"))
issue = importlib.util.module_from_spec(spec)
spec.loader.exec_module(issue)


class CoreRepairIssueTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.receipt = self.root / "receipt.json"
        self.patch = self.root / "fix.diff"
        self.patch.write_text("diff --git a/go/internal/example.go b/go/internal/example.go\n+// literal ```\n")
        self.description = self.root / "description.md"
        self.description.write_text("The rate was wrong.\n\nExpected the requested rate.\n\nReproduces with the example site.")
        self.record = {
            "schema": 1, "base_commit": "1" * 40, "base_archive_sha256": "2" * 64,
            "patch_sha256": issue.digest(self.patch.read_bytes()), "candidate_sha256": "3" * 64,
            "image_id": "sha256:" + "4" * 64, "suite": "core", "stage": "complete", "status": "passed", "exit_code": 0,
            "binary_startup_check": "passed",
            "private_logs": "device serial and raw output",
        }
        self.write_receipt()

    def write_receipt(self):
        self.receipt.write_text(json.dumps(self.record))

    def prepare(self):
        return issue.prepare(self.receipt, self.patch, "Keep the requested rate", self.description)

    def test_preview_includes_only_reviewed_text_and_passing_proof(self):
        title, body, fingerprint, _ = self.prepare()
        self.assertEqual(title, "[Core] Keep the requested rate")
        self.assertNotIn("device serial", body)
        self.assertIn("````diff\n", body)
        self.assertIn(self.record["candidate_sha256"], body)
        self.assertEqual(len(fingerprint), 64)

    def test_refuses_a_failed_run_or_a_different_patch(self):
        self.record["status"] = "failed"
        self.write_receipt()
        with self.assertRaisesRegex(issue.ReportError, "passing build and test"):
            self.prepare()
        self.record["status"] = "passed"
        self.write_receipt()
        self.patch.write_text("diff --git a/go/internal/example.go b/go/internal/example.go\n+// different fix\n")
        with self.assertRaisesRegex(issue.ReportError, "does not match"):
            self.prepare()

    def test_previews_a_tested_unified_diff(self):
        patch = "--- a/go/example.go\n+++ b/go/example.go\n@@ -1 +1 @@\n-old\n+new\n"
        self.patch.write_text(patch)
        self.record["patch_sha256"] = issue.digest(self.patch.read_bytes())
        self.write_receipt()
        _, body, _, _ = self.prepare()
        self.assertIn(patch, body)

    def test_requires_a_binary_startup_check(self):
        self.record["binary_startup_check"] = "failed"
        self.write_receipt()
        with self.assertRaisesRegex(issue.ReportError, "binary startup check did not pass"):
            self.prepare()

    def test_oversized_patch_keeps_the_receipt_and_digest(self):
        self.patch.write_text("diff --git a/example.go b/example.go\n+" + "a" * 70_000)
        self.record["patch_sha256"] = issue.digest(self.patch.read_bytes())
        self.write_receipt()
        _, body, _, _ = self.prepare()
        self.assertIn(self.record["patch_sha256"], body)
        self.assertIn("exceeds the issue size limit", body)
        self.assertLess(len(body.encode()), issue.MAX_BODY)

    def test_publish_requires_exact_approval_and_reuses_confirmed_issue(self):
        title, body, fingerprint, key = self.prepare()
        calls = []
        url = "https://github.com/srcfl/ftw/issues/123"

        def gh(args, **opts):
            calls.append(args[:5])
            if args[1:3] == ["auth", "status"]:
                return subprocess.CompletedProcess(args, 0, "", "")
            if args[1:3] == ["issue", "list"]:
                return subprocess.CompletedProcess(args, 0, "[]", "")
            self.assertEqual(args[:5], ["gh", "issue", "create", "--repo", "github.com/srcfl/ftw"])
            self.assertEqual(Path(args[-1]).read_text(), body)
            return subprocess.CompletedProcess(args, 0, url + "\n", "")

        with self.assertRaisesRegex(issue.ReportError, "approval does not match"):
            issue.submit(title, body, fingerprint, key, "other", self.receipt, run=gh)
        self.assertEqual(calls, [])
        self.assertEqual(issue.submit(title, body, fingerprint, key, fingerprint, self.receipt, run=gh), url)
        self.assertEqual(issue.submit(title, body, fingerprint, key, fingerprint, self.receipt, run=gh), url)
        self.assertEqual(len(calls), 3)

    def test_existing_public_repair_is_reused_on_another_machine(self):
        title, body, fingerprint, key = self.prepare()
        url = "https://github.com/srcfl/ftw/issues/123"

        def gh(args, **opts):
            if args[1:3] == ["auth", "status"]:
                return subprocess.CompletedProcess(args, 0, "", "")
            self.assertEqual(args[:5], ["gh", "issue", "list", "--repo", "github.com/srcfl/ftw"])
            return subprocess.CompletedProcess(args, 0, json.dumps([{"body": body, "url": url}]), "")

        self.assertEqual(issue.submit(title, body, fingerprint, key, fingerprint, self.receipt, run=gh), url)

    def test_timeout_preserves_unknown_result_instead_of_reposting(self):
        title, body, fingerprint, key = self.prepare()
        calls = []

        def gh(args, **opts):
            calls.append(args)
            if args[1] == "auth":
                return subprocess.CompletedProcess(args, 0, "", "")
            if args[1:3] == ["issue", "list"]:
                return subprocess.CompletedProcess(args, 0, "[]", "")
            raise subprocess.TimeoutExpired(args, timeout=1)

        with self.assertRaisesRegex(issue.ReportError, "did not answer in time"):
            issue.submit(title, body, fingerprint, key, fingerprint, self.receipt, run=gh)
        with self.assertRaisesRegex(issue.ReportError, "already attempted"):
            issue.submit(title, body, fingerprint, key, fingerprint, self.receipt, run=gh)
        self.assertEqual(sum(call[1:3] == ["issue", "create"] for call in calls), 1)


if __name__ == "__main__":
    unittest.main()
