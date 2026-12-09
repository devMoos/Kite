# Install the latest Kite release on Windows:
#   irm https://raw.githubusercontent.com/devmoos/kite/HEAD/scripts/install.ps1 | iex
$ErrorActionPreference = "Stop"
$repo = "devmoos/kite"
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
# $env:KITE_VERSION = "v0.2.0" installs that release instead of the latest
$tag = if ($env:KITE_VERSION) { $env:KITE_VERSION } else { (Invoke-RestMethod "https://api.github.com/repos/$repo/releases/latest").tag_name }
$name = "kite_${tag}_windows_${arch}.exe"
$dest = Join-Path $env:LOCALAPPDATA "Programs\kite"
New-Item -ItemType Directory -Force -Path $dest | Out-Null
$exe = Join-Path $dest "kite.exe"
Invoke-WebRequest "https://github.com/$repo/releases/download/$tag/$name" -OutFile $exe
$sums = (Invoke-WebRequest "https://github.com/$repo/releases/download/$tag/checksums.txt").Content
$expected = ($sums -split "`n" | Where-Object { $_ -match [regex]::Escape($name) }) -split "\s+" | Select-Object -First 1
$actual = (Get-FileHash $exe -Algorithm SHA256).Hash.ToLower()
if ($expected -ne $actual) { Remove-Item $exe; throw "checksum mismatch" }
$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($userPath -notlike "*$dest*") { [Environment]::SetEnvironmentVariable("Path", "$userPath;$dest", "User"); Write-Host "added $dest to PATH (restart your terminal)" }
Write-Host "installed kite $tag to $exe"
