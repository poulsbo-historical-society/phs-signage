#!/usr/bin/env bash
# Remove the player software from a Pi.
#
# By default the media library and configuration are kept, so this can be used
# to back the software out without losing content. Pass --purge to remove
# everything.
set -euo pipefail

PURGE="no"
[ "${1:-}" = "--purge" ] && PURGE="yes"
[ "$(id -u)" -eq 0 ] || { echo "run this with sudo" >&2; exit 1; }

systemctl disable --now phs-player 2>/dev/null || true
rm -f /etc/systemd/system/phs-player.service
rm -f /etc/sudoers.d/phs-player
rm -f /etc/logrotate.d/phs-player
rm -f /etc/systemd/journald.conf.d/phs-player.conf
rm -f /usr/local/bin/phs-player /usr/local/bin/phs-player.previous
systemctl daemon-reload

if [ "$PURGE" = "yes" ]; then
  echo "removing configuration, media and the service account"
  rm -rf /etc/phs-player /var/lib/phs-player /var/log/phs-player
  userdel phs-player 2>/dev/null || true
else
  echo "kept /etc/phs-player and /var/lib/phs-player (pass --purge to remove them)"
fi
