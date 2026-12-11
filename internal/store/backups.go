package store

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// KeepSchemaBackups is how many copies from before a schema change stay.
const KeepSchemaBackups = 2

// SchemaBackup is a copy of the database made before a schema change.
type SchemaBackup struct {
	Path   string
	Schema int // the schema the update went to; the copy is from before it
	Size   int64
}

// SchemaBackups lists the copies next to a database, newest schema first.
func SchemaBackups(dbPath string) ([]SchemaBackup, error) {
	prefix := filepath.Base(dbPath) + ".before-schema-"
	entries, err := os.ReadDir(filepath.Dir(dbPath))
	if err != nil {
		return nil, err
	}
	var out []SchemaBackup
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || e.IsDir() {
			continue
		}
		n, err := strconv.Atoi(rest)
		if err != nil {
			continue // not one of ours
		}
		b := SchemaBackup{Path: filepath.Join(filepath.Dir(dbPath), e.Name()), Schema: n}
		if info, err := e.Info(); err == nil {
			b.Size = info.Size()
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Schema > out[j].Schema })
	return out, nil
}

// PruneSchemaBackups removes all but the newest keep copies and returns the
// ones it removed.
func PruneSchemaBackups(dbPath string, keep int) ([]SchemaBackup, error) {
	if keep < 0 {
		keep = 0
	}
	all, err := SchemaBackups(dbPath)
	if err != nil || len(all) <= keep {
		return nil, err
	}
	var removed []SchemaBackup
	for _, b := range all[keep:] {
		if err := os.Remove(b.Path); err != nil {
			return removed, err
		}
		removed = append(removed, b)
	}
	return removed, nil
}
