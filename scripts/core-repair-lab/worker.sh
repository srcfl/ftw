#!/usr/bin/env bash
set -euo pipefail
# Do not inherit Docker's host-dependent mask. Go tests create numbered
# TempDir children with mode 0777 before the mask is applied.
umask 022

export HOME=/tmp GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
export GOFLAGS=-mod=readonly CGO_ENABLED=0 GOMAXPROCS=2 GOGC=70
export GOMODCACHE=/opt/ftw-deps GOCACHE=/work/go-cache GOTMPDIR=/work/go-tmp

check_limits() {
  # The host also passes limits to Docker. Check cgroup v2 inside the container
  # so a daemon that silently ignores a limit cannot run a candidate.
  local memory swap pids quota period
  read -r memory < /sys/fs/cgroup/memory.max
  read -r swap < /sys/fs/cgroup/memory.swap.max
  read -r pids < /sys/fs/cgroup/pids.max
  read -r quota period < /sys/fs/cgroup/cpu.max
  [[ $memory =~ ^[0-9]+$ && $memory -le 2684354560 && $swap = 0 &&
     $pids =~ ^[0-9]+$ && $pids -le 128 && $quota =~ ^[0-9]+$ &&
     $period =~ ^[0-9]+$ && $period -gt 0 && $quota -le 2*period ]]
}

case "${1:-}" in
  check)
    [[ $# = 1 ]] && check_limits
    ;;
  apply)
    [[ $# = 1 ]]
    mkdir /work/source
    tar --extract --file /input/base.tar --directory /work/source --no-same-owner
    cd /work/source
    git init --quiet --template=''
    git add --force --all
    baseline=$(git write-tree)
    git -c core.hooksPath=/dev/null apply --index --check -- /input/patch
    git -c core.hooksPath=/dev/null apply --index -- /input/patch
    # Keep the fixed test corpus and all locks identical to the trusted base.
    # The patch may change source. Tests still execute inside the sandbox.
    git diff --cached --no-renames --name-only -z "$baseline" -- > /work/changes
    [[ -s /work/changes ]]
    while IFS= read -r -d '' changed; do
      case "$changed" in
        *_test.go|testdata/*|*/testdata/*|go/test/*|drivers/*|scripts/core-repair-lab*|.gitattributes|*/.gitattributes|\
        go.mod|*/go.mod|go.sum|*/go.sum|go.work|*/go.work|go.work.sum|*/go.work.sum)
          echo 'The patch changes the fixed tests, a dependency lock, or another input owned by the lab.' >&2
          exit 2
          ;;
      esac
    done < /work/changes
    for locked in go/go.mod go/go.sum go/protocol/go.mod go/protocol/go.sum drivers/BUNDLED_SOURCE.json; do
      cmp -- "$locked" "/trusted/base/$locked"
    done
    cp -- /trusted/base/drivers/*.lua drivers/
    # The build and tests run as a different unprivileged user. The sticky
    # workspace and these modes keep that user from changing the source.
    chmod -R a-w /work/source
    ;;
  build)
    [[ $# = 1 ]]
    cd /work/source/go
    mkdir -p "$GOTMPDIR"
    go build -p 1 -buildvcs=false -trimpath -tags netgo,osusergo -o /work/candidate ./cmd/ftw >&2
    ;;
  startup)
    [[ $# = 1 ]]
    # Core handles --help in flag.Parse before opening config or starting I/O.
    cd /tmp
    /work/candidate --help >&2
    sha256sum /work/candidate | cut -d ' ' -f 1
    ;;
  test)
    [[ $# = 2 ]]
    case "$2" in
      core) packages=(./...) ;;
      api) packages=(./internal/api ./internal/appproto ./internal/apiauth) ;;
      drivers) packages=(./internal/drivers ./internal/mqtt ./internal/modbus) ;;
      control) packages=(./internal/control ./internal/loadpoint) ;;
      *) exit 2 ;;
    esac
    cd /work/source/go
    # A cached success is not a test of this patch. Limit compiler and test
    # concurrency as well as the container's CPU and process count.
    go test -exec '/trusted/core-repair-worker test-exec' -p 1 -parallel 2 -count=1 -tags netgo,osusergo "${packages[@]}"
    if [[ $2 = core ]]; then
      cd protocol
      go test -exec '/trusted/core-repair-worker test-exec' -p 1 -parallel 2 -count=1 ./...
    fi
    ;;
  test-exec)
    [[ $# -ge 2 ]]
    shift
    # t.TempDir uses GOTMPDIR. Use a private test filesystem for identities
    # and keep the forecast archive's 1 GiB free-space floor away from the
    # compiler's working files and cache.
    export TMPDIR=/test-tmp GOTMPDIR=/test-tmp
    exec "$@"
    ;;
  *) exit 2 ;;
esac
