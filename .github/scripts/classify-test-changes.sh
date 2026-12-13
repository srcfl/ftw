#!/usr/bin/env bash
# Classify the paths changed by test.yml. Keep this beside the workflow so
# the routing rules have a small, deterministic contract test.

set -euo pipefail

core=false
optimizer=false
web=false
drivers=false
compose=false

while IFS= read -r file; do
  [ -n "${file}" ] || continue
  case "${file}" in
    # A pin move changes the released driver set even though it is JSON, not
    # Lua. It must therefore run both snapshot checks and the normal core
    # suite that validates the generated driver facts.
    drivers/*.lua|drivers/BUNDLED_SOURCE.json|scripts/sync-bundled-drivers.sh)
      core=true
      drivers=true
      ;;
    # contract/ is here because the Go suite checks the generated constants
    # against the registry.
    go/*|contract/*|drivers/*|config*.yaml|Dockerfile|.dockerignore|.github/scripts/race.sh)
      core=true
      ;;
    optimizer/*|Dockerfile.optimizer|go/internal/mpc/*|go/cmd/ftw/main.go)
      optimizer=true
      ;;
    web/*|package.json|package-lock.json)
      web=true
      ;;
    deploy/docker/*|deploy/balena/*|scripts/test-balena-mdns.sh|README.md|docs/install.md|docs/native-beta.md|docs/setup-guide/*.md|scripts/test_install_docs.py|scripts/test-release-docker-context.sh|Dockerfile|Dockerfile.optimizer|docker-compose*.yml|scripts/enable-modular-stack.sh|scripts/migrate-legacy-compose.sh|scripts/upgrade-paired-release.sh|scripts/test-upgrade-paired-release.sh|scripts/test-modular-compose.sh|scripts/test-container-boundaries.sh|scripts/install-macos.sh|.github/scripts/classify-test-changes.sh|.github/scripts/test-change-classifier.sh)
      compose=true
      ;;
    .github/workflows/beta.yml|.github/workflows/release.yml|scripts/install.sh|scripts/test-install-native.sh|scripts/testdata/install/*|.github/workflows/release-assets.yml|scripts/check-legacy-release-line.sh|scripts/check-stable-release.py|scripts/package-linux.py|scripts/test_package_linux.py|scripts/ftwctl.py|scripts/test_ftwctl.py|scripts/upload-release-assets.sh|scripts/test-upload-release-assets.sh|scripts/check-ghcr-write-access.sh|scripts/test-ghcr-write-access.sh|scripts/test-exact-image-promotion.sh|scripts/github-release-by-id.sh|scripts/test-github-release-by-id.sh|scripts/promote-paired-latest.sh|scripts/test-promote-paired-latest.sh)
      compose=true
      ;;
    Makefile|.github/workflows/test.yml)
      core=true
      optimizer=true
      web=true
      drivers=true
      compose=true
      ;;
  esac
  case "${file}" in
    optimizer/*|Dockerfile.optimizer|go/internal/mpc/*|go/cmd/ftw/main.go)
      optimizer=true
      ;;
  esac
  # The web tests read these too: the page's words follow the registry, and
  # its limits and modes follow these Go files.
  case "${file}" in
    contract/*|go/protocol/testdata/invitation-vectors.json|go/internal/api/api_control_capability.go|go/internal/api/api_control_feedback.go|go/internal/config/planner_prefs.go|go/internal/loadpoint/load_balancer.go)
      web=true
      ;;
  esac
done

printf 'core=%s\noptimizer=%s\nweb=%s\ndrivers=%s\ncompose=%s\n' \
  "${core}" "${optimizer}" "${web}" "${drivers}" "${compose}"
