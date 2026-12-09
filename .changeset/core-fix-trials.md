---
"ftw": minor
---

An owner's AI assistant can now try a Core fix on the owner's own native box.

CI in `srcfl/ftw-candidates` builds the patch on the release and commit the
box runs and publishes it outside the release channels. With the owner's yes
in the chat, the box runs it for up to an hour and returns to its release
when the window ends, when the fix stops, when the box restarts or when the
owner reverts it. Core puts back `config.yaml` and the settings document when
a trial ends without keep; everything else the fix changed stays. Settings →
System shows a running fix, the files it changes and its patch's SHA-256,
with **Keep this fix** and **Revert now**. A fix runs with Core's full
rights, CI's test results come from the patched code, and its patch and logs
are public. Docker,
Home Assistant and boxes with an older launcher refuse fix trials;
`install.sh --refresh` updates the launcher.
