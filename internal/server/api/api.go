// Package api wires the HTTP routes (chi) and the SSE writer for streamed
// agent responses.
package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	harlequin "github.com/ivoras/harlequin"
	"github.com/ivoras/harlequin/internal/server/agent"
	"github.com/ivoras/harlequin/internal/server/audit"
	"github.com/ivoras/harlequin/internal/server/auth"
	"github.com/ivoras/harlequin/internal/server/config"
	"github.com/ivoras/harlequin/internal/server/cron"
	"github.com/ivoras/harlequin/internal/server/docevents"
	"github.com/ivoras/harlequin/internal/server/documents"
	"github.com/ivoras/harlequin/internal/server/email"
	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/server/mcp"
	"github.com/ivoras/harlequin/internal/server/memory"
	"github.com/ivoras/harlequin/internal/server/notify"
	"github.com/ivoras/harlequin/internal/server/pdfextract"
	"github.com/ivoras/harlequin/internal/server/presence"
	"github.com/ivoras/harlequin/internal/server/project"
	"github.com/ivoras/harlequin/internal/server/projectchat"
	"github.com/ivoras/harlequin/internal/server/session"
	"github.com/ivoras/harlequin/internal/server/sessionhub"
	"github.com/ivoras/harlequin/internal/server/sessionlog"
	"github.com/ivoras/harlequin/internal/server/skills"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/server/telegrambot"
	"github.com/ivoras/harlequin/internal/server/usage"
	"github.com/ivoras/harlequin/internal/server/userconfig"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// DocConverter converts an uploaded document to Markdown, richer than the
// built-in pure-Go extractors (layout analysis, table structure, OCR). Both
// docling.Client and xberg.Client implement it; which one a server uses is a
// config choice, and neither is required.
//
// ConvertPaged additionally returns the rune offset at which each page of the
// returned text begins, so document chunks keep their page citations. A nil
// mapping means the source was not page-addressable.
type DocConverter interface {
	// Name identifies the backend in logs.
	Name() string
	// Healthy reports whether the backend is reachable. Advisory only: an
	// unhealthy converter stays registered, since each upload retries it.
	Healthy(ctx context.Context) bool
	Convert(ctx context.Context, filename string, data []byte) (string, error)
	ConvertPaged(ctx context.Context, filename string, data []byte) (string, []int, error)
}

// Server holds the dependencies for the HTTP handlers.
type Server struct {
	limiter    rateLimiter // auth-route attempt limits (zero value ready)
	Cfg        *config.Config
	Storage    *storage.Manager
	Auth       *auth.Store
	Sessions   *session.Store
	Memory     *memory.Store
	Docs       *documents.Store
	Skills     *skills.Manager
	Usage      *usage.Store
	Audit      *audit.Store
	Session    *sessionlog.Logger
	Agent      *agent.Agent
	MCP        *mcp.Manager
	Notify     *notify.Store
	Cron       *cron.Store
	CronSched  *cron.Scheduler
	UserConfig *userconfig.Store
	Presence   *presence.Tracker
	Email      *email.Sender
	PDFExtract *pdfextract.Extractor
	// Converter, if set, converts PDF/DOCX uploads to structured Markdown; on
	// failure the built-in extractors (PDFExtract, docxextract) take over.
	Converter DocConverter
	Hub       *sessionhub.Hub
	DocEvents *docevents.Bus // document change notifications pushed to connected clients
	Projects  *project.Store
	ChatHub   *projectchat.Hub
	Telegram  *telegrambot.Bot // nil when no bot token is configured

	// ingest tracks asynchronous document ingestions (POST /documents/async).
	ingest ingestJobs
}

// Router builds the chi router.
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/login", s.handleLogin)
		// Public self-registration (gated by config; the handlers themselves
		// enforce auth.allow_registration).
		r.Get("/auth/registration", s.handleRegistrationStatus)
		// Public so the login screen can show the organisation name.
		r.Get("/org", s.handleOrg)
		r.Post("/auth/register", s.handleRegister)
		r.Post("/auth/verify", s.handleVerify)
		// OAuth redirect target for MCP authorization (browser-facing; the state
		// parameter authenticates the request, so it is outside the bearer group).
		if s.MCP != nil {
			r.Get("/mcp/oauth/callback", s.handleMCPOAuthCallback)
		}

		// Live session WebSocket: streaming + prompt submission. Outside the bearer
		// middleware group because browsers cannot set the Authorization header on a
		// WebSocket; handleSessionWS authenticates from the header or the
		// `bearer.<token>` subprotocol itself.
		if s.Hub != nil {
			r.Get("/sessions/{id}/ws", s.handleSessionWS)
			if s.Projects != nil {
				r.Get("/projects/{id}/sessions/{sid}/ws", s.handleProjectSessionWS)
				if s.ChatHub != nil {
					r.Get("/projects/{id}/ws", s.handleProjectChatWS)
				}
			}
		}

		// Authenticated routes.
		r.Group(func(r chi.Router) {
			r.Use(s.Auth.Middleware)
			r.Use(s.touchPresence)
			r.Use(attributeRequest)

			r.Post("/auth/logout", s.handleLogout)
			r.Get("/me", s.handleMe)
			r.Post("/me/password", s.handleChangeOwnPassword)
			r.Get("/users", s.handleListUsers)
			r.Post("/users", s.handleCreateUser)
			r.Patch("/users/{id}", s.handleUpdateUser)
			r.Delete("/users/{id}", s.handleDeleteUser)
			r.Get("/developer/requests", s.handleListDeveloperRequests)
			r.Put("/developer/requests/{id}", s.handleUpdateDeveloperRequest)
			r.Delete("/developer/requests/{id}", s.handleDeleteDeveloperRequest)
			r.Get("/users/directory", s.handleUserDirectory)

			r.Get("/sessions", s.handleListSessions)
			r.Post("/sessions", s.handleCreateSession)
			r.Get("/sessions/{id}/messages", s.handleListMessages)
			r.Delete("/sessions/{id}", s.handleDeleteSession)
			r.Patch("/sessions/{id}", s.handleRenameSession)
			r.Get("/sessions/{id}/context", s.handleSessionContext)
			r.Post("/sessions/{id}/hat", s.handleSetSessionHat)
			r.Post("/sessions/{id}/clear", s.handleClearSession)
			r.Post("/sessions/{id}/rewind", s.handleRewindSession)

			r.Get("/hats", s.handleListHats)
			r.Post("/hats", s.handleCreateHat)
			r.Get("/hats/{name}", s.handleGetHat)
			r.Put("/hats/{name}", s.handlePutHat)
			r.Delete("/hats/{name}", s.handleDeleteHat)
			r.Get("/hats/{name}/files", s.handleGetHatFiles)
			r.Get("/hats/{name}/files/*", s.handleGetHatFile)
			r.Put("/hats/{name}/files/*", s.handlePutHatFile)
			r.Post("/hats/{name}/skills", s.handleAddHatSkill)
			r.Delete("/hats/{name}/skills/{skill}", s.handleRemoveHatSkill)
			r.Post("/hats/{name}/prompt", s.handleSetHatPrompt)
			r.Get("/system-prompt", s.handleGetSystemPromptTemplate)

			r.Get("/skills", s.handleListSkills)
			r.Post("/skills", s.handleCreateSkill)
			r.Get("/skills/{name}", s.handleGetSkill)
			r.Put("/skills/{name}", s.handlePutSkill)
			r.Delete("/skills/{name}", s.handleDeleteSkill)
			r.Post("/skills/{name}/publish", s.handlePublishSkill)
			r.Get("/skills/{name}/files/*", s.handleGetSkillFile)
			r.Put("/skills/{name}/files/*", s.handlePutSkillFile)

			r.Get("/memory", s.handleListMemory)
			r.Get("/memory/conflicts", s.handleListMemoryConflicts)
			r.Get("/memory/search", s.handleSearchMemory)
			r.Get("/memory/find", s.handleFindMemory)
			r.Get("/memory/{id}", s.handleGetMemory)
			r.Post("/memory", s.handleCreateMemory)
			r.Patch("/memory/{id}", s.handlePatchMemory)
			r.Delete("/memory/{id}", s.handleDeleteMemory)
			r.Post("/memory/conflicts/{id}/resolve", s.handleResolveMemoryConflict)

			r.Get("/documents", s.handleListDocuments)
			r.Post("/documents", s.handleCreateDocument)
			r.Post("/documents/async", s.handleCreateDocumentAsync)
			r.Get("/documents/jobs/{id}", s.handleGetIngestJob)
			r.Delete("/documents/{id}", s.handleDeleteDocument)
			r.Get("/documents/search", s.handleSearchDocuments)
			r.Get("/documents/align", s.handleAlignDocuments)
			r.Get("/documents/chunk/{cid}", s.handleGetDocChunk)
			r.Get("/documents/{id}/file", s.handleGetDocumentFile)
			r.Get("/files/tmp/*", s.handleGetTmpFile)
			r.Get("/documents/{id}/content", s.handleGetDocumentContent)

			if s.MCP != nil {
				// A server is addressed by ?scope=&name= (not a path segment) so
				// arbitrary names encode safely.
				r.Get("/mcp", s.handleListMCP)
				r.Post("/mcp", s.handleRegisterMCP)
				r.Get("/mcp/server", s.handleGetMCP)
				r.Patch("/mcp/server", s.handleUpdateMCP)
				r.Delete("/mcp/server", s.handleDeleteMCP)
				r.Post("/mcp/server/test", s.handleTestMCP)
				r.Post("/mcp/server/oauth/start", s.handleMCPOAuthStart)
			}

			r.Get("/notifications", s.handleListNotifications)
			r.Post("/notifications/{id}/ack", s.handleAckNotification)
			r.Post("/notifications/{id}/dismiss", s.handleDismissNotification)
			// Owner/admin broadcast alert to all users (handler enforces the role).
			r.Post("/alerts", s.handleBroadcastAlert)

			if s.Projects != nil {
				// Static "/projects/invites" is registered before "/projects/{id}"
				// so it isn't captured by the id param.
				r.Get("/projects", s.handleListProjects)
				r.Post("/projects", s.handleCreateProject)
				r.Get("/projects/invites", s.handleListProjectInvites)
				r.Post("/projects/invites/{inviteID}/accept", s.handleAcceptInvite)
				r.Post("/projects/invites/{inviteID}/decline", s.handleDeclineInvite)
				r.Get("/projects/chat/unread", s.handleChatUnread)
				r.Put("/projects/{id}/chat/read", s.handleChatRead)
				r.Get("/projects/{id}", s.handleGetProject)
				r.Delete("/projects/{id}", s.handleDeleteProject)
				r.Post("/projects/{id}/invite", s.handleInviteProject)
				r.Post("/projects/{id}/depart", s.handleDepartProject)
				r.Delete("/projects/{id}/members/{uid}", s.handleRemoveMember)
				r.Post("/projects/{id}/documents/{docID}/transfer", s.handleTransferProjectDocument)
				r.Get("/projects/{id}/sessions", s.handleListProjectSessions)
				r.Post("/projects/{id}/sessions/{sid}", s.handleAssignSession)
				r.Post("/projects/{id}/sessions/{sid}/hat", s.handleSetProjectSessionHat)
				r.Get("/projects/{id}/messages", s.handleProjectMessages)
			}

			if s.UserConfig != nil {
				r.Get("/config", s.handleGetConfig)
				r.Put("/config/{key}", s.handleSetConfig)
				r.Delete("/config/{key}", s.handleDeleteConfig)
			}

			r.Get("/telegram/link", s.handleTelegramStatus)
			r.Post("/telegram/link", s.handleTelegramLink)
			r.Delete("/telegram/link", s.handleTelegramUnlink)

			if s.Cron != nil {
				r.Get("/cron", s.handleListCron)
				r.Post("/cron", s.handleCreateCron)
				r.Get("/cron/{id}", s.handleGetCron)
				r.Patch("/cron/{id}", s.handleUpdateCron)
				r.Delete("/cron/{id}", s.handleDeleteCron)
				r.Post("/cron/{id}/run", s.handleRunCron)
			}

			r.Get("/usage", s.handleUsage)
			r.Get("/usage/daily", s.handleUsageDaily)
			r.Get("/usage/users", s.handleUsageUsers)
			r.Get("/usage/live", s.handleUsageLive)
			r.Get("/audit", s.handleAudit)
			r.Get("/audit/stats", s.handleAuditStats)
			r.Get("/admin/projects", s.handleAdminProjects)
			r.Get("/admin/projects/{id}/documents", s.handleAdminProjectDocs)
			r.Post("/admin/projects/{id}/join", s.handleAdminJoinProject)
			r.Post("/admin/projects/{id}/members", s.handleAdminAddMember)
		})
	})

	// Serve the web UI at / (same origin as the API). The /api/v1 routes above
	// are matched first; everything else falls through to the SPA handler. A
	// configured web.dir serves from disk (dev: pick up rebuilds without
	// recompiling); otherwise the UI embedded in the binary is used, if the
	// binary was built with one.
	if s.Cfg != nil && s.Cfg.Server.Web.Dir != "" {
		r.Handle("/*", spaHandler(os.DirFS(s.Cfg.Server.Web.Dir)))
	} else if ui, ok := harlequin.EmbeddedWebUI(); ok {
		r.Handle("/*", spaHandler(ui))
	}

	return r
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	// Server-side failures must be visible in the console, not only in the
	// response body (the chi request logger prints just the status line).
	if status >= 500 {
		log.Printf("api: HTTP %d: %s", status, msg)
	}
	writeJSON(w, status, types.ErrorResponse{Error: msg})
}

func decode(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

// reqInterface returns the interface a REST client announced via the
// X-Harlequin-Interface header, defaulting to the TUI (the built-in client).
func reqInterface(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get(types.HeaderInterface)); v != "" {
		return v
	}
	return types.InterfaceTUI
}

// touchPresence records each authenticated request as a heartbeat for the
// caller's (user, interface), so background tasks can tell which interfaces are
// live. Runs after the auth middleware (user is in context).
func (s *Server) touchPresence(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Presence != nil {
			if u, ok := auth.UserFromContext(r.Context()); ok {
				s.Presence.Touch(u.ID, reqInterface(r))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// requireElevated allows owners and admins (org-wide administrative actions).
func requireElevated(w http.ResponseWriter, r *http.Request) (*types.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	if !types.IsElevated(u.Role) {
		writeErr(w, http.StatusForbidden, "owner or admin required")
		return nil, false
	}
	return u, true
}

// requireOwner allows only the owner (user management).
func requireOwner(w http.ResponseWriter, r *http.Request) (*types.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	if !types.IsOwner(u.Role) {
		writeErr(w, http.StatusForbidden, "owner required")
		return nil, false
	}
	return u, true
}

// attributeRequest charges LLM and embedding calls made while serving an
// authenticated request (document search, memory edits, …) to the caller, unless
// a handler already set a more specific attribution.
func attributeRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := auth.UserFromContext(r.Context()); ok {
			if _, has := llm.AttributionFrom(r.Context()); !has {
				r = r.WithContext(llm.WithAttribution(r.Context(), llm.Attribution{UserID: u.ID}))
			}
		}
		next.ServeHTTP(w, r)
	})
}
