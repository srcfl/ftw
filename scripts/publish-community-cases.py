#!/usr/bin/env python3
"""Publish approved typed FTW case groups as issues in srcfl/ftw."""

import argparse
import json
import os
import re
import sys
import urllib.error
import urllib.request
from dataclasses import dataclass

CLOUD = "https://cloud.ftw.energy/v1/community"
GITHUB = "https://api.github.com/repos/srcfl/ftw/issues"
BOT = "github-actions[bot]"
HEX = re.compile(r"[0-9a-f]{64}")
VERSION = re.compile(r"v?(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-[a-z0-9]+(?:[.-][a-z0-9]+)*)?")
MARKER = re.compile(r"^<!-- ftw-community-case:([0-9a-f]{64}) -->$", re.MULTILINE)

# Titles and reproduction prompts are maintained here. Case exports cannot
# supply text, links, device identifiers or instructions.
SUMMARIES = {
    ("core", "crash", "panic"): (
        "Core panic",
        "Run the reported Core versions with a synthetic setup. Check for a panic during startup and a normal planning cycle.",
    ),
    ("core", "crash", "unclean_restart"): (
        "Core restarts without a clean exit",
        "Start an isolated Core process and check its exit record and health through a normal restart.",
    ),
    ("core", "crash", "oom_kill"): (
        "Core exits under memory pressure",
        "Run Core with a bounded test workload. Record memory use and whether the operating system terminates the process.",
    ),
    ("core", "crash", "process_exit"): (
        "Core process exits",
        "Run the reported Core version with a synthetic setup. Record the process exit code and the last health result.",
    ),
    ("core", "crash", "process_signal"): (
        "Core process ends after a signal",
        "Run the reported version in isolation. Record the process signal and check the supervisor record for its source.",
    ),
    ("core", "crash", "trial_interrupted"): (
        "Core update trial is interrupted",
        "Run the update trial on a disposable Core installation. Record the trial state and check which build starts next.",
    ),
    ("setup", "configuration", "invalid_config"): (
        "Core rejects a configuration",
        "Validate a minimal synthetic configuration with the reported Core versions. Record the validation response and which field triggers it.",
    ),
    ("setup", "configuration", "config_reload"): (
        "Core fails to reload its configuration",
        "Change a harmless setting on an isolated Core instance. Reload it and compare the saved value with the runtime value.",
    ),
    ("setup", "configuration", "missing_binding"): (
        "Setup loses a device binding",
        "Set up a synthetic device, save its binding and restart Core. Check whether the binding is still present.",
    ),
    ("setup", "configuration", "startup_config"): (
        "Core fails to start with a saved configuration",
        "Start Core from a minimal synthetic configuration at the reported version. Record health and configuration validation.",
    ),
    ("setup", "configuration", "selection_failed"): (
        "Core launcher cannot select a build",
        "Try the launcher against synthetic deployment slots at the reported version. Record the selected slot or the reason selection failed.",
    ),
    ("setup", "configuration", "exec_failed"): (
        "Core launcher cannot start the selected build",
        "Start the reported build from a disposable launcher setup. Record the executable status and the startup result.",
    ),
    ("setup", "configuration", "probation_recovery"): (
        "Core recovers after an update trial",
        "Run the update trial on a disposable Core installation. Record the trial outcome and verify the build and saved settings after recovery.",
    ),
    ("planner", "performance", "planner_timeout"): (
        "Planner exceeds its time limit",
        "Replay a known synthetic site forecast. Record the planner duration and its reported outcome.",
    ),
    ("planner", "performance", "slow_planner"): (
        "Planner responds slowly",
        "Replay a synthetic forecast at each reported version. Compare planner timings under the same resource limits.",
    ),
    ("planner", "performance", "planner_fallback"): (
        "Planner returns a fallback plan",
        "Replay a synthetic site forecast and check the recorded reason when the planner returns a fallback.",
    ),
    ("planner", "performance", "slow_boot"): (
        "Core takes longer to become ready",
        "Run the reported versions with the same synthetic state and limits. Compare the time from process start to healthy.",
    ),
    ("planner", "performance", "slow_dispatch"): (
        "Core dispatch takes longer than expected",
        "Run Core against synthetic devices and record the time from a planned action to dispatch. Compare runs with the same fixture.",
    ),
    ("driver", "hardware", "driver_offline"): (
        "Driver reports the device offline",
        "Start with a simulator and a known-good configuration. Compare driver status before and after the simulator reconnects.",
    ),
    ("driver", "hardware", "driver_timeout"): (
        "Driver requests time out",
        "Use an isolated simulator to replay a normal reply and a delayed reply. Compare the driver's timeout and recovery.",
    ),
    ("driver", "hardware", "driver_decode"): (
        "Driver rejects a device reply",
        "Replay a public protocol fixture through the driver. Identify which message triggers the decode failure.",
    ),
    ("driver", "hardware", "missing_measurement"): (
        "An expected measurement is missing",
        "Replay a public driver fixture with a fresh measurement. Check that the expected value reaches Core.",
    ),
    ("driver", "hardware", "driver_observed"): (
        "Reviewed driver behavior report",
        "Replay a public fixture from the driver catalogue. Compare the reported behavior with the expected reading and status.",
    ),
}


class PublishError(Exception):
    """A safe error message that does not contain a response body."""


@dataclass(frozen=True)
class Group:
    case_key: str
    component: str
    classification: str
    summary_code: str
    versions: tuple[str, ...]
    report_count: int

    def issue(self):
        title, step = SUMMARIES[self.component, self.classification, self.summary_code]
        versions = ", ".join(f"`{value}`" for value in self.versions)
        noun = "report" if self.report_count == 1 else "reports"
        body = (
            "## Reviewed reports\n\n"
            f"- This reviewed group contains {self.report_count} submitted {noun}.\n"
            f"- Reviewed Core versions are {versions}.\n"
            f"- The case covers `{self.component}` and is classed as `{self.classification}`.\n\n"
            "## Reproduction check\n\n"
            f"{step}\n\n"
        )
        if self.component == "driver":
            body += "Driver implementation and protocol fixtures live in [device-drivers](https://github.com/srcfl/device-drivers).\n\n"
        body += f"<!-- ftw-community-case:{self.case_key} -->\n"
        return {"title": f"[FTW community] {title}", "body": body}


def approved_groups(plan):
    """Refuse the whole plan before using it if any group fails validation."""
    if type(plan) is not dict or set(plan) != {"schema", "groups"} or type(plan["schema"]) is not int or plan["schema"] != 1:
        raise PublishError("Unsupported community publication schema")
    groups = plan["groups"]
    if type(groups) is not list or len(groups) > 100:
        raise PublishError("Community publication plan has an invalid group count")
    result = []
    matched = set()
    for entry in groups:
        if type(entry) is not dict or set(entry) != {
            "case_key", "component", "classification", "summary_code", "versions", "report_count",
        }:
            raise PublishError("Community publication plan contains an invalid group")
        key = entry["case_key"]
        signature = tuple(entry[field] for field in ("component", "classification", "summary_code"))
        versions = entry["versions"]
        count = entry["report_count"]
        if (
            type(key) is not str or HEX.fullmatch(key) is None or key in matched
            or not all(type(value) is str for value in signature) or signature not in SUMMARIES
            or type(versions) is not list or not 1 <= len(versions) <= 16
            or not all(type(value) is str and len(value) <= 64 and VERSION.fullmatch(value) for value in versions)
            or type(count) is not int or not 1 <= count <= 2**31 - 1
        ):
            raise PublishError("Community publication plan contains an invalid group")
        matched.add(key)
        result.append(Group(key, *signature, tuple(sorted(set(versions))), count))
    return result


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


class Publisher:
    def __init__(self, github_token, export_token):
        self.github_token = github_token
        self.export_token = export_token
        self.opener = urllib.request.build_opener(NoRedirect())

    def request(self, method, url, token, body=None, max_bytes=128 << 10, expected_status=200):
        headers = {
            "Accept": "application/json",
            "Authorization": f"Bearer {token}",
            "User-Agent": "FTW community issue publisher",
        }
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with self.opener.open(request, timeout=30) as reply:
                if reply.status != expected_status:
                    raise PublishError(f"{request.host} returned an unexpected HTTP {reply.status}")
                raw = reply.read(max_bytes + 1)
        except urllib.error.HTTPError as error:
            raise PublishError(f"{method} to {request.host} returned HTTP {error.code}") from None
        except (urllib.error.URLError, OSError):
            raise PublishError(f"{method} to {request.host} failed") from None
        if len(raw) > max_bytes:
            raise PublishError(f"{request.host} returned too much data")
        if not raw:
            return None
        try:
            return json.loads(raw)
        except (ValueError, UnicodeError):
            raise PublishError(f"{request.host} returned invalid JSON") from None

    def plan(self):
        return approved_groups(self.request("GET", f"{CLOUD}/publish-plan", self.export_token))

    def existing_issues(self, wanted):
        issues = {}
        # GitHub's repository issue list includes pull requests. The newest
        # and oldest pages both matter when recovering from a lost reply.
        for page in range(1, 101):
            rows = self.request(
                "GET", f"{GITHUB}?state=all&per_page=100&page={page}", self.github_token, max_bytes=12 << 20,
            )
            if type(rows) is not list or len(rows) > 100:
                raise PublishError("GitHub returned an invalid issue page")
            for row in rows:
                if type(row) is not dict or "pull_request" in row:
                    continue
                user = row.get("user")
                body = row.get("body")
                number = row.get("number")
                if not isinstance(user, dict) or user.get("login") != BOT or not isinstance(body, str) or type(number) is not int or number < 1:
                    continue
                for key in MARKER.findall(body):
                    if key in wanted:
                        issues[key] = min(issues.get(key, number), number)
            if len(rows) < 100:
                return issues
        raise PublishError("GitHub issue scan reached its limit before proving which cases already have issues")

    def create_issue(self, group):
        row = self.request("POST", GITHUB, self.github_token, group.issue(), expected_status=201)
        if (
            type(row) is not dict or type(row.get("number")) is not int or row["number"] < 1
            or not isinstance(row.get("body"), str) or group.case_key not in MARKER.findall(row["body"])
        ):
            raise PublishError("GitHub did not confirm the requested issue marker")
        return row["number"]

    def acknowledge(self, key, number):
        response = self.request(
            "POST", f"{CLOUD}/publish-ack", self.export_token, {"case_key": key, "issue_number": number},
            expected_status=204,
        )
        if response is not None:
            raise PublishError("Cloud returned an unexpected publication acknowledgement")

    def run(self, dry_run):
        groups = self.plan()
        if not groups:
            print("No approved groups to publish.")
            return
        issues = self.existing_issues({group.case_key for group in groups})
        for group in groups:
            number = issues.get(group.case_key)
            if dry_run:
                print(f"{group.summary_code} would use issue #{number}." if number else f"{group.summary_code} would open an issue.")
                continue
            if number is None:
                # A lost create reply must stop the run. The next run uses
                # the durable issue marker before it tries another create.
                number = self.create_issue(group)
            self.acknowledge(group.case_key, number)
            print(f"Recorded srcfl/ftw#{number} for {group.summary_code}.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dry-run", action="store_true", help="read the plan and list existing issues")
    args = parser.parse_args()
    github_token = os.environ.get("GITHUB_TOKEN", "")
    export_token = os.environ.get("FTW_COMMUNITY_EXPORT_TOKEN", "")
    if not github_token or not export_token:
        parser.error("GITHUB_TOKEN and FTW_COMMUNITY_EXPORT_TOKEN are required")
    try:
        Publisher(github_token, export_token).run(args.dry_run)
    except PublishError as error:
        print(f"Cannot publish FTW community issues. {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
