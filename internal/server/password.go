package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// Sign-in with an email and a password, for the dashboard of a Kite that
// runs on a server. Accounts are made on the server with `kite users add`
// or with an invitation from an admin (accounts.go); nobody can register on
// their own. A sign-in gets the same kind of
// token as a sign-in with an identity provider, but it is kept in the store
// (as a hash), so it lasts passwordHours whether or not the server restarts
// in between. Changing the password ends the account's other sign-ins.

const passwordHours = 7 * 24

func (s *Server) passwordInfo(w http.ResponseWriter, r *http.Request) {
	n, _ := s.deps.Store.CountPasswords(r.Context())
	out := map[string]any{"enabled": n > 0, "min_password": store.MinPasswordLen}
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
//
// Three limits apply: per address, per account and address, and per
// account. The last stops guessing spread over many addresses, but an
// address with no failures passes it: otherwise anybody could lock the
// owner out of their account by failing on purpose.
func (s *Server) checkPassword(r *http.Request, email, password string) (keyID string, ok, limited bool) {
	ip, acct := "ip:"+s.clientIP(r), "acct:"+email
	pair := acct + "|" + ip
	if s.deps.Store != nil && s.deps.Store.TakeUnlock(r.Context(), email) {
		s.unlockAccount(email)
	}
	clean := s.failed.clean(ip) && s.guesses.clean(pair)
	if !s.failed.allow(ip) {
		s.lockedOut(r, email, "too many failures from "+s.clientIP(r))
		return "", false, true
	}
	if !s.guesses.allow(pair) {
		s.lockedOut(r, email, "too many wrong passwords from "+s.clientIP(r))
		return "", false, true
	}
	took := s.acctGuesses.allow(acct)
	if !took && !clean {
		s.lockedOut(r, email, "too many wrong passwords for the account")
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
		s.guesses.refund(pair)
		if took {
			s.acctGuesses.refund(acct)
		}
	}
	return keyID, ok, false
}

// unlockAccount forgets the wrong passwords counted against an account.
func (s *Server) unlockAccount(email string) {
	s.acctGuesses.forget("acct:" + email)
	s.guesses.forget("acct:" + email + "|")
}

// lockoutLog remembers when a lockout was last written to the audit log,
// so one under attack is recorded once in ten minutes and not per request.
type lockoutLog struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (s *Server) lockedOut(r *http.Request, email, why string) {
	key, now := email+"\x00"+why, time.Now()
	s.lockouts.mu.Lock()
	if s.lockouts.last == nil || len(s.lockouts.last) > 10000 {
		s.lockouts.last = map[string]time.Time{}
	}
	seen := now.Sub(s.lockouts.last[key]) < 10*time.Minute
	if !seen {
		s.lockouts.last[key] = now
	}
	s.lockouts.mu.Unlock()
	if !seen {
		s.signinAudit(r, email, "deny", "locked out: "+why, store.PasswordOwner)
	}
}

// unlockUser lets an account sign in again at once from anywhere.
func (s *Server) unlockUser(w http.ResponseWriter, r *http.Request) {
	me := s.accountAdmin(w, r)
	if me == nil {
		return
	}
	k := s.account(w, r)
	if k == nil {
		return
	}
	email := strings.TrimPrefix(k.Name, "user:")
	s.unlockAccount(email)
	s.accountAudit(r, me, "unlocked "+email)
	writeJSON(w, 200, map[string]any{"ok": true})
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
	tok, err := s.startSignin(r, keyID)
	if err != nil {
		writeErr(w, 500, "the sign-in could not be saved")
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok, "email": email, "role": s.signinRole(r, tok), "hours": passwordHours})
}
