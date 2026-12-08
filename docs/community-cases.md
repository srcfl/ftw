# Send a case to FTW

Use **Settings → System → Send to FTW**. Describe the problem or open a draft
from a connected assistant. Read the fields FTW prepared, then send the report.
The driver diagnostics open the same form with the selected driver. You can
send a case without a GitHub account or an assistant.

The case stays in a local queue until FTW receives it. Open the private link
to see its status away from the box. FTW can link separately approved,
verified facts to a public issue when you allow that in the review. The
description, expected result and test steps stay in the private case.
Remove a case from the list to withdraw the private report. A public issue
that already used the approved facts can stay.

## When Core is down

Open the [FTW report form](https://cloud.ftw.energy/community). On a native
install, `ftw-launcher incident` shows the last typed boot observation. In
Home Assistant, look for `FTW_BOOT_INCIDENT` in the add-on log. The form can
read the structured record. Review what it contains before sending it.
A prior interrupted start can have several causes. The launcher reports a
known process exit or signal only when it observed one.

Automatic sharing is a separate choice. Turning it on lets the box queue
future typed Core startup and exit observations. Turning it off pauses
unsent automatic reports. FTW keeps the normal supervisor health and
rollback checks. This setting has no effect on research sharing.

## What FTW can learn from a case

Core prepares allowlisted observations about the build, selected managed
driver, health, startup and planner duration. A driver observation describes
what Core received. Physical verification needs a separate field test with
a measured result. The private form can hold the report's own explanation.

The intake keeps private reports distinct from groups approved for public
publication. A GitHub workflow publishes a single typed issue per approved
group with its own repository token. A reviewed issue identifies a problem.
A verified remedy can then appear in lookup for the exact affected version.
The first machine check is the charger binding diagnostic on an exact
published Core build, demonstrated before and after the configuration change.
