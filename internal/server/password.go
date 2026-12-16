package server

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// Sign-in with an email and a password, for the dashboard of a Kite that
// runs on a server. Accounts are made on the server with `kite users add`;
// nobody can register over the network. A sign-in gets the same kind of
// token as a sign-in with an identity provider, but it is kept in the store
// (as a hash), so it lasts passwordHours whether or not the server restarts
// in between. Changing the password ends the account's other sign-ins.

const passwordHours = 7 * 24

func (s *Server) passwordInfo(w http.ResponseWriter, r *http.Request) {
	n, _ := s.deps.Store.CountPasswords(r.Context())
	out := map[string]any{"enabled": n > 0}
	// with its own sign-in token, the dashboard learns whose account it is
	if k := s.passwordAccount(r); k != nil {
		out["email"] = strings.TrimPrefix(k.Name, "user:")
		out["role"] = k.Role
	}
	writeJSON(w, 200, out)
}

// passwordAccount is the account of a request that carries the token of a
// sign-in with a password (nil for every other request).
func (s *Server) passwordAccount(r *http.Request) *store.APIKey {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(tok, "kses_") {
		return nil
	}
	k := s.signedIn(r.Context(), tok)
	if k == nil || k.CreatedBy != store.PasswordOwner {
		return nil
	}
	return k
}

// passwordChange gives the signed-in account a new password. It asks for the
// current one again, so a token someone else got hold of cannot lock the
// owner out, and it ends the account's other sign-ins.
func (s *Server) passwordChange(w http.ResponseWriter, r *http.Request) {
	ip := "ip:" + s.clientIP(r)
	if !s.failed.has(ip) {
		w.Header().Set("Retry-After", "30")
		writeErr(w, 429, "too many failed attempts; wait and try again")
		return
	}
	k := s.passwordAccount(r)
	if k == nil {
		s.failed.allow(ip)
		writeErr(w, 401, "sign in with your email and password first")
		return
	}
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"current\": ..., \"new\": ...}")
		return
	}
	email := strings.TrimPrefix(k.Name, "user:")
	id, ok, limited := s.checkPassword(r, email, req.Current)
	if limited {
		w.Header().Set("Retry-After", "30")
		writeErr(w, 429, "too many failed attempts; wait and try again")
		return
	}
	if !ok || id != k.ID {
		s.signinAudit(r, email, "deny", "password change: wrong current password", store.PasswordOwner)
		writeErr(w, 403, "the current password is wrong")
		return
	}
	if req.New == req.Current {
		writeErr(w, 400, "the new password is the same as the current one")
		return
	}
	if err := s.deps.Store.SetPassword(r.Context(), k.ID, email, req.New); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	_ = s.deps.Store.DeleteSignins(r.Context(), k.ID, tok)
	s.signinAudit(r, email, "allow", "password changed", store.PasswordOwner)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// checkPassword checks a password with the attempt counted before the slow
// hash is computed, against the address and against the account, and
// uncounted when the password is right. Attempts sent all at once therefore
// cannot each see a count that none of them has added to yet. limited is
// true when the attempt was refused without being checked.
func (s *Server) checkPassword(r *http.Request, email, password string) (keyID string, ok, limited bool) {
	ip, acct := "ip:"+s.clientIP(r), "acct:"+email
	if !s.failed.allow(ip) {
		return "", false, true
	}
	if !s.guesses.allow(acct) {
		return "", false, true
	}
	// a few hashes at a time: each one is deliberately expensive
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
	case <-r.Context().Done():
		return "", false, true
	}
	keyID, ok = s.deps.Store.CheckPassword(r.Context(), email, password)
	if ok {
		s.failed.refund(ip)
		s.guesses.refund(acct)
	}
	return keyID, ok, false
}

func (s *Server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"email\": ..., \"password\": ...}")
		return
	}
	email := store.NormalEmail(req.Email)
	keyID, ok, limited := s.checkPassword(r, email, req.Password)
	if limited {
		w.Header().Set("Retry-After", "30")
		writeErr(w, 429, "too many failed sign-ins; wait and try again")
		return
	}
	if ok && !s.deps.Store.APIKeyActive(r.Context(), keyID) {
		ok = false
	}
	if !ok {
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
	if err := s.deps.Store.SaveSignin(r.Context(), tok, keyID, store.PasswordOwner, time.Now().Add(passwordHours*time.Hour)); err != nil {
		writeErr(w, 500, "the sign-in could not be saved")
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok, "email": email, "hours": passwordHours})
}
