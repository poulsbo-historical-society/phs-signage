# Operating a player

## Provisioning a new Pi

Start from a stock **Raspberry Pi OS Lite (64-bit)** installation with SSH
enabled and the network configured. A custom image is not needed.

```bash
git clone <this-repo> phs-signage
cd phs-signage
sudo ./provisioning/install.sh --name front-gallery
```

The script will ask for an Admin password, then install mpv and its
dependencies, create the `phs-player` service account, create
`/var/lib/phs-player`, write `/etc/phs-player/config.json`, install the
`systemd` unit, log rotation and a narrow sudoers rule, and start the player.

It is idempotent: re-running upgrades the binary and leaves the configuration
and media library alone.

If the Pi has no Go toolchain (the normal case), build on your workstation
first and pass the binary:

```bash
# on the workstation
scripts/build.sh arm64
scp dist/phs-player-linux-arm64 pi@front-gallery.local:/tmp/

# on the Pi
sudo ./provisioning/install.sh --name front-gallery --binary /tmp/phs-player-linux-arm64
```

Useful options:

| Option | Purpose |
|---|---|
| `--name NAME` | Required. Display name, and the default player ID. |
| `--id ID` | Player ID if it should differ from the name. |
| `--binary PATH` | Install a pre-built binary instead of compiling. |
| `--listen ADDR` | Listen address; default `:8080`. |
| `--admin-password PASS` | Set the password non-interactively. |
| `--skip-packages` | Do not run `apt-get`. |
| `--yes` | Do not prompt. |

## Day-to-day use

- **Simple Mode** — `http://<player>:8080/` — what museum staff use. It shows
  what is playing, lists the approved programs, and offers restart and
  pause. It cannot delete anything, edit a program, restart the service or
  reboot the device.
- **Admin UI** — `http://<player>:8080/admin` — everything else, behind the
  Admin password.

A program only appears in Simple Mode if an administrator has ticked
**Offer this program in Simple Mode** while editing it.

## Upgrading

From a workstation:

```bash
scripts/deploy.sh front-gallery.local
```

This builds an arm64 binary, installs it atomically, restarts the service, and
rolls back to the previous binary if the new one fails to come up. The
configuration and media library are untouched.

On the Pi itself, re-running `provisioning/install.sh` does the same thing.

To roll back manually:

```bash
sudo mv /usr/local/bin/phs-player.previous /usr/local/bin/phs-player
sudo systemctl restart phs-player
```

## Troubleshooting

```bash
sudo systemctl status phs-player
sudo journalctl -u phs-player -f
sudo journalctl -u phs-player -b        # since this boot
curl -s localhost:8080/api/v1/health | less
```

**Nothing on the screen.** Check the Diagnostics page (or
`/api/v1/status`). If the engine is not running, mpv is failing to start;
check the journal for its error. If `Displays` shows the connector as
`disconnected`, it is a cable or a monitor that is off, not the software.

**The player is running but the display is black between items.** That is the
transition gap. It should be well under a second; if it is not, the SD card is
probably slow — check `Disk` on the Diagnostics page and consider a faster
card or smaller files.

**mpv will not start on a Pi with no desktop.** The configuration must use the
DRM output. `provisioning/install.sh` writes this by default:

```json
"mpv_args": ["--vo=gpu", "--gpu-context=drm", "--hwdec=auto-safe"]
```

Try mpv by hand as the service user to see the real error:

```bash
sudo -u phs-player mpv --vo=gpu --gpu-context=drm /var/lib/phs-player/media/<ab>/<digest>
```

**A program will not activate.** The Programs page lists the exact reason
under the program name — usually a media file that has gone missing. The
previously active program keeps playing regardless.

**Suspected SD-card corruption.** Diagnostics → **Verify media checksums**
re-hashes every file and reports any that no longer match. This takes a while
on a large library.

**Disk filling up.** Diagnostics → **Remove unused files** deletes stored
files that no media record refers to. Deleting media from the Media page is
refused while a program still uses it.

**Forgotten Admin password.**

```bash
sudo /usr/local/bin/phs-player hash-password
sudo nano /etc/phs-player/config.json    # replace http.admin_password_hash
sudo systemctl restart phs-player
```

## Configuration reference

`/etc/phs-player/config.json`, mode `0640`, owned by `root:phs-player`.

| Key | Meaning |
|---|---|
| `player_id`, `player_name` | Identity. Assigned at provisioning. |
| `data_dir`, `runtime_dir` | On-disk layout. |
| `http.listen` | Address for both web interfaces and the API. |
| `http.admin_user`, `http.admin_password_hash` | The Admin credential. Only the hash is stored. |
| `http.allow_unauthenticated_admin` | Development only. Never enable in service. |
| `http.max_upload_bytes` | Per-upload cap; default 8 GiB. |
| `playback.engine` | `mpv` in production. `null` simulates; `auto` picks. |
| `playback.mpv_path`, `playback.mpv_args` | mpv binary and extra arguments. |
| `playback.auto_start` | Resume the active program at startup. Keep on. |
| `playback.default_image_duration_seconds` | Fallback for images with no explicit duration. |
| `playback.restart_backoff_seconds` | Initial delay before restarting a dead mpv. |
| `controller.*` | Reserved for the central controller. Inert while `url` is empty. |
| `system.allow_reboot` | Whether the Admin UI may reboot the device. |
| `system.drm_dir`, `system.thermal_file` | Where display and temperature status are read from. |

Restart the service after editing: `sudo systemctl restart phs-player`.

## Removing the software

```bash
sudo ./provisioning/uninstall.sh            # keeps media and configuration
sudo ./provisioning/uninstall.sh --purge    # removes everything
```
