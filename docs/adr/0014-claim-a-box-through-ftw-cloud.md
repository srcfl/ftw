# ADR 0014: A new box joins its owner's assistant through FTW Cloud

- Status: accepted. Steps 1–6 shipped in v0.188.0-beta.1 and FTW Cloud
  cbcdf2f. Step 7's first way, the assistant's phone link, is built and not
  yet released; its second way, the label that opens the app, is not built.
- Date: 2026-12-09
- Changed: 9 December 2026, one place to type the code (decision 3,
  srcfl/ftw-cloud#99). 20 December 2026: the box image of
  [ADR 0013](0013-ftw-box.md) is retired, with its label and
  `provision.py`. Every box now makes its own code at its first start, as a
  self-installed box does; Core still reads `ftw-box.json` on a card
  already flashed from that image.
- Asked for by: Fredrik on 9 December 2026: setup runs "fully in one flow",
  and no user should need to open their box, since "often you are not even
  there". He chose to build this directly, not the box-page path first.
- Decided by: Fredrik on 9 December 2026: a box Sourceful gives away links
  before its claim, with one line on its label saying so; `install.sh` asks
  first, with yes as the default. A phone added through the assistant or
  the label may control the home: "Ja, med styrning" (step 7).
- Builds on: [ADR 0008](0008-ftw-cloud.md) (FTW Cloud),
  [ADR 0011](0011-agent-led-setup.md) (agent-led setup), the agent
  invitation in [agents.md](../agents.md) and the link and roster in
  [protocol-cloud.md](../protocol-cloud.md).
- Replaces, for a box with a claim code: decision 7 of the unmerged box-image
  ADR ("No Cloud before consent … not even its address"), and the box-page
  invitation on the unmerged `assistant-first` branch.

## Context

[VISION.md](../../VISION.md) asks that an owner set up the full system
through their own assistant, starting with a new box, in one flow and
without opening the box's page or being at home.

Today a new owner chooses a house password twice, signs in, accepts FTW
Cloud's terms under Settings → Access, connects the assistant, types its
code on the box and ticks setup: about ten clicks and three typed fields,
all on the box's page. FTW Cloud's "Open my box" button leads to
`/connect`, which no Core release has.

Most of what a remote first claim needs exists:

- A box can link to FTW Cloud with no owner, password or grant. The link
  makes `cloud.key` and the home id; the grant for a readable copy is
  separate and stays off.
- An agent invitation is a secret the box makes and checks itself. FTW
  Cloud carries it to the box in the first Noise message with a signed
  offer; the box saves the agent row and sends a new roster, and that
  roster is the only approval.
- The box image writes a per-card file, `ftw-box.json`, and prints a
  label with the box's name and Wi-Fi password.

What is missing is a secret the owner has without visiting the box, and a
way for FTW Cloud to find the box from it.

## Decision

1. **Each box has a claim code.** Ten characters of Crockford base32 (50
   bits), shown as `XXXXX-XXXXX`. For the box image, `provision.py` makes it
   and writes it to `ftw-box.json`, the register and the label, beside the
   Wi-Fi password. The label's QR code holds
   `https://cloud.ftw.energy/claim#<code>`; the part after `#` never
   reaches a server. A self-installed box makes one at its first start;
   `install.sh` prints it, and the welcome page shows it. The code works
   until the box has an owner: a saved agent, a house password or a paired
   phone. Once the box has had an owner it stays owned until a reset, even
   if the password is later removed. The box stores the code as it stores a
   pairing code, and sends only the lookup below.

2. **An unclaimed box links for the claim only.** At its first start with a
   network, a box with a claim code and no owner links to FTW Cloud. Its
   roster lists `claim: {lookup}`, where `lookup` is the first three bytes
   of SHA-256(`ftw.box.claim.lookup.v1` ‖ code). FTW Cloud then knows the
   home id, the box's address, that the box is waiting for its owner, and
   24 bits about the code. It gets no readable copy and no statistics. The
   label says this in one line. `install.sh` asks before it turns it on,
   with yes as the default, and the welcome page can turn it off.

3. **The owner scans the label or types the code once.** The QR
   code opens FTW Cloud's claim page, which keeps the code for 15 minutes
   and says whether a box with that code is waiting. The owner then picks
   ChatGPT or Claude and gives one Allow, typing nothing (Fredrik,
   9 December 2026). Without the QR code, after "How will you use … with
   FTW?", FTW Cloud's page asks: "New box? Type the code on its label."
   That page is the one place an owner types it. An assistant that
   already reaches a box takes the code in the chat and passes it to
   `box_add`; the add page it links to offers only the scan's one Allow.
   The claim page has no field. FTW Cloud
   finds the boxes whose `lookup` matches and opens the Noise session it
   opens for an invitation. Its first message carries
   `ftw.box.claim.v1\0` and CBOR `{code, offer}`. The box checks the code
   in constant time, checks the offer's signature and that it has no owner,
   then saves the agent row with the offer's scopes and sends its roster
   without the claim entry. The scopes are the reads, plus setup when the
   owner chose "Set up and configure". A claim never gives the assistant
   control; a phone can have it (step 7).

4. **Wrong codes lock the claim for a while.** The box counts wrong codes
   that come with a valid offer signed by FTW Cloud, so a stranger without
   one cannot lock the owner out. After five within an hour it refuses
   claims for an hour and says so on its welcome page. FTW Cloud applies its invitation limits per address and overall.
   A guess reaches only a box whose `lookup` matches, so a random guess
   rarely reaches a box at all.

5. **After the claim nothing is special.** The assistant reaches the box
   through the owner's connection, as after any approval. Setup runs as
   [ADR 0011](0011-agent-led-setup.md) describes: a draft, the owner's yes
   in the chat for each save and restart, and Core's checks. The owner can
   add a house password, a phone or control later, by asking the
   assistant or on the box's page.

6. **Starting over takes the box.** An owner who lost access resets the
   claim on the box's page or with `ftw claim reset` on the box. On the
   page, the owner signs in first with the house password if one is set;
   without one, the page on the home network is the owner's (see the
   19 December 2026 note under Security). That removes every agent and
   always makes a new claim code, shown on the page and by `ftw claim`; the
   label's code stops working. Reflashing a card from the image restores
   the label's code, as it restores the Wi-Fi password. On the box itself,
   `ftw password reset` and `ftw claim reset` need neither password nor
   code; the box image runs both when the owner puts an empty
   `ftw-reset.txt` on the card.

7. **A phone joins in the same flow, and may control.** Fredrik chose this
   on 9 December 2026, so that the owner gets the app without the home
   network or the box's page. The phone gets the rights of a phone paired
   on the box's page today. It joins one of two ways:

   - **The assistant gives a link.** An assistant with setup asks the box
     for a phone link and answers with `https://app.ftw.energy/p#…` and
     links to the App Store and Google Play. The box makes the token as it
     does for its own QR code, and only its hash enters the roster. A link
     made for an assistant works once and for five minutes, since it
     passes through the chat and its maker's logs. Built: the box's
     `phone_link` setup action and FTW Cloud's `phone_link` tool
     ([agents.md](../agents.md#technical-reads-and-setup)). The answer
     links to the App Store only, for now. The box refuses a link once it
     has any phone, and when it has no home at FTW Cloud.
   - **The label opens the app.** When the app is on the phone, the
     label's QR code opens it instead of the claim page, through universal
     links on `cloud.ftw.energy` and Android app links. The app claims the
     box with the code and becomes the owner's phone. Without the app, the
     claim page offers the assistants and a link to get the app. Not built
     yet.

   The box lists each phone with when and how it joined, and the owner can
   remove it there, in the app or by asking the assistant. Built: how a
   phone joined (`via`), and "Added by your assistant" on the box's page;
   removal by asking the assistant is not. An assistant
   adds the box's first phone on its own. Open, for Fredrik: whether a
   later phone from the assistant waits for a yes on a paired phone or the
   house password, as step 6 asks before access widens on an owned box.

## What FTW Cloud learns before the claim

The home id, the box's address, when traffic goes, that the box waits for
its owner, and 24 bits of the code's hash. This is less than a linked box
sends today and nothing about the home's energy. When the owner scans or
types the code, FTW Cloud sees the whole code in transit to the box. It does
not store it, and a claimed code is spent: a reset draws a new one.

## Security

- Holding the code is owning an unclaimed box, as holding the label's Wi-Fi
  password is joining its network. Keep the label; whoever reads it first
  can claim the box. The owner sees which assistant has the box, and step 6
  undoes a stranger's claim.
- Someone inside FTW Cloud knows 24 bits of a waiting box's code. The other
  26 bits can only be guessed against the box, which counts wrong codes. FTW
  Cloud sees a code whole only when its owner uses it, and then the box has
  an owner.
- A claim gives the assistant reads and setup, never control. Core
  validates every saved setting and every command, as for any agent.
- Setup now covers adding a phone that may control. The setup right's text,
  on Settings → Access and on FTW Cloud's consent page, says so. An
  assistant tricked by what it reads could hand a link to a stranger; the
  link's five minutes, its single use and the box's phone list limit that.
- Whoever reads the label of a waiting box can now take control through the
  app, not only setup through an assistant. Keep the label as a key.
- A phone added either way sends commands that Core validates, as any
  phone's do.
- The box's own page stays open on the home network while no house
  password is set, before and after the box has an owner. With the lock off,
  whoever reaches the page at home is the owner, as on every other route
  (Fredrik, 25 October 2026). From 9 December 2026 a box with an owner and
  no password asked for the claim code before anyone at home changed who
  has access. That locked out an owner whose assistant had set the box up:
  a balena box has no label, and the page hides the code once the box is
  owned. Fredrik dropped it on 19 December 2026 ("krångla inte till med
  lösenord … enkelt!"). An owner who wants the home network kept out sets a
  house password; then the page asks for it on every change.

## What changes

- **Core:** the claim code and its store; linking while unclaimed; the
  roster's `claim` entry; the `ftw.box.claim.v1` message, with its wrong-code
  count; the welcome page's code and its off switch; `ftw claim reset`;
  `install.sh` output. For step 7: a phone link an assistant with setup can
  ask for; a claim from the app that pairs a phone; how each phone joined.
- **FTW Cloud:** the code field on the connection page; lookup by
  roster; the claim over Noise; `box_add` and setup texts that ask for the
  label's code; the "Open my box" link removed. For step 7: a tool that
  returns the phone link; `apple-app-site-association` and `assetlinks.json`
  on `cloud.ftw.energy`; "Get the app" on the claim page; the setup right's
  text.
- **Apps:** the iPhone and Android apps open `cloud.ftw.energy/claim` links
  and claim the box.
- **Box image:** `provision.py` writes the code to `ftw-box.json`, the
  register and the label.
- **Contract:** the message tag and the roster field are protocol shapes
  in `go/protocol`, with golden vectors that FTW Cloud tests against. They
  are not registry names, as [protocol-cloud.md](../protocol-cloud.md)
  says of signing tags and field names.
- **Docs:** [protocol-cloud.md](../protocol-cloud.md),
  [agents.md](../agents.md), the box guide and the website's box page.

## Evidence before release

- The simulation: a new box from the image, claimed by ChatGPT and by
  Claude without opening the box's page, then set up; the same from the
  label's QR code; a second box added with `box_add`; a wrong code five
  times; `ftw claim reset`; a guest on the home network trying to reset a
  claimed box; a phone added by ChatGPT and by Claude; the label's QR code
  on a phone with the app and on one without; a phone link used twice and
  one used after five minutes.
- Tests for the code's store, the lookup, constant-time checks, the count,
  an offer for another home, a box that already has an owner, and a claim
  that never grants control.
- One given-away box set up by a colleague who has not done it before,
  with cable, from the label alone.
