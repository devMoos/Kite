package server

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// Sign-in with an email and a password, for the dashboard of a Kite that
// runs on a server. Accounts are made on the server with `kite users add`;
// nobody can register over the network. A sign-in gets the same kind of
// token as a sign-in with an identity provider: it lives in this process's
// memory and ends after passwordHours or when the server restarts.

const passwordHours = 7 * 24

func (s *Server) passwordInfo(w http.ResponseWriter, r *http.Request) {
	n, _ := s.deps.Store.CountPasswords(r.Context())
	writeJSON(w, 200, map[string]any{"enabled": n > 0})
}

func (s *Server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	ip := "ip:" + s.clientIP(r)
	if !s.failed.has(ip) {
		w.Header().Set("Retry-After", "30")
		writeErr(w, 429, "too many failed sign-ins; wait and try again")
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"email\": ..., \"password\": ...}")
		return
	}
	email := store.NormalEmail(req.Email)
	keyID, ok := s.deps.Store.CheckPassword(r.Context(), email, req.Password)
	if ok && !s.deps.Store.APIKeyActive(r.Context(), keyID) {
		ok = false
	}
	if !ok {
		s.failed.allow(ip)
		s.signinAudit(r, email, "deny", "wrong email or password", store.PasswordOwner)
		writeErr(w, 401, "wrong email or password")
		return
	}
	// a sign-in nobody can find in the audit log does not happen
	if !s.signinAudit(r, email, "allow", "signed in", store.PasswordOwner) {
		writeErr(w, 500, "the sign-in could not be recorded")
		return
	}
	tok := "kses_" + hex.EncodeToString([]byte(randomToken(24)))
	st := &s.oidc
	st.mu.Lock()
	if st.signins == nil {
		st.signins = map[string]oidcSignin{}
	}
	now := time.Now()
	for k, v := range st.signins {
		if now.After(v.expires) {
			delete(st.signins, k)
		}
	}
	st.signins[tok] = oidcSignin{keyID: keyID, owner: store.PasswordOwner, expires: now.Add(passwordHours * time.Hour)}
	st.mu.Unlock()
	writeJSON(w, 200, map[string]any{"token": tok, "email": email, "hours": passwordHours})
}
