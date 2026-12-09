## What and why

<!-- What does this change do, and why is it needed? Link the issue: Fixes #… -->

## How it was tested

<!-- Tests added or changed, and what you ran by hand. -->

- [ ] `gofmt -l internal pkg cmd` prints nothing
- [ ] `go vet ./...` and `GOOS=windows go vet ./...`
- [ ] `go test ./...` (and `-race` on Linux or macOS)
- [ ] SDK: `npm run build && npm test` in `sdk/typescript`, if it changed

## Checklist

- [ ] No new third-party Go dependency
- [ ] Public interfaces (routes, JSON fields, events, flags, schema) only gained things
- [ ] Security-relevant code has a test for what it blocks
- [ ] Docs and `CHANGELOG.md` (*Unreleased*) updated
