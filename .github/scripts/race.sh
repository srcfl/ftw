#!/usr/bin/env bash
# Runs the Go race detector on the packages whose goroutines share state
# with the control loop. Same command locally and in CI:
#   bash .github/scripts/race.sh
# Races in #787 and #789 merged because no check ran -race; on their parent
# commits this command fails with WARNING: DATA RACE.
set -euo pipefail
cd "$(dirname "$0")/../../go"
# Wall-clock budget tests assert speed, not memory safety. The race
# detector makes code 5-10x slower, so they fail here without a bug; the
# plain test job still runs them.
skip='^TestForecastRetentionLargeOverflowWithinScoringBudget$'
# internal/state alone took 760-898 s under -race on hosted runners in
# December 2026, so a 900 s limit failed it by chance. The limit is per
# package binary.
exec go test -race -count=1 -timeout 1800s -skip "$skip" \
  ./internal/control/... ./internal/loadpoint/... ./internal/telemetry/... \
  ./internal/drivers/... ./internal/api/... ./internal/state/... \
  ./internal/mpc/... ./internal/cars/... ./internal/appproto/... \
  ./internal/appuplink/... ./internal/ocpp/... ./internal/ha/... \
  ./internal/config/... ./internal/backup/... ./internal/notifications/... \
  ./internal/diskcheck/... \
  ./cmd/ftw/...
