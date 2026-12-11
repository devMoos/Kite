package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchemaMigrations(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "kite.db")
	backup := fmt.Sprintf("%s.before-schema-%d", path, SchemaVersion)
	version := func(st *Store) int {
		v, _, err := st.schemaVersion()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	// a new database is at the current schema and needs no copy
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if version(st) != SchemaVersion {
		t.Fatalf("a new database is at schema %d, want %d", version(st), SchemaVersion)
	}
	if _, err := os.Stat(backup); err == nil {
		t.Fatal("an empty database was copied")
	}
	key, token, _ := st.CreateAPIKey(ctx, "k")
	st.Close()

	// a database from before schema_migrations (and before the newer steps):
	// it is copied, then brought up to date, and its data is still there
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE schema_migrations`, `DROP TABLE audit_chain`, `ALTER TABLE api_keys DROP COLUMN budget_usd_daily`} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	raw.Close()
	st, err = Open(path)
	if err != nil {
		t.Fatalf("open an older database: %v", err)
	}
	if version(st) != SchemaVersion {
		t.Fatalf("after the upgrade the schema is %d", version(st))
	}
	if got, err := st.VerifyAPIKey(ctx, token); err != nil || got.ID != key.ID {
		t.Fatalf("the key did not survive the upgrade: %v", err)
	}
	if ok, err := st.SetAPIKeyBudget(ctx, key.ID, 2); err != nil || !ok {
		t.Fatalf("the new column is not usable: %v", err)
	}
	if _, err := st.VerifyAudit(ctx); err != nil {
		t.Fatalf("the audit chain after the upgrade: %v", err)
	}
	st.Close()
	if fi, err := os.Stat(backup); err != nil || fi.Size() == 0 {
		t.Fatalf("no copy of the database from before the upgrade: %v", err)
	}
	// the copy is the old database: it opens, and has no budget yet
	old, err := sql.Open("sqlite", "file:"+backup)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := old.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the copy does not hold the old data: %d %v", n, err)
	}
	if err := old.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('api_keys') WHERE name='budget_usd_daily'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the copy was taken after the upgrade: %d %v", n, err)
	}
	old.Close()

	// opening again changes nothing
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var applied int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied)
	if applied != SchemaVersion {
		t.Fatalf("%d migration rows, want %d", applied, SchemaVersion)
	}

	// a database a newer Kite has written is refused, untouched
	if _, err := st.db.Exec(`INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,0)`, SchemaVersion+1, "from the future"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	_, err = Open(path)
	if !errors.Is(err, ErrNewerSchema) || !strings.Contains(err.Error(), "update Kite") {
		t.Fatalf("a newer database was opened: %v", err)
	}
	raw, _ = sql.Open("sqlite", "file:"+path)
	_ = raw.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&n)
	raw.Close()
	if n != SchemaVersion+1 {
		t.Fatalf("the refused database was changed: schema %d", n)
	}
}
