---
"ftw": minor
---

A new box can join its owner's assistant through FTW Cloud with a claim
code (ADR 0014). A box with no owner and its claim link on waits on FTW
Cloud; the owner asks ChatGPT or Claude to set up FTW and types the code
when it asks. The claim lets the assistant read and set up the box, never
control it. The code comes from `ftw-box.json` on the FTW image, or the box
makes one; `ftw claim` shows it, and the welcome page and Settings → Access
show it with a switch for the claim link. `install.sh` asks "Set up with
your assistant?" and prints the code; `--no-assistant` says no. Five wrong
codes within an hour from one assistant key, each with a signed offer, lock
that key out for an hour; twenty from all keys lock the claim.
`ftw claim reset`, or the reset in Settings → Access, removes every
assistant and makes a new code; the label's code then no longer works.

A box with an owner asks you to sign in before anyone at home changes who
has access: with the house password, or with the claim code if you have
not set one. The box itself, an owner's phone and a script with
`FTW_API_TOKEN` skip it. The page's one sign-in takes either. That covers
the claim reset and link, the first house password, every pairing code (a
guest's too), changing or removing a phone, turning FTW Cloud on or off,
turning the app link off, changing an assistant's access, sending alerts to
a browser, sharing the home's data for research, and listing, making,
downloading or deleting a backup. Reads, other settings and control stay
open. Wrong codes count per device, so one guest cannot lock the owner
out, and each sign-in with the code leaves an audit line. `ftw backup` on
the box needs no sign-in; under Docker without host networking, `ftw` says
to run it inside the container. The box itself is a
loopback request with a loopback `Host`; a `.local` name is not. No
assistant downloads a backup, whatever scopes it holds: the archive holds
the app link's Noise secret. Backups leave the code out. A reverse proxy on
the box must send a forwarding header, or Core takes its requests for the
box itself.
