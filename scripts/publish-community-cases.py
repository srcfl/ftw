#!/usr/bin/env python3
"""Open one GitHub issue for each case an FTW box sent.

A driver fix goes to srcfl/device-drivers with a diff against the released
driver it changes. A Core fix goes to srcfl/ftw with its patch. A report has
no code: it goes to srcfl/device-drivers when it names a driver, otherwise
to srcfl/ftw. Fixes and reports carry different labels and title prefixes.
Each issue carries a marker, so a lost reply never opens a second issue for
a case.
"""

import argparse
import base64
import difflib
import hashlib
import json
import os
import re
import sys
import unicodedata
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field

CLOUD = "https://cloud.ftw.energy/v1/community"
API = "https://api.github.com"
FTW = "srcfl/ftw"
DRIVERS = "srcfl/device-drivers"
BOT = "github-actions[bot]"
SCHEMA = "ftw.community.case/2"
SOURCE_MAX = 128 << 10
# GitHub refuses an issue or comment body over 65,536 characters.
BODY_MAX = 60_000
PLAN_MAX = 20
# A maintainer can tell a tested fix from a report by its label.
LABELS = {"driver": "community-fix", "core": "community-fix", "report": "community-report"}

CASE_ID = re.compile(r"[0-9a-f]{32}")
HEX64 = re.compile(r"[0-9a-f]{64}")
HEX40 = re.compile(r"[0-9a-f]{40}")
DRIVER_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,79}")
VERSION = re.compile(r"v?[0-9A-Za-z][0-9A-Za-z.+-]{0,39}")
CANDIDATE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._+/:#?=&%~-]{0,199}")
MARKER = re.compile(r"<!-- ftw-fix-case:([0-9a-f]{32})(?: part ([1-9][0-9]?)/([1-9][0-9]?))? -->")
# Invisible, and breaks GitHub's #12, @name, GH-12 and URL autolinks.
JOINER = "\u2060"


class PublishError(Exception):
    """A safe error message that does not contain a response body."""


def text_ok(value, limit, line=False, required=True):
    if type(value) is not str or (required and not value.strip()):
        return False
    try:
        size = len(value.encode())
    except UnicodeError:
        return False
    if size > limit or (line and ("\n" in value or "\r" in value)):
        return False
    return all(ch in "\n\r\t" or unicodedata.category(ch) != "Cc" for ch in value)


def marker_of(body):
    """The case id and part a body carries, from its last line only.

    The script writes the marker as the last line of every body it posts. A
    marker anywhere else is case text or code, and does not count. A web
    edit stores line ends as CRLF, so they are normalised first.
    """
    if not isinstance(body, str):
        return None
    lines = body.replace("\r\n", "\n").replace("\r", "\n").rstrip().split("\n")
    found = MARKER.fullmatch(lines[-1].strip())
    if not found:
        return None
    case_id, part, parts = found.groups()
    return case_id, int(part) if part else None, int(parts) if parts else None


def inert(text):
    """Text that cannot reference an issue or mention anyone on GitHub."""
    text = re.sub(r"[#@]", lambda found: found.group(0) + JOINER, text)
    text = re.sub(r"(?i)\b(gh)-(?=[0-9])", lambda found: found.group(1) + JOINER + "-", text)
    return text.replace("://", ":" + JOINER + "//")


def match(pattern, value, required=True):
    if value == "" and not required:
        return True
    return type(value) is str and pattern.fullmatch(value) is not None


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def validate_report(report):
    """Mirror Core's CommunityCaseReport.Validate. Refuse anything else."""
    if type(report) is not dict or set(report) != {"schema", "title", "summary", "evidence", "fix", "box"}:
        raise PublishError("A case has unexpected fields")
    if (
        report["schema"] != SCHEMA or not text_ok(report["title"], 140, line=True)
        or not text_ok(report["summary"], 1000) or not text_ok(report["evidence"], 2048)
    ):
        raise PublishError("A case has invalid text")
    box, fix = report["box"], report["fix"]
    if (
        type(box) is not dict or not set(box) <= {"core_version", "core_commit", "arch", "runtime"}
        or not match(VERSION, box.get("core_version"))
        or not match(HEX40, box.get("core_commit", ""), required=False)
        or box.get("arch", "") not in ("", "arm64", "amd64")
        or box.get("runtime", "") not in ("", "native", "home_assistant", "container", "unknown")
    ):
        raise PublishError("A case has invalid box facts")
    if type(fix) is not dict:
        raise PublishError("A case has no fix")
    if fix.get("kind") == "driver":
        allowed = {"kind", "driver_id", "driver_version", "base_version", "base_sha256", "source_sha256", "source"}
        if (
            not set(fix) <= allowed or not match(DRIVER_ID, fix.get("driver_id"))
            or not match(VERSION, fix.get("driver_version"))
            or not match(VERSION, fix.get("base_version", ""), required=False)
            or not match(HEX64, fix.get("base_sha256", ""), required=False)
            or not text_ok(fix.get("source"), SOURCE_MAX)
            or fix.get("source_sha256") != digest(fix["source"])
            or fix.get("base_sha256") == fix["source_sha256"]
        ):
            raise PublishError("A case has an invalid driver fix")
    elif fix.get("kind") == "core":
        allowed = {"kind", "base_commit", "patch", "patch_sha256", "candidate"}
        if (
            not set(fix) <= allowed or not match(HEX40, fix.get("base_commit"))
            or not text_ok(fix.get("patch"), SOURCE_MAX)
            or fix.get("patch_sha256") != digest(fix["patch"])
            or not match(CANDIDATE, fix.get("candidate", ""), required=False)
        ):
            raise PublishError("A case has an invalid Core fix")
    elif fix.get("kind") == "report":
        if (
            not set(fix) <= {"kind", "driver_id", "driver_version"}
            or bool(fix.get("driver_id")) != bool(fix.get("driver_version"))
            or not match(DRIVER_ID, fix.get("driver_id", ""), required=False)
            or not match(VERSION, fix.get("driver_version", ""), required=False)
        ):
            raise PublishError("A case has an invalid report")
    else:
        raise PublishError("A case carries no driver fix, Core fix or report")
    return report


def sent_cases(plan):
    """The valid cases in a plan, and how many cases it refused.

    A plan with a bad shape is refused whole. A single invalid case is
    skipped, so it cannot hold back the cases after it.
    """
    if type(plan) is not dict or set(plan) != {"schema", "cases"} or plan["schema"] != 2:
        raise PublishError("Unsupported community publication schema")
    cases = plan["cases"]
    if type(cases) is not list or len(cases) > PLAN_MAX:
        raise PublishError("Community publication plan has an invalid case count")
    seen = set()
    result = []
    for entry in cases:
        if type(entry) is not dict or set(entry) != {"case_id", "report"}:
            raise PublishError("Community publication plan contains an invalid case")
        case_id = entry["case_id"]
        if not match(CASE_ID, case_id) or case_id in seen:
            raise PublishError("Community publication plan contains an invalid case id")
        seen.add(case_id)
        try:
            result.append(Case(case_id, validate_report(entry["report"])))
        except PublishError as error:
            print(f"::error::Case {case_id}: {error}", file=sys.stderr)
    return result, len(cases) - len(result)


def fence(content, language=""):
    """A Markdown code block no line of content can close."""
    longest = max((len(run) for run in re.findall(r"`+", content)), default=0)
    ticks = "`" * max(3, longest + 1)
    return f"{ticks}{language}\n{content.rstrip(chr(10))}\n{ticks}\n"


def lines(text):
    """Lines that all end in a newline, so the diff stays well formed."""
    result = text.splitlines(keepends=True)
    if result and not result[-1].endswith("\n"):
        result[-1] += "\n"
    return result


def chunks(content, limit):
    """Split content on line ends into pieces no longer than limit bytes."""
    pieces, current, size = [], [], 0
    for line in content.splitlines(keepends=True):
        while len(line.encode()) > limit:
            head = line.encode()[:limit].decode(errors="ignore")
            line = line[len(head):]
            pieces.append(head)
        if size + len(line.encode()) > limit and current:
            pieces.append("".join(current))
            current, size = [], 0
        current.append(line)
        size += len(line.encode())
    if current:
        pieces.append("".join(current))
    return pieces


@dataclass(frozen=True)
class Base:
    """The released driver a fix changes, read from srcfl/device-drivers."""

    version: str
    commit: str
    path: str
    source: str
    # exact: the box changed this file. Otherwise the box's own base is not
    # in the repository and the diff is against the newest release.
    exact: bool = True


@dataclass(frozen=True)
class Case:
    case_id: str
    report: dict

    @property
    def kind(self):
        return self.report["fix"]["kind"]

    @property
    def driver(self):
        """The driver a fix changes or a report names, if any."""
        return self.report["fix"].get("driver_id", "")

    @property
    def repository(self):
        return DRIVERS if self.driver else FTW

    def marker(self, part=None, parts=None):
        suffix = f" part {part}/{parts}" if part else ""
        return f"<!-- ftw-fix-case:{self.case_id}{suffix} -->"

    def title(self):
        # Every other piece of case text sits in a code block or span.
        report = self.report
        if self.kind == "driver":
            return inert(f"[driver fix] {self.driver}: {report['title']}")
        if self.kind == "report" and self.driver:
            return inert(f"[driver report] {self.driver}: {report['title']}")
        if self.kind == "report":
            return inert(f"[report] {report['title']}")
        return inert(f"[Core fix] {report['title']}")

    def facts(self, base):
        fix, box = self.report["fix"], self.report["box"]
        core = ", ".join(f"`{value}`" for value in (box["core_version"], box.get("arch"), box.get("runtime")) if value)
        lines = []
        if self.kind == "driver":
            released = f" (released {fix['base_version']})" if fix.get("base_version") else ""
            lines.append(f"- Driver: `{fix['driver_id']}` version `{fix['driver_version']}`{released}")
            if base:
                lines.append(
                    f"- Diff against `{base.path}` version `{base.version}` at "
                    f"https://github.com/{DRIVERS}/blob/{base.commit}/{base.path}"
                )
                if not base.exact:
                    lines.append("- The box changed a copy this repository does not hold. The diff may undo other changes.")
            else:
                lines.append("- New driver: the full source follows.")
            lines.append(f"- Source SHA-256: `{fix['source_sha256']}`")
        elif self.kind == "report":
            if self.driver:
                lines.append(f"- Driver: `{fix['driver_id']}` version `{fix['driver_version']}`")
        else:
            lines.append(f"- Base commit: https://github.com/{FTW}/commit/{fix['base_commit']}")
            lines.append(f"- Patch SHA-256: `{fix['patch_sha256']}`")
            if fix.get("candidate"):
                lines.append(f"- Candidate build: `{fix['candidate']}`")
        lines.append(f"- Box: Core {core}")
        return "\n".join(lines) + "\n"

    def code(self, base):
        """The code blocks, in order, as (heading, language, content)."""
        fix = self.report["fix"]
        if self.kind == "report":
            return []
        if self.kind == "core":
            return [("Patch", "diff", fix["patch"])]
        source = fix["source"]
        if base is None:
            return [("Driver source", "lua", source)]
        diff = "".join(difflib.unified_diff(
            lines(base.source), lines(source), fromfile=f"a/{base.path}", tofile=f"b/{base.path}",
        ))
        return [("Diff", "diff", diff), ("Full driver source", "lua", source)]

    def issue(self, base):
        """The issue body, and comments for code that does not fit in it."""
        report = self.report
        if self.kind == "report":
            intro = "An FTW user and their assistant sent this report. It has no tested fix."
            evidence, facts = "What the assistant found", "Facts"
        else:
            intro = "An FTW user and their assistant found and tested this fix."
            evidence, facts = "How it was tested", "Change"
        head = (
            intro + " The user confirmed this report before the box sent it.\n\n"
            "### What was wrong\n\n" + fence(report["summary"], "text") + "\n"
            f"### {evidence}\n\n" + fence(report["evidence"], "text") + "\n"
            f"### {facts}\n\n" + self.facts(base) + "\n"
        )
        labels = [LABELS[self.kind]]
        blocks = self.code(base)
        whole = head
        for heading, language, content in blocks:
            block = fence(content, language)
            if heading == "Full driver source":
                whole += f"<details><summary>{heading}</summary>\n\n{block}\n</details>\n\n"
            else:
                whole += f"### {heading}\n\n{block}\n"
        if len((whole + self.marker()).encode()) <= BODY_MAX:
            return {"title": self.title(), "body": whole + self.marker() + "\n", "labels": labels}, []
        pieces = []
        for heading, language, content in blocks:
            parts = chunks(content, BODY_MAX - 1000)
            for index, piece in enumerate(parts, 1):
                label = heading if len(parts) == 1 else f"{heading}, part {index} of {len(parts)}"
                pieces.append(f"### {label}\n\n" + fence(piece, language))
        if len(pieces) > 99:
            raise PublishError("A case has more code than FTW publishes")
        comments = [piece + "\n" + self.marker(index, len(pieces)) + "\n" for index, piece in enumerate(pieces, 1)]
        body = head + f"The code follows in {len(pieces)} comments.\n\n" + self.marker() + "\n"
        return {"title": self.title(), "body": body, "labels": labels}, comments


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


@dataclass
class Repository:
    name: str
    token: str
    author: str
    issues: dict = field(default_factory=dict)


class Publisher:
    def __init__(self, export_token, github_token, drivers_token):
        self.export_token = export_token
        self.repositories = {FTW: Repository(FTW, github_token, BOT), DRIVERS: Repository(DRIVERS, drivers_token, "")}
        self.history = None
        self.opener = urllib.request.build_opener(NoRedirect())

    def request(self, method, url, token, body=None, max_bytes=128 << 10, expected_status=200):
        headers = {
            "Accept": "application/json",
            "Authorization": f"Bearer {token}",
            "User-Agent": "FTW fix case publisher",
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
        return sent_cases(self.request("GET", f"{CLOUD}/publish-plan", self.export_token, max_bytes=8 << 20))

    def contents(self, path, ref):
        """A file from srcfl/device-drivers, or None if it is not there."""
        url = f"{API}/repos/{DRIVERS}/contents/{urllib.parse.quote(path)}?ref={urllib.parse.quote(ref)}"
        try:
            row = self.request("GET", url, self.repositories[DRIVERS].token, max_bytes=2 << 20)
        except PublishError as error:
            if "HTTP 404" in str(error):
                return None
            raise
        if type(row) is not dict or row.get("encoding") != "base64" or type(row.get("content")) is not str:
            raise PublishError("GitHub returned an invalid file")
        try:
            return base64.b64decode(row["content"]).decode()
        except (ValueError, UnicodeError):
            return None

    def base(self, fix):
        """The released source a driver fix changes, checked by its hash."""
        if self.history is None:
            text = self.contents("driver-history.json", "main")
            try:
                history = json.loads(text or "{}")
            except ValueError:
                history = {}
            drivers = history.get("drivers") if type(history) is dict else None
            self.history = drivers if type(drivers) is dict else {}
        entries = self.history.get(fix["driver_id"])
        if type(entries) is not list:
            return None
        entries = [entry for entry in entries if type(entry) is dict]
        exact = [entry for entry in entries if fix.get("base_sha256") and entry.get("sha256") == fix["base_sha256"]]
        version = [entry for entry in entries if fix.get("base_version") and entry.get("version") == fix["base_version"]]
        for entry, same in [(entry, True) for entry in reversed(exact)] + [(entry, False) for entry in reversed(version)] + \
                [(entry, False) for entry in reversed(entries[-1:])]:
            path, commit, released = entry.get("source_path"), entry.get("commit"), entry.get("version")
            if not (type(path) is str and path.startswith("drivers/") and path.endswith(".lua") and ".." not in path
                    and match(HEX40, commit) and match(VERSION, released)):
                continue
            source = self.contents(path, commit)
            if source is not None and digest(source) == entry.get("sha256"):
                return Base(released, commit, path, source, same)
        return None

    def author(self, repository):
        if not repository.author:
            user = self.request("GET", f"{API}/user", repository.token)
            if type(user) is not dict or type(user.get("login")) is not str or not user["login"]:
                raise PublishError("GitHub did not name the device-drivers token's account")
            repository.author = user["login"]
        return repository.author

    def scan(self, repository, wanted):
        """Find issues this publisher already opened, by their marker."""
        author = self.author(repository)
        # The repository issue list includes pull requests. Both the newest
        # and the oldest pages matter when recovering from a lost reply.
        for page in range(1, 101):
            rows = self.request(
                "GET", f"{API}/repos/{repository.name}/issues?state=all&per_page=100&page={page}",
                repository.token, max_bytes=12 << 20,
            )
            if type(rows) is not list or len(rows) > 100:
                raise PublishError("GitHub returned an invalid issue page")
            for row in rows:
                if type(row) is not dict or "pull_request" in row:
                    continue
                user, body, number = row.get("user"), row.get("body"), row.get("number")
                if not isinstance(user, dict) or user.get("login") != author or not isinstance(body, str) \
                        or type(number) is not int or number < 1:
                    continue
                found = marker_of(body)
                if found and found[0] in wanted and found[1] is None:
                    case_id = found[0]
                    repository.issues[case_id] = min(repository.issues.get(case_id, number), number)
            if len(rows) < 100:
                return
        raise PublishError("GitHub issue scan reached its limit before proving which cases already have issues")

    def parts(self, repository, case, number):
        """The code comments this publisher posted for a case, by part."""
        author = self.author(repository)
        posted = {}
        for page in range(1, 101):
            rows = self.request(
                "GET", f"{API}/repos/{repository.name}/issues/{number}/comments?per_page=100&page={page}",
                repository.token, max_bytes=16 << 20,
            )
            if type(rows) is not list or len(rows) > 100:
                raise PublishError("GitHub returned an invalid comment page")
            for row in rows:
                if type(row) is not dict or not isinstance(row.get("user"), dict) or row["user"].get("login") != author \
                        or type(row.get("id")) is not int:
                    continue
                found = marker_of(row.get("body"))
                if found and found[0] == case.case_id and found[1]:
                    posted.setdefault(found[1], []).append(row["id"])
            if len(rows) < 100:
                return posted
        raise PublishError("GitHub comment list reached its limit")

    def create(self, repository, case, issue):
        row = self.request("POST", f"{API}/repos/{repository.name}/issues", repository.token, issue, expected_status=201)
        if (
            type(row) is not dict or type(row.get("number")) is not int or row["number"] < 1
            or marker_of(row.get("body")) != (case.case_id, None, None)
        ):
            raise PublishError("GitHub did not confirm the requested issue marker")
        return row["number"]

    def comment(self, repository, number, body):
        self.request("POST", f"{API}/repos/{repository.name}/issues/{number}/comments", repository.token,
                     {"body": body}, expected_status=201)

    def acknowledge(self, case, url):
        """Tell FTW Cloud the issue exists. False if the sender withdrew it."""
        try:
            response = self.request("POST", f"{CLOUD}/publish-ack", self.export_token,
                                    {"case_id": case.case_id, "issue_url": url}, expected_status=204)
        except PublishError as error:
            # 410 means the sender withdrew the case. A 404 is a missing
            # route, not a missing case, and must not clear an issue.
            if "HTTP 410" in str(error):
                return False
            raise
        if response is not None:
            raise PublishError("Cloud returned an unexpected publication acknowledgement")
        return True

    def retract(self, repository, case, number):
        """Clear an issue whose case the sender withdrew while it was published.

        This deletes the code comments, replaces the title and body, and
        closes the issue. GitHub still shows the old title in the timeline
        and the old body in the edit history. These tokens cannot delete an
        issue or an edit revision: a maintainer with write access can delete
        the revision, and a repository admin can delete the issue.
        """
        for ids in self.parts(repository, case, number).values():
            for comment in ids:
                self.request("DELETE", f"{API}/repos/{repository.name}/issues/comments/{comment}",
                             repository.token, expected_status=204)
        body = "The sender withdrew this case. FTW removed its text and code.\n\n" + case.marker() + "\n"
        title = "[withdrawn] FTW report" if case.kind == "report" else "[withdrawn] FTW fix case"
        self.request("PATCH", f"{API}/repos/{repository.name}/issues/{number}", repository.token,
                     {"title": title, "body": body, "state": "closed"})

    def run(self, dry_run):
        """Publish each case on its own. Return the number that failed."""
        cases, failed = self.plan()
        if not cases and not failed:
            print("No cases to publish.")
            return 0
        for name, repository in self.repositories.items():
            wanted = {case.case_id for case in cases if case.repository == name}
            if not wanted:
                continue
            try:
                self.scan(repository, wanted)
            except PublishError as error:
                # Without the scan a case could get a second issue.
                print(f"::error::Cannot list issues in {name}; skipped {len(wanted)} cases. {error}", file=sys.stderr)
                failed += len(wanted)
                cases = [case for case in cases if case.repository != name]
        for case in cases:
            try:
                self.publish(case, dry_run)
            except PublishError as error:
                # One case must not hold back the cases after it. A lost
                # create reply is safe: the next run finds the issue by its
                # marker before it tries another create.
                print(f"::error::Case {case.case_id}: {error}", file=sys.stderr)
                failed += 1
        return failed

    def publish(self, case, dry_run):
        repository = self.repositories[case.repository]
        number = repository.issues.get(case.case_id)
        base = self.base(case.report["fix"]) if case.kind == "driver" else None
        issue, comments = case.issue(base)
        if dry_run:
            state = f"would use {case.repository}#{number}" if number else f"would open an issue in {case.repository}"
            print(f"Case {case.case_id} {state} with {len(comments)} code comments.")
            return
        if number is None:
            number = self.create(repository, case, issue)
            repository.issues[case.case_id] = number
        if comments:
            posted = self.parts(repository, case, number)
            for index, body in enumerate(comments, 1):
                if index not in posted:
                    self.comment(repository, number, body)
        url = f"https://github.com/{case.repository}/issues/{number}"
        if self.acknowledge(case, url):
            print(f"Published case {case.case_id} as {case.repository}#{number}.")
            return
        try:
            self.retract(repository, case, number)
        except PublishError as error:
            # The case has left the plan, so no later run will retry this.
            raise PublishError(f"was withdrawn, but {case.repository}#{number} still holds its code. "
                               f"Clear and close it by hand. {error}") from None
        print(f"::warning::Case {case.case_id} was withdrawn; {case.repository}#{number} is cleared and closed. "
              "GitHub keeps its old title in the timeline and its old text in the edit history.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dry-run", action="store_true", help="read the plan and list existing issues")
    args = parser.parse_args()
    tokens = {
        name: os.environ.get(name, "")
        for name in ("FTW_COMMUNITY_EXPORT_TOKEN", "GITHUB_TOKEN", "FTW_DEVICE_DRIVERS_ISSUES_TOKEN")
    }
    missing = [name for name, value in tokens.items() if not value]
    if missing:
        parser.error(", ".join(missing) + " must be set")
    try:
        failed = Publisher(*tokens.values()).run(args.dry_run)
    except PublishError as error:
        print(f"Cannot publish FTW cases. {error}", file=sys.stderr)
        return 1
    if failed:
        print(f"{failed} cases were not published.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
