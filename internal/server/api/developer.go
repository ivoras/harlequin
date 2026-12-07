package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ivoras/harlequin/internal/server/auth"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// requireDeveloper allows accounts with types.UserDeveloperFlag.
func requireDeveloper(w http.ResponseWriter, r *http.Request) bool {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if !u.IsDeveloper() {
		writeErr(w, http.StatusForbidden, "developer required")
		return false
	}
	return true
}

// handleListDeveloperRequests lists what the agent filed with developer_request, newest first.
func (s *Server) handleListDeveloperRequests(w http.ResponseWriter, r *http.Request) {
	if !requireDeveloper(w, r) {
		return
	}
	rows, err := s.Storage.System.QueryContext(r.Context(),
		`SELECT d.id, d.user_id, COALESCE(u.email, ''), d.request, d.created_at
		 FROM developer_requests d LEFT JOIN users u ON u.id = d.user_id ORDER BY d.id DESC`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []types.DeveloperRequest{}
	for rows.Next() {
		var d types.DeveloperRequest
		if err := rows.Scan(&d.ID, &d.UserID, &d.Email, &d.Request, &d.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleUpdateDeveloperRequest replaces a request's text.
func (s *Server) handleUpdateDeveloperRequest(w http.ResponseWriter, r *http.Request) {
	if !requireDeveloper(w, r) {
		return
	}
	var req struct {
		Request string `json:"request"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	text := strings.TrimSpace(req.Request)
	if text == "" {
		writeErr(w, http.StatusBadRequest, "request is empty")
		return
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	s.developerRequestDone(w, r, `UPDATE developer_requests SET request = ? WHERE id = ?`, text, id)
}

// handleDeleteDeveloperRequest removes a request.
func (s *Server) handleDeleteDeveloperRequest(w http.ResponseWriter, r *http.Request) {
	if !requireDeveloper(w, r) {
		return
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	s.developerRequestDone(w, r, `DELETE FROM developer_requests WHERE id = ?`, id)
}

// developerRequestDone runs a one-row statement: 204, or 404 when no row matched.
func (s *Server) developerRequestDone(w http.ResponseWriter, r *http.Request, query string, args ...any) {
	res, err := s.Storage.System.ExecContext(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "no such request")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
