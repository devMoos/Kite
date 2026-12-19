package server

import (
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/store"
)

func TestSignInSaysTheRole(t *testing.T) {
	f := newAccounts(t)
	f.account("ann@example.com", store.RoleOperator)
	rec := f.call("POST", "/auth/password/login", "", `{"email":"ann@example.com","password":"correct horse battery"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"role": "operator"`) {
		t.Fatalf("sign-in: %d %s", rec.Code, rec.Body)
	}
}
