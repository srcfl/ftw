#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CLASSIFIER="${ROOT}/.github/scripts/classify-test-changes.sh"

assert_paths() {
  local paths="$1"
  shift
  local actual expected
  actual="$(printf '%s\n' "${paths}" | bash "${CLASSIFIER}")"
  expected="$(printf '%s\n' "$@")"
  if [ "${actual}" != "${expected}" ]; then
    echo "unexpected test-suite routing for: ${paths}" >&2
    diff -u <(printf '%s\n' "${expected}") <(printf '%s\n' "${actual}") >&2 || true
    exit 1
  fi
}

# This was the release hole: before the special case came first, this path
# matched drivers/* and selected only core.
assert_paths 'drivers/BUNDLED_SOURCE.json' \
  'core=true' 'optimizer=false' 'web=false' 'drivers=true' 'compose=false'

assert_paths 'drivers/example.lua' \
  'core=true' 'optimizer=false' 'web=false' 'drivers=true' 'compose=false'

assert_paths 'config.example.yaml' \
  'core=true' 'optimizer=false' 'web=false' 'drivers=false' 'compose=false'

# The web tests read every file here. With only core selected, two assistant
# ops reached master without words on the approval page.
while IFS= read -r path; do
  case "$(printf '%s\n' "${path}" | bash "${CLASSIFIER}")" in
    *web=true*) ;;
    *) echo "a web test reads ${path}, but its change does not run the web tests" >&2; exit 1 ;;
  esac
done < <(cd "${ROOT}" && grep -rhoE --include='*.test.mjs' --exclude-dir=node_modules '(\.\./)+(contract|go)/[A-Za-z0-9_./-]+' web | sed -E 's#^(\.\./)+##' | sort -u)

assert_paths 'contract/registry.yaml' \
  'core=true' 'optimizer=false' 'web=true' 'drivers=false' 'compose=false'

# Editing the race command alone must exercise it in CI.
assert_paths '.github/scripts/race.sh' \
  'core=true' 'optimizer=false' 'web=false' 'drivers=false' 'compose=false'

assert_paths '.github/workflows/test.yml' \
  'core=true' 'optimizer=true' 'web=true' 'drivers=true' 'compose=true'

assert_paths '.github/scripts/classify-test-changes.sh' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths '.github/workflows/release-assets.yml' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths 'scripts/promote-paired-latest.sh' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths 'scripts/check-legacy-release-line.sh' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths 'scripts/github-release-by-id.sh' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths 'scripts/test-github-release-by-id.sh' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths 'scripts/check-stable-release.py' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths 'scripts/upgrade-paired-release.sh' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

assert_paths 'scripts/test-upgrade-paired-release.sh' \
  'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'

for path in deploy/docker/.dockerignore deploy/balena/docker-compose.yml deploy/balena/mdns/publish.sh scripts/test-balena-mdns.sh docs/native-beta.md docs/setup-guide/update-sv.md scripts/test_install_docs.py scripts/test-release-docker-context.sh scripts/ftwctl.py scripts/test_ftwctl.py scripts/install.sh scripts/test-install-native.sh scripts/testdata/install/github-releases-page.json; do
  assert_paths "$path" \
    'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'
done

# Pages that carry the install line run the install-docs test.
for path in README.md docs/install.md docs/setup-guide/install-sv.md docs/setup-guide/en.md docs/setup-guide/es.md; do
  assert_paths "$path" \
    'core=false' 'optimizer=false' 'web=false' 'drivers=false' 'compose=true'
done

echo "test workflow path classifier contract passed"
