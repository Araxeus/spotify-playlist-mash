# Spotify Playlist Mash

Merges Spotify playlists into one auto-synced playlist, ordered by when each track was originally added.

`metal` + `rap` → `metal-rap`, kept up to date as the sources change.

Single Go binary with an embedded Svelte UI and SQLite.

## Features

- Adds and removes tracks as sources change
- Sorts by original added date, oldest or newest first
- Optional **strict mode** makes Spotify's *Date added* sort match too
- Previews changes and API cost before writing anything
- Stays under Spotify's rate limits with a shared pacer and a daily budget
- Sends ntfy alerts on failure and recovery

## Strict mode

Spotify stamps every track in one request with the same time. Strict mode adds tracks one at a time, so each gets its own timestamp.

It costs one request per track, so it is built to survive large playlists:

- Rebuilds resume where they stopped
- Work runs in chunks of 300 tracks
- Syncing pauses when the daily budget runs out, then continues

## Run locally

```powershell
# API server
go run .\cmd\server --addr :8080 --db .\data\mash.db

# UI dev server (proxies /api to :8080)
cd web
bun install
bun run dev
```

Run `bun run build` in `web/` before `go build` on a fresh clone. The binary embeds `web/dist`.

## Build

```powershell
.\build.ps1
```

Lints, tests, and writes both binaries to `dist\`.

## Release

Push a tag like `v1.2.0` from `main`. The Release workflow builds Linux (amd64, arm64) and Windows binaries, attests them and uploads them to a draft release. Review the draft, then publish it.

## Deploy to an LXC

`lxc.ps1` manages the app on a Debian LXC over SSH. It needs [gum](https://github.com/charmbracelet/gum) and root SSH access.

```powershell
.\lxc.ps1                 # interactive menu
.\lxc.ps1 status          # or run one action directly
.\lxc.ps1 help            # list every action and option
```

On first run it asks for the SSH host and saves it to `lxc.env` (gitignored). Then:

1. Run **Setup** to install the service.
2. Run **Deploy** to build and upload the app.
3. Open the dashboard and connect Spotify.

### Actions

| Action | Options | What it does |
|---|---|---|
| `status` | | Service health, version, API usage and a table of mashes |
| `deploy` | `build`, `existing` | Builds and ships, or ships the last build |
| `logs` | `follow`, `recent`, `problems` | Live journal, last 500 lines, or errors from the last 24h |
| `service` | `start`, `stop`, `restart` | Controls the systemd service |
| `backup` | | Downloads a database snapshot to `backups\` |
| `restore` | a file path | Replaces the LXC database with a backup |
| `rollback` | | Switches to the previous build. Run it again to switch back. |
| `password` | `set`, `remove` | Sets or removes the dashboard password |
| `open` | | Opens the dashboard in your browser |
| `shell` | | Opens an SSH session |
| `setup` | | Installs or repairs the service |
| `uninstall` | `keep`, `delete` | Removes the service, and optionally the data |

The option answers the action's menu, as in `.\lxc.ps1 service restart`. Add `-Yes` to accept every confirmation and default, as in `.\lxc.ps1 deploy build -Yes`.

### Safety

- Deploy backs up the database first. If the new build fails its health check, the previous build comes back on its own.
- Restore backs up the current database, and the app checks the new file before replacing anything.
- Backups hold your Spotify tokens, so keep `backups\` private.

## Configuration

| Setting | Source | Default |
|---|---|---|
| Listen address | `--addr` or `MASH_ADDR` | `:8080` |
| Database | `--db` or `MASH_DB` | `./data/mash.db` |
| Password | `MASH_PASSWORD` in `/etc/spotify-mash.env` | none |
| Daily API budget | Settings page | 1500 calls |
| Active hours | Settings page | off |

## Security

- Set `MASH_PASSWORD` to require a login.
- Other websites can't send requests to the API through your browser.
- The database and backups hold your Spotify tokens, so keep them private.

## Docs

- [HTTP API](docs/API.md)
- [OpenAPI spec](docs/openapi.yaml)
