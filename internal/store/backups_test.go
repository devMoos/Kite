package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSchemaBackupsArePruned(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "kite.db")
	for _, n := range []int{2, 3, 4, 10} {
		if err := os.WriteFile(fmt.Sprintf("%s.before-schema-%d", db, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// files that only look similar are left alone
	for _, name := range []string{"kite.db.before-schema-x", "kite.db.bak", "other.db.before-schema-1"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := PruneSchemaBackups(db, KeepSchemaBackups)
	if err != nil || len(removed) != 2 {
		t.Fatalf("removed %v, %v", removed, err)
	}
	left, _ := SchemaBackups(db)
	if len(left) != 2 || left[0].Schema != 10 || left[1].Schema != 4 {
		t.Fatalf("left: %+v (10 is newer than 4: the order is by number, not by name)", left)
	}
	for _, name := range []string{"kite.db.before-schema-x", "kite.db.bak", "other.db.before-schema-1"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was removed", name)
		}
	}
	if removed, _ := PruneSchemaBackups(db, 0); len(removed) != 2 {
		t.Errorf("keep 0 removed %d", len(removed))
	}
}
