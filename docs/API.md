# Spotify Playlist Mash - HTTP API

Base URL: `http://<host>:8080/api`. Spotify OAuth tokens are managed server-side in SQLite.

## Request rules

- Every `POST`, `PUT` and `DELETE` must send `X-Mash-Client: 1`. Requests without it, or with `Sec-Fetch-Site: cross-site`, get `403`. This stops other websites from driving the API through your browser.
- If the server runs with `MASH_PASSWORD`, every route except `/api/health` needs HTTP Basic auth (any username).
- Errors return `{ "error": "..." }`. `429` means Spotify is rate limited or the daily API budget is used up. `409` means the mash is already syncing.

See also the machine-readable OpenAPI 3.1 specification in [openapi.yaml](./openapi.yaml).

---

## Health

### `GET /api/health`
Returns `{ "ok": true }`.

---

## Authentication (Spotify OAuth)

### `GET /api/status`
Returns pause state and Spotify API usage:
```json
{
  "rateLimitUntil": "",
  "pausedUntil": "",
  "schedulerPaused": false,
  "usage": { "last30s": 3, "last24h": 412, "dailyBudget": 1500, "perMash": { "1": 380, "0": 32 } }
}
```
`pausedUntil` is the later of the Spotify rate limit and the time the daily budget frees up.

### `GET /api/auth/status`
Returns current configuration and Spotify connection status:
```json
{
  "configured": true,
  "authenticated": true,
  "clientId": "8f3a1c...",
  "hasClientSecret": true,
  "redirectUri": "http://127.0.0.1:8080/api/auth/callback",
  "userId": "oaeben",
  "userName": "Or Ben-Moshe"
}
```

### `POST /api/auth/credentials`
Save Spotify Developer App credentials. `clientSecret` may be omitted on updates to keep the saved secret.
```json
{
  "clientId": "...",
  "clientSecret": "...",
  "redirectUri": "http://127.0.0.1:8080/api/auth/callback"
}
```

### `GET /api/auth/url`
Generates a CSRF `state` and returns `{ "url": "https://accounts.spotify.com/authorize?..." }`.

### `GET /api/auth/callback`
OAuth callback handler (`?code=...&state=...`). The `state` must match the one from `/api/auth/url`. Exchanges the code for tokens and redirects to `/`.

### `POST /api/auth/manual-callback`
Plain-HTTP LAN fallback: accepts the full redirected `http://127.0.0.1:8080/api/auth/callback?code=...&state=...` URL (or raw authorization code) and completes token exchange.
```json
{
  "callbackUrl": "http://127.0.0.1:8080/api/auth/callback?code=...&state=..."
}
```

### `POST /api/auth/disconnect`
Clears saved Spotify OAuth tokens and user profile from SQLite.

---

## Spotify Playlists & Preview

### `GET /api/playlists`
Lists all playlists (`/me/playlists`) and saved library albums (`/me/albums`, prefixed with `album:`) from the connected Spotify account, cached in SQLite for 10 minutes (`?refresh=true` to force refresh). While Spotify is paused, a stale cache is returned with a `warning`.

### `GET /api/search?q=...`
Searches Spotify's catalog (`type=album,playlist&limit=10`) so any public album or playlist can be added as a mash source.

### `POST /api/preview`
Fetches tracks from the given source playlists, applies deduplication, optional max-age filtering, and chronological sorting, and returns the merged preview without modifying Spotify.
```json
{
  "sourcePlaylistIds": ["id1", "id2"],
  "dedupeMode": "earliest",
  "sortOrder": "oldest_first",
  "maxAgeDays": 0
}
```

---

## Mashes

### `GET /api/mashes`
Returns `{ "mashes": [...], "status": {...} }`. Each mash carries its configuration, sources, `state` (`idle`, `queued` or `running`), live `progress` (`phase`, `done`, `total`, `etaSec`), `failCount` and `calls24h`. `status` matches `GET /api/status`.

### `POST /api/mashes`
Creates a new mash (optionally creating a new Spotify target playlist via `createTargetPlaylist: true`).
- If `syncImmediately: true`, queues an initial rebuild and returns `201 Created` immediately.
- A source may not be the target playlist of any mash. Use that mash's sources instead.

```json
{
  "name": "metal-rap",
  "createTargetPlaylist": true,
  "targetPlaylistName": "metal-rap",
  "targetPublic": false,
  "syncIntervalSec": 300,
  "dedupeMode": "earliest",
  "sortOrder": "oldest_first",
  "maxAgeDays": 0,
  "strictAddedOrder": false,
  "autoRebuildOnSourceChange": true,
  "updateDescription": false,
  "descriptionTemplate": "Auto-mashed from: {sources} • {count} tracks • Synced {date}",
  "enabled": true,
  "syncImmediately": true,
  "sources": [
    { "sourcePlaylistId": "...", "sourcePlaylistName": "metal" },
    { "sourcePlaylistId": "...", "sourcePlaylistName": "rap" }
  ]
}
```

### `PUT /api/mashes/{id}`
Updates an existing mash. Changing `targetPlaylistId`, `dedupeMode`, `sortOrder` or `maxAgeDays` marks `rebuildNeeded = true`. Adding or removing sources does too when `autoRebuildOnSourceChange` is true. Otherwise the new source's tracks are inserted at their sorted positions on the next sync.

### `DELETE /api/mashes/{id}`
Stops any running sync and deletes the mash rule from SQLite (does **not** delete the Spotify playlist).

### `POST /api/mashes/{id}/toggle`
Enable or pause scheduled syncing: `{ "enabled": true }`. Pausing also stops a queued or running sync.

### `POST /api/mashes/{id}/sync`
Queues a sync for mash `{id}`. Syncs run one at a time.
- Query params:
  - `rebuild=true` - makes the playlist match the merged order exactly. In strict mode it keeps tracks already in place and re-adds only the rest, at most 300 per run.
  - `async=true` - returns `202 Accepted` once queued instead of waiting for the result.

### `POST /api/mashes/{id}/cancel`
Removes a queued sync or stops a running one, then pauses the mash so the scheduler does not restart it. Returns `{ "cancelled": true, "paused": true }`. Strict rebuild progress already on Spotify is kept.

### `POST /api/mashes/{id}/dry-run`
Computes what the next sync would do without writing to Spotify. It reads sources and the target, which costs a few API calls. Add `?rebuild=true` to preview a forced rebuild.
```json
{
  "plan": "rebuild",
  "reason": "new tracks belong mid-playlist, so strict mode re-adds the tail to keep Date added order",
  "strict": true,
  "currentTracks": 1200,
  "totalTracks": 1205,
  "toAdd": [{ "trackUri": "spotify:track:...", "trackName": "...", "artistName": "...", "position": 1180 }],
  "toRemove": [],
  "alreadyInPlace": 1179,
  "estimatedRequests": 27,
  "estimatedSeconds": 28,
  "runs": 1
}
```

### `POST /api/mashes/sync-all`
Queues a sync for every enabled mash (`202 Accepted`).

### `GET /api/mashes/{id}/tracks`
Returns the last synced chronological track list stored in SQLite.

### `GET /api/mashes/{id}/logs`
Returns the last 100 sync log entries for mash `{id}`. The server keeps 200 per mash. `status` is `ok`, `partial`, `error`, `paused` or `cancelled`.

---

## Settings & Backup

### `GET /api/settings/ntfy`
Returns `{ "ntfyUrl": "...", "ntfyOnError": true, "ntfyOnChanges": false }`.

### `POST /api/settings/ntfy`
Updates ntfy webhook alert settings.

### `POST /api/settings/ntfy/test`
Sends a test notification to `{ "ntfyUrl": "..." }` (or the saved URL if omitted).

### `GET /api/settings/sync-hours`
Returns `{ "enabled": false, "startHour": 8, "endHour": 23 }` (local time hours `0–23`).

### `POST /api/settings/sync-hours`
Updates active local-time hours for scheduled background syncs.

### `GET /api/settings/budget` / `POST /api/settings/budget`
Daily cap on Spotify API calls over a rolling 24 hours: `{ "dailyBudget": 1500 }`. `0` means no cap. When the cap is reached, all syncs pause until old calls age out.

### `POST /api/settings/scheduler`
Pause or resume all scheduled syncs: `{ "paused": true }`. Manual syncs still run.

### `GET /api/backup`
Downloads a consistent SQLite snapshot (`VACUUM INTO`) as `mash-backup-YYYY-MM-DD.db`. It contains the Spotify refresh token and client secret.

### `POST /api/backup/import`
Restores a previously downloaded `mash.db` backup (`multipart/form-data` with field `file`, max 50 MB). Stops all syncs, validates SQLite integrity, migrates older schemas if needed, and atomically replaces local data. The API usage history stays local.
