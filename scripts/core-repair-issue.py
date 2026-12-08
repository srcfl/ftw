#!/usr/bin/env python3
"""Review a local Core repair receipt and optionally open a public FTW issue."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


REPO = "srcfl/ftw"
GITHUB_REPO = f"github.com/{REPO}"
SUITES = {"core", "api", "drivers", "control"}
MAX_PATCH = 512 * 1024
MAX_BODY = 60_000
MAX_RECEIPT = 16_000
MAX_DESCRIPTION = 6_000


class ReportError(ValueError):
    pass


def digest(value):
    return hashlib.sha256(value).hexdigest()


def read_bytes(path, limit):
    with path.open("rb") as source:
        data = source.read(limit + 1)
    if len(data) > limit:
        raise ReportError(f"{path.name} exceeds {limit} bytes")
    return data


def require_hash(receipt, name, digits):
    value = receipt.get(name)
    if not isinstance(value, str) or not re.fullmatch(rf"[a-f0-9]{{{digits}}}", value):
        raise ReportError(f"The receipt has no valid {name}")
    return value


def receipt_inputs(path, patch):
    record = json.loads(read_bytes(path, MAX_RECEIPT))
    if not isinstance(record, dict) or record.get("schema") != 1:
        raise ReportError("Use a Core repair lab receipt with schema 1")
    if record.get("stage") != "complete" or record.get("status") != "passed" or record.get("exit_code") != 0:
        raise ReportError("A completed, passing build and test are required before filing a Core repair issue")
    if record.get("binary_startup_check") != "passed":
        raise ReportError("The candidate binary startup check did not pass")
    base = require_hash(record, "base_commit", 40)
    archive = require_hash(record, "base_archive_sha256", 64)
    applied_patch = require_hash(record, "patch_sha256", 64)
    candidate = require_hash(record, "candidate_sha256", 64)
    if applied_patch != digest(patch):
        raise ReportError("The patch does not match the passing receipt")
    if record.get("suite") not in SUITES:
        raise ReportError("The receipt names an unknown test suite")
    image = str(record.get("image_id", ""))
    if not re.fullmatch(r"sha256:[a-f0-9]{64}", image):
        raise ReportError("The receipt has no immutable runner image ID")
    return base, archive, applied_patch, candidate, record["suite"], image


def prepare(receipt, patch_path, title, description_path):
    patch = read_bytes(patch_path, MAX_PATCH)
    git_diff = patch.startswith(b"diff --git ")
    unified_diff = patch.startswith(b"--- ") and b"\n+++ " in patch and b"\n@@ " in patch
    if not (git_diff or unified_diff):
        raise ReportError("Supply the tested Git or unified patch")
    if not title.strip() or title != title.strip() or len(title) > 160 or "\n" in title or "\r" in title:
        raise ReportError("Give the issue a single short title")
    title = f"[Core] {title}"
    description = read_bytes(description_path, MAX_DESCRIPTION).decode("utf-8").strip()
    if not description:
        raise ReportError("Describe what failed, what you expected and how you saw it")
    base, archive, applied_patch, candidate, suite, image = receipt_inputs(receipt, patch)
    patch_text = patch.decode("utf-8").rstrip("\r\n")
    max_fence = max((len(run) for run in re.findall(r"`+", patch_text)), default=0)
    fence = "`" * max(3, max_fence + 1)
    key = digest(f"{base}\0{applied_patch}".encode())
    overview = f"""## Report

{description}

## Isolated test

- Core source [{base[:12]}](https://github.com/{REPO}/tree/{base})
- Core compiled and the candidate ran with `--help`.
- Test suite `{suite}` passed.
- Base archive SHA-256 `{archive}`
- Patch SHA-256 `{applied_patch}`
- Candidate binary SHA-256 `{candidate}`
- Runner image `{image}`

This receipt records the isolated build and selected suite. Review the patch and reproduce the reported fault before accepting it for a release.

"""
    patch_section = f"## Proposed patch\n\n{fence}diff\n{patch_text}\n{fence}\n\n"
    marker = f"<!-- ftw-core-repair:{key} -->\n"
    if len((overview + patch_section + marker).encode()) > MAX_BODY:
        patch_section = (
            "## Proposed patch\n\n"
            "The tested patch exceeds the issue size limit. "
            "Use the patch SHA-256 above to identify the exact file when submitting it for review.\n\n"
        )
    body = overview + patch_section + marker
    fingerprint = digest(f"{REPO}\0{title}\0{body}".encode())
    return title, body, fingerprint, key


def previous_submission(record, fingerprint):
    try:
        previous = json.loads(read_bytes(record, 4096))
        url = previous.get("url", "")
        if isinstance(url, str) and re.fullmatch(rf"https://github\.com/{REPO}/issues/\d+", url):
            if previous.get("sha256") != fingerprint:
                print("This patch already has an issue. Add any new details there.", file=sys.stderr)
            return url
    except (ValueError, AttributeError):
        pass
    return None


def find_public_issue(run, key):
    marker = f"<!-- ftw-core-repair:{key} -->"
    result = run(
        ["gh", "issue", "list", "--repo", GITHUB_REPO, "--state", "all", "--search", f'"{key}" in:body',
         "--limit", "25", "--json", "url,body"],
        check=False, capture_output=True, text=True, timeout=15,
    )
    if result.returncode:
        raise ReportError("Could not check GitHub for an existing repair issue")
    issues = json.loads(result.stdout)
    if not isinstance(issues, list):
        raise ReportError("GitHub did not return an issue list")
    for issue in issues:
        if not isinstance(issue, dict):
            continue
        url, body = issue.get("url"), issue.get("body")
        if isinstance(body, str) and isinstance(url, str) and marker in body and re.fullmatch(rf"https://github\.com/{REPO}/issues/\d+", url):
            return url
    return None


def submit(title, body, fingerprint, key, confirmed, receipt, run=subprocess.run):
    if confirmed != fingerprint:
        raise ReportError("The approval does not match this exact public issue. Review the preview again")
    records = receipt.parent / ".ftw-core-repair-issues"
    record = records / f"{key}.json"
    if record.exists():
        if url := previous_submission(record, fingerprint):
            return url
    try:
        auth = run(["gh", "auth", "status", "--hostname", "github.com"], check=False, capture_output=True, text=True, timeout=15)
    except (FileNotFoundError, subprocess.TimeoutExpired) as err:
        raise ReportError("GitHub CLI authentication is unavailable. The issue has not been submitted") from err
    if auth.returncode:
        raise ReportError("Sign in to GitHub CLI before submitting the reviewed issue")
    try:
        if url := find_public_issue(run, key):
            print("This patch already has an issue. Add any new details there.", file=sys.stderr)
            return url
    except subprocess.TimeoutExpired as err:
        raise ReportError("GitHub did not answer the duplicate check. The issue has not been submitted") from err
    if record.exists():
        raise ReportError(f"A submission was already attempted. Check GitHub for marker ftw-core-repair:{key} before retrying")
    records.mkdir(mode=0o700, exist_ok=True)
    try:
        with record.open("x", encoding="utf-8") as state:
            json.dump({"state": "submitting", "sha256": fingerprint}, state)
            state.flush()
            os.fsync(state.fileno())
    except FileExistsError:
        if url := previous_submission(record, fingerprint):
            return url
        raise ReportError(f"Another submission is in progress. Check GitHub for marker ftw-core-repair:{key}")

    with tempfile.TemporaryDirectory(prefix="ftw-core-issue-") as temp:
        body_path = Path(temp) / "body.md"
        body_path.write_text(body, encoding="utf-8")
        try:
            result = run(
                ["gh", "issue", "create", "--repo", GITHUB_REPO, "--title", title, "--body-file", str(body_path)],
                check=False, capture_output=True, text=True, timeout=30,
            )
        except FileNotFoundError as err:
            record.unlink()
            raise ReportError("Install and sign in to GitHub CLI to submit the reviewed issue") from err
        except subprocess.TimeoutExpired as err:
            raise ReportError(f"GitHub did not answer in time. Check for marker ftw-core-repair:{key}") from err
    url = result.stdout.strip()
    if result.returncode or not re.fullmatch(rf"https://github\.com/{REPO}/issues/\d+", url):
        raise ReportError(f"GitHub did not confirm the issue. Check for marker ftw-core-repair:{key} before retrying")
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=records, delete=False) as state:
        json.dump({"state": "published", "sha256": fingerprint, "url": url}, state)
        state.flush()
        os.fsync(state.fileno())
    Path(state.name).replace(record)
    return url


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--receipt", required=True, type=Path)
    parser.add_argument("--patch", required=True, type=Path)
    parser.add_argument("--title", required=True)
    parser.add_argument("--description-file", required=True, type=Path, help="Owner-reviewed summary and reproduction")
    parser.add_argument("--publish", metavar="ISSUE_SHA256", help="Publish this exact preview using your GitHub CLI login")
    args = parser.parse_args(argv)
    try:
        title, body, fingerprint, key = prepare(args.receipt, args.patch, args.title, args.description_file)
        if args.publish:
            print(submit(title, body, fingerprint, key, args.publish, args.receipt))
        else:
            print(f"# {title}\n\n{body}")
            print(f"Issue SHA-256 {fingerprint}", file=sys.stderr)
    except (OSError, ValueError) as err:
        print(f"Core repair issue: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
