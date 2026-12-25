package server

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/midagedev/gadak/internal/jql"
	"github.com/midagedev/gadak/internal/sync"
)

// POST/GET /api/v1/issues/jql/ — parse a JQL string or Jira URL into the
// ViewFilters shape the client already applies. GET takes ?q= and optional
// ?email=. Never 4xx for "cannot express this clause": those land in
// unsupported. 400 only for an empty body.
func (s *server) handleJql(w http.ResponseWriter, r *http.Request) {
	var input, email string
	switch r.Method {
	case http.MethodGet:
		input = r.URL.Query().Get("q")
		email = r.URL.Query().Get("email")
	default:
		var req struct {
			Input string `json:"input"`
			Email string `json:"email"`
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			fail(w, http.StatusBadRequest, "invalid_json")
			return
		}
		if len(body) > 0 {
			if err := json.Unmarshal(body, &req); err != nil {
				fail(w, http.StatusBadRequest, "invalid_json")
				return
			}
		}
		input, email = req.Input, req.Email
	}
	me := configuredIdentity(s, email)
	if input == "" {
		fail(w, http.StatusBadRequest, "jql_required")
		return
	}

	res := jql.Parse(input, jql.Opts{Now: s.now(), Email: me.Email, AccountID: me.AccountID})
	if res.Error == "" {
		if err := s.db.ResolveJQL(r.Context(), &res, me); err == nil {
			res.JQL, res.Omitted = jql.Emit(res.Filters, res.Display, jql.EmitOpts(me))
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) handleJqlEmit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filters jql.Filter  `json:"filters"`
		Display jql.Display `json:"display"`
		Email   string      `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "invalid_json")
		return
	}
	me := configuredIdentity(s, req.Email)
	canonical, omitted := jql.Emit(req.Filters, req.Display, jql.EmitOpts(me))
	writeJSON(w, http.StatusOK, map[string]any{
		"jql":     canonical,
		"omitted": omitted,
	})
}

func configuredIdentity(s *server, email string) jql.Identity {
	me := sync.IdentityFromConfig(s.config())
	if email != "" {
		me.Email = email
	}
	return me
}
