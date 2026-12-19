package server

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// Accounts over the network. Nobody registers on their own: a Kite on a
// server runs commands, so an account is something an admin hands out. The
// admin makes a link (an invitation, or a reset for an account that forgot
// its password); whoever opens the link sets a password and is signed in.
// A link works once, and only its hash is stored.
//
// The routes that take a link are open, like the sign-in itself, and are
// counted against the caller's address the same way, so tokens cannot be
// guessed any faster than passwords.

const (
	inviteHours    = 72
	inviteMaxHours = 30 * 24
	resetHours     = 24
)

// startSignin signs the account in and returns its token.
func (s *Server) startSignin(r *http.Request, keyID string) (string, error) {
	tok := "kses_" + hex.EncodeToString([]byte(randomToken(24)))
	err := s.deps.Store.SaveSigninFrom(r.Context(), tok, keyID, store.PasswordOwner, time.Now().Add(passwordHours*time.Hour),
		deviceLabel(r.Header.Get("User-Agent")), s.clientIP(r))
	return tok, err
}

// deviceLabel says in a few words what signed in, from its User-Agent: the
// account's owner tells their sign-ins apart by it.
func deviceLabel(ua string) string {
	if ua == "" {
		return ""
	}
	has := func(s string) bool { return strings.Contains(ua, s) }
	system := ""
	switch {
	case has("Android"):
		system = "Android"
	case has("iPhone"), has("iPad"):
		system = "iOS"
	case has("Windows"):
		system = "Windows"
	case has("Mac OS X"), has("Macintosh"):
		system = "macOS"
	case has("CrOS"):
		system = "ChromeOS"
	case has("Linux"):
		system = "Linux"
	}
	app := ""
	switch {
	case has("KiteAndroid"):
		app = "Kite app"
	case has("Edg/"), has("EdgA/"):
		app = "Edge"
	case has("OPR/"):
		app = "Opera"
	case has("Firefox/"):
		app = "Firefox"
	case has("Chrome/"), has("CriOS/"):
		app = "Chrome"
	case has("Safari/"):
		app = "Safari"
	case strings.HasPrefix(ua, "kite"), strings.HasPrefix(ua, "Go-http-client"), strings.HasPrefix(ua, "curl"):
		app = "A program"
	}
	switch {
	case app != "" && system != "":
		return app + " on " + system
	case app != "":
		return app
	case system != "":
		return system
	}
	return "Unknown device"
}

// linkCaller counts a request that brings a link token against its address
// and says whether it may go on. The count is given back with good().
func (s *Server) linkCaller(w http.ResponseWriter, r *http.Request) (good func(), ok bool) {
	ip := "ip:" + s.clientIP(r)
	if !s.failed.allow(ip) {
		w.Header().Set("Retry-After", "30")
		writeErr(w, 429, "too many attempts; wait and try again")
		return nil, false
	}
	return func() { s.failed.refund(ip) }, true
}

// inviteInfo tells the page that opened a link what the link is for.
// legacyInviteGet keeps GET /auth/invite?token= working, marked deprecated,
// for one version after POST took its place. Set it to false in the next.
var legacyInviteGet = true

// inviteInfoGet is the old way to ask, while it lasts. Said with a 405, not
// the page's 404, so an old client learns why it stopped working.
func (s *Server) inviteInfoGet(w http.ResponseWriter, r *http.Request) {
	if !legacyInviteGet {
		w.Header().Set("Allow", http.MethodPost)
		writeErr(w, 405, "send POST /auth/invite with {\"token\": ...}")
		return
	}
	s.inviteInfo(w, r)
}

func (s *Server) inviteInfo(w http.ResponseWriter, r *http.Request) {
	good, ok := s.linkCaller(w, r)
	if !ok {
		return
	}
	token := r.URL.Query().Get("token")
	if r.Method == http.MethodGet {
		// The token in the address ends up in proxy and server logs and in
		// the browser's history. GET stays for one version for old pages.
		w.Header().Set("Deprecation", "true")
	} else {
		var req struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeErr(w, 400, "send {\"token\": ...}")
			return
		}
		token = req.Token
	}
	in, err := s.deps.Store.InviteByToken(r.Context(), token)
	if err != nil {
		writeErr(w, 404, store.ErrInviteGone.Error())
		return
	}
	good()
	role := in.Role
	if role == "" {
		role = store.RoleAdmin
	}
	out := map[string]any{"kind": in.Kind, "email": in.Email, "expires_at": in.Expires, "min_password": store.MinPasswordLen}
	if in.Kind == store.InviteAccount {
		out["role"] = role
	}
	writeJSON(w, 200, out)
}

func validEmail(email string) bool {
	at := strings.LastIndex(email, "@")
	return at > 0 && at < len(email)-3 && len(email) <= 254 && strings.Contains(email[at:], ".") && !strings.ContainsAny(email, " \t\r\n<>,;\"")
}

// signup makes the account an invitation is for and signs it in.
func (s *Server) signup(w http.ResponseWriter, r *http.Request) {
	good, ok := s.linkCaller(w, r)
	if !ok {
		return
	}
	var req struct {
		Token    string `json:"token"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"token\": ..., \"email\": ..., \"password\": ...}")
		return
	}
	ctx := r.Context()
	in, err := s.deps.Store.InviteByToken(ctx, req.Token)
	if err != nil || in.Kind != store.InviteAccount {
		writeErr(w, 404, "this invitation is not valid any more; ask for a new one")
		return
	}
	good()
	email := in.Email
	if email == "" {
		email = store.NormalEmail(req.Email)
	}
	if !validEmail(email) {
		writeErr(w, 400, "that does not look like an email address")
		return
	}
	if len(req.Password) < store.MinPasswordLen {
		writeErr(w, 400, "the password needs at least 10 characters")
		return
	}
	if _, known := s.deps.Config.Tenants[in.Tenant]; in.Tenant != "" && !known {
		writeErr(w, 409, "this invitation is for a group that no longer exists; ask for a new one")
		return
	}
	if id, _ := s.deps.Store.PasswordKey(ctx, email); id != "" {
		if s.deps.Store.APIKeyActive(ctx, id) {
			writeErr(w, 409, email+" already has an account; sign in instead")
			return
		}
		// what is left of an account that was removed
		_ = s.deps.Store.DeletePassword(ctx, id)
	}
	if won, err := s.deps.Store.ClaimInvite(ctx, req.Token); err != nil || !won {
		writeErr(w, 404, "this invitation is not valid any more; ask for a new one")
		return
	}
	undo := func(keyID string) {
		if keyID != "" {
			_, _ = s.deps.Store.RevokeAPIKey(ctx, keyID)
			_ = s.deps.Store.DeletePassword(ctx, keyID)
		}
		_ = s.deps.Store.ReleaseInvite(ctx, req.Token)
	}
	k, _, err := s.deps.Store.CreateAPIKeyIn(ctx, in.Tenant, "user:"+email, store.PasswordOwner, in.Role)
	if err != nil {
		undo("")
		writeErr(w, 500, "the account could not be made")
		return
	}
	if err := s.deps.Store.SetPassword(ctx, k.ID, email, req.Password); err != nil {
		undo(k.ID)
		writeErr(w, 400, err.Error())
		return
	}
	// an account nobody can find in the audit log is not made
	if !s.signinAudit(r, email, "allow", "account created with an invitation from "+orUnknown(in.CreatedBy), store.PasswordOwner) {
		undo(k.ID)
		writeErr(w, 500, "the account could not be recorded")
		return
	}
	tok, err := s.startSignin(r, k.ID)
	if err != nil {
		writeErr(w, 500, "the account is made, but the sign-in could not be saved; sign in with your new password")
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok, "email": email, "role": k.Role, "hours": passwordHours})
}

// signinRole is the role of the account a new sign-in token is for, as
// every sign-in answers it, so a client knows what to show without asking.
func (s *Server) signinRole(r *http.Request, tok string) string {
	k := s.signedIn(r.Context(), tok)
	if k == nil || k.Role == "" {
		return store.RoleAdmin
	}
	return k.Role
}

func orUnknown(s string) string {
	if s == "" {
		return "the server"
	}
	return s
}

// resetPassword gives the account of a reset link a new password, ends its
// sign-ins and signs it in.
func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) {
	good, ok := s.linkCaller(w, r)
	if !ok {
		return
	}
	var req struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"token\": ..., \"password\": ...}")
		return
	}
	ctx := r.Context()
	const gone = "this reset link is not valid any more; ask for a new one"
	in, err := s.deps.Store.InviteByToken(ctx, req.Token)
	if err != nil || in.Kind != store.InviteReset || !s.deps.Store.APIKeyActive(ctx, in.KeyID) {
		writeErr(w, 404, gone)
		return
	}
	good()
	if len(req.Password) < store.MinPasswordLen {
		writeErr(w, 400, "the password needs at least 10 characters")
		return
	}
	if won, err := s.deps.Store.ClaimInvite(ctx, req.Token); err != nil || !won {
		writeErr(w, 404, gone)
		return
	}
	// recorded first, like signup: the old password cannot be put back
	if !s.signinAudit(r, in.Email, "allow", "password set with a reset link from "+orUnknown(in.CreatedBy), store.PasswordOwner) {
		_ = s.deps.Store.ReleaseInvite(ctx, req.Token)
		log.Printf("audit: the password reset of %s was not recorded, so it is refused", in.Email)
		writeErr(w, 500, notRecorded)
		return
	}
	if err := s.deps.Store.SetPassword(ctx, in.KeyID, in.Email, req.Password); err != nil {
		_ = s.deps.Store.ReleaseInvite(ctx, req.Token)
		writeErr(w, 400, err.Error())
		return
	}
	_ = s.deps.Store.DeleteSignins(ctx, in.KeyID, "")
	tok, err := s.startSignin(r, in.KeyID)
	if err != nil {
		writeErr(w, 500, "the password is changed, but the sign-in could not be saved; sign in with your new password")
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok, "email": in.Email, "role": s.signinRole(r, tok), "hours": passwordHours})
}

// ownAccount is passwordAccount for the routes an account uses on itself,
// which are counted like wrong passwords when they come without a sign-in.
func (s *Server) ownAccount(w http.ResponseWriter, r *http.Request) *store.APIKey {
	ip := "ip:" + s.clientIP(r)
	if !s.failed.has(ip) {
		w.Header().Set("Retry-After", "30")
		writeErr(w, 429, "too many failed attempts; wait and try again")
		return nil
	}
	k := s.passwordAccount(r)
	if k == nil {
		s.failed.allow(ip)
		writeErr(w, 401, "sign in with your email and password first")
	}
	return k
}

// listSignins shows an account where it is signed in.
func (s *Server) listSignins(w http.ResponseWriter, r *http.Request) {
	k := s.ownAccount(w, r)
	if k == nil {
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	list, err := s.deps.Store.ListSignins(r.Context(), k.ID, tok)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if list == nil {
		list = []store.SigninInfo{}
	}
	writeJSON(w, 200, map[string]any{"signins": list})
}

// endSignin signs one of the account's devices out.
func (s *Server) endSignin(w http.ResponseWriter, r *http.Request) {
	k := s.ownAccount(w, r)
	if k == nil {
		return
	}
	found, err := s.deps.Store.DeleteSigninByID(r.Context(), k.ID, r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !found {
		writeErr(w, 404, "no such sign-in")
		return
	}
	s.signinAudit(r, strings.TrimPrefix(k.Name, "user:"), "allow", "signed a device out", store.PasswordOwner)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// accountAdmin is the caller when it may manage accounts: an admin of the
// installation itself (not of a tenant) that is a person's account or a key
// made on the server. A key that another key made over the API may not: it
// could not make keys either.
func (s *Server) accountAdmin(w http.ResponseWriter, r *http.Request) *store.APIKey {
	k := apiKey(r)
	person := k != nil && (k.CreatedBy == store.PasswordOwner || k.CreatedBy == oidcOwner)
	if k == nil || k.Tenant != "" || (k.Role != "" && k.Role != store.RoleAdmin) || (k.Limited && !person) {
		writeErr(w, 403, "managing accounts needs an admin")
		return nil
	}
	return k
}

func callerName(k *store.APIKey) string {
	if n, ok := strings.CutPrefix(k.Name, "user:"); ok {
		return n
	}
	return "key " + k.Name
}

type userView struct {
	ID      string    `json:"id"`
	Email   string    `json:"email"`
	Role    string    `json:"role"`
	Tenant  string    `json:"tenant,omitempty"`
	Created time.Time `json:"created_at"`
	// LastUsed is the later of the last request and the last sign-in.
	LastUsed *time.Time `json:"last_used,omitempty"`
	Signins  int        `json:"signins"`
	You      bool       `json:"you"`
}

// passwordAccounts are the accounts that sign in with a password.
func (s *Server) passwordAccounts(r *http.Request) ([]store.APIKey, error) {
	keys, err := s.deps.Store.ListAPIKeys(r.Context())
	if err != nil {
		return nil, err
	}
	var out []store.APIKey
	for _, k := range keys {
		if k.CreatedBy == store.PasswordOwner && !k.Revoked && strings.HasPrefix(k.Name, "user:") {
			out = append(out, k)
		}
	}
	return out, nil
}

// listUsers shows the accounts and the links that are still open.
func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	me := s.accountAdmin(w, r)
	if me == nil {
		return
	}
	accts, err := s.passwordAccounts(r)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	open, newest, _ := s.deps.Store.CountSignins(r.Context())
	users := []userView{}
	for _, k := range accts {
		role := k.Role
		if role == "" {
			role = store.RoleAdmin
		}
		u := userView{ID: k.ID, Email: strings.TrimPrefix(k.Name, "user:"), Role: role, Tenant: k.Tenant, Created: k.CreatedAt, Signins: open[k.ID], You: k.ID == me.ID}
		// a sign-in is use too: an account that only ever signed in has no
		// last use of its own
		if t := newest[k.ID]; t.After(k.LastUsed) {
			u.LastUsed = &t
		} else if !k.LastUsed.IsZero() {
			t := k.LastUsed
			u.LastUsed = &t
		}
		users = append(users, u)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].Email < users[j].Email })
	invites, err := s.deps.Store.ListInvites(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if invites == nil {
		invites = []store.Invite{}
	}
	tenants := []string{}
	for name := range s.deps.Config.Tenants {
		tenants = append(tenants, name)
	}
	sort.Strings(tenants)
	writeJSON(w, 200, map[string]any{"users": users, "invites": invites, "tenants": tenants})
}

// linkAnswer is what making a link returns: the token once, and the part of
// the address that opens it in the dashboard.
func linkAnswer(in *store.Invite, token string) map[string]any {
	return map[string]any{"id": in.ID, "kind": in.Kind, "email": in.Email, "role": in.Role, "token": token,
		"path": "/#" + in.Kind + "=" + token, "expires_at": in.Expires}
}

// inviteUser makes an invitation.
func (s *Server) inviteUser(w http.ResponseWriter, r *http.Request) {
	me := s.accountAdmin(w, r)
	if me == nil {
		return
	}
	var req struct {
		Email  string `json:"email"`
		Role   string `json:"role"`
		Tenant string `json:"tenant"`
		Hours  int    `json:"hours"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"role\": ..., \"email\": ...}")
		return
	}
	email := store.NormalEmail(req.Email)
	if email != "" && !validEmail(email) {
		writeErr(w, 400, "that does not look like an email address")
		return
	}
	if req.Role == "" {
		req.Role = store.RoleOperator
	}
	if !store.ValidRole(req.Role) {
		writeErr(w, 400, "the role is admin, operator or viewer")
		return
	}
	if _, known := s.deps.Config.Tenants[req.Tenant]; req.Tenant != "" && !known {
		writeErr(w, 400, "no such tenant in config.yaml")
		return
	}
	if req.Hours <= 0 {
		req.Hours = inviteHours
	}
	if req.Hours > inviteMaxHours {
		writeErr(w, 400, "an invitation lasts at most 30 days")
		return
	}
	if email != "" {
		if id, _ := s.deps.Store.PasswordKey(r.Context(), email); id != "" && s.deps.Store.APIKeyActive(r.Context(), id) {
			writeErr(w, 409, email+" already has an account")
			return
		}
	}
	in, token, err := s.deps.Store.CreateInvite(r.Context(), store.Invite{Kind: store.InviteAccount, Email: email, Role: req.Role, Tenant: req.Tenant,
		CreatedBy: callerName(me), Expires: time.Now().Add(time.Duration(req.Hours) * time.Hour)})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	who := email
	if who == "" {
		who = "anyone with the link"
	}
	if !s.accountAudit(r, me, "invited "+who+" as "+req.Role) {
		_, _ = s.deps.Store.DeleteInvite(r.Context(), in.ID)
		writeErr(w, 500, notRecorded)
		return
	}
	writeJSON(w, 200, linkAnswer(in, token))
}

// accountAudit records a change to the accounts. It reports whether that
// worked: like signup, a change nobody could find in the audit log is not
// made, so the caller undoes it or never does it, and answers 500.
func (s *Server) accountAudit(r *http.Request, by *store.APIKey, what string) bool {
	_, err := s.deps.Store.Audit(r.Context(), store.AuditRecord{Tool: "accounts", Kind: "account", Summary: what, Decision: "allow",
		Reason: "by " + callerName(by) + " from " + s.clientIP(r), DecidedBy: "api"})
	if err != nil {
		log.Printf("audit: %q by %s was not recorded, so it is refused: %v", what, callerName(by), err)
	}
	return err == nil
}

const notRecorded = "the change could not be recorded in the audit log, so it was not made"

// account finds the password account with this ID.
func (s *Server) account(w http.ResponseWriter, r *http.Request) *store.APIKey {
	accts, err := s.passwordAccounts(r)
	if err != nil {
		writeErr(w, 500, err.Error())
		return nil
	}
	for i := range accts {
		if accts[i].ID == r.PathValue("id") {
			return &accts[i]
		}
	}
	writeErr(w, 404, "no such account")
	return nil
}

// resetUser makes a reset link for an account.
func (s *Server) resetUser(w http.ResponseWriter, r *http.Request) {
	me := s.accountAdmin(w, r)
	if me == nil {
		return
	}
	k := s.account(w, r)
	if k == nil {
		return
	}
	email := strings.TrimPrefix(k.Name, "user:")
	in, token, err := s.deps.Store.CreateInvite(r.Context(), store.Invite{Kind: store.InviteReset, Email: email, KeyID: k.ID,
		CreatedBy: callerName(me), Expires: time.Now().Add(resetHours * time.Hour)})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !s.accountAudit(r, me, "made a password reset link for "+email) {
		_, _ = s.deps.Store.DeleteInvite(r.Context(), in.ID)
		writeErr(w, 500, notRecorded)
		return
	}
	writeJSON(w, 200, linkAnswer(in, token))
}

// errLastAdmin keeps an installation from losing the last account that can
// manage it from the dashboard.
var errLastAdmin = errors.New("this is the only admin account; make another admin first")

func (s *Server) lastAdmin(r *http.Request, k *store.APIKey) bool {
	if k.Role != "" && k.Role != store.RoleAdmin {
		return false
	}
	accts, _ := s.passwordAccounts(r)
	for _, a := range accts {
		if a.ID != k.ID && a.Tenant == "" && (a.Role == "" || a.Role == store.RoleAdmin) {
			return false
		}
	}
	return true
}

// setUserRole changes what an account may do.
func (s *Server) setUserRole(w http.ResponseWriter, r *http.Request) {
	me := s.accountAdmin(w, r)
	if me == nil {
		return
	}
	k := s.account(w, r)
	if k == nil {
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || req.Role == "" || !store.ValidRole(req.Role) {
		writeErr(w, 400, "the role is admin, operator or viewer")
		return
	}
	if req.Role != store.RoleAdmin && s.lastAdmin(r, k) {
		writeErr(w, 409, errLastAdmin.Error())
		return
	}
	if _, err := s.deps.Store.SetAPIKeyRole(r.Context(), k.ID, req.Role); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !s.accountAudit(r, me, "made "+strings.TrimPrefix(k.Name, "user:")+" "+req.Role) {
		_, _ = s.deps.Store.SetAPIKeyRole(r.Context(), k.ID, k.Role)
		writeErr(w, 500, notRecorded)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// removeUser takes an account away: it can no longer sign in, and where it
// is signed in ends.
func (s *Server) removeUser(w http.ResponseWriter, r *http.Request) {
	me := s.accountAdmin(w, r)
	if me == nil {
		return
	}
	k := s.account(w, r)
	if k == nil {
		return
	}
	if k.ID == me.ID {
		writeErr(w, 409, "you cannot remove the account you are signed in with")
		return
	}
	if s.lastAdmin(r, k) {
		writeErr(w, 409, errLastAdmin.Error())
		return
	}
	ctx := r.Context()
	// recorded first: a removed account cannot be put back as it was
	if !s.accountAudit(r, me, "removed the account "+strings.TrimPrefix(k.Name, "user:")) {
		writeErr(w, 500, notRecorded)
		return
	}
	if _, err := s.deps.Store.RevokeAPIKey(ctx, k.ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	_ = s.deps.Store.DeletePassword(ctx, k.ID)
	_ = s.deps.Store.DeleteSignins(ctx, k.ID, "")
	_ = s.deps.Store.DeleteInvitesOf(ctx, k.ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// withdrawInvite takes back a link that was not used yet.
func (s *Server) withdrawInvite(w http.ResponseWriter, r *http.Request) {
	me := s.accountAdmin(w, r)
	if me == nil {
		return
	}
	id := r.PathValue("id")
	list, err := s.deps.Store.ListInvites(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	var in *store.Invite
	for i := range list {
		if list[i].ID == id {
			in = &list[i]
		}
	}
	if in == nil {
		writeErr(w, 404, "no such link")
		return
	}
	who := in.Email
	if who == "" {
		who = "anyone with the link"
	}
	// recorded first, with what the link was: a withdrawn token is gone for good
	if !s.accountAudit(r, me, fmt.Sprintf("withdrew the %s link %s for %s", in.Kind, in.ID, who)) {
		writeErr(w, 500, notRecorded)
		return
	}
	found, err := s.deps.Store.DeleteInvite(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !found {
		writeErr(w, 404, "no such link")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
