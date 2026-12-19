package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// An operator deletes its own sessions; another key's needs an admin.
func TestOperatorDeletesOnlyItsOwnSessions(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	op, _, _ := st.CreateAPIKeyWith(ctx, "op", "", store.RoleOperator)
	other, _, _ := st.CreateAPIKeyWith(ctx, "other", "", store.RoleOperator)
	admin, _, _ := st.CreateAPIKeyWith(ctx, "admin", "", store.RoleAdmin)
	mine := &store.Session{Workspace: dir, APIKeyID: op.ID}
	theirs := &store.Session{Workspace: dir, APIKeyID: other.ID}
	for _, sess := range []*store.Session{mine, theirs} {
		if err := st.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	s := New(agent.Deps{Config: config.Default(), Store: st, KiteDir: dir})
	del := func(k *store.APIKey, id string) int {
		r := httptest.NewRequest("DELETE", "/sessions/"+id, nil)
		r.SetPathValue("id", id)
		r = r.WithContext(context.WithValue(r.Context(), keyCtx, k))
		w := httptest.NewRecorder()
		s.deleteSession(w, r)
		return w.Code
	}
	if code := del(op, theirs.ID); code != http.StatusForbidden {
		t.Fatalf("an operator deleted another key's session: %d", code)
	}
	if code := del(op, mine.ID); code >= 300 {
		t.Fatalf("an operator could not delete its own session: %d", code)
	}
	if code := del(admin, theirs.ID); code >= 300 {
		t.Fatalf("an admin could not delete a session: %d", code)
	}
}
