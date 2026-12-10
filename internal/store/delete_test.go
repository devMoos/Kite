package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestDeleteSession(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, s := range []*Session{
		{ID: "ses_a", Title: "a", Workspace: "/w"},
		{ID: "ses_b", ParentID: "ses_a", Title: "b", Workspace: "/w"},
		{ID: "ses_c", ParentID: "ses_b", Title: "c", Workspace: "/w"},
		{ID: "ses_keep", Title: "keep", Workspace: "/w"},
	} {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AppendEvent(ctx, "ses_a", "message", map[string]string{"text": "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession(ctx, "ses_a"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ses_a", "ses_b", "ses_c"} {
		if _, err := st.GetSession(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s still there: %v", id, err)
		}
	}
	if evs, err := st.ListEvents(ctx, "ses_a", 0, 10); err != nil || len(evs) != 0 {
		t.Fatalf("events left: %d %v", len(evs), err)
	}
	if _, err := st.GetSession(ctx, "ses_keep"); err != nil {
		t.Fatalf("unrelated session gone: %v", err)
	}
	if err := st.DeleteSession(ctx, "ses_a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}
