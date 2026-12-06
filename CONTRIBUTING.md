# Contributing to FTW

Sourceful develops and maintains FTW; Fredrik owns its direction. External
PRs are welcome, including code, drivers, documentation and website changes.
Prefer an [issue](https://github.com/srcfl/ftw/issues) that states the need and
evidence, and link it from the PR. Small fixes do not need a separate issue.
The [product vision](VISION.md) guides scope and priority.

For a broad product or architecture idea, a short Markdown PR is a useful
start. Explain the problem, proposed result and how we could test it in the
PR description or relevant maintained docs. Mark proposals as proposed;
keep agent scratch notes and task breakdowns out of the repository. Concrete
fixes can include code and tests. No proposal promises a delivery date.

## Agentic first

People and agents should be able to assess and continue the work from its
record. State the problem, scope, relevant issue, test steps and results.
Use focused changes and reproducible evidence. The submitter checks agent
output and remains responsible for the contribution.

Test evidence should fit the change. For device behaviour, include hardware
model, firmware, test steps and observed results before merge. State missing
hardware tests and keep the PR as a proposal or draft until they are done.
Simulator tests help catch bugs but do not prove physical support. Docs do
not need hardware tests; UI changes need a browser review. Driver control
keeps its separate safety and hardware acceptance gates.

This policy changes no license, past attribution or release authority.

## Website

The public website (<https://ftw.energy>) lives in its own
repository, [`srcfl/ftw-web`](https://github.com/srcfl/ftw-web). Landing-page
copy, install instructions and other site content live there. Use
[its issue tracker](https://github.com/srcfl/ftw-web/issues) and PRs for website
changes. Shared Lua drivers belong in
[`srcfl/device-drivers`](https://github.com/srcfl/device-drivers).

## License of contributions

This version uses **GNU AGPL v3 only with the Energyplan combination
permission** in [`LICENSE`](LICENSE). Contributions to this version must
carry those terms, including that permission. Preserve all third-party
licenses and attributions. See [LICENSING.md](LICENSING.md).

Separately licensed paths use their own terms for contributions. In
`contract/` and `go/protocol/`, contributions use Apache-2.0 as their LICENSE
files state, including future changes. The rest of Core keeps the terms above.

## Contributor License Agreement

Before your first pull request is merged, read and sign the
[Contributor License Agreement](CLA.md) by posting this comment on it:

    I have read CLA.md and I sign it.

You sign once, for this repository and the other Sourceful repositories that
use the agreement, such as
[`srcfl/device-drivers`](https://github.com/srcfl/device-drivers). You keep
your copyright. The agreement also lets Sourceful offer FTW on other terms,
for example to a partner, and Sourceful promises to keep your contribution
available under an open source license. The `CLA` status on the pull request
says whether it has your signature. Sourceful's own staff need none.

If you contributed before the agreement, post the same comment on one of your
own pull requests here, merged or not. Your signature then covers those
contributions too.

The agreement replaces the Developer Certificate of Origin sign-off that this
repository asked for until December 2026. Commits no longer need a
`Signed-off-by` line.

## Report a need or bug

Describe the result you expected, what happened and the version and equipment
involved. Add relevant logs, screenshots or protocol documents when available.
Do not post credentials or private site data. You do not need to design an API
or write a patch to report a problem.

Fredrik sets direction and priority; Sourceful reviews and maintains changes.
Link related issues and PRs so the evidence stays easy to follow. General
questions can use Discussions or Discord.

## Pull requests

- State the household need, selected scope and relevant issue or owner request.
- Keep the change focused and coordinate overlap with open work.
- Test changed behaviour and failure paths; run the relevant repository checks.
- Review changed UI in a browser.
- Add a Changeset for user-visible runtime changes; documentation is exempt.
- Keep VISION.md, the roadmap and current-behaviour docs consistent.

## Betas, issues and releases

Every merged change ships in the next beta, aiming for one a week — the beta
channel is where new work gets its real test. Run beta on your site if you
can live with the occasional rough edge; it is the most useful thing a
contributor can do.

- When you find a problem, open an issue and name the version you saw it on
  (`ftw status` and the version in the web UI show it, and `GET /api/status`
  returns it).
- Say so in the issue when you believe the line must not promote to stable
  until it is fixed — a maintainer applies the `release-blocker` label that
  gates promotion.
- Fixes land on `master` and reach you in the next beta. A stable follows
  once a beta has run a week on the home box and another real site with no
  open `release-blocker`.

The repository owner cuts every release and may merge ahead of a pending
review to keep pace; the review then happens on the running beta. The full
rules, including the old Docker line's repair path, are in the Releases section of
[`AGENTS.md`](AGENTS.md).
