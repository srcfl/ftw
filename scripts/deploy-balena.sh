#!/usr/bin/env bash
# Deploys FTW to an openBalena fleet: the published release that
# deploy/balena/docker-compose.yml names, and no other. Every device in the
# fleet that runs an older release starts it at its next check, once as a
# trial, as `ftw update` would; one that updated itself past it keeps its own.
# Run it only with the fleet owner's yes.
#
#   scripts/deploy-balena.sh <org>/<fleet>
#
# Needs the balena CLI, logged in, and Docker. DOCKER_HOST may name a socket.
set -euo pipefail

fleet=${1:?usage: scripts/deploy-balena.sh <org>/<fleet>}
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"

git fetch -q origin master
if ! git diff --quiet origin/master -- deploy/balena deploy/docker; then
	echo "deploy/balena or deploy/docker differs from master: merge it first" >&2
	exit 1
fi
version=$(sed -n 's/^        FTW_VERSION: //p' deploy/balena/docker-compose.yml)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "$fleet gets FTW $version"
url=https://github.com/srcfl/ftw/releases/download/$version
for file in ftw-linux-arm64.tar.gz ftw-linux-arm64.tar.gz.sha256; do
	curl -fsSL --retry 3 -o "$work/$file" "$url/$file"
done
(cd "$work" && shasum -a 256 -c ftw-linux-arm64.tar.gz.sha256)
want=$(cut -c1-64 "$work/ftw-linux-arm64.tar.gz.sha256")

# The Dockerfile is a link to deploy/docker's, which a build context outside
# it cannot follow. Without the cache, a version is never an older download.
cp -RL deploy/balena "$work/stage"
docker_args=()
case "${DOCKER_HOST:-}" in unix://*) docker_args=(--docker "${DOCKER_HOST#unix://}") ;; esac
balena deploy "$fleet" --source "$work/stage" --build --nocache -n ftw-balena \
	${docker_args[@]+"${docker_args[@]}"} \
	--note "FTW $version" --release-tag ftw-version "$version"

# ftw-launcher installs Core from the package in /app/image.
got=$(docker run --rm --entrypoint sha256sum ftw-balena_ftw:latest /app/image/ftw-linux-arm64.tar.gz | cut -c1-64)
if [ "$want" != "$got" ]; then
	echo "the image holds another package than the release: pin the fleet to its earlier release; a device that started this one goes back with ftw rollback" >&2
	exit 1
fi
echo "$fleet gets FTW $version, the published package"

# The fleet has the release now; a box flashed today still starts with the
# image's. This only says so, since the deploy itself is done.
scripts/check-box-image.sh || true
