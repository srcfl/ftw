import base64
import hashlib
import importlib.util
import json
import re
import sys
import unittest
from pathlib import Path


spec = importlib.util.spec_from_file_location(
    "publish_community_cases", Path(__file__).with_name("publish-community-cases.py")
)
publisher = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = publisher
spec.loader.exec_module(publisher)

API = publisher.API
DRIVER_CASE = "a" * 32
CORE_CASE = "b" * 32
REPORT_CASE = "d" * 32
COMMIT = "c" * 40
RELEASED = 'DRIVER = { id = "fixture_meter", version = "1.0.0" }\nreturn 0\n'
FIXED = 'DRIVER = { id = "fixture_meter", version = "1.0.1" }\nreturn 1200\n'


def sha(text):
    return hashlib.sha256(text.encode()).hexdigest()


def driver_report(source=FIXED, **fix):
    return {
        "schema": publisher.SCHEMA,
        "title": "Meter reads zero",
        "summary": "The meter always read 0 W. ``` @someone",
        "evidence": "Replay of the vendor fixture now shows 1200 W.",
        "fix": {
            "kind": "driver", "driver_id": "fixture_meter", "driver_version": "1.0.1",
            "base_version": "1.0.0", "base_sha256": sha(RELEASED), "source": source, "source_sha256": sha(source),
            **fix,
        },
        "box": {"core_version": "v0.187.0-beta.1", "arch": "arm64", "runtime": "native"},
    }


def core_report():
    patch = "--- a/go/x.go\n+++ b/go/x.go\n@@ -1 +1 @@\n-a\n+b\n"
    return {
        "schema": publisher.SCHEMA,
        "title": "Rounding lost a watt",
        "summary": "Rounding lost a watt.",
        "evidence": "go test ./x passes.",
        "fix": {"kind": "core", "base_commit": COMMIT, "patch": patch, "patch_sha256": sha(patch)},
        "box": {"core_version": "v0.187.0-beta.1"},
    }


def report_case(**fix):
    return {
        "schema": publisher.SCHEMA,
        "title": "Meter drops out at night",
        "summary": "Readings stop after 22:00.",
        "evidence": "The driver log shows timeouts every night from 22:03.",
        "fix": {"kind": "report", **fix},
        "box": {"core_version": "v0.187.0-beta.1"},
    }


def plan(*cases):
    return {"schema": 2, "cases": [{"case_id": case_id, "report": report} for case_id, report in cases]}


def encoded(text):
    return {"encoding": "base64", "content": base64.b64encode(text.encode()).decode()}


HISTORY = json.dumps({"schema_version": "sourceful.driver-history/v1", "drivers": {"fixture_meter": [
    {"version": "1.0.0", "sha256": sha(RELEASED), "commit": COMMIT, "source_path": "drivers/lua/fixture_meter.lua"},
]}})


class FakePublisher(publisher.Publisher):
    def __init__(self, exported):
        super().__init__("local-export", "local-github", "local-drivers")
        self.exported = exported
        self.issues = {publisher.FTW: [], publisher.DRIVERS: []}
        self.comments = {}
        self.comment_ids = 0
        self.calls = []
        self.ack_status = 204
        self.ack_fails = set()
        self.files = {
            ("driver-history.json", "main"): HISTORY,
            ("drivers/lua/fixture_meter.lua", COMMIT): RELEASED,
        }

    def request(self, method, url, token, body=None, max_bytes=0, expected_status=200):
        self.calls.append((method, url, token, body))
        if url == f"{publisher.CLOUD}/publish-plan" and method == "GET":
            return self.exported
        if url == f"{API}/user":
            assert token == "local-drivers"
            return {"login": "ftw-community"}
        if url.startswith(f"{API}/repos/{publisher.DRIVERS}/contents/"):
            path, ref = url.split("/contents/")[1].split("?ref=")
            if (path, ref) not in self.files:
                raise publisher.PublishError("GET to api.github.com returned HTTP 404")
            return encoded(self.files[path, ref])
        if url == f"{publisher.CLOUD}/publish-ack" and method == "POST":
            assert expected_status == 204
            if body["case_id"] in self.ack_fails:
                raise publisher.PublishError("POST to cloud.ftw.energy returned HTTP 503")
            if self.ack_status != 204:
                raise publisher.PublishError(f"POST to cloud.ftw.energy returned HTTP {self.ack_status}")
            return None
        for repository, token_name in ((publisher.FTW, "local-github"), (publisher.DRIVERS, "local-drivers")):
            prefix = f"{API}/repos/{repository}/issues"
            if not url.startswith(prefix):
                continue
            assert token == token_name, (repository, token)
            rest = url[len(prefix):]
            author = publisher.BOT if repository == publisher.FTW else "ftw-community"
            if rest.startswith("?state=all") and method == "GET":
                return self.issues[repository]
            if rest == "" and method == "POST":
                assert expected_status == 201
                issue = {"number": 100 + len(self.issues[repository]), "user": {"login": author}, **body}
                self.issues[repository].append(issue)
                return issue
            if rest.startswith("/comments/") and method == "DELETE":
                assert expected_status == 204
                comment = int(rest.split("/")[2])
                for key, rows in self.comments.items():
                    self.comments[key] = [row for row in rows if row["id"] != comment]
                return None
            number = int(rest.split("/")[1].split("?")[0])
            if rest.endswith("/comments") and method == "POST":
                self.add_comment(repository, number, author, body["body"])
                return {}
            if "/comments?" in rest and method == "GET":
                page = int(rest.split("page=")[-1])
                return self.comments.get((repository, number), [])[(page - 1) * 100:page * 100]
            if method == "PATCH":
                issue = next(row for row in self.issues[repository] if row["number"] == number)
                issue.update(body)
                return issue
        raise AssertionError((method, url))

    def add_comment(self, repository, number, author, body):
        self.comment_ids += 1
        self.comments.setdefault((repository, number), []).append(
            {"id": self.comment_ids, "user": {"login": author}, "body": body})

    def posts(self, repository):
        return [call for call in self.calls if call[0] == "POST" and call[1] == f"{API}/repos/{repository}/issues"]


def outside_code(body):
    """The Markdown of a body without its code blocks and code spans."""
    kept, fence = [], None
    for line in body.split("\n"):
        if fence is None and line.startswith("```"):
            fence = "`" * (len(line) - len(line.lstrip("`")))
        elif fence is not None and line == fence:
            fence = None
        elif fence is None:
            kept.append(line)
    return re.sub(r"`[^`\n]*`", "", "\n".join(kept))


class PlanTests(unittest.TestCase):
    def test_skips_a_bad_case_and_keeps_the_rest(self):
        good = (DRIVER_CASE, driver_report())
        broken = [
            driver_report(source_sha256="0" * 64),
            driver_report(base_sha256=sha(FIXED)),
            {**driver_report(), "extra": "x"},
            {**driver_report(), "title": "two\nlines"},
            {**driver_report(), "schema": "ftw.community.case/1"},
            {**core_report(), "fix": {**core_report()["fix"], "base_commit": "short"}},
            {**core_report(), "fix": {**core_report()["fix"], "driver_id": "x"}},
            report_case(source=FIXED, source_sha256=sha(FIXED)),
            report_case(patch="+x\n", patch_sha256=sha("+x\n")),
            report_case(base_commit=COMMIT),
            report_case(candidate="srcfl/ftw#1"),
            report_case(base_version="1.0.0"),
            report_case(driver_id="fixture_meter"),
            report_case(driver_version="1.0.0"),
            report_case(driver_id="../meter", driver_version="1.0.0"),
            {**report_case(), "fix": {"kind": "note"}},
        ]
        for report in broken:
            with self.subTest(report=report):
                cases, failed = publisher.sent_cases(plan(("c" * 32, report), good))
                self.assertEqual(([case.case_id for case in cases], failed), ([DRIVER_CASE], 1))
        # A plan with a bad shape is refused whole.
        with self.assertRaises(publisher.PublishError):
            publisher.sent_cases(plan(good, good))
        with self.assertRaises(publisher.PublishError):
            publisher.sent_cases({"schema": 1, "cases": []})
        cases, failed = publisher.sent_cases(plan(good, (CORE_CASE, core_report())))
        self.assertEqual((len(cases), failed), (2, 0))
        cases, failed = publisher.sent_cases(plan(
            (REPORT_CASE, report_case()), (CORE_CASE, report_case(driver_id="fixture_meter", driver_version="1.0.0"))))
        self.assertEqual(([case.repository for case in cases], failed), ([publisher.FTW, publisher.DRIVERS], 0))


class PublishTests(unittest.TestCase):
    def test_driver_fix_opens_one_device_drivers_issue_with_a_diff(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report())))
        fake.run(False)
        [issue] = fake.issues[publisher.DRIVERS]
        self.assertEqual(fake.issues[publisher.FTW], [])
        self.assertEqual(issue["title"], "[driver fix] fixture_meter: Meter reads zero")
        body = issue["body"]
        self.assertIn("\n-return 0\n", body)
        self.assertIn("\n+return 1200\n```", body)
        self.assertIn(f"https://github.com/srcfl/device-drivers/blob/{COMMIT}/drivers/lua/fixture_meter.lua", body)
        self.assertIn("<details><summary>Full driver source</summary>", body)
        self.assertIn(f"<!-- ftw-fix-case:{DRIVER_CASE} -->", body)
        # User text sits in a fence it cannot close, so it renders as text.
        self.assertIn("````text\nThe meter always read 0 W. ``` @someone\n````", body)
        ack = [call for call in fake.calls if call[1].endswith("/publish-ack")]
        self.assertEqual(ack[0][3], {"case_id": DRIVER_CASE, "issue_url": "https://github.com/srcfl/device-drivers/issues/100"})

    def test_fixes_and_reports_carry_their_own_label(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report()), (CORE_CASE, core_report())))
        fake.run(False)
        self.assertEqual(fake.issues[publisher.DRIVERS][0]["labels"], ["community-fix"])
        self.assertEqual(fake.issues[publisher.FTW][0]["labels"], ["community-fix"])

    def test_report_names_its_driver_and_carries_no_code(self):
        fake = FakePublisher(plan(
            (REPORT_CASE, report_case(driver_id="fixture_meter", driver_version="1.0.0")),
            (CORE_CASE, report_case()),
        ))
        self.assertEqual(fake.run(False), 0)
        [driver] = fake.issues[publisher.DRIVERS]
        [core] = fake.issues[publisher.FTW]
        self.assertEqual(driver["title"], "[driver report] fixture_meter: Meter drops out at night")
        self.assertEqual(core["title"], "[report] Meter drops out at night")
        for issue in (driver, core):
            self.assertEqual(issue["labels"], ["community-report"])
            self.assertIn("It has no tested fix.", issue["body"])
            self.assertIn("### What the assistant found\n\n```text\nThe driver log shows timeouts", issue["body"])
            self.assertNotIn("### How it was tested", issue["body"])
            self.assertNotIn("```diff", issue["body"])
            self.assertNotIn("```lua", issue["body"])
        self.assertIn("- Driver: `fixture_meter` version `1.0.0`", driver["body"])
        self.assertNotIn("- Driver:", core["body"])
        self.assertEqual(publisher.marker_of(driver["body"]), (REPORT_CASE, None, None))
        # A report fetches no released driver to diff against.
        self.assertFalse([call for call in fake.calls if "/contents/" in call[1]])
        acks = {call[3]["case_id"]: call[3]["issue_url"] for call in fake.calls if call[1].endswith("/publish-ack")}
        self.assertEqual(acks, {
            REPORT_CASE: "https://github.com/srcfl/device-drivers/issues/100",
            CORE_CASE: "https://github.com/srcfl/ftw/issues/100",
        })
        withdrawn = FakePublisher(plan((CORE_CASE, report_case())))
        withdrawn.ack_status = 410
        self.assertEqual(withdrawn.run(False), 0)
        self.assertEqual(withdrawn.issues[publisher.FTW][0]["title"], "[withdrawn] FTW report")

    def test_never_publishes_a_case_twice(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report()), (CORE_CASE, core_report())))
        fake.ack_status = 503
        self.assertEqual(fake.run(False), 2)
        self.assertEqual(len(fake.posts(publisher.DRIVERS)), 1)
        self.assertEqual(len(fake.posts(publisher.FTW)), 1)
        self.assertIn("```diff\n--- a/go/x.go", fake.issues[publisher.FTW][0]["body"])
        # The next run finds each issue by its marker and only acknowledges it,
        # also after a web edit stored the body with CRLF line ends.
        fake.issues[publisher.FTW][0]["body"] = fake.issues[publisher.FTW][0]["body"].replace("\n", "\r\n")
        retry = FakePublisher(fake.exported)
        retry.issues = fake.issues
        self.assertEqual(retry.run(False), 0)
        self.assertEqual(retry.posts(publisher.DRIVERS), [])
        self.assertEqual(retry.posts(publisher.FTW), [])
        # A marker in an issue someone else opened does not count.
        stranger = FakePublisher(plan((CORE_CASE, core_report())))
        stranger.issues[publisher.FTW] = [{"number": 7, "user": {"login": "someone"}, "body": f"<!-- ftw-fix-case:{CORE_CASE} -->"}]
        stranger.run(False)
        self.assertEqual(len(stranger.posts(publisher.FTW)), 1)

    def test_a_marker_in_case_text_or_code_does_not_count(self):
        quoted = f"<!-- ftw-fix-case:{CORE_CASE} -->"
        report = driver_report(source=FIXED + f"-- {quoted}\n{quoted}\n")
        report["summary"] = f"{quoted}\n<!-- ftw-fix-case:{CORE_CASE} part 1/2 -->"
        fake = FakePublisher(plan((DRIVER_CASE, report)))
        fake.run(False)
        # A Core issue by the same bot that only quotes the marker in its text.
        fake.issues[publisher.FTW] = [{"number": 9, "user": {"login": publisher.BOT}, "body": f"{quoted}\n\nText after it.\n"}]
        core = FakePublisher(plan((CORE_CASE, core_report())))
        core.issues = fake.issues
        core.run(False)
        self.assertEqual(len(core.posts(publisher.FTW)), 1)
        self.assertEqual(publisher.marker_of(fake.issues[publisher.DRIVERS][0]["body"]), (DRIVER_CASE, None, None))

    def test_one_failing_case_does_not_hold_back_the_rest(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report()), (CORE_CASE, core_report())))
        fake.ack_fails = {DRIVER_CASE}
        self.assertEqual(fake.run(False), 1)
        acks = [call[3]["case_id"] for call in fake.calls if call[1].endswith("/publish-ack")]
        self.assertEqual(acks, [DRIVER_CASE, CORE_CASE])
        bad = FakePublisher(plan((DRIVER_CASE, {**driver_report(), "extra": 1}), (CORE_CASE, core_report())))
        self.assertEqual(bad.run(False), 1)
        self.assertEqual(len(bad.posts(publisher.FTW)), 1)

    def test_case_text_cannot_reference_issues_or_mention_people(self):
        report = core_report()
        report["title"] = "Fixes #12 for @octocat, see GH-7 and https://github.com/srcfl/ftw/issues/3"
        report["summary"] = "Fixes #12. Closes srcfl/ftw#3. Thanks @octocat."
        report["evidence"] = "Resolves GH-7 for @team/name."
        fake = FakePublisher(plan((CORE_CASE, report)))
        fake.run(False)
        [issue] = fake.issues[publisher.FTW]
        for needle in ("#12", "@octocat", "GH-7", "://github.com/srcfl/ftw/issues/3"):
            self.assertNotIn(needle, issue["title"])
        self.assertIn("Fixes #" + publisher.JOINER + "12", issue["title"])
        prose = outside_code(issue["body"])
        for needle in ("#12", "#3", "@octocat", "@team", "GH-7"):
            self.assertNotIn(needle, prose)
        self.assertIn("Fixes #12. Closes srcfl/ftw#3. Thanks @octocat.", issue["body"])

    def test_a_withdrawn_case_is_cleared_from_its_issue(self):
        fake = FakePublisher(plan((CORE_CASE, core_report())))
        fake.ack_status = 410
        self.assertEqual(fake.run(False), 0)
        [issue] = fake.issues[publisher.FTW]
        self.assertEqual(issue["state"], "closed")
        self.assertEqual(issue["title"], "[withdrawn] FTW fix case")
        self.assertNotIn("go/x.go", issue["body"])
        self.assertIn(f"<!-- ftw-fix-case:{CORE_CASE} -->", issue["body"])
        missing_route = FakePublisher(plan((CORE_CASE, core_report())))
        missing_route.ack_status = 404
        self.assertEqual(missing_route.run(False), 1)
        self.assertNotIn("state", missing_route.issues[publisher.FTW][0])

    def test_a_withdrawn_case_loses_its_code_comments(self):
        source = "".join(f"-- line {index} {'x' * 90}\n" for index in range(1100)) + "return 1\n"
        fake = FakePublisher(plan((DRIVER_CASE, driver_report(source=source))))
        fake.ack_status = 410
        self.assertEqual(fake.run(False), 0)
        [issue] = fake.issues[publisher.DRIVERS]
        self.assertEqual(fake.comments[publisher.DRIVERS, issue["number"]], [])
        self.assertNotIn("line 1 ", issue["body"])
        # A comment from someone else stays.
        other = FakePublisher(fake.exported)
        other.ack_status = 410
        other.add_comment(publisher.DRIVERS, 100, "someone", "A reply.")
        self.assertEqual(other.run(False), 0)
        self.assertEqual([row["body"] for row in other.comments[publisher.DRIVERS, 100]], ["A reply."])

    def test_unknown_base_publishes_the_full_source(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report(base_sha256="", base_version=""))))
        fake.files[("driver-history.json", "main")] = json.dumps({"drivers": {}})
        fake.run(False)
        body = fake.issues[publisher.DRIVERS][0]["body"]
        self.assertIn("New driver", body)
        self.assertIn("```lua\nDRIVER", body)
        self.assertNotIn("```diff", body)

    def test_large_code_goes_to_marked_comments_and_resumes(self):
        source = "".join(f"-- line {index} {'x' * 90}\n" for index in range(1100)) + "return 1\n"
        fake = FakePublisher(plan((DRIVER_CASE, driver_report(source=source))))
        fake.ack_status = 503
        self.assertEqual(fake.run(False), 1)
        [issue] = fake.issues[publisher.DRIVERS]
        comments = fake.comments[publisher.DRIVERS, issue["number"]]
        self.assertLessEqual(len(issue["body"]), publisher.BODY_MAX)
        self.assertGreater(len(comments), 2)
        self.assertTrue(all(len(comment["body"].encode()) <= publisher.BODY_MAX for comment in comments))
        self.assertIn(f"The code follows in {len(comments)} comments.", issue["body"])
        # Drop the last comment as if the run died; the next run adds only it.
        last = comments.pop()
        # Replies push the code comments past the first pages of the list.
        for index in range(350):
            comments.insert(0, {"id": 10_000 + index, "user": {"login": "ftw-community"}, "body": "Thanks."})
        retry = FakePublisher(fake.exported)
        retry.issues, retry.comments = fake.issues, fake.comments
        retry.comment_ids = fake.comment_ids
        self.assertEqual(retry.run(False), 0)
        self.assertEqual(retry.posts(publisher.DRIVERS), [])
        self.assertEqual(retry.comments[publisher.DRIVERS, issue["number"]][-1]["body"], last["body"])
        self.assertEqual(len(retry.comments[publisher.DRIVERS, issue["number"]]), len(comments))

    def test_dry_run_writes_nothing(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report()), (CORE_CASE, core_report())))
        fake.run(True)
        self.assertEqual([call for call in fake.calls if call[0] != "GET"], [])


if __name__ == "__main__":
    unittest.main()
