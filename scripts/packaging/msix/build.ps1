# Builds the Microsoft Store package of Kite: kite.exe (the command line) and
# kitew.exe (the same program without a console, which the Start menu runs)
# for x64 and arm64, one .msix for each, and Kite_<version>.msixbundle, the
# file to upload in Partner Center. The Store signs it.
#
#   powershell -File scripts\packaging\msix\build.ps1 -Version v0.3.0 `
#     -Name 12345devMoos.Kite -Publisher "CN=..." -PublisherName devMoos
#
# -Name and -Publisher are the package identity Partner Center shows under
# Product management > Product identity; -DisplayName is the reserved name.
# ("Kite" alone was taken in the Store.) -Tools is a folder with makeappx.exe
# and makepri.exe; without it the Windows SDK's are used, or the pinned
# Microsoft.Windows.SDK.BuildTools package is downloaded from NuGet.
# -Layout only lays the files out (dist\msix\<arch>) without packing, for
# Add-AppxPackage -Register on a computer in developer mode.
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [string]$Commit = 'unknown',
    [string]$Name = 'devMoos.Kite',
    [string]$Publisher = 'CN=devMoos',
    [string]$PublisherName = 'devMoos',
    [string]$DisplayName = 'Kite Agent',
    [string]$Out = 'dist',
    [string]$Tools = '',
    [string[]]$Arch = @('x64', 'arm64'),
    [switch]$Layout
)
$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
$root = (Resolve-Path (Join-Path $here '..\..\..')).Path
$buildToolsVersion = '10.0.28000.3231'

# v1.2.3 or 1.2.3-rc1 -> 1.2.3.0; the Store wants the fourth number 0
$num = ($Version -replace '^v', '') -replace '[^0-9.].*$', ''
$parts = @($num.Split('.') | Where-Object { $_ -ne '' }) + @('0', '0', '0')
$pkgVersion = '{0}.{1}.{2}.0' -f $parts[0], $parts[1], $parts[2]

function Find-Tools {
    if ($Tools) { return (Resolve-Path $Tools).Path }
    $kits = Join-Path ${env:ProgramFiles(x86)} 'Windows Kits\10\bin'
    if (Test-Path $kits) {
        $found = Get-ChildItem $kits -Directory | Sort-Object Name -Descending |
            ForEach-Object { Join-Path $_.FullName 'x64' } |
            Where-Object { (Test-Path (Join-Path $_ 'makeappx.exe')) -and (Test-Path (Join-Path $_ 'makepri.exe')) } |
            Select-Object -First 1
        if ($found) { return $found }
    }
    $dir = Join-Path $root "$Out\buildtools"
    $bin = Get-ChildItem $dir -Recurse -Filter makeappx.exe -ErrorAction SilentlyContinue | Where-Object { $_.FullName -match '\\x64\\' } | Select-Object -First 1
    if (-not $bin) {
        New-Item -ItemType Directory -Force $dir | Out-Null
        $zip = Join-Path $dir 'buildtools.zip'
        $url = "https://api.nuget.org/v3-flatcontainer/microsoft.windows.sdk.buildtools/$buildToolsVersion/microsoft.windows.sdk.buildtools.$buildToolsVersion.nupkg"
        Invoke-WebRequest -UseBasicParsing $url -OutFile $zip
        Expand-Archive $zip (Join-Path $dir 'pkg') -Force
        $bin = Get-ChildItem $dir -Recurse -Filter makeappx.exe | Where-Object { $_.FullName -match '\\x64\\' } | Select-Object -First 1
    }
    return $bin.DirectoryName
}

function Invoke-Tool([string]$exe, [string[]]$arguments) {
    & $exe @arguments | Out-Host
    if ($LASTEXITCODE -ne 0) { throw "$(Split-Path -Leaf $exe) failed with exit code $LASTEXITCODE" }
}

$outDir = Join-Path $root $Out
$work = Join-Path $outDir 'msix'
if (Test-Path $work) { Remove-Item -Recurse -Force $work }
New-Item -ItemType Directory -Force $work | Out-Null
if (-not $Layout) {
    $tooldir = Find-Tools
    $makeappx = Join-Path $tooldir 'makeappx.exe'
    $makepri = Join-Path $tooldir 'makepri.exe'
}

$template = [IO.File]::ReadAllText((Join-Path $here 'AppxManifest.xml'))
$esc = { param($s) [Security.SecurityElement]::Escape($s) }
$ldflags = "-s -w -X github.com/devmoos/kite/internal/version.Version=$Version -X github.com/devmoos/kite/internal/version.Commit=$Commit"
$bundleDir = Join-Path $work 'bundle'
New-Item -ItemType Directory -Force $bundleDir | Out-Null

foreach ($a in $Arch) {
    $goarch = @{ x64 = 'amd64'; arm64 = 'arm64' }[$a]
    if (-not $goarch) { throw "unknown architecture $a" }
    $dir = Join-Path $work $a
    New-Item -ItemType Directory -Force $dir | Out-Null
    Copy-Item -Recurse (Join-Path $here 'Assets') $dir
    $env:CGO_ENABLED = '0'; $env:GOOS = 'windows'; $env:GOARCH = $goarch
    Push-Location $root
    try {
        go build -trimpath -ldflags $ldflags -o (Join-Path $dir 'kite.exe') ./cmd/kite
        if ($LASTEXITCODE -ne 0) { throw 'go build kite.exe failed' }
        go build -trimpath -ldflags "$ldflags -H windowsgui" -o (Join-Path $dir 'kitew.exe') ./cmd/kite
        if ($LASTEXITCODE -ne 0) { throw 'go build kitew.exe failed' }
    } finally {
        Pop-Location
        Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    }
    $manifest = $template.Replace('{{NAME}}', (& $esc $Name)).Replace('{{PUBLISHER}}', (& $esc $Publisher)).
        Replace('{{PUBLISHER_NAME}}', (& $esc $PublisherName)).Replace('{{DISPLAY_NAME}}', (& $esc $DisplayName)).Replace('{{VERSION}}', $pkgVersion).Replace('{{ARCH}}', $a)
    [IO.File]::WriteAllText((Join-Path $dir 'AppxManifest.xml'), $manifest, (New-Object Text.UTF8Encoding $false))
    if ($Layout) { continue }

    # resources.pri lets Windows pick the image of the right size and theme
    $pricfg = Join-Path $work "priconfig-$a.xml"
    Invoke-Tool $makepri @('createconfig', '/cf', $pricfg, '/dq', 'en-US', '/pv', '10.0.0', '/o')
    Invoke-Tool $makepri @('new', '/pr', $dir, '/cf', $pricfg, '/mn', (Join-Path $dir 'AppxManifest.xml'), '/of', (Join-Path $dir 'resources.pri'), '/o')
    Invoke-Tool $makeappx @('pack', '/d', $dir, '/p', (Join-Path $bundleDir "Kite_${pkgVersion}_$a.msix"), '/o')
}

if ($Layout) {
    "laid out in $work"
    return
}
$bundle = Join-Path $outDir "Kite_$($Version -replace '^v', '').msixbundle"
Invoke-Tool $makeappx @('bundle', '/d', $bundleDir, '/p', $bundle, '/bv', $pkgVersion, '/o')
"wrote $bundle"
