# Project rules for agents

Only what cannot be found out from the code. Kite reads this before every task in this repository.

## Commands
- Build: `go build ./...`
- Vet: `go vet ./...`
- Test: `go test ./...` (one: `go test ./internal/x -run TestY`)
- Format: `gofmt -l internal pkg cmd` must print nothing
- Dashboard: plain files in `internal/server/web`, embedded in the binary; there is no build step and no Node

## Conventions not visible in code
- Every user-visible change gets an entry under "Unreleased" in CHANGELOG.md.
- Every HTTP route is served under `/v1` too, is listed in `internal/server/openapi.go` and documented in docs/API.md.
- Wire and storage changes are additive: no field, route or column is removed or repurposed.
- A schema change is a new numbered step in the `migrations` list of `internal/store/store.go`; an old step is never edited.
- The dashboard: corners of at most 12 px, flat colours and no gradients, every animation off under reduced motion.
- Comments and messages say what happens in plain words; no model names in code or commits.

## Never
- Edit `Formula/kite.rb` (the release workflow writes it).
- Add a third-party Go dependency.
- Weaken or delete a test to make a check pass.
- Push to `main`: it is protected; work goes through a branch and a pull request.

## Pointers
- Policy gate: `internal/policy` · state machine: `internal/agent/fsm.go` · tools: `internal/tools`
- Built-in agents: `internal/agents/builtin` · the harness check: `internal/harness` · evals: `internal/agent/eval.go`
- The layers around the model and the superagent: docs/HARNESS.md
