# Send a fix to FTW

When you and your assistant find and test a fix, the box can send it to FTW
as a GitHub issue with the code. A fix to a Lua driver goes to
[srcfl/device-drivers](https://github.com/srcfl/device-drivers). A fix to
Core goes to [srcfl/ftw](https://github.com/srcfl/ftw). Problems without a
fix belong in the GitHub issue forms, in Discord or with your assistant.

## How a case travels

1. The assistant stages the case with the `community_case` tool: a title,
   what was wrong, how the fix was tested, and the fix.
2. The box fills in the facts itself. For a driver fix, the assistant names
   the device. The box reads that device's Lua file and takes the driver id
   and version from its header. It also records the released version it
   replaced, and SHA-256 hashes of both. For a Core fix, the assistant gives
   the base commit and the patch. The box adds its Core version.
3. The assistant shows you the exact report, code included. It sends the case
   only after you say yes in the chat, with `confirmed: true`. You can also
   send it, or withdraw it, under **Settings → System → Fixes sent to FTW**.
4. The box keeps the case in a local queue and sends it to FTW Cloud signed
   with the box's FTW Cloud key. It retries when the service is offline.
5. A GitHub workflow in this repository opens one issue for each case,
   through FTW's own accounts. A driver issue shows a diff against the
   released driver and the full source. A Core issue shows the patch. Each
   issue carries a marker, so a lost reply never opens a second issue.

## Who can send

Only a box linked to FTW Cloud sends cases. FTW Cloud checks the signature,
that the box has a signed roster, and that it first reached FTW Cloud at
least an hour ago. A newer box keeps the case and sends it when the hour is
up; fixing the box itself never waits. FTW Cloud takes three cases per box
a day and caps how many issues it publishes each day. There is no anonymous
form.

If FTW is not accepting cases, the box marks the case **Not sent** and stops
retrying. The same happens when the box is not linked. Send it again from
Settings once the cause is gone.

## Withdraw a case

Withdraw a case in Settings. A case that never left the box disappears at
once. Otherwise the box asks FTW Cloud to delete its copy, and keeps asking
until it can.

If the workflow opened the issue before it learned of the withdrawal, it
deletes the code comments, replaces the title and text, and closes the
issue. GitHub still shows the old title in the issue's timeline and the old
text in its edit history; the workflow cannot remove those. A maintainer
with write access can delete the old text from the edit history, and only a
repository admin can delete the issue. The workflow log names each such
issue. An issue that FTW already recorded stays public on GitHub.

## Limits

The driver source or the patch may be up to 128 KiB. A Core patch staged by
an assistant must fit in one setup call, about 6 KiB after the texts. The
evidence text is up to 2 KiB. Larger code reaches GitHub in comments under
the issue.

## Operating the publisher

The `Publish fix cases from FTW boxes` workflow runs every two hours when the
repository variable `FTW_COMMUNITY_PUBLISH_ENABLED` is `true`. It needs these
secrets:

- `FTW_COMMUNITY_EXPORT_TOKEN`: reads sent cases from FTW Cloud and records
  each issue.
- `FTW_DEVICE_DRIVERS_ISSUES_TOKEN`: a fine-grained token, owned by FTW's
  account, with **Issues: read and write** on `srcfl/device-drivers` only.

Issues in this repository come from `github-actions[bot]`. Run the workflow by
hand with **dry run** to see what it would open.
