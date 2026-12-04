$ErrorActionPreference = 'Stop'

Write-Host "1/3 Checking & building Svelte UI with Bun..."
Push-Location web
try {
    bun install
    if ($LASTEXITCODE -ne 0) { throw 'bun install failed' }
    bun run check
    if ($LASTEXITCODE -ne 0) { throw 'web lint failed' }
    bun run build
    if ($LASTEXITCODE -ne 0) { throw 'web build failed' }
} finally {
    Pop-Location
}

Write-Host "2/3 Checking and testing Go code..."
$unformatted = gofmt -l .
if ($unformatted) {
    throw "gofmt needed on: $unformatted"
}
go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }
go test ./...
if ($LASTEXITCODE -ne 0) { throw 'go test failed' }

Write-Host "3/3 Building binaries..."
New-Item -ItemType Directory -Force -Path dist | Out-Null

# Commit hash, with -dirty when there are uncommitted changes.
$version = git describe --tags --always --dirty 2>$null
if (-not $version) { $version = 'dev' }
$ldflags = "-s -w -X main.version=$version"

$env:CGO_ENABLED = '0'
$env:GOOS = 'linux'
$env:GOARCH = 'amd64'
go build -ldflags="$ldflags" -o dist\spotify-mash-linux-amd64 .\cmd\server
if ($LASTEXITCODE -ne 0) { throw 'linux build failed' }

$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
go build -ldflags="$ldflags" -o dist\spotify-mash-windows-amd64.exe .\cmd\server
if ($LASTEXITCODE -ne 0) { throw 'windows build failed' }

Remove-Item Env:\GOOS -ErrorAction SilentlyContinue
Remove-Item Env:\GOARCH -ErrorAction SilentlyContinue
Remove-Item Env:\CGO_ENABLED -ErrorAction SilentlyContinue

Set-Content -Path dist\version.txt -Value $version -NoNewline

Write-Host "Done! Version $version, artifacts in dist\:"
Get-ChildItem dist | Select-Object Name, Length
