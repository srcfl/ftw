# Try a Core fix before reporting it

Start with your assistant. Describe what you expected, what happened and
how to reproduce it. In FTW, the diagnostics catalogue and the support
report identify the Core build. Use the exact source commit for the running
build when it is available. If the build is dirty or only gives a release
tag, record that before choosing a clean source revision for the test.

## Start a test from chat

A connected assistant with setup and diagnostic access can use
`core_repair_lab` when the box has a paired repair worker. Ask it to read
the status, write a patch for the running Core commit and request a test.
Open **Settings → System → Test a fix in FTW** on your FTW box or in Home
Assistant. Review the patch, commit and suite, then approve that test.
The assistant can read the job status and its receipt. You can cancel
the job from the same screen.

The worker needs that exact source and its dependencies before a test
can start. For Home Assistant, follow the
[test app setup](https://github.com/srcfl/home-assistant-addons/tree/main/pilot/ftw-core-repair).
FTW reads the worker's HTTPS address, certificate SHA-256 and
token from the operator's settings. For a service install use
`FTW_CORE_REPAIR_WORKER_URL`, `FTW_CORE_REPAIR_WORKER_CERT_SHA256` and
`FTW_CORE_REPAIR_WORKER_TOKEN`. Set these on the Core host. Keep the token
out of chat and public issues.

A passing job lets the owner download the patch and receipt in FTW.
The public issue has its own review step below.

## Build and test from a terminal

Run the repair lab on a Linux arm64 or amd64 host with Docker, cgroup v2
and 2.5 GiB available for the test. Preparing the image also needs Git,
curl and Python 3. The lab works from a clean copy of Core in an isolated
container. Use these commands on a Linux computer with Docker, including
when the FTW service runs in Home Assistant.

1. From a trusted checkout, set `base` to the full Core commit SHA.
   Prepare a runner image for that commit. This step fetches dependencies
   with a Go toolchain pinned by digest.

    ```bash
    prepared_image=$(scripts/core-repair-lab.sh --prepare --base "$base")
    ```

    The command prints the image ID on your machine. To use a different
    trusted Go toolchain, pass its image digest with `--toolchain`.
2. Ask the assistant to reproduce the bug and write a Core source patch.
   Save the patch as a Git or unified diff. Review it before running the test.
3. Run the fixed suite that covers the affected code, for example `api`.
   Give each run a new receipt filename. Keep the passing JSON receipt
   with the exact patch.

    ```bash
    scripts/core-repair-lab.sh --base "$base" --patch fix.diff \
      --image "$prepared_image" --suite api --receipt receipt.json
    ```

The lab compiles the candidate, runs its `--help` command and runs the selected
test suite in the isolated workspace. The lab uses no FTW settings,
history or credentials. The normal Core service stays on its current
binary. Include a way to reproduce the specific symptom for the reviewer,
such as a test the maintainer can run against the original and the fix.

## Send an FTW case

Open the test receipt and choose **Prepare a private FTW case**. The report
includes the base commit, test suite, result and hashes that identify the
patch and candidate. Review the report before sending. The patch and
worker logs stay on the box. You can follow the case without GitHub.

## Review and open a GitHub issue

Write a short description of the observation, the expected result and the
steps to reproduce it. Keep pairing codes, keys and private site readings
out of the description and patch.

```bash
python3 scripts/core-repair-issue.py --receipt receipt.json --patch fix.diff \
  --title 'Describe what failed' --description-file description.md
```

The command presents the exact public issue and its SHA-256. It checks that
the local receipt records a passing build, startup and suite, and checks
that its patch hash matches the file. The issue shows the patch when it
fits and always includes its SHA-256. Review the title, description and patch, then repeat
the command with `--publish ISSUE_SHA256` using your GitHub CLI login. It
submits to `github.com/srcfl/ftw` and looks for earlier reports of the same
base and patch. Submit each patch from one machine because GitHub search
can take time to catch up. If GitHub does not confirm the submission, check
for the reported issue marker before trying again.

The issue starts the normal Core review and release process. The test binary
exists only in the isolated workspace.
