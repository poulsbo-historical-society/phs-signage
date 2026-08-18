#!/usr/bin/env bash
# Upgrade the player software on a running Pi without reflashing (O-005).
#
#   scripts/deploy.sh front-gallery.local
#   scripts/deploy.sh pi@10.0.1.24
#
# Builds an arm64 binary, copies it into place and restarts the service. The
# previous binary is kept as phs-player.previous so a bad release can be
# rolled back with one command over SSH.
set -euo pipefail

TARGET="${1:-}"
if [ -z "$TARGET" ]; then
  echo "usage: scripts/deploy.sh <ssh-target>" >&2
  exit 1
fi
if [[ "$TARGET" != *@* ]]; then
  TARGET="pi@${TARGET}"
fi

cd "$(dirname "$0")/.."
./scripts/build.sh arm64

BINARY="dist/phs-player-linux-arm64"
echo "copying ${BINARY} to ${TARGET}"
scp "$BINARY" "${TARGET}:/tmp/phs-player.new"

ssh "$TARGET" 'bash -euo pipefail -s' <<'REMOTE'
sudo install -m 0755 -o root -g root /tmp/phs-player.new /usr/local/bin/phs-player.new
if [ -f /usr/local/bin/phs-player ]; then
  sudo cp -a /usr/local/bin/phs-player /usr/local/bin/phs-player.previous
fi
# Replacing the binary with a rename is atomic: the running process keeps its
# open file until systemd restarts it.
sudo mv /usr/local/bin/phs-player.new /usr/local/bin/phs-player
rm -f /tmp/phs-player.new
sudo systemctl restart phs-player
sleep 2
sudo systemctl is-active --quiet phs-player && echo "phs-player is running" || {
  echo "phs-player failed to start; rolling back" >&2
  sudo mv /usr/local/bin/phs-player.previous /usr/local/bin/phs-player
  sudo systemctl restart phs-player
  exit 1
}
/usr/local/bin/phs-player version
REMOTE
