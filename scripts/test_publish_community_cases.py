import base64
import hashlib
import importlib.util
import json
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
        self.calls = []
        self.ack_status = 204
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
            number = int(rest.split("/")[1].split("?")[0])
            if rest.endswith("/comments") and method == "POST":
                self.comments.setdefault((repository, number), []).append({"user": {"login": author}, **body})
                return {}
            if "/comments?" in rest and method == "GET":
                return self.comments.get((repository, number), [])
            if method == "PATCH":
                issue = next(row for row in self.issues[repository] if row["number"] == number)
                issue.update(body)
                return issue
        raise AssertionError((method, url))

    def posts(self, repository):
        return [call for call in self.calls if call[0] == "POST" and call[1] == f"{API}/repos/{repository}/issues"]


class PlanTests(unittest.TestCase):
    def test_refuses_the_whole_plan_for_one_bad_case(self):
        good = (DRIVER_CASE, driver_report())
        broken = [
            driver_report(source_sha256="0" * 64),
            driver_report(base_sha256=sha(FIXED)),
            {**driver_report(), "extra": "x"},
            {**driver_report(), "title": "two\nlines"},
            {**driver_report(), "schema": "ftw.community.case/1"},
            {**core_report(), "fix": {**core_report()["fix"], "base_commit": "short"}},
            {**core_report(), "fix": {**core_report()["fix"], "driver_id": "x"}},
        ]
        for report in broken:
            with self.subTest(report=report), self.assertRaises(publisher.PublishError):
                publisher.sent_cases(plan(good, ("c" * 32, report)))
        with self.assertRaises(publisher.PublishError):
            publisher.sent_cases(plan(good, good))
        self.assertEqual(len(publisher.sent_cases(plan(good, (CORE_CASE, core_report())))), 2)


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

    def test_never_publishes_a_case_twice(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report()), (CORE_CASE, core_report())))
        fake.ack_status = 503
        with self.assertRaises(publisher.PublishError):
            fake.run(False)
        self.assertEqual(len(fake.posts(publisher.DRIVERS)), 1)
        # The next run finds the issue by its marker and only acknowledges it.
        retry = FakePublisher(fake.exported)
        retry.issues = fake.issues
        retry.run(False)
        self.assertEqual(retry.posts(publisher.DRIVERS), [])
        self.assertEqual(len(retry.posts(publisher.FTW)), 1)
        self.assertIn("```diff\n--- a/go/x.go", retry.issues[publisher.FTW][0]["body"])
        # A marker in an issue someone else opened does not count.
        stranger = FakePublisher(plan((CORE_CASE, core_report())))
        stranger.issues[publisher.FTW] = [{"number": 7, "user": {"login": "someone"}, "body": f"<!-- ftw-fix-case:{CORE_CASE} -->"}]
        stranger.run(False)
        self.assertEqual(len(stranger.posts(publisher.FTW)), 1)

    def test_a_withdrawn_case_is_cleared_from_its_issue(self):
        fake = FakePublisher(plan((CORE_CASE, core_report())))
        fake.ack_status = 410
        fake.run(False)
        [issue] = fake.issues[publisher.FTW]
        self.assertEqual(issue["state"], "closed")
        self.assertNotIn("go/x.go", issue["body"])
        self.assertIn(f"<!-- ftw-fix-case:{CORE_CASE} -->", issue["body"])
        missing_route = FakePublisher(plan((CORE_CASE, core_report())))
        missing_route.ack_status = 404
        with self.assertRaises(publisher.PublishError):
            missing_route.run(False)
        self.assertNotIn("state", missing_route.issues[publisher.FTW][0])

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
        with self.assertRaises(publisher.PublishError):
            fake.run(False)
        [issue] = fake.issues[publisher.DRIVERS]
        comments = fake.comments[publisher.DRIVERS, issue["number"]]
        self.assertLessEqual(len(issue["body"]), publisher.BODY_MAX)
        self.assertGreater(len(comments), 2)
        self.assertTrue(all(len(comment["body"].encode()) <= publisher.BODY_MAX for comment in comments))
        self.assertIn(f"The code follows in {len(comments)} comments.", issue["body"])
        # Drop the last comment as if the run died; the next run adds only it.
        last = comments.pop()
        retry = FakePublisher(fake.exported)
        retry.issues, retry.comments = fake.issues, fake.comments
        retry.run(False)
        self.assertEqual(retry.posts(publisher.DRIVERS), [])
        self.assertEqual(retry.comments[publisher.DRIVERS, issue["number"]][-1]["body"], last["body"])
        self.assertEqual(len(retry.comments[publisher.DRIVERS, issue["number"]]), len(comments))

    def test_dry_run_writes_nothing(self):
        fake = FakePublisher(plan((DRIVER_CASE, driver_report()), (CORE_CASE, core_report())))
        fake.run(True)
        self.assertEqual([call for call in fake.calls if call[0] != "GET"], [])


if __name__ == "__main__":
    unittest.main()
