# Project memory (facts only; procedures live in skills)

- 2026-12-13 · The versions of the Python and TypeScript SDKs must match `internal/version`. (release process)
- 2026-12-13 · CI runs the tests on Linux with the race detector, on macOS and on Windows; a test that needs `make` or a POSIX shell cannot be relied on to pass on a Windows desktop. (CI workflow)
- 2026-12-13 · CodeQL checks every pull request; a path that comes from a request must be opened through `os.OpenRoot` or checked against the workspace roots. (PR #78)
- 2026-12-13 · A name of a style class in `internal/server/web/style.css` may already be taken by an older part of the dashboard: search before adding one. (v0.3.24)
