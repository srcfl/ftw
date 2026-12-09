import hashlib
import importlib.util
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest


spec = importlib.util.spec_from_file_location("fix_candidate", Path(__file__).with_name("fix-candidate.py"))
fix = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fix)

GOOD_PATCH = """diff --git a/go/internal/mpc/plan.go b/go/internal/mpc/plan.go
index 1111111..2222222 100644
--- a/go/internal/mpc/plan.go
+++ b/go/internal/mpc/plan.go
@@ -1,3 +1,3 @@
-a
+b
diff --git a/go/internal/mpc/plan_fix_test.go b/go/internal/mpc/plan_fix_test.go
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/go/internal/mpc/plan_fix_test.go
@@ -0,0 +1 @@
+package mpc
"""


def change(path, mode=None):
    header = f"diff --git a/{path} b/{path}\n"
    if mode:
        header += f"new file mode {mode}\n"
    return header + f"--- a/{path}\n+++ b/{path}\n@@ -1 +1 @@\n-a\n+b\n"


class PatchTest(unittest.TestCase):
    def test_accepts_core_code_and_new_tests(self):
        self.assertEqual(fix.check_patch(GOOD_PATCH.encode()),
                         ["go/internal/mpc/plan.go", "go/internal/mpc/plan_fix_test.go"])

    def test_refuses_paths_that_run_in_ci_or_change_the_update_chain(self):
        for path in (".github/workflows/test.yml", "scripts/build-core.sh", "Makefile", "go/go.mod",
                     "go/protocol/go.sum", "go/go.work", "package.json", "state-schema.json",
                     "go/cmd/ftw-launcher/main.go", "go/internal/nativeupdate/fix.go",
                     "go/internal/selfupdate/fix.go", "go/cmd/ftw/native_update.go",
                     "optimizer/native/bundle/manifest.json", "drivers/sungrow.lua",
                     "contract/registry.yaml", "install.sh", "LICENSE"):
            with self.subTest(path=path), self.assertRaises(fix.Refused):
                fix.check_patch(change(path).encode())

    def test_refuses_renames_into_denied_paths(self):
        patch = ("diff --git a/go/x.go b/scripts/x.sh\nsimilarity index 100%\n"
                 "rename from go/x.go\nrename to scripts/x.sh\n")
        with self.assertRaises(fix.Refused):
            fix.check_patch(patch.encode())

    def test_refuses_binary_links_odd_names_and_size(self):
        for patch in (
            "diff --git a/web/a.png b/web/a.png\nGIT binary patch\nliteral 1\n",
            change("web/link", mode="120000"),
            'diff --git "a/web/a b" "b/web/a b"\n',
            change("go/../etc/passwd"),
            "not a patch\n",
            GOOD_PATCH + "+" + "x" * fix.MAX_PATCH_BYTES,
        ):
            with self.subTest(patch=patch[:40]), self.assertRaises(fix.Refused):
                fix.check_patch(patch.encode())

    def test_reads_cloud_fix_record(self):
        record = {"id": "a1b2c3d4", "base_tag": "v0.182.0-beta.1", "base_commit": "a" * 40,
                  "patch": GOOD_PATCH, "summary": "Fix the plan"}
        meta, patch = fix.read_fix_input(json.dumps(record).encode())
        self.assertEqual(meta["tag"], "v0.182.0-beta.1-fix.a1b2c3d4")
        self.assertEqual(patch, GOOD_PATCH.encode())
        for key, value in (("id", "UPPER"), ("base_tag", "main"), ("base_commit", "abc"), ("patch", None)):
            with self.subTest(key=key), self.assertRaises(fix.Refused):
                fix.read_fix_input(json.dumps({**record, key: value}).encode())


def write_archive(directory, tag, arch, schema=7, extra=None):
    path = Path(directory) / f"ftw-linux-{arch}.tar.gz"
    with tarfile.open(path, "w:gz") as archive:
        files = {"ftw": b"binary", "release-version.json":
                 json.dumps({"version": tag, "arch": arch, "state_schema": schema}).encode()}
        files.update(extra or {})
        for name, data in files.items():
            info = tarfile.TarInfo(name)
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    path.with_name(path.name + ".sha256").write_text(f"{digest}  {path.name}\n")
    return digest


class BuildTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.dir = Path(self.temp.name)
        self.tag = "v0.182.0-fix.a1b2c3d4"

    def test_verifies_both_archives(self):
        want = {arch: write_archive(self.dir, self.tag, arch) for arch in fix.ARCHES}
        self.assertEqual(fix.verify_build(self.dir, self.tag, 7), want)

    def test_refuses_wrong_identity_schema_checksum_and_entries(self):
        cases = (
            lambda: write_archive(self.dir, "v0.182.0", "arm64"),
            lambda: write_archive(self.dir, self.tag, "arm64", schema=8),
            lambda: write_archive(self.dir, self.tag, "arm64", extra={"../x": b"x"}),
            lambda: (write_archive(self.dir, self.tag, "arm64"),
                     (self.dir / "ftw-linux-arm64.tar.gz.sha256").write_text("0" * 64 + "  ftw-linux-arm64.tar.gz\n")),
        )
        for make in cases:
            write_archive(self.dir, self.tag, "amd64")
            make()
            with self.assertRaises(fix.Refused):
                fix.verify_build(self.dir, self.tag, 7)

    def test_summarizes_stage_logs(self):
        (self.dir / "stages.tsv").write_text("apply\t0\t1\ntest\t1\t90\n")
        (self.dir / "test.log").write_text("ok  \tgithub.com/srcfl/ftw/go/internal/a\t0.1s\n"
                                           "--- FAIL: TestPlan (0.00s)\nFAIL\tgithub.com/srcfl/ftw/go/internal/mpc\t0.2s\n")
        result = fix.summarize(self.dir)
        self.assertFalse(result["passed"])
        self.assertEqual(result["tests"]["go_packages_ok"], 1)
        self.assertEqual(result["tests"]["failed_tests"], ["TestPlan"])
        self.assertIn("--- FAIL: TestPlan", result["log_tail"])

    def test_a_build_cut_short_does_not_pass(self):
        (self.dir / "stages.tsv").write_text("apply\t0\t1\ntest\t0\t90\n")
        result = fix.summarize(self.dir)
        self.assertFalse(result["passed"])
        self.assertIn("stopped after test", result["log_tail"])
        self.assertFalse(fix.bounded_build({**result, "passed": True})["passed"])

    def test_report_bounds_untrusted_build_output(self):
        meta = {"id": "a1b2c3d4", "tag": self.tag, "base_tag": "v0.182.0", "base_commit": "a" * 40}
        stages = [{"name": name, "passed": True, "seconds": 3, "extra": "x"} for name in fix.STAGES]
        build = {"passed": True, "stages": stages,
                 "tests": {"go_packages_ok": 3, "failed_tests": [], "evil": "x"}, "log_tail": "y" * 100_000}
        published = {"sha256": {"amd64": "b" * 64, "arm64": "c" * 64}, "fix_commit": "d" * 40}
        result = fix.report(meta, "", build, published, "https://github.com/srcfl/ftw/actions/runs/1")
        self.assertEqual(result["state"], "published")
        self.assertEqual(result["sha256"]["arm64"], "c" * 64)
        self.assertNotIn("evil", result["tests"])
        self.assertLessEqual(len(result["log_tail"].encode()), fix.MAX_TAIL_BYTES)
        refused = fix.report(meta, "scripts/x: not allowed", None, None, "u")
        self.assertEqual(refused["state"], "refused")
        failed = fix.report(meta, "", {**build, "passed": False}, None, "u")
        self.assertEqual(failed["state"], "failed")


if __name__ == "__main__":
    unittest.main()
