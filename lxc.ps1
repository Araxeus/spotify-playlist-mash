#Requires -Version 7.2
<#
.SYNOPSIS
    Installs, updates and inspects Spotify Playlist Mash on the LXC.

.DESCRIPTION
    Run with no arguments for the interactive menu, or name an action.
    The optional second argument answers the action's menu, and -Yes
    answers its confirmations. Run `.\lxc.ps1 help` for the full list.

    Connection settings live in lxc.env. Needs gum, ssh and scp.

.EXAMPLE
    .\lxc.ps1 deploy build -Yes
.EXAMPLE
    .\lxc.ps1 service restart
.EXAMPLE
    .\lxc.ps1 restore backups\mash-20261204-221500.db
#>
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [string]$Action,

    [Parameter(Position = 1)]
    [string]$Choice,

    [switch]$Yes
)

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
[Console]::OutputEncoding = [Text.Encoding]::UTF8
$OutputEncoding = [Text.Encoding]::UTF8
Set-Location $PSScriptRoot

# ---- Look ----

$Accent = '#1DB954'
$env:GUM_CHOOSE_CURSOR_FOREGROUND = $Accent
$env:GUM_CHOOSE_HEADER_FOREGROUND = '#9CA3AF'
$env:GUM_CONFIRM_PROMPT_FOREGROUND = '#E5E7EB'
$env:GUM_CONFIRM_SELECTED_BACKGROUND = $Accent
$env:GUM_CONFIRM_SELECTED_FOREGROUND = '#041208'
$env:GUM_INPUT_CURSOR_FOREGROUND = $Accent
$env:GUM_INPUT_PROMPT_FOREGROUND = $Accent
$env:GUM_INPUT_HEADER_FOREGROUND = '#E5E7EB'
$env:GUM_SPIN_SPINNER_FOREGROUND = $Accent
$env:GUM_TABLE_BORDER_FOREGROUND = '#4B5563'
$env:GUM_TABLE_HEADER_FOREGROUND = $Accent

$Style = @{
    Accent = $PSStyle.Foreground.FromRgb(0x1DB954)
    Warn   = $PSStyle.Foreground.FromRgb(0xF59E0B)
    Fail   = $PSStyle.Foreground.FromRgb(0xF87171)
    Dim    = $PSStyle.Foreground.BrightBlack
    Bold   = $PSStyle.Bold
    Reset  = $PSStyle.Reset
}

function Write-Ok([string]$Text) { Write-Host "  $($Style.Accent)✓$($Style.Reset) $Text" }
function Write-Warn([string]$Text) { Write-Host "  $($Style.Warn)!$($Style.Reset) $Text" }
function Write-Fail([string]$Text) { Write-Host "  $($Style.Fail)✗ $Text$($Style.Reset)" }
function Write-Note([string]$Text) { Write-Host "  $($Style.Dim)$Text$($Style.Reset)" }
function Write-Title([string]$Text) { Write-Host "`n$($Style.Bold)$($Style.Accent)$Text$($Style.Reset)" }

function Write-Field([string]$Name, [string]$Value) {
    Write-Host ("  $($Style.Dim){0,-10}$($Style.Reset) {1}" -f $Name, $Value)
}

# ---- Prompts ----

# Esc or Ctrl+C in any prompt cancels the current action.
class CancelledException : Exception {
    CancelledException() : base('Cancelled') {}
}

# Items are "label|value". A -Choice from the command line answers the first menu,
# and -Yes picks the first item of any other.
function Select-Item([string]$Header, [string[]]$Items) {
    $values = foreach ($item in $Items) { ($item -split '\|')[-1] }
    if ($script:Choice) {
        $preset = $script:Choice
        $script:Choice = $null
        if ($preset -notin $values) { throw "'$preset' is not an option here. Use one of: $($values -join ', ')" }
        return $preset
    }
    if ($Yes) {
        Write-Note "$Header`: $(($Items[0] -split '\|')[0].Trim())"
        return $values[0]
    }
    $choice = gum choose --header $Header --label-delimiter '|' @Items
    if ($LASTEXITCODE -ne 0) { throw [CancelledException]::new() }
    $choice
}

function Read-Text([string]$Header, [string]$Value = '', [switch]$Password) {
    if ($Yes) { throw "This step needs typed input, so it can't run with -Yes: $Header" }
    $gumArgs = @('input', '--header', $Header, '--value', $Value, '--width', '60')
    if ($Password) { $gumArgs += '--password' }
    $text = gum @gumArgs
    if ($LASTEXITCODE -ne 0) { throw [CancelledException]::new() }
    $text
}

function Confirm-Step([string]$Prompt, [switch]$DefaultYes) {
    if ($Yes) {
        Write-Note "$Prompt Yes"
        return $true
    }
    gum confirm $Prompt "--default=$($DefaultYes.IsPresent.ToString().ToLower())"
    $LASTEXITCODE -eq 0
}

# Runs a local command under a spinner and throws if it fails. Output shows only on failure.
function Invoke-Spin([string]$Title, [string[]]$Command) {
    gum spin --show-error --title $Title -- @Command
    if ($LASTEXITCODE -ne 0) { throw "$Title failed" }
}

# ---- Formatting ----

function Format-Span([TimeSpan]$Span) {
    if ($Span.TotalMinutes -lt 1) { return "$([int]$Span.TotalSeconds)s" }
    if ($Span.TotalHours -lt 1) { return "$([int]$Span.TotalMinutes)m" }
    if ($Span.TotalDays -lt 1) { return "$($Span.Hours)h $($Span.Minutes)m" }
    "$([int][Math]::Floor($Span.TotalDays))d $($Span.Hours)h"
}

function Format-Ago([datetime]$Time) { "$(Format-Span ((Get-Date) - $Time.ToLocalTime())) ago" }

# API timestamps arrive in UTC. Returns local time, or $null for an empty or past time.
function Get-FutureTime($Value) {
    if (-not $Value) { return $null }
    $time = ([datetime]$Value).ToLocalTime()
    if ($time -gt (Get-Date)) { $time }
}

function Format-Size([long]$Bytes) {
    if ($Bytes -ge 1MB) { return '{0:N1} MB' -f ($Bytes / 1MB) }
    '{0:N0} KB' -f ($Bytes / 1KB)
}

# ---- Config ----

function Read-EnvFile([string]$Path) {
    $values = @{}
    foreach ($line in Get-Content $Path) {
        if ($line -match '^\s*([A-Z_]+)\s*=\s*(.*?)\s*$') {
            $values[$Matches[1]] = $Matches[2].Trim('"', "'")
        }
    }
    $values
}

function Import-Config {
    $path = Join-Path $PSScriptRoot 'lxc.env'
    if (-not (Test-Path $path)) {
        Write-Title 'First run'
        Write-Note 'Connection settings go in lxc.env, which git ignores.'
        $default = (Read-EnvFile 'lxc.env.example').LXC_HOST
        $sshHost = Read-Text 'SSH host (an alias from ~/.ssh/config, or user@host)' $default
        (Get-Content 'lxc.env.example') -replace '^LXC_HOST=.*', "LXC_HOST=$sshHost" |
            Set-Content $path
        Write-Ok 'Saved lxc.env'
    }

    $config = Read-EnvFile $path
    if (-not $config.LXC_HOST) { throw 'LXC_HOST is empty in lxc.env' }
    if (-not $config.LXC_URL) {
        $address = (ssh -G $config.LXC_HOST 2>$null | Select-String '^hostname (.+)$').Matches[0].Groups[1].Value
        $config.LXC_URL = "http://${address}:8080"
    }
    if (-not $config.BACKUP_KEEP) { $config.BACKUP_KEEP = 10 }
    $config
}

# ---- Remote ----

# Every remote script starts with this. Lines starting with ok:, warn:, fail: or log:
# are shown as status lines. Anything else prints dimmed.
$RemotePrelude = @'
exec 2>&1
set -euo pipefail

SVC=spotify-mash
BIN=/usr/local/bin/spotify-mash
DATA=/var/lib/spotify-mash
ENVF=/etc/spotify-mash.env
UNIT=/etc/systemd/system/spotify-mash.service

ok() { echo "ok:$*"; }
warn() { echo "warn:$*"; }
fail() { echo "fail:$*"; exit 1; }

password() {
  if [ -f "$ENVF" ]; then sed -n 's/^MASH_PASSWORD=//p' "$ENVF" | tail -n 1; fi
}

api() {
  local path=$1
  shift
  curl -sS --fail-with-body --max-time 120 -u "x:$(password)" "http://127.0.0.1:$PORT$path" "$@"
}

# Prints the running version once the health check passes, waiting up to $1 seconds.
health_version() {
  local i body
  for ((i = 0; i < ${1:-1}; i++)); do
    if body=$(curl -fsS --max-time 2 "http://127.0.0.1:$PORT/api/health" 2>/dev/null); then
      body=$(echo "$body" | sed -n 's/.*"version": *"\([^"]*\)".*/\1/p')
      echo "${body:-unknown}"
      return 0
    fi
    if [ $((i + 1)) -lt "${1:-1}" ]; then sleep 1; fi
  done
  return 1
}

# Snapshots the database into $DATA/backups and prints the path. Keeps the newest 5.
backup_db() {
  [ -f "$DATA/mash.db" ] || return 0
  mkdir -p "$DATA/backups"
  local out
  out="$DATA/backups/$1-$(date +%Y%m%d-%H%M%S).db"
  if systemctl is-active -q "$SVC"; then
    api /api/backup -o "$out" || return 1
  else
    cp "$DATA/mash.db" "$out" || return 1
  fi
  ls -1t "$DATA"/backups/*.db | tail -n +6 | xargs -r rm -f
  echo "$out"
}

journal_tail() {
  journalctl -u "$SVC" -n "${1:-15}" --no-pager -o cat | sed 's/^/log:/'
}

restart_and_check() {
  systemctl restart "$SVC"
  local v
  if v=$(health_version 20); then ok "Running $v"; return 0; fi
  journal_tail
  return 1
}
'@

$Remote = @{
    Quick     = @'
installed=no; [ -f "$UNIT" ] && installed=yes
binary=no; [ -x "$BIN" ] && binary=yes
echo "$installed|$binary|$(systemctl is-active "$SVC" 2>/dev/null || true)|$(health_version 1 || true)"
'@

    Status    = @'
kv() { printf '%s=%s\n' "$1" "$2"; }
kv installed "$([ -f "$UNIT" ] && echo yes || echo no)"
kv active "$(systemctl is-active "$SVC" 2>/dev/null || true)"
kv enabled "$(systemctl is-enabled "$SVC" 2>/dev/null || true)"
kv since "$(systemctl show --timestamp=unix -p ActiveEnterTimestamp --value "$SVC" 2>/dev/null | tr -d @ || true)"
kv memory "$(systemctl show -p MemoryCurrent --value "$SVC" 2>/dev/null || true)"
kv version "$(health_version 1 || true)"
kv previous "$([ -x "$BIN.prev" ] && "$BIN.prev" --version 2>/dev/null || true)"
kv password "$([ -n "$(password)" ] && echo yes || echo no)"
kv disk "$(df -h / | awk 'NR == 2 { print $3 " of " $2 }')"
kv mashes "$(api /api/mashes 2>/dev/null | tr -d '\n' || true)"
'@

    Setup     = @'
if id -u spotify-mash >/dev/null 2>&1; then
  ok "Service user exists"
else
  useradd --system --no-create-home --shell /usr/sbin/nologin spotify-mash
  ok "Created the spotify-mash service user"
fi

install -d -o spotify-mash -g spotify-mash -m 750 "$DATA"
ok "Data folder is $DATA"

if ! command -v curl >/dev/null; then
  apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl >/dev/null
  ok "Installed curl"
fi

changed=no
if cmp -s /tmp/spotify-mash.service "$UNIT"; then
  ok "Service unit is up to date"
else
  install -m 644 /tmp/spotify-mash.service "$UNIT"
  systemctl daemon-reload
  changed=yes
  ok "Installed the service unit"
fi
rm -f /tmp/spotify-mash.service

systemctl enable -q "$SVC"
ok "Service starts on boot"

if [ -x "$BIN" ] && { [ "$changed" = yes ] || ! systemctl is-active -q "$SVC"; }; then
  restart_and_check || fail "The service did not start. Check the logs."
fi
'@

    Deploy    = @'
[ -f "$UNIT" ] || fail "The service is not installed yet. Run Setup first."
chmod 755 "$BIN.new"
got=$("$BIN.new" --version 2>/dev/null) || fail "The uploaded binary does not run on this machine."
[ "$got" = "$VERSION" ] || warn "The uploaded binary reports $got, expected $VERSION"

if backup=$(backup_db pre-deploy); then
  if [ -n "$backup" ]; then ok "Backed up the database to $backup"; fi
else
  rm -f "$BIN.new"
  fail "The database backup failed, so nothing was changed."
fi

if [ -f "$BIN" ]; then mv -f "$BIN" "$BIN.prev"; fi
mv -f "$BIN.new" "$BIN"
ok "Installed $VERSION"

restart_and_check && exit 0

if [ -x "$BIN.prev" ]; then
  mv -f "$BIN" "$BIN.failed"
  mv -f "$BIN.prev" "$BIN"
  restart_and_check || fail "The new build failed, and so did the previous one. Check the logs."
  fail "The new build failed its health check, so the previous build is back. The failed binary is at $BIN.failed."
fi
fail "The new build failed its health check."
'@

    Rollback  = @'
[ -x "$BIN.prev" ] || fail "There is no previous build to roll back to."
mv -f "$BIN" "$BIN.swap"
mv -f "$BIN.prev" "$BIN"
mv -f "$BIN.swap" "$BIN.prev"
restart_and_check || fail "The previous build did not start. Roll back again to return to the newer one."
'@

    Service   = @'
if [ "$VERB" != stop ] && [ ! -x "$BIN" ]; then
  fail "Nothing is deployed yet. Run Deploy first."
fi
systemctl "$VERB" "$SVC"
if [ "$VERB" = stop ]; then
  ok "Stopped"
else
  restart_and_check || fail "The service did not come up. Check the logs."
fi
'@

    Backup    = @'
if systemctl is-active -q "$SVC"; then
  api /api/backup -o /tmp/mash-download.db
elif [ -f "$DATA/mash.db" ]; then
  cp "$DATA/mash.db" /tmp/mash-download.db
else
  fail "There is no database yet."
fi
ok "Snapshot taken"
'@

    Restore   = @'
if ! systemctl is-active -q "$SVC"; then
  rm -f /tmp/mash-upload.db
  fail "Start the service first. The app checks the file before it replaces anything."
fi

if backup=$(backup_db pre-restore); then
  if [ -n "$backup" ]; then ok "Backed up the current database to $backup"; fi
else
  rm -f /tmp/mash-upload.db
  fail "Could not back up the current database, so nothing was changed."
fi

if result=$(api /api/backup/import -H 'X-Mash-Client: 1' -F "file=@/tmp/mash-upload.db"); then
  rm -f /tmp/mash-upload.db
  ok "Database restored"
else
  rm -f /tmp/mash-upload.db
  fail "The app rejected the file: $result"
fi
'@

    Password  = @'
touch "$ENVF"
chmod 600 "$ENVF"
sed -i '/^MASH_PASSWORD=/d' "$ENVF"
if [ -n "$NEW_PASSWORD" ]; then
  echo "MASH_PASSWORD=$NEW_PASSWORD" >> "$ENVF"
  ok "Password saved"
else
  ok "Password removed"
fi
if systemctl is-active -q "$SVC"; then
  restart_and_check || fail "The service did not come back. Check the logs."
fi
'@

    Uninstall = @'
systemctl disable --now -q "$SVC" 2>/dev/null || true
rm -f "$UNIT" "$BIN" "$BIN.prev" "$BIN.new" "$BIN.failed"
systemctl daemon-reload
ok "Removed the service and its binaries"
if [ "$WIPE" = yes ]; then
  rm -rf "$DATA" "$ENVF"
  userdel spotify-mash 2>/dev/null || true
  ok "Deleted the database, settings and service user"
fi
'@
}

$SshOptions = @('-o', 'BatchMode=yes', '-o', 'ConnectTimeout=8')

function ConvertTo-BashLiteral([string]$Value) { "'" + ($Value -replace "'", "'\''") + "'" }

# Builds a one-line ssh command that runs the prelude, the variables and the script.
# Base64 keeps quoting and line endings intact on the way through Windows.
function Get-RemoteCommand([string]$Script, [hashtable]$Vars) {
    $assignments = foreach ($name in $Vars.Keys) { "$name=$(ConvertTo-BashLiteral $Vars[$name])" }
    $full = ($RemotePrelude, "PORT=$Port", ($assignments -join "`n"), $Script) -join "`n"
    $encoded = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(($full -replace "`r", '')))
    "echo $encoded | base64 -d | bash"
}

# Runs a remote script and returns its output lines without formatting them.
function Invoke-RemoteRaw([string]$Script, [hashtable]$Vars = @{}) {
    ssh @SshOptions $Config.LXC_HOST (Get-RemoteCommand $Script $Vars)
}

# Runs a remote script under a spinner, prints its status lines, and throws on fail:.
function Invoke-Remote([string]$Title, [string]$Script, [hashtable]$Vars = @{}) {
    $lines = gum spin --show-output --title $Title -- ssh @SshOptions $Config.LXC_HOST (Get-RemoteCommand $Script $Vars)
    $code = $LASTEXITCODE
    $failure = $null
    foreach ($line in $lines) {
        switch -Regex ($line) {
            '^ok:(.*)' { Write-Ok $Matches[1]; break }
            '^warn:(.*)' { Write-Warn $Matches[1]; break }
            '^fail:(.*)' { $failure = $Matches[1]; break }
            '^log:(.*)' { Write-Note "│ $($Matches[1])"; break }
            default { Write-Note $line }
        }
    }
    if ($failure) { throw $failure }
    if ($code -ne 0) { throw "$Title failed (exit $code)" }
}

function Send-File([string]$Path, [string]$RemotePath) {
    Invoke-Spin "Uploading $(Split-Path $Path -Leaf)" (@('scp', '-q') + $SshOptions + $Path, "$($Config.LXC_HOST):$RemotePath")
}

# One-line state for the menu header: installed, binary present, systemd state, version.
function Get-QuickState {
    $line = Invoke-RemoteRaw $Remote.Quick | Select-Object -Last 1
    if ($LASTEXITCODE -ne 0 -or -not $line) { return $null }
    $installed, $binary, $active, $version = $line -split '\|'
    [pscustomobject]@{
        Installed = $installed -eq 'yes'
        Binary    = $binary -eq 'yes'
        Active    = $active
        Version   = $version
    }
}

# ---- Actions ----

function Show-Status {
    $info = @{}
    foreach ($line in Invoke-RemoteRaw $Remote.Status) {
        $name, $value = $line -split '=', 2
        $info[$name] = $value
    }
    if ($LASTEXITCODE -ne 0) { throw "Could not reach $($Config.LXC_HOST)" }

    Write-Title 'Service'
    if ($info.installed -ne 'yes') {
        Write-Warn 'Not installed. Run Setup first.'
        return
    }

    $service = $info.active
    if ($info.active -eq 'active' -and $info.since) {
        $started = [DateTimeOffset]::FromUnixTimeSeconds([long]$info.since).LocalDateTime
        $service += " · up $(Format-Span ((Get-Date) - $started))"
    }
    if ($info.enabled -eq 'enabled') { $service += ' · starts on boot' }
    Write-Field 'State' $service
    if ($info.version) {
        $version = $info.version
        if ($info.previous) { $version += "$($Style.Dim) (previous $($info.previous))$($Style.Reset)" }
        Write-Field 'Version' $version
    }
    Write-Field 'Password' $(if ($info.password -eq 'yes') { 'on' } else { "$($Style.Warn)off$($Style.Reset)" })
    if ($info.memory -match '^\d+$') { Write-Field 'Memory' (Format-Size $info.memory) }
    Write-Field 'Disk' $info.disk
    Write-Field 'Dashboard' $Config.LXC_URL

    if (-not $info.mashes) { return }
    $data = $info.mashes | ConvertFrom-Json
    $usage = $data.status.usage

    Write-Title 'Spotify API'
    $budget = if ($usage.dailyBudget) { " of $($usage.dailyBudget)" } else { '' }
    Write-Field 'Last 24h' "$($usage.last24h)$budget calls"
    $rateLimit = Get-FutureTime $data.status.rateLimitUntil
    $paused = Get-FutureTime $data.status.pausedUntil
    if ($rateLimit) {
        Write-Field 'Paused' "$($Style.Warn)rate limited by Spotify until $($rateLimit.ToString('ddd HH:mm'))$($Style.Reset)"
    }
    elseif ($paused) {
        Write-Field 'Paused' "$($Style.Warn)daily budget used up until $($paused.ToString('ddd HH:mm'))$($Style.Reset)"
    }
    if ($data.status.schedulerPaused) {
        Write-Field 'Scheduler' "$($Style.Warn)paused$($Style.Reset)"
    }

    if (-not $data.mashes) { return }
    Write-Title 'Mashes'
    $rows = foreach ($m in $data.mashes) {
        $state = switch ($true) {
            (-not $m.enabled) { 'paused'; break }
            ($m.state -eq 'running' -and $m.progress.total) { "syncing $($m.progress.done)/$($m.progress.total)"; break }
            ($m.state -ne 'idle') { $m.state; break }
            ($m.failCount -gt 0) { "failing ×$($m.failCount)"; break }
            ($m.rebuildNeeded) { 'rebuild pending'; break }
            default { 'ok' }
        }
        $last = if ($m.lastSyncedAt) { Format-Ago ([datetime]$m.lastSyncedAt) } else { 'never' }
        $mode = if ($m.strictAddedOrder) { 'strict' } else { 'batched' }
        ($m.name, $state, $m.trackCount, $mode, $last, $m.calls24h) -join "`t"
    }
    @("Mash`tState`tTracks`tMode`tLast sync`tAPI 24h") + $rows |
        gum table --print --lazy-quotes --separator "`t"

    foreach ($m in $data.mashes | Where-Object { $_.failCount -gt 0 -and $_.lastError }) {
        Write-Fail "$($m.name): $($m.lastError)"
    }
}

function Invoke-Setup {
    Write-Title "Setting up $($Config.LXC_HOST)"
    Send-File 'deploy\spotify-mash.service' '/tmp/spotify-mash.service'
    Invoke-Remote 'Installing the service' $Remote.Setup

    $state = Get-QuickState
    if (-not $state.Binary) {
        Write-Host
        Write-Note 'A password stops other devices on your network from opening the dashboard.'
        if ($Yes) { Write-Note 'Set one later with: .\lxc.ps1 password set' }
        elseif (Confirm-Step 'Set a password now?' -DefaultYes) { Set-Password -New }
        Write-Host
        if (Confirm-Step 'The app is not deployed yet. Deploy it now?' -DefaultYes) { Invoke-Deploy }
        else { Write-Note 'The service starts on the first deploy.' }
    }
}

function Invoke-Deploy {
    $binary = 'dist\spotify-mash-linux-amd64'
    $versionFile = 'dist\version.txt'

    $options = @('Build and deploy        lint, test and build first|build')
    if ((Test-Path $binary) -and (Test-Path $versionFile)) {
        $built = Format-Ago (Get-Item $binary).LastWriteTime
        $options += "Deploy existing build   $(Get-Content $versionFile), built $built|existing"
    }
    $choice = Select-Item 'Deploy' $options

    if ($choice -eq 'build') {
        Write-Title 'Building'
        Invoke-Spin 'Building (lint, tests, binaries)' @('pwsh', '-NoProfile', '-File', 'build.ps1')
        Write-Ok "Built $(Get-Content $versionFile)"
    }
    $version = Get-Content $versionFile

    Write-Title "Deploying to $($Config.LXC_HOST)"
    $state = Get-QuickState
    if (-not $state) { throw "Could not reach $($Config.LXC_HOST)" }
    if ($state.Version) { Write-Note "Running $($state.Version) → deploying $version" }
    if ($state.Version -eq $version -and $version -notlike '*-dirty') {
        if (-not (Confirm-Step "$version is already running. Deploy it again?")) { return }
    }

    Send-File $binary '/usr/local/bin/spotify-mash.new'
    Invoke-Remote 'Swapping in the new build' $Remote.Deploy @{ VERSION = $version }
}

function Invoke-Rollback {
    $info = @{}
    foreach ($line in Invoke-RemoteRaw $Remote.Status) {
        $name, $value = $line -split '=', 2
        $info[$name] = $value
    }
    if (-not $info.previous) { throw 'There is no previous build to roll back to.' }

    Write-Note "Running $($info.version) → rolling back to $($info.previous)"
    Write-Note 'Running Rollback again switches back.'
    if (-not (Confirm-Step "Roll back to $($info.previous)?")) { return }
    Invoke-Remote 'Rolling back' $Remote.Rollback
}

function Show-Logs {
    $choice = Select-Item 'Logs' @(
        'Follow live          Ctrl+C to stop|follow'
        'Recent               last 500 lines, newest first|recent'
        'Problems             errors and warnings from the last 24h|problems'
    )
    $journal = 'journalctl -u spotify-mash --no-pager -o short'
    switch ($choice) {
        'follow' { ssh -t $Config.LXC_HOST 'journalctl -u spotify-mash -f -n 50 -o short' }
        'recent' { ssh @SshOptions $Config.LXC_HOST "$journal -r -n 500" | gum pager }
        'problems' {
            $filter = "grep -iE 'error|fail|panic|warn|rate.?limit|429' || echo 'No problems in the last 24 hours.'"
            ssh @SshOptions $Config.LXC_HOST "$journal -r --since -24h | $filter" | gum pager
        }
    }
}

function Invoke-Service {
    $verb = Select-Item 'Service' @('Restart|restart', 'Stop|stop', 'Start|start')
    if ($verb -eq 'stop') {
        Write-Note 'Stopping pauses all syncing. A strict rebuild in progress resumes after the next start.'
        if (-not (Confirm-Step 'Stop the service?')) { return }
    }
    Invoke-Remote "Running systemctl $verb" $Remote.Service @{ VERB = $verb }
}

function Invoke-Backup {
    Write-Title "Backing up $($Config.LXC_HOST)"
    Invoke-Remote 'Taking a snapshot' $Remote.Backup

    New-Item -ItemType Directory -Force -Path 'backups' | Out-Null
    $target = "backups\mash-$(Get-Date -Format 'yyyyMMdd-HHmmss').db"
    Invoke-Spin 'Downloading' (@('scp', '-q') + $SshOptions + "$($Config.LXC_HOST):/tmp/mash-download.db", $target)
    ssh @SshOptions $Config.LXC_HOST 'rm -f /tmp/mash-download.db'
    Write-Ok "Saved $target ($(Format-Size (Get-Item $target).Length))"
    Write-Warn 'Backups hold your Spotify tokens. Keep them private.'

    $old = Get-ChildItem 'backups\mash-*.db' | Sort-Object LastWriteTime -Descending |
        Select-Object -Skip ([int]$Config.BACKUP_KEEP)
    if ($old) {
        $old | Remove-Item
        Write-Note "Removed $(@($old).Count) old backup(s), keeping $($Config.BACKUP_KEEP)"
    }
}

function Invoke-Restore {
    if ($script:Choice) {
        $path = $script:Choice
        $script:Choice = $null
    }
    else {
        $path = Select-Backup
    }
    $path = $path.Trim('"')
    if (-not (Test-Path $path -PathType Leaf)) { throw "No file at $path" }

    Write-Note 'The app checks the file first. The current database is backed up on the LXC before it is replaced.'
    if (-not (Confirm-Step "Replace the LXC database with $(Split-Path $path -Leaf)?")) { return }

    Write-Title 'Restoring'
    Send-File $path '/tmp/mash-upload.db'
    Invoke-Remote 'Importing' $Remote.Restore
}

function Select-Backup {
    $files = @(Get-ChildItem 'backups\*.db' -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending)
    $options = foreach ($f in $files) {
        '{0,-26} {1}, {2}|{3}' -f $f.Name, (Format-Ago $f.LastWriteTime), (Format-Size $f.Length), $f.FullName
    }
    $options = @($options) + 'Another file…|other'
    $path = Select-Item 'Which database should replace the one on the LXC?' $options
    if ($path -eq 'other') { $path = Read-Text 'Path to a .db file' }
    $path
}

function Set-Password([switch]$New) {
    $choice = if ($New) { 'set' } else { Select-Item 'Dashboard password' @('Set a new password|set', 'Remove the password|remove') }
    $password = ''
    if ($choice -eq 'set') {
        $password = Read-Text 'New password (any username works at the login prompt)' -Password
        if ($password -notmatch '^\S{8,}$' -or $password -match '[\\"''$`]') {
            throw 'Use at least 8 characters, with no spaces, quotes, backslashes, $ or backticks.'
        }
        if ((Read-Text 'Repeat the password' -Password) -ne $password) { throw 'The passwords do not match.' }
    }
    Invoke-Remote 'Saving' $Remote.Password @{ NEW_PASSWORD = $password }
    if ($password) { Write-Note 'Your browser asks for it on the next visit. Any username works.' }
}

function Invoke-Uninstall {
    Write-Warn 'This stops the service and removes the binary and systemd unit.'
    $choice = Select-Item 'What about the database and settings?' @(
        'Keep them              a later Setup and Deploy picks them up again|keep'
        'Delete them too        downloads a backup first|delete'
    )
    if (-not (Confirm-Step "Uninstall from $($Config.LXC_HOST)?")) { return }
    if ($choice -eq 'delete') { Invoke-Backup }
    Write-Title 'Uninstalling'
    Invoke-Remote 'Removing' $Remote.Uninstall @{ WIPE = $(if ($choice -eq 'delete') { 'yes' } else { 'no' }) }
}

$Actions = [ordered]@{
    status    = @{ Label = 'Status'; About = 'service health, API usage and mashes'; Run = { Show-Status } }
    deploy    = @{ Label = 'Deploy'; About = 'build and ship a new version'; Run = { Invoke-Deploy } }
    logs      = @{ Label = 'Logs'; About = 'follow or browse the journal'; Run = { Show-Logs } }
    service   = @{ Label = 'Service'; About = 'start, stop or restart'; Run = { Invoke-Service } }
    backup    = @{ Label = 'Backup'; About = 'download a database snapshot'; Run = { Invoke-Backup } }
    restore   = @{ Label = 'Restore'; About = 'replace the database with a backup'; Run = { Invoke-Restore } }
    rollback  = @{ Label = 'Rollback'; About = 'switch back to the previous build'; Run = { Invoke-Rollback } }
    password  = @{ Label = 'Password'; About = 'set or remove the dashboard password'; Run = { Set-Password } }
    open      = @{ Label = 'Open'; About = 'open the dashboard in your browser'; Run = { Start-Process $Config.LXC_URL } }
    shell     = @{ Label = 'Shell'; About = 'SSH into the LXC'; Run = { ssh $Config.LXC_HOST } }
    setup     = @{ Label = 'Setup'; About = 'install or repair the service'; Run = { Invoke-Setup } }
    uninstall = @{ Label = 'Uninstall'; About = 'remove the service from the LXC'; Run = { Invoke-Uninstall } }
}

# Returns $false when the action failed.
function Invoke-Action([string]$Name) {
    try {
        & $Actions[$Name].Run
        $true
    }
    catch [CancelledException] {
        Write-Note 'Cancelled'
        $true
    }
    catch {
        Write-Fail $_.Exception.Message
        $false
    }
}

function Get-MenuHeader {
    $state = Get-QuickState
    if (-not $state) { return "Can't reach $($Config.LXC_HOST)" }
    if (-not $state.Installed) { return 'Not installed yet. Start with Setup.' }
    if (-not $state.Binary) { return 'Installed but not deployed yet. Run Deploy.' }
    if ($state.Active -eq 'active' -and $state.Version) { return "● Running $($state.Version)" }
    "○ Service is $($state.Active)"
}

function Show-Menu {
    gum style --border rounded --border-foreground $Accent --padding '0 2' --margin '1 0' `
        "$($Style.Bold)Spotify Playlist Mash$($Style.Reset)" "LXC manager · $($Config.LXC_HOST)"

    while ($true) {
        $header = Get-MenuHeader
        $names = @($Actions.Keys)
        $first = if ($header -like 'Not installed*') { 'setup' } elseif ($header -like '*not deployed*') { 'deploy' }
        if ($first) { $names = @($first) + ($names -ne $first) }
        $items = foreach ($name in $names) { '{0,-10} {1}|{2}' -f $Actions[$name].Label, $Actions[$name].About, $name }
        $items = @($items) + 'Quit|quit'

        $choice = gum choose --header $header --height 14 --label-delimiter '|' @items
        if ($LASTEXITCODE -ne 0 -or $choice -eq 'quit') { return }
        Invoke-Action $choice | Out-Null
        Write-Host
    }
}

function Show-Usage {
    Write-Host @"

$($Style.Bold)Usage$($Style.Reset)  .\lxc.ps1 [action] [choice] [-Yes]

  No action opens the menu. The choice answers the action's menu, and -Yes
  answers its confirmations.

$($Style.Bold)Actions$($Style.Reset)
  status                           service health, API usage and mashes
  deploy    [build|existing]       build and ship, or ship the last build
  logs      [follow|recent|problems]
  service   [start|stop|restart]
  backup                           download a snapshot to backups\
  restore   [file]                 replace the LXC database with a backup
  rollback                         switch to the previous build and back
  password  [set|remove]
  open                             open the dashboard in your browser
  shell                            SSH into the LXC
  setup                            install or repair the service
  uninstall [keep|delete]          keep or delete the database and settings

"@
}

# ---- Main ----

foreach ($tool in 'gum', 'ssh', 'scp') {
    if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) {
        $hint = if ($tool -eq 'gum') { ' Install it with `vendor add gum` or `winget install charmbracelet.gum`.' } else { '' }
        Write-Fail "$tool is not on PATH.$hint"
        exit 1
    }
}

if ($Action -in 'help', '-h', '--help', '/?') {
    Show-Usage
    exit
}

$Config = Import-Config
$Port = ([uri]$Config.LXC_URL).Port

if (-not $Action) {
    Show-Menu
}
elseif ($Actions.Contains($Action.ToLower())) {
    if (-not (Invoke-Action $Action.ToLower())) { exit 1 }
}
else {
    Write-Fail "Unknown action '$Action'. Choose one of: $($Actions.Keys -join ', ')"
    exit 1
}
