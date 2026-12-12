# /// script
# requires-python = ">=3.10"
# dependencies = ["segno==1.6.6"]
# ///
"""Make one FTW box unique and print its label.

Run it on a card just flashed with the FTW box image, while the card's boot
partition is mounted (macOS mounts it at /Volumes/bootfs):

    uv run deploy/box/provision.py

It writes ftw-box.json to the boot partition: the box's name, the password
of the Wi-Fi network the box opens for setup, and the claim code its owner
types when an assistant asks for it (ADR 0014). It sets the Wi-Fi country,
and it writes a label to print (HTML with two QR codes) and a line in a
register beside it. The register holds the passwords and codes: keep it
private.

To give a reflashed card the name, password and code on its old label, pass
--id, --password and --claim.
"""

from __future__ import annotations

import argparse
import csv
import datetime
import html
import json
import os
import re
import secrets
import sys
from pathlib import Path

import segno

ID_ALPHABET = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"  # no 0/O, 1/I/L
PASSWORD_ALPHABET = "23456789abcdefghjkmnpqrstuvwxyz"
# Crockford base32, as go/protocol's box claim code: no I, L, O or U.
CLAIM_ALPHABET = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
REGISTER_FIELDS = ["id", "ssid", "wifi_password", "country", "made_utc", "claim"]
# The label's first QR code: FTW Cloud's claim page, with the code in the
# fragment, which no server receives (ADR 0014).
CLAIM_URL = "https://cloud.ftw.energy/claim#"

TEXTS = {
    "sv": {
        "step1": "Koppla kabeln till routern och sätt i strömmen.",
        "step2": "Skanna koden och välj din AI-assistent.",
        "nocable": "Ingen kabel? Anslut telefonen till boxens Wi-Fi",
        "password": "Lösenord",
        "claim": "Eller ge din AI-assistent koden",
        "cloud": "Boxen väntar på dig hos FTW Cloud tills du har kopplat den.",
    },
    "en": {
        "step1": "Plug the cable into your router, then plug in the power.",
        "step2": "Scan the code and choose your AI assistant.",
        "nocable": "No cable? Join the box's Wi-Fi with your phone",
        "password": "Password",
        "claim": "Or give your AI assistant the code",
        "cloud": "The box waits for you at FTW Cloud until you connect it.",
    },
}


def new_id() -> str:
    return "".join(secrets.choice(ID_ALPHABET) for _ in range(4))


def new_password() -> str:
    # 12 characters from 31: about 59 bits, enough for WPA2.
    chars = "".join(secrets.choice(PASSWORD_ALPHABET) for _ in range(12))
    return "-".join(chars[i : i + 4] for i in range(0, 12, 4))


def new_claim() -> str:
    # Ten characters from 32: fifty bits, as NewBoxClaimCode in go/protocol.
    return "".join(secrets.choice(CLAIM_ALPHABET) for _ in range(10))


def normalize_claim(typed: str) -> str | None:
    """The code's ten characters, as NormalizeBoxClaimCode reads a typed one."""
    out = []
    for c in typed.upper():
        if c in " -\t":
            continue
        c = {"I": "1", "L": "1", "O": "0"}.get(c, c)
        if c not in CLAIM_ALPHABET:
            return None
        out.append(c)
    return "".join(out) if len(out) == 10 else None


def format_claim(code: str) -> str:
    return f"{code[:5]}-{code[5:]}"


def read_register(register: Path) -> list[dict[str, str]]:
    """Every row, with the claim column even in a register made before it."""
    if not register.exists():
        return []
    with register.open(newline="") as f:
        return [{k: row.get(k) or "" for k in REGISTER_FIELDS} for row in csv.DictReader(f)]


def wifi_qr_text(ssid: str, password: str) -> str:
    def esc(s: str) -> str:
        return re.sub(r'([\\;,":])', r"\\\1", s)

    return f"WIFI:T:WPA;S:{esc(ssid)};P:{esc(password)};;"


def default_boot() -> Path | None:
    for p in (Path("/Volumes/bootfs"), Path("/media") / os.environ.get("USER", "") / "bootfs"):
        if p.is_dir():
            return p
    return None


def check_card(boot: Path) -> None:
    cmdline = boot / "cmdline.txt"
    meta = boot / "meta-data"
    if not cmdline.is_file() or not meta.is_file():
        sys.exit(f"{boot} is not a Raspberry Pi boot partition (no cmdline.txt or meta-data).")
    if "local-hostname: ftw" not in meta.read_text():
        sys.exit(f"{boot} is not from the FTW box image: flash the image first.")


def set_country(boot: Path, country: str) -> None:
    cmdline = boot / "cmdline.txt"
    line = cmdline.read_text().strip()
    line = re.sub(r"\s*cfg80211\.ieee80211_regdom=\S*", "", line)
    cmdline.write_text(f"{line} cfg80211.ieee80211_regdom={country}\n")


def qr_svg(data: str) -> str:
    return segno.make(data, error="m").svg_inline(scale=4, border=2, dark="#000", light="#fff", omitsize=True)


def label_html(box_id: str, ssid: str, password: str, claim: str, lang: str) -> str:
    t = TEXTS[lang]
    e = html.escape
    return f"""<!doctype html>
<html lang="{lang}"><head><meta charset="utf-8"><title>{e(ssid)}</title>
<style>
@page {{ size: 90mm 55mm; margin: 0; }}
* {{ box-sizing: border-box; }}
body {{ margin: 0; font: 8pt/1.25 -apple-system, "Helvetica Neue", Arial, sans-serif; color: #000; }}
.label {{ width: 90mm; height: 55mm; padding: 3mm 5mm 4mm; display: grid; overflow: hidden;
  grid-template-columns: 1fr 20mm; grid-template-rows: auto auto 1fr; column-gap: 4mm; }}
.label + .label {{ break-before: page; }}
h1 {{ margin: 0; font-size: 13pt; letter-spacing: .02em; }}
ol {{ margin: 1mm 0 0; padding-left: 4mm; }}
.claim {{ grid-column: 1 / 3; margin-top: 1mm; }}
.claim code {{ font-size: 11pt; letter-spacing: .04em; }}
.qr svg {{ width: 20mm; height: 20mm; display: block; }}
.wifi {{ grid-column: 1 / 3; display: grid; grid-template-columns: 1fr 17mm; column-gap: 4mm;
  border-top: .3mm solid #000; margin-top: 1mm; padding-top: 1mm; align-items: end; }}
.wifi .qr svg {{ width: 17mm; height: 17mm; }}
code {{ font: 600 9pt/1.2 ui-monospace, Menlo, monospace; }}
small {{ font-size: 7pt; }}
</style></head><body>
<section class="label">
  <div>
    <h1>{e(ssid)}</h1>
    <ol><li>{e(t["step1"])}</li><li>{e(t["step2"])}</li></ol>
  </div>
  <div class="qr">{qr_svg(CLAIM_URL + claim)}</div>
  <div class="claim">{e(t["claim"])} <code>{e(format_claim(claim))}</code><br><small>{e(t["cloud"])}</small></div>
  <div class="wifi">
    <div>{e(t["nocable"])} <code>{e(ssid)}</code><br>{e(t["password"])}: <code>{e(password)}</code></div>
    <div class="qr">{qr_svg(wifi_qr_text(ssid, password))}</div>
  </div>
</section>
</body></html>
"""


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--boot", type=Path, help="the card's mounted boot partition (default: /Volumes/bootfs)")
    ap.add_argument("--id", help="keep this box name (4 to 8 capital letters or digits)")
    ap.add_argument("--password", help="keep this Wi-Fi password (8 to 63 printable ASCII characters)")
    ap.add_argument("--claim", help="keep this claim code (ten characters, as on the old label)")
    ap.add_argument("--country", default="SE", help="Wi-Fi country, two letters (default: SE)")
    ap.add_argument("--lang", choices=sorted(TEXTS), default="sv", help="language of the label (default: sv)")
    ap.add_argument("--register", type=Path, default=Path.home() / "ftw-boxes",
                    help="folder for labels and the register (default: ~/ftw-boxes)")
    args = ap.parse_args()

    boot = args.boot or default_boot()
    if boot is None:
        sys.exit("No boot partition found. Insert the flashed card or pass --boot.")
    check_card(boot)

    register = args.register / "boxes.csv"
    rows = read_register(register)
    taken = {row["id"] for row in rows}
    box_id = (args.id or new_id()).upper()
    while not args.id and (box_id in taken or (args.register / f"FTW-{box_id}.html").exists()):
        box_id = new_id()
    if not re.fullmatch(r"[A-Z0-9]{4,8}", box_id):
        sys.exit("--id must be 4 to 8 capital letters or digits.")
    password = args.password or new_password()
    if not (8 <= len(password) <= 63 and all(0x20 <= ord(c) <= 0x7E for c in password)):
        sys.exit("--password must be 8 to 63 printable ASCII characters.")
    country = args.country.upper()
    if not re.fullmatch(r"[A-Z]{2}", country):
        sys.exit("--country must be two letters, such as SE.")
    claim = normalize_claim(args.claim) if args.claim else new_claim()
    if claim is None:
        sys.exit("--claim must be ten characters from the label, such as 7KQ2M-X9TBC.")
    ssid = f"FTW-{box_id}"

    (boot / "ftw-box.json").write_text(
        json.dumps({"id": box_id, "wifi_password": password, "country": country, "claim": claim},
                   indent=2) + "\n"
    )
    set_country(boot, country)

    args.register.mkdir(parents=True, exist_ok=True)
    os.chmod(args.register, 0o700)
    label = args.register / f"{ssid}.html"
    label.write_text(label_html(box_id, ssid, password, claim, args.lang))
    rows.append({"id": box_id, "ssid": ssid, "wifi_password": password, "country": country,
                 "made_utc": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                 "claim": claim})
    # Written whole, so a register from before the claim column gains it.
    tmp = register.with_suffix(".csv.tmp")
    with tmp.open("w", newline="") as f:
        os.chmod(tmp, 0o600)
        w = csv.DictWriter(f, fieldnames=REGISTER_FIELDS)
        w.writeheader()
        w.writerows(rows)
    tmp.replace(register)

    print(f"{ssid} is ready.")
    print(f"  Wi-Fi password: {password}")
    print(f"  Claim code:     {format_claim(claim)}")
    print(f"  Label to print: {label}")
    print(f"  Register:       {register}")


if __name__ == "__main__":
    main()
