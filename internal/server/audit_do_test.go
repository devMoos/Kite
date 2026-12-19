package server

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/store"
)

func TestAccountChangesThatCannotBeAuditedAreRefused(t *testing.T) {
	f := newAccounts(t)
	_, admin := f.account("ann@example.com", store.RoleAdmin)
	bobID, _ := f.account("bob@example.com", store.RoleOperator)
	var link madeLink
	decode(t, f.call("POST", "/users/invite", admin, `{"email":"cy@example.com","role":"viewer"}`), &link)
	var reset madeLink
	decode(t, f.call("POST", "/users/"+bobID+"/reset", admin, ""), &reset)

	// the withdrawal says which link it was
	var other madeLink
	decode(t, f.call("POST", "/users/invite", admin, `{"email":"dee@example.com","role":"viewer"}`), &other)
	if rec := f.call("DELETE", "/users/invites/"+other.ID, admin, ""); rec.Code != 200 {
		t.Fatalf("withdraw: %d %s", rec.Code, rec.Body)
	}
	recs, _, err := f.st.ListAuditPageWith(context.Background(), "", true, 1, 0)
	if err != nil || len(recs) == 0 {
		t.Fatal(err)
	}
	if !strings.Contains(recs[0].Summary, other.ID) || !strings.Contains(recs[0].Summary, "invite") || !strings.Contains(recs[0].Summary, "dee@example.com") {
		t.Fatalf("withdrawal record: %q", recs[0].Summary)
	}

	db, err := sql.Open("sqlite", f.db)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'audit is down'); END`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path, bearer, body string }{
		{"POST", "/auth/reset", "", `{"token":"` + reset.Token + `","password":"staple staple staple"}`},
		{"POST", "/users/invite", admin, `{"email":"eve@example.com","role":"viewer"}`},
		{"POST", "/users/" + bobID + "/reset", admin, ""},
		{"POST", "/users/" + bobID + "/role", admin, `{"role":"viewer"}`},
		{"DELETE", "/users/invites/" + link.ID, admin, ""},
		{"DELETE", "/users/" + bobID, admin, ""},
	} {
		if rec := f.call(c.method, c.path, c.bearer, c.body); rec.Code != 500 {
			t.Fatalf("%s %s with the audit down: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	// and nothing of it happened
	if _, err := db.Exec(`DROP TRIGGER no_audit`); err != nil {
		t.Fatal(err)
	}
	if rec := f.call("POST", "/auth/invite", "", `{"token":"`+link.Token+`"}`); rec.Code != 200 {
		t.Fatalf("the link was withdrawn anyway: %d", rec.Code)
	}
	f.signIn("bob@example.com", "correct horse battery") // the old password still works
	if !f.st.APIKeyActive(context.Background(), bobID) {
		t.Fatal("the account was removed anyway")
	}
}
