# Try a Core fix before reporting it

Start with your assistant. Describe what you expected, what happened and
how to reproduce it. In FTW, the diagnostics catalogue and the support
report identify the Core build. Use the exact source commit for the running
build when it is available. If the build is dirty or only gives a release
tag, record that before choosing a clean source revision for the test.

Use the commands below yourself or with an assistant that can run commands
on the Linux host. The remote FTW assistant connection shares diagnostics.
The repair lab builds and tests on the Linux host.

## Build and test on a Linux host

Run the repair lab on a Linux arm64 or amd64 host with Docker, cgroup v2
and 2.5 GiB available for the test. Preparing the image also needs Git,
curl and Python 3. The lab works from a clean copy of Core in an isolated
container. For a Home Assistant install, run the lab on a separate Linux
computer. The FTW add-on keeps running during the test.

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
that its patch hash matches the file. The issue shows the patch when it fits and always
includes its SHA-256. Review the title, description and patch, then repeat
the command with `--publish ISSUE_SHA256` using your GitHub CLI login. It
submits to `github.com/srcfl/ftw` and looks for earlier reports of the same
base and patch. Submit each patch from one machine because GitHub search
can take time to catch up. If GitHub does not confirm the submission, check
for the reported issue marker before trying again.

The issue starts the normal Core review and release process. The test binary
exists only in the isolated workspace.
