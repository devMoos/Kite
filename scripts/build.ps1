# Build Kite on Windows (PowerShell). Usage: .\scripts\build.ps1
$ErrorActionPreference = "Stop"
$version = (git describe --tags --always --dirty 2>$null); if (-not $version) { $version = "dev" }
$commit = (git rev-parse --short HEAD 2>$null); if (-not $commit) { $commit = "unknown" }
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags "-s -w -X github.com/devmoos/kite/internal/version.Version=$version -X github.com/devmoos/kite/internal/version.Commit=$commit" -o kite.exe ./cmd/kite
Write-Host "built kite.exe ($version)"
