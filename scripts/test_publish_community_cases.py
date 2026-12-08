import importlib.util
import sys
import unittest
from pathlib import Path


spec = importlib.util.spec_from_file_location(
    "publish_community_cases", Path(__file__).with_name("publish-community-cases.py")
)
publisher = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = publisher
spec.loader.exec_module(publisher)

KEY = "a" * 64


def valid_group(**changes):
    return {
        "case_key": KEY,
        "component": "core",
        "classification": "crash",
        "summary_code": "panic",
        "versions": ["v0.182.0-beta.1", "0.181.0"],
        "report_count": 2,
        **changes,
    }


def plan(*groups):
    return {"schema": 1, "groups": list(groups)}


class FakePublisher(publisher.Publisher):
    def __init__(self, exported, issues=None):
        super().__init__("local-github", "local-export")
        self.exported = exported
        self.issues = issues if issues is not None else []
        self.calls = []
        self.fail_ack = False

    def request(self, method, url, token, body=None, max_bytes=0, expected_status=200):
        self.calls.append((method, url, token, body))
        if url == f"{publisher.CLOUD}/publish-plan" and method == "GET":
            return self.exported
        if url.startswith(f"{publisher.GITHUB}?state=all") and method == "GET":
            return self.issues
        if url == publisher.GITHUB and method == "POST":
            assert expected_status == 201
            issue = {"number": 123, "user": {"login": publisher.BOT}, **body}
            self.issues.append(issue)
            return issue
        if url == f"{publisher.CLOUD}/publish-ack" and method == "POST":
            assert expected_status == 204
            if self.fail_ack:
                raise publisher.PublishError("simulated lost acknowledgement")
            return None
        raise AssertionError((method, url))


class PublishTests(unittest.TestCase):
    def test_only_approved_schema_reaches_github(self):
        for changes in (
            {"observed": "private device log"},
            {"summary_code": "arbitrary text"},
            {"classification": "hardware"},
            {"case_key": "</code>"},
            {"versions": ["This is not a version"]},
            {"versions": []},
            {"report_count": True},
        ):
            with self.subTest(changes=changes):
                service = FakePublisher(plan(valid_group(**changes)))
                with self.assertRaises(publisher.PublishError):
                    service.run(dry_run=False)
                self.assertEqual(len(service.calls), 1)
                self.assertEqual(service.calls[0][:2], ("GET", f"{publisher.CLOUD}/publish-plan"))
        with self.assertRaises(publisher.PublishError):
            publisher.approved_groups(plan(valid_group(), valid_group()))

    def test_machine_observation_codes_are_supported(self):
        for component, classification, code in (
            ("core", "crash", "process_exit"),
            ("core", "crash", "process_signal"),
            ("core", "crash", "trial_interrupted"),
            ("setup", "configuration", "selection_failed"),
            ("setup", "configuration", "exec_failed"),
            ("setup", "configuration", "probation_recovery"),
            ("planner", "performance", "slow_boot"),
            ("planner", "performance", "slow_dispatch"),
            ("driver", "hardware", "driver_observed"),
        ):
            with self.subTest(code=code):
                group = valid_group(component=component, classification=classification, summary_code=code)
                prepared = publisher.approved_groups(plan(group))[0]
                self.assertIn("## Reproduction check", prepared.issue()["body"])

    def test_issue_contains_only_template_and_approved_aggregate(self):
        service = FakePublisher(plan(valid_group()))
        service.run(dry_run=False)
        self.assertEqual(
            [x[:3] for x in service.calls],
            [
                ("GET", f"{publisher.CLOUD}/publish-plan", "local-export"),
                ("GET", f"{publisher.GITHUB}?state=all&per_page=100&page=1", "local-github"),
                ("POST", publisher.GITHUB, "local-github"),
                ("POST", f"{publisher.CLOUD}/publish-ack", "local-export"),
            ],
        )
        self.assertEqual(service.calls[3][3], {"case_key": KEY, "issue_number": 123})
        issue = service.calls[2][3]
        self.assertEqual(issue["title"], "[FTW community] Core panic")
        self.assertIn("2 submitted reports", issue["body"])
        self.assertIn("v0.182.0-beta.1", issue["body"])
        self.assertEqual(publisher.MARKER.findall(issue["body"]), [KEY])

    def test_retry_uses_the_durable_marker_after_a_lost_ack(self):
        service = FakePublisher(plan(valid_group()))
        service.fail_ack = True
        with self.assertRaises(publisher.PublishError):
            service.run(dry_run=False)
        self.assertEqual(len(service.issues), 1)
        service.issues[0]["state"] = "closed"
        service.fail_ack = False
        service.calls.clear()
        service.run(dry_run=False)
        self.assertEqual(len(service.issues), 1)
        self.assertNotIn(("POST", publisher.GITHUB), [x[:2] for x in service.calls])
        self.assertEqual(service.calls[-1][3], {"case_key": KEY, "issue_number": 123})

    def test_preview_ignores_forged_markers_and_writes_nothing(self):
        spoof = {"number": 12, "user": {"login": "someone"}, "body": f"<!-- ftw-community-case:{KEY} -->"}
        service = FakePublisher(plan(valid_group()), [spoof])
        service.run(dry_run=True)
        self.assertTrue(all(call[0] == "GET" for call in service.calls))
        self.assertEqual(service.existing_issues({KEY}), {})

    def test_other_repository_is_never_selected_for_driver_group(self):
        group = valid_group(component="driver", classification="hardware", summary_code="driver_decode")
        service = FakePublisher(plan(group))
        service.run(dry_run=False)
        self.assertEqual(service.calls[2][:3], ("POST", publisher.GITHUB, "local-github"))
        self.assertIn("github.com/srcfl/device-drivers", service.calls[2][3]["body"])
        self.assertEqual(service.calls[3][3], {"case_key": KEY, "issue_number": 123})


if __name__ == "__main__":
    unittest.main()
