---
name: release
description: Prepare a release of Kite: version bump, changelog, commit. Use when asked to release or to bump the version.
---
1. The working tree is clean and on a branch from `main`; run every verify command. Stop if anything fails.
2. Bump the version together in `internal/version/version.go`, `sdk/python/pyproject.toml`, `sdk/python/kite_client/__init__.py`, `sdk/typescript/package.json` and `sdk/typescript/package-lock.json` (its two entries for the package itself).
3. In CHANGELOG.md put a heading `## [X.Y.Z] - <today>` under `## [Unreleased]`, and update the compare links at the end of the file.
4. Commit "vX.Y.Z". Do not tag and do not push: ask the user (an approval point).
5. Report the version, the changelog section and the results of the verify commands.

Never: edit `Formula/kite.rb`, skip the tests, tag without approval.
