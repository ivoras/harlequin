package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/ivoras/harlequin/internal/server/auth"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// Developer requests are listed (with the filer's email), changed and deleted
// only by accounts with the developer flag; the flag is read from users.flags.
func TestDeveloperRequestsAPI(t *testing.T) {
	dir := t.TempDir()
	mgr, err := storage.New(dir, filepath.Join(dir, "harlequin.db"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	st := auth.NewStore(mgr.System)
	owner, _ := st.CreateUser(t.Context(), "o@x.io", "password1", "owner")
	dev, _ := st.CreateUser(t.Context(), "d@x.io", "password1", "user")
	if _, err := mgr.System.Exec(`UPDATE users SET flags = ? WHERE id = ?`, types.UserDeveloperFlag, dev.ID); err != nil {
		t.Fatal(err)
	}
	if dev, err = st.UserByID(t.Context(), dev.ID); err != nil || !dev.IsDeveloper() {
		t.Fatalf("developer flag not loaded: %+v %v", dev, err)
	}
	if _, err := mgr.System.Exec(`INSERT INTO developer_requests (user_id, request) VALUES (?, 'a pptx reader')`, owner.ID); err != nil {
		t.Fatal(err)
	}
	s := &Server{Auth: st, Storage: mgr}

	call := func(u *types.User, h http.HandlerFunc, body, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/", strings.NewReader(body))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", id)
		req = req.WithContext(auth.ContextWithUser(req.Context(), u))
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}
	list := func() []types.DeveloperRequest {
		w := call(dev, s.handleListDeveloperRequests, "", "")
		var out []types.DeveloperRequest
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		return out
	}

	for _, h := range []http.HandlerFunc{s.handleListDeveloperRequests, s.handleUpdateDeveloperRequest, s.handleDeleteDeveloperRequest} {
		if w := call(owner, h, `{"request":"x"}`, "1"); w.Code != http.StatusForbidden {
			t.Fatalf("non-developer owner got %d", w.Code)
		}
	}
	if got := list(); len(got) != 1 || got[0].Email != "o@x.io" || got[0].Request != "a pptx reader" {
		t.Fatalf("list = %+v", got)
	}
	if w := call(dev, s.handleUpdateDeveloperRequest, `{"request":"  "}`, "1"); w.Code != http.StatusBadRequest {
		t.Fatalf("empty update: %d", w.Code)
	}
	if w := call(dev, s.handleUpdateDeveloperRequest, `{"request":"a .pptx reader tool"}`, "1"); w.Code != http.StatusNoContent {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if got := list(); got[0].Request != "a .pptx reader tool" {
		t.Fatalf("after update = %+v", got)
	}
	if w := call(dev, s.handleDeleteDeveloperRequest, "", "1"); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := call(dev, s.handleDeleteDeveloperRequest, "", "1"); w.Code != http.StatusNotFound {
		t.Fatalf("second delete: %d", w.Code)
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("after delete = %+v", got)
	}
}
