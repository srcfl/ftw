---
"ftw": minor
---

An owner's AI assistant can now try a Core fix on the owner's own native box.

CI builds the patch on the release the box runs and publishes it outside the
release channels. With the owner's yes in the chat, the box runs it for up to
an hour and returns to its release when the window ends, when the fix stops,
when the box restarts or when the owner reverts it. Settings → System shows a
running fix with **Keep this fix** and **Revert now**. Docker, Home Assistant
and boxes with an older launcher refuse fix trials; `install.sh --refresh`
updates the launcher.
