# Kite in the Microsoft Store

On Windows, Kite is published as an MSIX package in the Microsoft Store. The
Store signs it, so Windows trusts it (Smart App Control included), installs it
like any app and keeps it up to date. The package holds two programs:

| File | What it is |
|---|---|
| `kitew.exe` | the Start menu entry *Kite Agent*: starts `kite serve` in the background when it is not running, opens the dashboard in a window of its own (`kite app`) and keeps an icon in the notification area; its startup task (off until turned on in Settings > Apps > Startup) starts it at sign-in |
| `kite.exe` | the command line: `kite` in any terminal, through an app execution alias |

Both are the same Go program; `kitew.exe` is built without a console.

## How a release reaches the Store

1. Tag a release (see [CONTRIBUTING.md](../CONTRIBUTING.md)). The `msix` job of
   the [release workflow](../.github/workflows/release.yml) builds
   `Kite_<version>.msixbundle` (x64 and arm64) with
   [`scripts/packaging/msix/build.ps1`](../scripts/packaging/msix/build.ps1)
   and attaches it to the GitHub release.
2. In [Partner Center](https://partner.microsoft.com/dashboard/apps-and-games/overview),
   open Kite Agent, start a new submission, and upload the bundle under *Packages*.
3. Submit. Certification usually takes one to three days; the Store then
   offers the update to everyone who installed Kite.

## One-time setup

1. **Reserve the name.** Partner Center → *Apps and games* → *New product* →
   *MSIX or PWA app* → name `Kite Agent` (`Kite` alone was taken). The
   package's display name must be the reserved name: `build.ps1 -DisplayName`,
   in a release the `MSIX_DISPLAY_NAME` variable (`Kite Agent` when unset).
2. **Package identity.** *Product management* → *Product identity* shows
   `Package/Identity/Name`, `Package/Identity/Publisher` and
   `Package/Properties/PublisherDisplayName`. Store them as repository
   variables (they are not secrets):

   ```bash
   gh variable set MSIX_IDENTITY_NAME   --body "<Package/Identity/Name>"
   gh variable set MSIX_PUBLISHER       --body "<Package/Identity/Publisher>"
   gh variable set MSIX_PUBLISHER_NAME  --body "<PublisherDisplayName>"
   ```

   Without them the `msix` job builds nothing and says so.
3. **Restricted capabilities.** The package asks for `runFullTrust` and
   `unvirtualizedResources`. Partner Center asks why; this text answers it:

   > Kite is a developer tool: a command-line program and a local web
   > dashboard that run coding agents on the user's own projects.
   > `runFullTrust`: Kite is a Win32 desktop program (Go) that runs the
   > user's build tools (git, go, npm, compilers) inside the projects the
   > user opens. `unvirtualizedResources`: Kite and the tools it runs must
   > read and write the same configuration files as the user's terminal
   > (for example `%APPDATA%\kite\config.yaml`, git's and npm's settings);
   > redirected writes would give the packaged Kite a separate configuration
   > and break the tools it starts.

4. **Store listing.** Category *Developer tools*. Screenshots: the ones in
   [`docs/img`](img). Privacy policy URL:
   `https://github.com/devmoos/kite/blob/main/PRIVACY.md`.
   Pricing: free. Age rating questionnaire: no user-generated content shared
   with others, no purchases.

## Building and trying it locally

```powershell
# the bundle, as a release builds it (downloads makeappx and makepri from
# NuGet when the Windows SDK is not installed)
.\scripts\packaging\msix\build.ps1 -Version v0.3.0

# install from the files without signing: needs Settings → System →
# For developers → Developer Mode
.\scripts\packaging\msix\build.ps1 -Version v0.3.0 -Arch x64 -Layout
Add-AppxPackage -Register dist\msix\x64\AppxManifest.xml
kite version
```

Remove it again with `Get-AppxPackage devMoos.Kite | Remove-AppxPackage`.
CI does the same on every pull request (the `msix` job): it builds the
bundle, installs the layout and runs `kite version` and `kite app --no-window`
through the alias.

The tile and icon images in `scripts/packaging/msix/Assets` are drawn from the
Kite mark by [`assets.ps1`](../scripts/packaging/msix/assets.ps1).

## Updates

The Store updates Kite by itself. `kite update` still says when a newer
release exists, but `kite update --install` leaves a Store install to the
Store.
