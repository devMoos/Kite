---
name: schema-migration
description: Add a database schema change to Kite's store. Use for any new table or column.
---
1. Add a numbered step at the end of the `migrations` list in `internal/store/store.go`; never edit an old step.
2. The step is additive and safe to meet a database that already has it (CREATE ... IF NOT EXISTS; check a column before ALTER).
3. Add a test in `internal/store/migrate_test.go`: an old database gets the new schema and keeps its data.
4. Run `go test ./internal/store`, then `go test ./...`.
5. Note the change in CHANGELOG.md and, if the layout of the store changed for people, in docs/STORE.md.
