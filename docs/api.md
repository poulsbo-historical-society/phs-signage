# Local API

The player exposes a JSON API on the same port as the web interfaces. It is
what the two UIs poll, and it is the documented way to script or monitor a
player.

Base path: `http://<player>:8080/api/v1`

## Privilege levels

| Level | Credential | Endpoints |
|---|---|---|
| Read | none | status, health, playback, version, programs |
| Operator | none | switch to an approved program, restart, pause |
| Admin | HTTP Basic | media, program editing, playback control, system, maintenance |

Reads and operator actions are open because the deployment is a trusted museum
LAN and they expose nothing a person standing at the display cannot already
see or do. Everything destructive requires the Admin credential (SPEC §9).

State-changing requests must be same-origin: a cross-site `Origin` or
`Sec-Fetch-Site` header is rejected with `403`.

## Errors

```json
{ "error": "program prog_01J… cannot be activated: asset … file missing",
  "problems": ["asset … (poster.png): file missing"] }
```

| Status | Meaning |
|---|---|
| `400` | Malformed request |
| `401` | Admin credentials required |
| `403` | Cross-site request, or an operation the host does not permit |
| `404` | No such asset or program |
| `409` | A program cannot be activated; `problems` lists why |
| `415` | Unsupported media type |
| `503` | Health is at error level (on `/health`), or admin access is not configured |

## Read

### `GET /status`

The full observed state: identity, active revision, playback and health. This
is the same `protocol.ObservedState` the player will report to a controller.

```json
{
  "schema_version": 1,
  "player_id": "front-gallery",
  "player_name": "Front Gallery",
  "reported_at": "2026-08-18T22:55:03Z",
  "active_revision": 4,
  "desired_revision": 4,
  "active_source": "local",
  "playback": {
    "state": "playing",
    "program_id": "prog_01J…", "program_name": "Main Gallery Loop",
    "revision": 4, "item_index": 0, "item_count": 3,
    "media_id": "asset_01J…", "media_name": "Logging in Poulsbo.mp4",
    "media_kind": "video",
    "position_seconds": 12.5, "duration_seconds": 184.0,
    "engine_running": true, "engine_restarts": 0, "engine_name": "mpv",
    "changed_at": "2026-08-18T22:54:58Z"
  },
  "health": { "level": "ok", "…": "…" }
}
```

### `GET /health`

Just the health object. Returns `503` when `level` is `error`, so it can be
used directly as a monitoring probe.

### `GET /playback`

Just the playback status. This is the endpoint the UIs poll every two seconds.

### `GET /programs`, `GET /programs/{id}`

Programs. Without admin credentials only operator-approved programs are
returned.

### `GET /version`

Build information.

### `GET /healthz`

Plain-text `ok`. Liveness only — it deliberately does not depend on playback
being healthy, so systemd and external monitors can tell "the process is up"
apart from "the display is fine".

## Operator

### `POST /operator/program`

```json
{ "program_id": "prog_01J…" }
```

Switches to a program. Refused unless the program is marked
`operator_visible`, or the caller has admin credentials.

### `POST /operator/restart`

Restarts the current program from its first item.

### `POST /operator/pause`

```json
{ "paused": true }
```

## Admin

All of the following require HTTP Basic authentication.

### Media

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/media` | List assets and how many program items use each |
| `POST` | `/media` | Upload; `multipart/form-data` with a `file` part |
| `GET` | `/media/{id}/content` | Download or preview the bytes (supports range requests) |
| `DELETE` | `/media/{id}` | Delete; refused while a program references it |

```bash
curl -u admin:… -F "file=@Logging in Poulsbo.mp4" http://front-gallery:8080/api/v1/media
```

Uploads are streamed straight to disk and hashed on the way through; nothing
is buffered. Identical content is stored once and reported with
`"duplicate": true`.

### Programs

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/programs` | Create or update. An empty `id` creates. |
| `DELETE` | `/programs/{id}` | Delete; refused while active |
| `POST` | `/programs/{id}/activate` | Validate, activate atomically, start playing |

```json
{
  "name": "Main Gallery Loop",
  "loop": true,
  "operator_visible": true,
  "items": [
    { "kind": "video", "media_id": "asset_01J…" },
    { "kind": "image", "media_id": "asset_01K…", "duration_seconds": 8, "label": "Exhibit poster" }
  ]
}
```

Activation is all-or-nothing: if any referenced asset is missing or does not
match its recorded size, the request fails with `409` and the previously
active program keeps playing (P-004).

### Playback

`POST /playback/{action}` where action is `play`, `stop`, `pause`, `resume`,
`restart`, `next` or `previous`. Returns the resulting playback status.

### System

`POST /system/restart-service` and `POST /system/reboot`. Both reply `202`
before acting, because both terminate the process answering the request.

### Maintenance

| Path | Purpose |
|---|---|
| `POST /maintenance/verify` | Re-hash every asset; returns `problems` |
| `POST /maintenance/collect-garbage` | Delete stored files no asset record refers to |
