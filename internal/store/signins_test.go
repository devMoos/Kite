package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSignins(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	in := time.Now().Add(time.Hour)
	for _, tok := range []string{"kses_a", "kses_b"} {
		if err := s.SaveSignin(ctx, tok, "key1", PasswordOwner, in); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveSignin(ctx, "kses_c", "key2", PasswordOwner, in); err != nil {
		t.Fatal(err)
	}
	if id, owner, ok := s.Signin(ctx, "kses_a"); !ok || id != "key1" || owner != PasswordOwner {
		t.Fatalf("sign-in: %q %q %v", id, owner, ok)
	}
	if _, _, ok := s.Signin(ctx, "kses_x"); ok {
		t.Fatal("an unknown token is a sign-in")
	}

	// only a hash of a token is written
	rows, err := s.db.QueryContext(ctx, `SELECT token_hash FROM signins`)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var h string
		_ = rows.Scan(&h)
		n++
		if strings.Contains(h, "kses_") || len(h) != 64 {
			t.Fatalf("stored as %q", h)
		}
	}
	rows.Close()
	if n != 3 {
		t.Fatalf("%d sign-ins stored", n)
	}

	// an ended sign-in is none, and the next save clears it away
	if err := s.SaveSignin(ctx, "kses_old", "key1", PasswordOwner, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Signin(ctx, "kses_old"); ok {
		t.Fatal("an ended sign-in still holds")
	}

	// ending the others of an account keeps the one named and other accounts
	if err := s.DeleteSignins(ctx, "key1", "kses_a"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Signin(ctx, "kses_a"); !ok {
		t.Fatal("the kept sign-in ended")
	}
	if _, _, ok := s.Signin(ctx, "kses_b"); ok {
		t.Fatal("another sign-in of the account still holds")
	}
	if _, _, ok := s.Signin(ctx, "kses_c"); !ok {
		t.Fatal("another account was signed out")
	}
	if err := s.DeleteSignin(ctx, "kses_c"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Signin(ctx, "kses_c"); ok {
		t.Fatal("a deleted sign-in still holds")
	}
}
