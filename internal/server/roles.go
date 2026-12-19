package server

import (
	"net/http"
	"strings"

	"github.com/devmoos/kite/internal/store"
)

// refusesForeign answers 403 when an operator key would end what another
// key is doing: put its session's machine to sleep, reset it, or delete the
// session. An operator may see sessions of others; only an admin may stop
// them this way.
func (s *Server) refusesForeign(w http.ResponseWriter, r *http.Request, id, what string) bool {
	k := apiKey(r)
	if k == nil || k.Role != store.RoleOperator {
		return false
	}
	sess, err := s.deps.Store.GetSession(r.Context(), id)
	if err != nil || sess.APIKeyID == k.ID {
		return false // the handler answers for a session that is not there
	}
	writeErr(w, 403, "this key is an operator: it can "+what+" only its own sessions; another key's needs an admin key")
	return true
}

// roleRefuses is why a key of this role may not make the request, or "".
//
// A viewer reads. An operator also works with sessions: starts them, sends
// messages, answers approvals, cancels. Everything that changes how the
// installation behaves (keys, secrets, hooks, schedules, apps, connections,
// guards, skills) needs an admin key. A key without a role is an admin key,
// as every key was before roles existed.
//
// The rule is on the method and the path, in one place, so that a new route
// is closed to viewers and operators unless it is opened here.
func roleRefuses(role, method, path string) string {
	if role == "" || role == store.RoleAdmin {
		return ""
	}
	if method == http.MethodGet || method == http.MethodHead {
		return ""
	}
	// a stream token only lets its holder read events, which a viewer may
	if path == "/auth/stream-token" {
		return ""
	}
	if role == store.RoleOperator && (path == "/sessions" || strings.HasPrefix(path, "/sessions/") || path == "/notifications/read") {
		return ""
	}
	if role == store.RoleViewer {
		return "this key is a viewer: it can read, and nothing else"
	}
	return "this key is an operator: it can work with sessions, and changing the installation needs an admin key"
}
