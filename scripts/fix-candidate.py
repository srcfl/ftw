#!/usr/bin/env python3
"""Checks for the Core fix workflow (.github/workflows/core-fix-candidate.yml).

The workflow builds a patch an owner's assistant wrote. This helper runs only
from the workflow's own trusted checkout. It reads patches, archives and logs
as data and never executes them.

  fix-candidate.py input FIX_JSON OUT_DIR      check Cloud's fix and write the patch
  fix-candidate.py check-patch PATCH           refuse paths a fix may not touch
  fix-candidate.py summarize STAGES_DIR OUT    the build job's bounded result
  fix-candidate.py verify-build DIR TAG SCHEMA check archives without running them
  fix-candidate.py report ...                  the result Cloud receives
"""

import argparse
import hashlib
import json
import re
import sys
import tarfile
from pathlib import Path

MAX_PATCH_BYTES = 128 << 10
MAX_ARCHIVE_BYTES = 1 << 30  # nativeupdate.maxArchiveBytes
MAX_TAIL_BYTES = 16 << 10
MAX_FAILED_TESTS = 20
ARCHES = ("amd64", "arm64")
STAGES = ("apply", "test", "build", "package")  # the build job's stages, in order

RELEASE_TAG = re.compile(r"^v[0-9]+\.[0-9]+\.[0-9]+(?:-beta\.[0-9]+)?$")
FIX_ID = re.compile(r"^[0-9a-z]{6,32}$")
COMMIT = re.compile(r"^[0-9a-f]{40}$")
DIGEST = re.compile(r"^[0-9a-f]{64}$")
SAFE_PATH = re.compile(r"^[A-Za-z0-9._/@+-]+$")

# Paths a fix may not change, with the reason the refusal gives. A fix runs
# Core code on the owner's box for a short trial. It does not change how the
# box builds, installs, updates or falls back, nor what data it stores.
DENIED = (
    (".github/", "CI workflows and their scripts run with publish rights"),
    ("scripts/", "build, package, release and install scripts run in CI"),
    ("Makefile", "the build runs it"),
    ("go.mod", "new or changed Go modules need human review"),
    ("go.sum", "new or changed Go modules need human review"),
    ("go.work", "new or changed Go modules need human review"),
    ("package.json", "Node packages need human review"),
    ("package-lock.json", "Node packages need human review"),
    ("state-schema.json", "a fix cannot change stored data; the release before it must read it again"),
    ("go/cmd/ftw-launcher/", "the launcher's fallback is what makes a trial safe"),
    ("go/internal/nativeupdate/", "the update chain ends the trial and falls back"),
    ("go/internal/selfupdate/", "the update chain ends the trial and falls back"),
    ("go/cmd/ftw/native_update.go", "the update chain ends the trial and falls back"),
    ("optimizer/native/", "compiled Energyplan workers come only from the Energyplan release"),
    ("drivers/", "bundled drivers are a pinned snapshot; fix drivers in srcfl/device-drivers"),
    ("contract/", "shared names need paired changes in the clients"),
    ("install.sh", "install-time files do not change in a trial"),
    ("deploy/", "install-time files do not change in a trial"),
    ("LICENSE", "license files change only by hand"),
    ("NOTICE", "license files change only by hand"),
    ("LICENSING.md", "license files change only by hand"),
    ("THIRD-PARTY-NOTICES.txt", "license files change only by hand"),
)


class Refused(Exception):
    pass


def denied_reason(path):
    name = path.rsplit("/", 1)[-1]
    for rule, reason in DENIED:
        if rule.endswith("/"):
            if path.startswith(rule):
                return reason
        elif rule in ("go.mod", "go.sum", "go.work", "package.json", "package-lock.json"):
            if name == rule or name.startswith(rule + "."):
                return reason
        elif path == rule or path.startswith(rule):
            return reason
    return None


def check_path(path):
    if (not path or len(path) > 200 or not SAFE_PATH.match(path) or path.startswith("/")
            or any(part in ("", ".", "..", ".git") for part in path.split("/"))):
        raise Refused(f"unsafe path in patch: {path[:80]!r}")
    reason = denied_reason(path)
    if reason:
        raise Refused(f"{path}: {reason}")


def check_patch(data):
    """Return the files a git patch changes, or raise Refused."""
    if len(data) > MAX_PATCH_BYTES:
        raise Refused(f"patch is {len(data)} bytes; the limit is {MAX_PATCH_BYTES}")
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError:
        raise Refused("patch is not UTF-8 text") from None
    if "\x00" in text:
        raise Refused("patch is not text")
    files = []
    seen_diff = False
    for line in text.splitlines():
        if line.startswith("diff --git "):
            seen_diff = True
            match = re.match(r"^diff --git a/(\S+) b/(\S+)$", line)
            if not match:
                raise Refused("patch has a quoted or unusual file name")
            for path in match.groups():
                check_path(path)
            if match.group(2) not in files:
                files.append(match.group(2))
        elif line.startswith(("rename from ", "rename to ", "copy from ", "copy to ")):
            check_path(line.split(" ", 2)[2])
        elif line.startswith(("--- ", "+++ ")) and seen_diff:
            target = line[4:]
            if target != "/dev/null":
                if not target.startswith(("a/", "b/")):
                    raise Refused("patch file header has no a/ or b/ prefix")
                check_path(target[2:])
        elif line.startswith(("GIT binary patch", "Binary files ")):
            raise Refused("binary changes are not accepted")
        elif re.match(r"^(new file mode|deleted file mode|old mode|new mode) ", line):
            mode = line.rsplit(" ", 1)[-1]
            if mode not in ("100644", "100755"):
                raise Refused(f"file mode {mode} is not accepted (links and submodules)")
    if not seen_diff or not files:
        raise Refused("not a git patch: no 'diff --git' header")
    return files


def read_fix_input(data):
    """Validate the fix record Cloud serves to CI."""
    try:
        fix = json.loads(data)
    except ValueError:
        raise Refused("Cloud's fix record is not JSON") from None
    if not isinstance(fix, dict):
        raise Refused("Cloud's fix record is not an object")
    fix_id, base_tag, base_commit, patch = (fix.get(k) for k in ("id", "base_tag", "base_commit", "patch"))
    if not isinstance(fix_id, str) or not FIX_ID.match(fix_id):
        raise Refused("invalid fix id")
    if not isinstance(base_tag, str) or not RELEASE_TAG.match(base_tag):
        raise Refused("base is not a published release tag")
    if not isinstance(base_commit, str) or not COMMIT.match(base_commit):
        raise Refused("invalid base commit")
    if not isinstance(patch, str):
        raise Refused("no patch")
    summary = fix.get("summary") if isinstance(fix.get("summary"), str) else ""
    return {
        "id": fix_id,
        "base_tag": base_tag,
        "base_commit": base_commit,
        "tag": f"{base_tag}-fix.{fix_id}",
        "summary": summary[:500],
    }, patch.encode("utf-8")


def tail(text, limit=MAX_TAIL_BYTES):
    data = text.encode("utf-8", "replace")
    if len(data) <= limit:
        return text
    return data[-limit:].decode("utf-8", "ignore")


def summarize_tests(log):
    ok = len(re.findall(r"^ok\s", log, re.M))
    failed_packages = len(re.findall(r"^FAIL\s+\S", log, re.M))
    failed_tests = re.findall(r"^\s*--- FAIL: (\S+)", log, re.M)
    node_pass = re.findall(r"^ℹ pass (\d+)", log, re.M)
    node_fail = re.findall(r"^ℹ fail (\d+)", log, re.M)
    return {
        "go_packages_ok": ok,
        "go_packages_failed": failed_packages,
        "failed_tests": failed_tests[:MAX_FAILED_TESTS],
        "web_tests_passed": sum(int(n) for n in node_pass),
        "web_tests_failed": sum(int(n) for n in node_fail),
    }


def summarize(stages_dir):
    """Build the bounded result of the build job from its stage logs.

    stages.tsv lists one 'name<TAB>exit<TAB>seconds' line per stage."""
    stages_dir = Path(stages_dir)
    stages = []
    failed_log = ""
    tests = {}
    table = stages_dir / "stages.tsv"
    lines = table.read_text().splitlines() if table.exists() else []
    for line in lines[:20]:
        parts = line.split("\t")
        if len(parts) != 3 or not re.match(r"^[a-z][a-z0-9-]{0,31}$", parts[0]):
            continue
        name, code, seconds = parts[0], parts[1], parts[2]
        passed = code == "0"
        stages.append({"name": name, "passed": passed,
                       "seconds": int(seconds) if seconds.isdigit() else 0})
        log_path = stages_dir / f"{name}.log"
        log = log_path.read_text(errors="replace") if log_path.exists() else ""
        if name == "test":
            tests = summarize_tests(log)
        if not passed and not failed_log:
            failed_log = log
    # A job cut short records fewer stages: that is no pass.
    passed = [stage["name"] for stage in stages if stage["passed"]] == list(STAGES)
    if not passed and not failed_log and stages:
        failed_log = "the build stopped after " + stages[-1]["name"]
    return {"passed": passed, "stages": stages, "tests": tests,
            "log_tail": tail(failed_log) if not passed else ""}


def verify_archive(path, tag, arch, schema):
    data_size = path.stat().st_size
    if data_size > MAX_ARCHIVE_BYTES or data_size == 0:
        raise Refused(f"{path.name} has an invalid size")
    hasher = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1 << 20), b""):
            hasher.update(block)
    digest = hasher.hexdigest()
    checksum = path.with_name(path.name + ".sha256")
    expected = f"{digest}  {path.name}\n"
    if not checksum.exists() or checksum.read_text() != expected:
        raise Refused(f"{checksum.name} does not match the archive")
    with tarfile.open(path, "r:gz") as archive:
        version_info = None
        for member in archive:
            name = member.name
            if (name.startswith("/") or ".." in name.split("/") or not (member.isfile() or member.isdir())):
                raise Refused(f"{path.name} holds an unsafe entry")
            if name == "release-version.json":
                version_info = member
        if version_info is None or version_info.size > 4096:
            raise Refused(f"{path.name} has no release-version.json")
        version = json.loads(archive.extractfile(version_info).read())
    if version != {"version": tag, "arch": arch, "state_schema": schema}:
        raise Refused(f"{path.name} names {version}, not {tag}/{arch} with state schema {schema}")
    return digest


def verify_build(directory, tag, schema):
    directory = Path(directory)
    return {arch: verify_archive(directory / f"ftw-linux-{arch}.tar.gz", tag, arch, schema) for arch in ARCHES}


def bounded_build(build):
    """Keep only expected fields of the untrusted build result."""
    if not isinstance(build, dict):
        return {"passed": False, "stages": [], "tests": {}, "log_tail": ""}
    stages = []
    for stage in build.get("stages", [])[:20] if isinstance(build.get("stages"), list) else []:
        if isinstance(stage, dict) and isinstance(stage.get("name"), str) and re.match(r"^[a-z][a-z0-9-]{0,31}$", stage["name"]):
            stages.append({"name": stage["name"], "passed": stage.get("passed") is True,
                           "seconds": stage["seconds"] if isinstance(stage.get("seconds"), int) and 0 <= stage["seconds"] < 86400 else 0})
    tests = {}
    raw_tests = build.get("tests") if isinstance(build.get("tests"), dict) else {}
    for key in ("go_packages_ok", "go_packages_failed", "web_tests_passed", "web_tests_failed"):
        if isinstance(raw_tests.get(key), int) and 0 <= raw_tests[key] < 1_000_000:
            tests[key] = raw_tests[key]
    failed = raw_tests.get("failed_tests") if isinstance(raw_tests.get("failed_tests"), list) else []
    tests["failed_tests"] = [name[:200] for name in failed[:MAX_FAILED_TESTS] if isinstance(name, str)]
    log_tail = build.get("log_tail") if isinstance(build.get("log_tail"), str) else ""
    return {"passed": build.get("passed") is True and [s["name"] for s in stages if s["passed"]] == list(STAGES),
            "stages": stages, "tests": tests, "log_tail": tail(log_tail)}


def report(fix, fetch_error, build, published, run_url):
    """The result CI posts to Cloud. state is one of refused, failed, published."""
    result = {"run_url": run_url, "state": "failed"}
    if fix:
        result.update({"tag": fix["tag"], "base_tag": fix["base_tag"], "base_commit": fix["base_commit"]})
    if fetch_error:
        result.update({"state": "refused", "error": fetch_error[:1000]})
        return result
    build = bounded_build(build)
    result.update({"stages": build["stages"], "tests": build["tests"], "log_tail": build["log_tail"]})
    if isinstance(published, dict) and isinstance(published.get("sha256"), dict) and \
            all(isinstance(published["sha256"].get(a), str) and DIGEST.match(published["sha256"][a]) for a in ARCHES):
        result.update({"state": "published", "sha256": {a: published["sha256"][a] for a in ARCHES},
                       "release_url": str(published.get("release_url", ""))[:300],
                       "fix_commit": published.get("fix_commit", "") if COMMIT.match(str(published.get("fix_commit", ""))) else ""})
    elif build["passed"]:
        result["error"] = (published or {}).get("error", "the build passed but did not publish")[:1000] \
            if isinstance(published, dict) else "the build passed but did not publish"
    else:
        result["error"] = "a build or test stage failed"
    return result


def read_json(path):
    if not path:
        return None
    try:
        return json.loads(Path(path).read_text())
    except (OSError, ValueError):
        return None


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("input")
    p.add_argument("fix_json")
    p.add_argument("out_dir")
    p = sub.add_parser("check-patch")
    p.add_argument("patch")
    p = sub.add_parser("summarize")
    p.add_argument("stages_dir")
    p.add_argument("out")
    p = sub.add_parser("verify-build")
    p.add_argument("dir")
    p.add_argument("tag")
    p.add_argument("schema", type=int)
    p = sub.add_parser("report")
    p.add_argument("--fix")
    p.add_argument("--fetch-error", default="")
    p.add_argument("--build")
    p.add_argument("--published")
    p.add_argument("--run-url", required=True)
    args = parser.parse_args(argv)
    try:
        if args.command == "input":
            fix, patch = read_fix_input(Path(args.fix_json).read_bytes())
            files = check_patch(patch)
            out = Path(args.out_dir)
            out.mkdir(parents=True, exist_ok=True)
            (out / "fix.patch").write_bytes(patch)
            (out / "fix.json").write_text(json.dumps({**fix, "files": files}, indent=2) + "\n")
            print(json.dumps({**fix, "files": files}))
        elif args.command == "check-patch":
            print(json.dumps({"files": check_patch(Path(args.patch).read_bytes())}))
        elif args.command == "summarize":
            Path(args.out).write_text(json.dumps(summarize(args.stages_dir), indent=2) + "\n")
        elif args.command == "verify-build":
            print(json.dumps({"sha256": verify_build(args.dir, args.tag, args.schema)}))
        elif args.command == "report":
            print(json.dumps(report(read_json(args.fix), args.fetch_error, read_json(args.build),
                                    read_json(args.published), args.run_url)))
    except Refused as refused:
        print(f"refused: {refused}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
