#!/usr/bin/env bash
# go/internal/cloudlink links the box to FTW Cloud, which never chooses an
# action: it carries the phones' sessions unread and, when an owner allows
# it, a readable copy. This check keeps the uplink's build graph honest:
# it may import go/protocol and nothing else of the box's own, so no control,
# API, loadpoint, planner or driver code can be reached from the code that
# talks to the service. Its tests are held to the same rule. The one other
# package it may use is internal/durablefile, which writes a file and imports
# only the standard library; anything that package imported from the box
# would still show up here.

set -euo pipefail

cd "${1:-go}"

reached=$(go list -deps -test -f '{{.ImportPath}}' ./internal/cloudlink | awk '
  $1 ~ /^github\.com\/srcfl\/ftw\/go\// &&
  $1 !~ /^github\.com\/srcfl\/ftw\/go\/protocol(\/|$)/ &&
  $1 != "github.com/srcfl/ftw/go/internal/durablefile" &&
  $1 !~ /^github\.com\/srcfl\/ftw\/go\/internal\/cloudlink(\.test| |$)/ { print $1 }
' | sort -u)

if [ -n "${reached}" ]; then
  echo "go/internal/cloudlink may import only go/protocol and internal/durablefile from the box. It reaches:" >&2
  printf '%s\n' "${reached}" >&2
  exit 1
fi

echo "go/internal/cloudlink: $(go list -deps ./internal/cloudlink | wc -l | tr -d ' ') packages, none from the box but go/protocol and internal/durablefile"
