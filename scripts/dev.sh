#!/usr/bin/env bash
# Run the player locally for development.
#
# Data lives in ./run, the Admin UI is open on localhost, and mpv is used only
# if it happens to be installed — otherwise playback is simulated so the whole
# application, including both web interfaces, still works on a workstation
# with no display.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "Simple Mode: http://127.0.0.1:8080/"
echo "Admin UI:    http://127.0.0.1:8080/admin"
echo

exec go run ./player/cmd/phs-player -dev -log-level "${LOG_LEVEL:-info}" "$@"
