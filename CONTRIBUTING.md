# Contributing to Kite

Thanks for helping. This page covers how the repository is organised, how a change gets in, and how releases are made.

## Branches

| Branch | Purpose |
|---|---|
| `main` | The default branch. Always releasable: every commit on it has passed CI. Protected: no direct pushes, no force-pushes, no deletion. |
| `feature/<topic>`, `fix/<topic>`, `docs/<topic>` | Short-lived work branches, opened from `main` and merged back through a pull request. Deleted after the merge. |
| `claude/<topic>` | Branches written by Claude Code sessions. They follow the same rules as any other work branch. |

The branch and tag rules are kept as code in [`scripts/repo-settings.sh`](scripts/repo-settings.sh), which a repository admin runs once with the GitHub CLI.

Releases are tags on `main` (`v0.2.0`, `v0.3.0`, …), not branches. A fix for an older release, if one is ever needed, goes on `release/v0.x` cut from that tag.

## Making a change

1. Open an issue first for anything larger than a small fix, so the approach can be agreed before the work.
2. Branch from `main`, keep the change focused on one thing, and add tests that fail without it.
3. Run the checks locally:

   ```bash
   gofmt -l internal pkg cmd   # must print nothing
   go vet ./...
   GOOS=windows go vet ./...
   go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...   # checks in staticcheck.conf
   go test ./...
   go test -race ./...         # Linux and macOS
   ```

   For the TypeScript SDK: `cd sdk/typescript && npm ci && npm run build && npm test`.
4. Open a pull request against `main` and fill in the template.

### Rules the code follows

- **No new third-party Go dependencies** without discussing it in an issue first. The binary is pure Go (no cgo).
- **Keep compatibility.** HTTP routes, JSON fields, event types, CLI flags and the SQLite schema are public. Add to them; do not rename or remove.
- **Do not weaken tests** to make a change pass. If a test is wrong, say why in the pull request.
- **Security first.** Anything that touches the policy gate, the sandbox, the vault, API keys or webhooks needs a test for the case it blocks, not only the case it allows. Read [docs/SECURITY.md](docs/SECURITY.md).
- **Dashboard:** plain HTML, CSS and JavaScript with no build step, corners of at most 12 px, no gradients.

## Code review

Every change to `main` goes through a pull request:

- **CI must be green**: `test` on Ubuntu, Windows and macOS, and `cross` (all release targets build).
- **One approving review** is required. Reviews are requested automatically from the owners in [`.github/CODEOWNERS`](.github/CODEOWNERS). A new push dismisses earlier approvals.
- **All review conversations must be resolved** before merging.
- Pull requests are **squash-merged**, so the title becomes the commit message on `main`: write it as one clear sentence in the imperative ("Add webhook signature check for Stripe").

What reviewers look at, in order: correctness and tests, security impact, compatibility of public interfaces, then readability.

## Commit messages

One short summary line (at most about 72 characters), a blank line, then the reason for the change if it is not obvious. Reference issues as `Fixes #12`.

## Releases

1. Update [CHANGELOG.md](CHANGELOG.md): move *Unreleased* under a new version heading.
2. Tag the commit on `main` and push the tag:

   ```bash
   git tag v0.3.0
   git push origin v0.3.0
   ```

3. The [release workflow](.github/workflows/release.yml) runs the tests, then publishes:
   - the binaries for Linux, macOS and Windows (`kite-windows-amd64.exe` and the others) with `checksums.txt` on the GitHub Release;
   - the container image `ghcr.io/devmoos/kite` (tags `0.3.0`, `0.3` and `latest`);
   - the TypeScript SDK `@devmoos/kite-sdk` on GitHub Packages;
   - `.deb` and `.rpm` packages, the Scoop manifest and winget manifests, and a pull request with the new Homebrew formula;
   - `Kite_<version>.msixbundle` for the Microsoft Store, to upload in Partner Center ([docs/STORE.md](docs/STORE.md)).

   The release text is the version's section of the changelog.

Versions follow [Semantic Versioning](https://semver.org). Until 1.0, a minor version may change behaviour; the changelog says how.

## Reporting security issues

Do not open a public issue. See [SECURITY.md](SECURITY.md).

## License

By contributing you agree that your contribution is licensed under the [Apache License 2.0](LICENSE).
