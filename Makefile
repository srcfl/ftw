# Top-level build for FTW (Go, SQLite and Lua drivers).
#
# Common targets:
#   make test                 — Go suites (full-stack e2e is separate)
#   make build                — native binaries for this machine
#   make build-arm64          — cross-compile for linux/arm64 (RPi)
#   make build-amd64          — cross-compile for linux/amd64 (x86_64 server)
#   make release-linux        — linux arm64/amd64 tarballs
#   make release              — Linux arm64/amd64 archives
#   make run-sim              — start both simulators locally
#   make dev                  — start sims + main app (hot-reload workflow)
#   make clean                — remove all build artifacts

.PHONY: help test compose-migration-test container-boundary-test release-workflow-test build build-arm64 build-amd64 release release-linux release-linux-arm64 release-linux-amd64 \
        run-sim sim-ocpp dev fmt vet clean e2e siterig siterig-full siterig-fast siterig-replay siterig-random siterig-coverage siterig-judge ci ci-ui docs \
		verify verify-all install-hooks driver-repository-validate driver-versions protocol-boundary cloudlink-boundary \
        drivers drivers-present driver-versions-across-pin box-test box-net box-image box-image-test box-wifi-test

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.Version=$(VERSION)
# Ordinary Core has no native database or compiler dependency.
export CGO_ENABLED := 0
export VERSION
GO_TAGS := netgo,osusergo

help:
	@echo "FTW — Go + Lua EMS"
	@echo ""
	@echo "Targets:"
	@echo "  test                 run Go suites"
	@echo "  build                native binaries into bin/"
	@echo "  build-arm64          cross-compile for linux/arm64"
	@echo "  build-amd64          cross-compile for linux/amd64"
	@echo "  release-linux        linux tarballs in release/"
	@echo "  release              Linux archives"
	@echo "  run-sim              start Ferroamp + Sungrow simulators"
	@echo "  sim-ocpp             dial Evify OCPP chargers at a running FTW"
	@echo "  dev                  start sims + main app against config.local.yaml"
	@echo "  e2e                  run the full-stack e2e test"
	@echo "  update-chain         install, update, crash and roll back real builds"
	@echo "  verify               fast pre-commit: test + compose + vet + build"
	@echo "  verify-all           pre-push: verify + Linux builds"
	@echo "  install-hooks        install git pre-commit + pre-push hooks (opt-in)"
	@echo "  driver-repository-validate  build and validate unsigned driver release artifacts"
	@echo "  driver-versions      require changed Lua drivers to increase SemVer"
	@echo "  driver-versions-across-pin  same rule, asked of the pinned snapshots"
	@echo "  ci                   run local CI incl. browser smoke"
	@echo "  ci-ui                browser smoke against FTW_BASE_URL"
	@echo "  fmt vet              Go format + static checks"
	@echo "  protocol-boundary    prove go/protocol imports nothing from the box"
	@echo "  cloudlink-boundary   prove the FTW Cloud uplink reaches no control code"
	@echo "  drivers              fetch drivers/ from the pinned device-drivers commit"
	@echo "  box-test             test ftw-box-net, the FTW box's network helper"
	@echo "  box-image TAG=v0.X.Y build the FTW box image for a Raspberry Pi (docs/ftw-box.md)"
	@echo "  box-image-test IMAGE=… boot a built box image in a container and check it"
	@echo "  box-wifi-test        test ftw-box-net's Wi-Fi in a VM with simulated radios"
	@echo "  clean                nuke build artifacts"

# ---- Bundled drivers ----
#
# drivers/ is a snapshot of srcfl/device-drivers at the commit pinned in
# drivers/BUNDLED_SOURCE.json. It is fetched, not authored here. The Go tests
# read it and the release tarballs carry it,
# so it has to be populated before any of those run.

# Fetch the snapshot. Safe to re-run; it writes the same bytes every time.
drivers:
	bash scripts/sync-bundled-drivers.sh

# Cheap enough to run before every test invocation: when the snapshot is on
# disk this costs one ls and no network, which is every run after the first.
#
# When it is not on disk the answer is to fetch it, not to stop and explain
# how. A fresh clone or worktree has an empty drivers/ -- they are gitignored
# -- and telling four people in a row to run one specific command is a worse
# use of their afternoon than running it for them. `go test` already downloads
# its modules on a fresh checkout; this is the same bargain, once.
drivers-present:
	@ls drivers/*.lua >/dev/null 2>&1 || { \
	  echo "drivers/ is empty; fetching the snapshot pinned in drivers/BUNDLED_SOURCE.json"; \
	  $(MAKE) --no-print-directory drivers || { \
	    echo "" >&2; \
	    echo "Could not fetch the bundled drivers. They come from" >&2; \
	    echo "srcfl/device-drivers over the network and are not in git, so this" >&2; \
	    echo "needs curl, jq and a route out. Fix that and run 'make drivers'," >&2; \
	    echo "or copy drivers/*.lua from a checkout that already has them." >&2; \
	    exit 1; }; }

# ---- Testing ----

test: drivers-present
	cd go && go test -tags=$(GO_TAGS) ./...
	cd go/protocol && go test ./...

compose-migration-test:
	bash -n scripts/enable-modular-stack.sh scripts/migrate-legacy-compose.sh scripts/upgrade-paired-release.sh scripts/install-macos.sh scripts/sync-bundled-drivers.sh scripts/check-driver-versions.sh scripts/check-debian-base.sh
	bash scripts/test-modular-compose.sh
	bash scripts/test-upgrade-paired-release.sh

container-boundary-test: release-workflow-test
	bash scripts/test-balena-mdns.sh
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_install_docs.py'
	bash scripts/test-release-docker-context.sh

release-workflow-test:
	bash scripts/test-install-native.sh
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_ftwctl.py'
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_package_linux.py'
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_check_native_release_order.py'
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_check_native_schema.py'
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_write_native_release_notes.py'
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_ha_addon_dispatch.py'
	bash scripts/test-upload-release-assets.sh
	bash -n scripts/build-core.sh

e2e: drivers-present
	cd go && FTW_E2E=1 go test ./test/e2e -v -timeout 180s

# The native update chain with real builds: install, update through a release
# mirror, three kills in probation, then a binary rollback. Run it before
# every stable. UPDATE_CHAIN_FROM (or FTW_UPDATE_CHAIN_FROM) lists the
# releases to update from; by default the last three betas before HEAD. With
# no beta tags the test fails; UPDATE_CHAIN_FROM=tree builds the previous
# release from this tree instead.
UPDATE_CHAIN_FROM ?= $(or $(FTW_UPDATE_CHAIN_FROM),$(shell git tag --list 'v0.*-beta.*' --merged HEAD --no-contains HEAD --sort=-v:refname 2>/dev/null | head -3))
.PHONY: update-chain
update-chain:
	cd go && FTW_UPDATE_CHAIN=1 FTW_UPDATE_CHAIN_FROM="$(UPDATE_CHAIN_FROM)" \
		go test -count=1 -timeout 60m -run 'TestUpdateChain$$' -v ./cmd/ftw-launcher/

# FTW against device-simulator's house with a real fuse
# (go/test/site/README.md). SITERIG_SET is short, full or scenario names;
# SITERIG_LANES runs that many at once on ports 100 apart.
SITERIG_SET ?= short
SITERIG_LANES ?= 2
siterig: drivers-present
	cd go && FTW_SITE=$(SITERIG_SET) FTW_SITE_LANES=$(SITERIG_LANES) \
		go test -count=1 -timeout 300m -run 'TestSite$$' -v ./test/site/

siterig-full:
	$(MAKE) siterig SITERIG_SET=full

# Every scenario on a clock that runs five times as fast
# (go/test/site/fastclock): about 10 min in ten lanes. Linux only.
# SITERIG_SET on the command line picks scenarios; without it, every one.
siterig-fast:
	overlay=$$(cd go && go run ./test/site/runner -overlay 5) && \
		GOFLAGS="$(GOFLAGS) -overlay=$$overlay" $(MAKE) siterig \
		SITERIG_SET=$(if $(filter command line,$(origin SITERIG_SET)),$(SITERIG_SET),full)

# Real households' days (go/test/site/replay_test.go): one each of winter,
# summer, snow, high load and gaps, a whole day each on a clock REPLAY_SPEED
# times as fast. Nightly, not per pull request: about 75 min a day at 20x.
# FTW_RESEARCH_DATA is the research days' directory (default
# ~/.local/share/ftw-research/episodes where it exists); the days are private
# and never enter the repository, and without them the replays skip. The test's
# own timeout runs on the fast clock too.
REPLAY_SPEED ?= 20
REPLAY_SET ?= replay
siterig-replay: drivers-present
	overlay=$$(cd go && go run ./test/site/runner -overlay $(REPLAY_SPEED)) && \
		cd go && GOFLAGS="$(GOFLAGS) -overlay=$$overlay" FTW_SITE=$(REPLAY_SET) \
		FTW_SITE_LANES=$(SITERIG_LANES) go test -count=1 -timeout 200h -run 'TestSite$$' -v ./test/site/

# Random cases: SEED=n replays one, COUNT=m runs m seeds from SEED.
SEED ?= 1
COUNT ?= 1
siterig-random:
	$(MAKE) siterig SITERIG_SET=random:$(SEED):$(COUNT)

# Which fault-catalog entries have a scenario: CATALOG=path/to/catalog.yaml
siterig-coverage:
	cd go && FTW_SITE_CATALOG=$(CATALOG) go test -count=1 -run TestCatalogCoverage -v ./test/site/

# Judge a recorded run again with the current criteria: DIR=results directory
siterig-judge:
	cd go && FTW_SITE_JUDGE=$(DIR) go test -count=1 -run 'TestJudge$$' -v ./test/site/

driver-repository-validate: drivers-present
	cd go && go run ./cmd/ftw-driver-repository publish -unsigned -drivers ../drivers -output ../dist/driver-repository -base-url https://example.invalid/releases/download/drivers-local -repository https://github.com/srcfl/ftw

DRIVER_BASE ?= origin/master
driver-versions:
	cd go && go run ./cmd/ftw-driver-repository check-versions -repo-root .. -base $(DRIVER_BASE) -head WORKTREE

# The same rule asked of the pins rather than of this repository's history:
# a bundled driver whose bytes moved between the old pin and the new one must
# have moved its version too. Quiet when the pin has not moved.
driver-versions-across-pin:
	bash scripts/check-driver-versions.sh $(DRIVER_BASE)

ci:
	./scripts/ci-local.sh

ci-ui:
	./scripts/ci-ui-browser.sh $${FTW_BASE_URL:-http://localhost:8080}

# ---- Fast local verification ----
#
# verify covers the fast implementation suites. Full-stack e2e and browser
# smoke remain explicit so the common local loop does not pay their startup
# cost; `make ci` runs both before handoff.
#
# verify-all checks both supported Linux targets on the developer host.

verify: test compose-migration-test container-boundary-test release-workflow-test native-solver-test protocol-boundary cloudlink-boundary box-test
	cd go && go vet -tags=$(GO_TAGS) ./...
	cd go/protocol && go vet ./...
	cd go && go build -tags=$(GO_TAGS) ./...
	@echo "verify: vet + test + build clean"

verify-all: verify
	FTW_BUILD_ALL=1 bash scripts/build-core.sh linux arm64 bin/verify-linux-arm64
	FTW_BUILD_ALL=1 bash scripts/build-core.sh linux amd64 bin/verify-linux-amd64
	@echo "verify-all: local checks and Linux builds clean"

install-hooks:
	@cp scripts/git-hooks/pre-commit .git/hooks/pre-commit
	@cp scripts/git-hooks/pre-push   .git/hooks/pre-push
	@chmod +x .git/hooks/pre-commit .git/hooks/pre-push
	@echo "git hooks installed — uninstall with: rm .git/hooks/pre-commit .git/hooks/pre-push"

# ---- Native builds ----

build:
	bash scripts/build-core.sh "$$(go env GOHOSTOS)" "$$(go env GOHOSTARCH)" bin
	@if [ "$$(go env GOHOSTOS)" = windows ]; then \
		cp bin/ftw.exe bin/forty-two-watts.exe; \
	else ln -sf ftw bin/forty-two-watts; fi
	cd go && go build -tags=$(GO_TAGS) -ldflags="$(LDFLAGS)" -o ../bin/sim-ferroamp ./cmd/sim-ferroamp
	cd go && go build -tags=$(GO_TAGS) -ldflags="$(LDFLAGS)" -o ../bin/sim-sungrow ./cmd/sim-sungrow
	cd go && go build -tags=$(GO_TAGS) -ldflags="$(LDFLAGS)" -o ../bin/sim-ocpp ./cmd/sim-ocpp
	@ls -la bin/

build-arm64:
	bash scripts/build-core.sh linux arm64 bin/linux-arm64
	@cp bin/linux-arm64/ftw bin/ftw-linux-arm64
	@cp bin/linux-arm64/ftw-backup bin/ftw-backup-linux-arm64
	@cp bin/ftw-linux-arm64 bin/forty-two-watts-linux-arm64

build-amd64:
	bash scripts/build-core.sh linux amd64 bin/linux-amd64
	@cp bin/linux-amd64/ftw bin/ftw-linux-amd64
	@cp bin/linux-amd64/ftw-backup bin/ftw-backup-linux-amd64
	@cp bin/ftw-linux-amd64 bin/forty-two-watts-linux-amd64

# ---- The FTW box ----
#
# A Raspberry Pi image with FTW installed and ftw-box-net for the first
# connection. The image build needs Linux and root; on a Mac it runs in the
# OrbStack machine BOX_MACHINE. See docs/ftw-box.md.

BOX_MACHINE ?= ftw-box-build

box-test:
	cd go/tools/box-net && go vet ./... && go test ./...

box-net:
	cd go/tools/box-net && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
		go build -trimpath -ldflags="-s -w" -o ../../../bin/box/ftw-box-net .

box-image: box-net
	@test -n "$(TAG)" || { echo "usage: make box-image TAG=v0.X.Y[-beta.N]"; exit 2; }
ifeq ($(shell uname -s),Darwin)
	orb -m $(BOX_MACHINE) -u root ./deploy/box/build-image.sh --tag $(TAG) --box-net bin/box/ftw-box-net --out bin/box $(if $(ARCHIVE),--archive $(ARCHIVE))
else
	sudo ./deploy/box/build-image.sh --tag $(TAG) --box-net bin/box/ftw-box-net --out bin/box $(if $(ARCHIVE),--archive $(ARCHIVE))
endif

box-wifi-test: box-net
	./deploy/box/test-wifi.sh bin/box/ftw-box-net

box-image-test:
	@test -n "$(IMAGE)" || { echo "usage: make box-image-test IMAGE=bin/box/ftw-box-….img.xz"; exit 2; }
ifeq ($(shell uname -s),Darwin)
	orb -m $(BOX_MACHINE) -u root ./deploy/box/test-image.sh $(IMAGE)
else
	sudo ./deploy/box/test-image.sh $(IMAGE)
endif

# ---- Release archives ----

release: release-linux

release-linux: release-linux-arm64 release-linux-amd64

release-linux-arm64: drivers-present build-arm64
	python3 scripts/package-linux.py arm64

release-linux-amd64: drivers-present build-amd64
	python3 scripts/package-linux.py amd64

# ---- Dev workflow ----

config.local.yaml: config.local.example.yaml
	@cp config.local.example.yaml config.local.yaml
	@mkdir -p dev-data
	@echo "Created config.local.yaml from the simulator template."

run-sim:
	@echo "Starting simulators (Ctrl+C to stop)..."
	@trap 'kill 0' SIGINT; \
	(cd go && go run ./cmd/sim-ferroamp) & \
	(cd go && go run ./cmd/sim-sungrow) & \
	wait

# Charge-point client: needs a running FTW with ocpp.enabled (see
# config.local.example.yaml). Tesla Wall Connector is in the catalog but has
# no OCPP and is skipped.
sim-ocpp:
	cd go && go run ./cmd/sim-ocpp -all -plug

dev: config.local.yaml
	@mkdir -p dev-data
	@echo "Starting sims + main app (Ctrl+C to stop)..."
	@trap 'kill 0' SIGINT; \
	(cd go && go run ./cmd/sim-ferroamp) & \
	(cd go && go run ./cmd/sim-sungrow) & \
	sleep 2 && \
	(cd go && go run ./cmd/ftw -config ../config.local.yaml -web ../web) & \
	wait

# ---- Hygiene ----

fmt:
	cd go && go fmt ./...
	cd go/protocol && go fmt ./...

vet:
	cd go && go vet -tags=$(GO_TAGS) ./...
	cd go/protocol && go vet ./...

# go/protocol is the wire format FTW Cloud imports. It is its own module, so
# ./... in go/ skips it, and it must build without the box.
protocol-boundary:
	bash .github/scripts/check-protocol-boundary.sh go/protocol

cloudlink-boundary:
	bash .github/scripts/check-cloudlink-imports.sh go

clean:
	rm -rf bin release
	cd go && go clean

docs:
	@echo "see docs/ for:"
	@ls -1 docs/

# Optional proprietary worker: verify bundled artifacts and the Core boundary.
.PHONY: native-solver-check native-solver-test
native-solver-check:
	python3 optimizer/native/verify.py
	python3 -m unittest discover -s optimizer/native -p verify_test.py

native-solver-test: native-solver-check
	@binary="$$(python3 optimizer/native/verify.py --host-binary)"; \
	if [ -n "$$binary" ]; then cd go && FTW_NATIVE_SOLVER="$$binary" FTW_FORECAST_WORKER="$$binary" go test -count=1 ./internal/mpc ./internal/energyforecast ./cmd/ftw -run 'Native|RustForecastHost'; \
	else echo "Native execution tests skipped: no bundled worker for this host"; fi
