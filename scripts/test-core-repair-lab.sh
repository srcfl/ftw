#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 2 ]]; then
  echo "Usage: $0 BASE_COMMIT PREPARED_IMAGE_ID" >&2
  exit 2
fi
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
runner="$root/scripts/core-repair-lab.sh"
base=$1
image=$2
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

make_patch() {
  local path=$1 operation=$2 name=$3
  git --no-replace-objects -C "$root" show "$base:$path" > "$work/before"
  python3 - "$work/before" "$work/after" "$operation" <<'PY'
import sys
from pathlib import Path

before, after, operation = sys.argv[1:]
text = Path(before).read_text()
if operation == "regression":
    site = '"Active arbitrage",'
    assert text.count(site) == 1
    text = text.replace(site, '"",', 1)
else:
    text += "\n// Core repair lab smoke fixture.\n"
Path(after).write_text(text)
PY
  local status=0
  diff -u --label "a/$path" --label "b/$path" "$work/before" "$work/after" > "$work/$name.patch" || status=$?
  [[ $status = 1 ]]
}

make_patch go/internal/control/modes_catalog.go comment pass
make_patch go/internal/control/modes_catalog.go regression fail
make_patch go/internal/control/modes_catalog_test.go comment blocked
cat > "$work/nested.patch" <<'PATCH'
--- /dev/null
+++ b/go/internal/control/go.mod
@@ -0,0 +1 @@
+module repair-fixture.invalid/control
PATCH

run_case() {
  local name=$1 image_ref=$2 expected_code=$3 expected_status=$4 expected_stage=$5 expected_reason=$6
  local code=0
  "$runner" --base "$base" --image "$image_ref" --suite control \
    --patch "$work/$name.patch" --receipt "$work/$name.receipt" > "$work/$name.stdout" || code=$?
  [[ $code = "$expected_code" ]]
  cmp "$work/$name.stdout" "$work/$name.receipt"
  python3 - "$work/$name.receipt" "$work/$name.patch" "$base" "$expected_status" "$expected_stage" "$expected_reason" <<'PY'
import hashlib
import json
from pathlib import Path
import re
import sys

report_path, patch_path, base, status, stage, reason = sys.argv[1:]
report = json.loads(Path(report_path).read_text())
assert report["schema"] == 1, report
assert report["base_commit"] == base, report
assert report["suite"] == "control", report
assert report["status"] == status and report["stage"] == stage, report
assert report["reason"] == (reason or None), report
if stage != "prepare":
    assert hashlib.sha256(Path(patch_path).read_bytes()).hexdigest() == report["patch_sha256"], report
    assert re.fullmatch(r"[a-f0-9]{64}", report["base_archive_sha256"]), report
if stage in ("test", "complete"):
    assert re.fullmatch(r"[a-f0-9]{64}", report["candidate_sha256"]), report
    assert report["binary_startup_check"] == "passed", report
else:
    assert report["candidate_sha256"] is None, report
if status == "passed":
    assert report["exit_code"] == 0, report
PY
  echo "Core repair lab smoke: $name -> $expected_status/$expected_stage"
}

printf 'earlier receipt\n' > "$work/existing.receipt"
code=0
"$runner" --base "$base" --image "$image" --suite control \
  --patch "$work/pass.patch" --receipt "$work/existing.receipt" \
  > "$work/existing.stdout" 2> "$work/existing.stderr" || code=$?
[[ $code = 2 && ! -s "$work/existing.stdout" ]]
grep -q -F -- '--receipt must name a new file' "$work/existing.stderr"
[[ $(cat "$work/existing.receipt") = 'earlier receipt' ]]

cp "$work/pass.patch" "$work/unpinned.patch"
run_case unpinned ftw-core-repair-lab:latest 2 stopped prepare immutable_prepared_image_required
run_case blocked "$image" 1 failed apply apply_failed
run_case nested "$image" 1 failed apply apply_failed
run_case pass "$image" 0 passed complete ''
run_case fail "$image" 1 failed test test_failed
