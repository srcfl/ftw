#!/usr/bin/env python3
"""Verify the known missing-charger-binding check against released Core."""

import argparse
import hashlib
import json
import os
import re
import select
import subprocess
import sys
import tempfile
import urllib.error
import urllib.request
from pathlib import Path

RULE = "charger_missing_binding/1"
NATIVE_TAG = re.compile(r"v0\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-beta\.[1-9][0-9]*)?")
COMMIT = re.compile(r"[0-9a-f]{40}")
SHA256 = re.compile(r"[0-9a-f]{64}")
FIXTURE = Path("go/test/fixtures/measurement-api/main.go")
MACHINE = "https://cloud.ftw.energy/v1/community/machine-knowledge"


class VerificationError(Exception):
    pass


def released_source(receipt, tag, revision):
    """The workflow peels the release tag independently of its receipt."""
    if type(receipt) is not dict or type(receipt.get("schema")) is not int or receipt["schema"] != 1:
        raise VerificationError("Unsupported native release receipt")
    channel = "beta" if "-beta." in tag else "stable"
    hashes = receipt.get("sha256")
    if (
        len(tag) > 40 or NATIVE_TAG.fullmatch(tag) is None or COMMIT.fullmatch(revision) is None
        or receipt.get("tag") != tag or receipt.get("commit") != revision or receipt.get("channel") != channel
        or type(hashes) is not dict or not all(
            isinstance(hashes.get(arch), str) and SHA256.fullmatch(hashes[arch]) for arch in ("amd64", "arm64")
        )
    ):
        raise VerificationError("The published receipt does not match the exact native release source")


def binding(result, want):
    try:
        connections = result["troubleshooting"]["charger_connections"]
        observed = connections[0]["status"]
    except (KeyError, IndexError, TypeError):
        raise VerificationError("The synthetic status did not include a charger binding") from None
    if type(connections) is not list or len(connections) != 1 or observed != want:
        raise VerificationError(f"The synthetic charger did not report {want}")
    return observed


def fixture_status(binary, mode, scratch):
    # The fixture has no site config and never opens a device. Give it only a
    # temporary state directory and read its own loopback diagnostic catalogue.
    env = {"PATH": os.defpath, "TMPDIR": str(scratch)}
    with subprocess.Popen([str(binary), mode], stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=env) as process:
        try:
            if not select.select([process.stdout], [], [], 30)[0]:
                raise VerificationError("The synthetic Core fixture did not start")
            endpoint = os.read(process.stdout.fileno(), 128).decode().strip()
            if re.fullmatch(r"http://127\.0\.0\.1:[1-9][0-9]{0,4}", endpoint) is None:
                raise VerificationError("The synthetic Core fixture did not bind loopback")
            local = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
            with local.open(endpoint + "/api/diagnostics/catalog", timeout=10) as response:
                raw = response.read(65_537)
            if len(raw) > 65_536:
                raise VerificationError("The synthetic status response was too large")
            return json.loads(raw)
        finally:
            process.stdin.close()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
                raise VerificationError("The synthetic Core fixture did not stop") from None
            if process.returncode:
                raise VerificationError("The synthetic Core fixture exited with an error")


def proof_for_release(source, receipt, tag):
    revision = subprocess.check_output(["git", "-C", str(source), "rev-parse", "HEAD"], text=True).strip()
    if subprocess.check_output(["git", "-C", str(source), "status", "--porcelain"], text=True).strip():
        raise VerificationError("Use a clean checkout of the exact native release")
    released_source(receipt, tag, revision)
    fixture_hash = hashlib.sha256((source / FIXTURE).read_bytes()).hexdigest()
    with tempfile.TemporaryDirectory(prefix="ftw-community-config-") as path:
        scratch = Path(path)
        binary = scratch / "measurement-api"
        # Run the released revision's existing synthetic measurement fixture.
        # The machine credential is used only after the proof is complete.
        env = os.environ.copy()
        env.pop("FTW_COMMUNITY_MACHINE_TOKEN", None)
        subprocess.run(
            ["go", "build", "-mod=readonly", "-trimpath", "-o", str(binary), "./test/fixtures/measurement-api"],
            cwd=source / "go", env=env, check=True, timeout=360,
        )
        before = binding(fixture_status(binary, "missing", scratch), "missing")
        after = binding(fixture_status(binary, "repaired", scratch), "configured")
    return {
        "schema": 1, "rule": RULE, "release_tag": tag, "core_commit": revision,
        "fixture_sha256": fixture_hash, "before": before, "after": after,
    }


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def submit(proof, token):
    request = urllib.request.Request(
        MACHINE, method="POST", data=json.dumps(proof).encode(),
        headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"},
    )
    try:
        with urllib.request.build_opener(NoRedirect()).open(request, timeout=30) as reply:
            if reply.status != 204:
                raise VerificationError("FTW Cloud did not acknowledge the configuration proof")
    except urllib.error.HTTPError as error:
        raise VerificationError(f"FTW Cloud rejected the configuration proof with HTTP {error.code}") from None
    except (urllib.error.URLError, OSError):
        raise VerificationError("FTW Cloud could not receive the configuration proof") from None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, required=True, help="clean checkout at the peeled native release tag")
    parser.add_argument("--release-receipt", type=Path, required=True)
    parser.add_argument("--release-tag", required=True)
    parser.add_argument("--publish", action="store_true", help="send the passing typed proof to FTW Cloud")
    args = parser.parse_args()
    token = os.environ.get("FTW_COMMUNITY_MACHINE_TOKEN", "")
    if args.publish and SHA256.fullmatch(token) is None:
        parser.error("Publishing requires the separate FTW_COMMUNITY_MACHINE_TOKEN")
    try:
        raw = args.release_receipt.read_bytes()
        if len(raw) > 8192:
            raise VerificationError("Native release receipt is too large")
        proof = proof_for_release(args.source.resolve(), json.loads(raw), args.release_tag)
        if args.publish:
            submit(proof, token)
        print(json.dumps(proof, sort_keys=True))
    except (VerificationError, OSError, UnicodeError, ValueError, subprocess.SubprocessError) as error:
        print(f"Configuration verification failed. {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
