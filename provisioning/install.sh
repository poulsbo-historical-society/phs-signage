#!/usr/bin/env bash
#
# Turn a stock Raspberry Pi OS Lite (64-bit) installation into a PHS signage
# player (SPEC §6).
#
#   sudo ./provisioning/install.sh --name front-gallery
#
# Safe to re-run: every step checks the current state first (O-002), so this
# is also how a player is upgraded or repaired. Re-running never overwrites an
# existing configuration file or touches the media library.
set -euo pipefail

# --- defaults ---------------------------------------------------------------

PLAYER_NAME=""
PLAYER_ID=""
BINARY=""
LISTEN=":8080"
ADMIN_USER="admin"
ADMIN_PASSWORD=""
ADMIN_PASSWORD_HASH=""
SKIP_PACKAGES="no"
ASSUME_YES="no"

SERVICE_USER="phs-player"
CONFIG_DIR="/etc/phs-player"
DATA_DIR="/var/lib/phs-player"
LOG_DIR="/var/log/phs-player"
BIN_PATH="/usr/local/bin/phs-player"
REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# Packages needed on a stock Pi OS Lite image. mpv pulls in the video and
# audio stack; the rest is what the player and this script rely on.
PACKAGES=(mpv ca-certificates sudo logrotate)

usage() {
  cat <<'USAGE'
Usage: sudo ./provisioning/install.sh --name <player-name> [options]

Required:
  --name NAME              Human-readable player name, also the default ID
                           (for example: front-gallery)

Options:
  --id ID                  Player ID if it should differ from --name
  --binary PATH            Pre-built phs-player binary to install
                           (default: build from this checkout, or use an
                           existing dist/phs-player-linux-arm64)
  --listen ADDR            Listen address for the web interfaces (default :8080)
  --admin-user USER        Admin username (default: admin)
  --admin-password PASS    Admin password; hashed before it is written
  --admin-password-hash H  A hash from `phs-player hash-password`
  --skip-packages          Do not run apt-get
  --yes                    Do not prompt for confirmation
  -h, --help               Show this help
USAGE
}

log()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m warning:\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31m error:\033[0m %s\n' "$*" >&2; exit 1; }

# --- arguments --------------------------------------------------------------

while [ $# -gt 0 ]; do
  case "$1" in
    --name)                PLAYER_NAME="${2:-}"; shift 2 ;;
    --id)                  PLAYER_ID="${2:-}"; shift 2 ;;
    --binary)              BINARY="${2:-}"; shift 2 ;;
    --listen)              LISTEN="${2:-}"; shift 2 ;;
    --admin-user)          ADMIN_USER="${2:-}"; shift 2 ;;
    --admin-password)      ADMIN_PASSWORD="${2:-}"; shift 2 ;;
    --admin-password-hash) ADMIN_PASSWORD_HASH="${2:-}"; shift 2 ;;
    --skip-packages)       SKIP_PACKAGES="yes"; shift ;;
    --yes|-y)              ASSUME_YES="yes"; shift ;;
    -h|--help)             usage; exit 0 ;;
    *) die "unknown option: $1 (try --help)" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "run this with sudo"
[ -n "$PLAYER_NAME" ] || { usage; die "--name is required (O-004)"; }

# The ID ends up in URLs, filenames and the controller protocol, so keep it
# strict even though the display name can be anything.
PLAYER_ID="${PLAYER_ID:-$(echo "$PLAYER_NAME" | tr '[:upper:] ' '[:lower:]-' | tr -cd 'a-z0-9-')}"
[ -n "$PLAYER_ID" ] || die "--name did not produce a usable player id; pass --id explicitly"

log "Provisioning player '${PLAYER_NAME}' (id: ${PLAYER_ID})"
if [ "$ASSUME_YES" != "yes" ]; then
  read -r -p "Continue? [y/N] " reply
  case "$reply" in y|Y|yes|YES) ;; *) die "aborted" ;; esac
fi

# --- 1. packages (O-003) ----------------------------------------------------

if [ "$SKIP_PACKAGES" = "yes" ]; then
  log "Skipping package installation"
else
  missing=()
  for pkg in "${PACKAGES[@]}"; do
    dpkg -s "$pkg" >/dev/null 2>&1 || missing+=("$pkg")
  done
  if [ ${#missing[@]} -eq 0 ]; then
    log "All required packages are already installed"
  else
    log "Installing packages: ${missing[*]}"
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    apt-get install -y --no-install-recommends "${missing[@]}"
  fi
fi
command -v mpv >/dev/null 2>&1 || die "mpv is not installed and is required for playback"

# --- 2. service account -----------------------------------------------------

if id -u "$SERVICE_USER" >/dev/null 2>&1; then
  log "Service account '${SERVICE_USER}' already exists"
else
  log "Creating service account '${SERVICE_USER}'"
  useradd --system --home-dir "$DATA_DIR" --shell /usr/sbin/nologin "$SERVICE_USER"
fi

# mpv needs these to reach the GPU, the framebuffer and the sound card when
# there is no desktop session.
for group in video render audio tty input; do
  getent group "$group" >/dev/null 2>&1 || continue
  id -nG "$SERVICE_USER" | tr ' ' '\n' | grep -qx "$group" || {
    log "Adding ${SERVICE_USER} to group ${group}"
    usermod -aG "$group" "$SERVICE_USER"
  }
done

# --- 3. directories (SPEC §5.3) ---------------------------------------------

log "Creating directories"
install -d -o root          -g root          -m 0755 "$CONFIG_DIR"
install -d -o "$SERVICE_USER" -g "$SERVICE_USER" -m 0755 \
  "$DATA_DIR" "$DATA_DIR/media" "$DATA_DIR/active" "$DATA_DIR/staging" "$DATA_DIR/state" "$LOG_DIR"

# --- 4. binary --------------------------------------------------------------

if [ -z "$BINARY" ]; then
  if [ -x "${REPO_DIR}/dist/phs-player-linux-arm64" ] && [ "$(uname -m)" = "aarch64" ]; then
    BINARY="${REPO_DIR}/dist/phs-player-linux-arm64"
  elif command -v go >/dev/null 2>&1; then
    log "Building phs-player from this checkout"
    ( cd "$REPO_DIR" && CGO_ENABLED=0 go build -trimpath -o /tmp/phs-player ./player/cmd/phs-player )
    BINARY="/tmp/phs-player"
  else
    die "no binary given and Go is not installed; build on a workstation with scripts/build.sh arm64 and pass --binary"
  fi
fi
[ -x "$BINARY" ] || die "binary not found or not executable: ${BINARY}"

log "Installing ${BINARY} -> ${BIN_PATH}"
if [ -f "$BIN_PATH" ]; then
  cp -a "$BIN_PATH" "${BIN_PATH}.previous"
fi
install -m 0755 -o root -g root "$BINARY" "${BIN_PATH}.new"
mv "${BIN_PATH}.new" "$BIN_PATH"

# --- 5. configuration -------------------------------------------------------

CONFIG_FILE="${CONFIG_DIR}/config.json"

if [ -z "$ADMIN_PASSWORD_HASH" ] && [ -n "$ADMIN_PASSWORD" ]; then
  ADMIN_PASSWORD_HASH="$("$BIN_PATH" hash-password "$ADMIN_PASSWORD")"
fi

if [ -f "$CONFIG_FILE" ]; then
  log "Keeping the existing ${CONFIG_FILE}"
  if [ -n "$ADMIN_PASSWORD_HASH" ]; then
    warn "an admin password was supplied but the configuration already exists; edit ${CONFIG_FILE} to change it"
  fi
else
  if [ -z "$ADMIN_PASSWORD_HASH" ]; then
    log "Set the Admin password for this player"
    while [ -z "$ADMIN_PASSWORD_HASH" ]; do
      read -r -s -p "Admin password: " pw1; echo
      read -r -s -p "Confirm:        " pw2; echo
      if [ -z "$pw1" ]; then warn "the password must not be empty"; continue; fi
      if [ "$pw1" != "$pw2" ]; then warn "the passwords did not match"; continue; fi
      ADMIN_PASSWORD_HASH="$("$BIN_PATH" hash-password "$pw1")"
    done
    unset pw1 pw2
  fi

  log "Writing ${CONFIG_FILE}"
  # Only the hash is stored; the plaintext password never touches the disk
  # and never enters source control (SPEC §9).
  cat > "$CONFIG_FILE" <<CONFIG
{
  "player_id": "${PLAYER_ID}",
  "player_name": "${PLAYER_NAME}",
  "data_dir": "${DATA_DIR}",
  "runtime_dir": "/run/phs-player",
  "http": {
    "listen": "${LISTEN}",
    "admin_user": "${ADMIN_USER}",
    "admin_password_hash": "${ADMIN_PASSWORD_HASH}",
    "allow_unauthenticated_admin": false,
    "max_upload_bytes": 8589934592
  },
  "playback": {
    "engine": "mpv",
    "mpv_path": "/usr/bin/mpv",
    "mpv_args": ["--vo=gpu", "--gpu-context=drm", "--hwdec=auto-safe", "--profile=fast", "--video-sync=display-resample"],
    "auto_start": true,
    "default_image_duration_seconds": 10,
    "restart_backoff_seconds": 2
  },
  "controller": {
    "url": "",
    "token": "",
    "poll_interval_seconds": 30
  },
  "system": {
    "service_name": "phs-player",
    "allow_reboot": true,
    "systemctl_path": "/usr/bin/systemctl",
    "drm_dir": "/sys/class/drm",
    "thermal_file": "/sys/class/thermal/thermal_zone0/temp"
  }
}
CONFIG
  chown root:"$SERVICE_USER" "$CONFIG_FILE"
  # The file holds the admin password hash, so it is not world readable.
  chmod 0640 "$CONFIG_FILE"
fi

# --- 6. privileges, logging, service (O-003) --------------------------------

log "Installing the sudoers rule for service restart and reboot"
install -m 0440 -o root -g root "${REPO_DIR}/provisioning/files/sudoers-phs-player" /etc/sudoers.d/phs-player
visudo -cf /etc/sudoers.d/phs-player >/dev/null || die "the generated sudoers file is invalid"

log "Installing log rotation"
install -m 0644 -o root -g root "${REPO_DIR}/provisioning/files/logrotate-phs-player" /etc/logrotate.d/phs-player
install -d -m 0755 /etc/systemd/journald.conf.d
install -m 0644 -o root -g root "${REPO_DIR}/provisioning/files/journald-phs-player.conf" \
  /etc/systemd/journald.conf.d/phs-player.conf

log "Installing the systemd service"
install -m 0644 -o root -g root "${REPO_DIR}/provisioning/files/phs-player.service" \
  /etc/systemd/system/phs-player.service
systemctl daemon-reload
systemctl restart systemd-journald
systemctl enable phs-player >/dev/null

# --- 7. boot behaviour ------------------------------------------------------

# A signage appliance should never wait at a login prompt or blank the screen.
if [ -w /sys/class/graphics/fb0/blank ] 2>/dev/null; then :; fi
if [ -f /etc/kbd/config ]; then
  sed -i 's/^BLANK_TIME=.*/BLANK_TIME=0/; s/^POWERDOWN_TIME=.*/POWERDOWN_TIME=0/' /etc/kbd/config || true
fi
if command -v raspi-config >/dev/null 2>&1; then
  # B2 = console autologin. Harmless if the display manager is absent, and it
  # keeps a tty available for on-site diagnosis.
  raspi-config nonint do_boot_behaviour B2 >/dev/null 2>&1 || \
    warn "could not set the console boot behaviour; check it manually"
fi

# --- 8. start ---------------------------------------------------------------

log "Starting phs-player"
systemctl restart phs-player
sleep 2

if systemctl is-active --quiet phs-player; then
  ADDRESS="$(hostname -I 2>/dev/null | awk '{print $1}')"
  PORT="${LISTEN##*:}"
  cat <<DONE

  phs-player is running.

    Simple Mode   http://${ADDRESS:-<player-address>}:${PORT}/
    Admin UI      http://${ADDRESS:-<player-address>}:${PORT}/admin   (user: ${ADMIN_USER})

    Status        sudo systemctl status phs-player
    Logs          sudo journalctl -u phs-player -f
    Configuration ${CONFIG_FILE}
    Media         ${DATA_DIR}/media

  Upload media and create a program from the Admin UI, then approve it for
  Simple Mode so museum staff can switch to it themselves.

DONE
else
  warn "phs-player did not start; recent log output follows"
  journalctl -u phs-player -n 40 --no-pager || true
  exit 1
fi
