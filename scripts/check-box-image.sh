#!/usr/bin/env bash
# Says whether the published box image still holds today's onboarding.
#
# A new box runs the release inside the image it was flashed from until it
# has been set up and online, so its first setup is the image's and not the
# fleet's. deploy/balena/image-version names that release. This lists what
# has changed in onboarding between it and the release that
# deploy/balena/docker-compose.yml names, or another commit.
#
#   scripts/check-box-image.sh [commit]
#
# Exits 0 when the image holds it all, 1 when a new image is needed, and 2
# when it cannot tell.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
image=$(tr -d '[:space:]' <deploy/balena/image-version)
to=${1:-$(sed -n 's/^        FTW_VERSION: //p' deploy/balena/docker-compose.yml)}
for ref in "$image" "$to"; do
	git rev-parse -q --verify "$ref^{commit}" >/dev/null ||
		git fetch -q origin "refs/tags/$ref:refs/tags/$ref" 2>/dev/null ||
		{ echo "check-box-image: no release or commit $ref here" >&2; exit 2; }
done

# What a phone and a new box do together, and what the image is built from.
paths=(
	go/internal/nearby go/internal/boxwifi go/internal/appenroll go/internal/onboarding
	go/cmd/ftw/nearby.go go/cmd/ftw/app_pairing_claim.go go/cmd/ftw/box_claim.go
	go/internal/api/api_pairing_claim.go go/internal/api/api_claim.go 'go/internal/api/api_setup*.go'
	deploy/balena deploy/docker/Dockerfile
)
# The version line moves with every release and says nothing about setup.
changed=$(git diff -I '^ *FTW_VERSION: ' "$image" "$to" -- "${paths[@]}" \
	':(exclude)*_test.go' ':(exclude)deploy/balena/image-version' |
	sed -n 's/^diff --git a\/\(.*\) b\/.*/  \1/p')

if [ -z "$changed" ]; then
	echo "The box image ($image) holds the onboarding of $to."
	exit 0
fi
echo "NEW BOX IMAGE NEEDED: onboarding changed between the image ($image) and $to:"
echo "$changed"
echo "Make, test and publish a new image, then name its release in deploy/balena/image-version (AGENTS.md, Releases)."
exit 1
