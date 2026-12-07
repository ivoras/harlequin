// Typed REST client mirroring internal/client/apiclient. Same-origin by default
// (base ""), so the server (or nginx) serves both the SPA and /api/v1. A base URL
// can be overridden for a standalone/decoupled deployment.
import { INTERFACE, type AuditEntry, type AuditStats } from "./types";
import type {
  LoginResponse, User, Session, Message, Hat, SkillInfo, SkillFiles, SkillFile, DocChunkInfo,
  Memory, MemoryConflict, SearchResult, MCPServer, RegisterMCPRequest,
  MCPTestResult, MCPAuthStartResult, CronJob, CreateCronJobRequest,
  UpdateCronJobRequest, UsageRecord, UsageDay, UsageUser, Notification, Document, CreateDocumentRequest,
  CreateMemoryRequest, UpdateMemoryRequest, Project, ProjectInvite, ChatUnreadProject, AlignResult, ContextBreakdown,
  IngestJobStatus, DeveloperRequest,
} from "./types";

const TOKEN_KEY = "harlequin.token";
const BASE_KEY = "harlequin.apiBase";

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) || "";
}
export function setToken(t: string): void {
  if (t) localStorage.setItem(TOKEN_KEY, t);
  else localStorage.removeItem(TOKEN_KEY);
}
export function getBase(): string {
  return localStorage.getItem(BASE_KEY) || "";
}
export function setBase(b: string): void {
  const v = b.replace(/\/+$/, "");
  if (v) localStorage.setItem(BASE_KEY, v);
  else localStorage.removeItem(BASE_KEY);
}

export function apiUrl(path: string): string {
  return getBase() + "/api/v1" + path;
}
export function authHeaders(extra?: Record<string, string>): Record<string, string> {
  const h: Record<string, string> = { "X-Harlequin-Interface": INTERFACE, ...(extra || {}) };
  const tok = getToken();
  if (tok) h["Authorization"] = "Bearer " + tok;
  return h;
}

// ApiError keeps the HTTP status so callers can tell "gone" (404) from a
// transient failure.
export class ApiError extends Error {
  constructor(message: string, public status: number) {
    super(message);
  }
}

async function req<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers = authHeaders();
  let bodyStr: string | undefined;
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    bodyStr = JSON.stringify(body);
  }
  const res = await fetch(apiUrl(path), { method, headers, body: bodyStr });
  if (!res.ok) {
    let msg = res.status + " " + res.statusText;
    try {
      const e = await res.json();
      if (e && e.error) msg = e.error;
    } catch { /* keep status */ }
    if (res.status === 401) setToken("");
    throw new ApiError(msg, res.status);
  }
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

// Go serializes an empty slice as JSON `null`, so list endpoints can return null
// for an empty result. Coalesce to [] so callers can always iterate.
async function reqList<T>(method: string, path: string, body?: unknown): Promise<T[]> {
  return (await req<T[] | null>(method, path, body)) ?? [];
}

const q = (s: string) => encodeURIComponent(s);
// Escape each segment of a file relpath, keeping the slashes routable.
const qpath = (p: string) => p.split("/").map(q).join("/");
const mcpRef = (scope: string, name: string) => `?scope=${q(scope)}&name=${q(name)}`;

// The active project id (0 = none), appended as ?project= to project-scope-aware
// endpoints (skills) so the server resolves the project scope. Kept in sync with
// the activeProject store (see stores.ts).
let activeProjectId = 0;
export function setActiveProject(id: number): void {
  activeProjectId = id;
}
const withProject = (path: string) =>
  activeProjectId ? `${path}${path.includes("?") ? "&" : "?"}project=${activeProjectId}` : path;

// uploadDoc posts a file as multipart/form-data (the server extracts text — PDFs
// via PDFium — and ingests it). We must NOT set Content-Type: the browser adds
// the multipart boundary itself.
async function uploadForm(endpoint: string, file: File, title?: string, scope?: string, projectID?: number): Promise<Response> {
  const fd = new FormData();
  fd.append("file", file);
  if (title) fd.append("title", title);
  if (scope) fd.append("scope", scope);
  if (projectID) fd.append("project_id", String(projectID));
  const res = await fetch(apiUrl(endpoint), { method: "POST", headers: authHeaders(), body: fd });
  if (!res.ok) {
    let msg = res.status + " " + res.statusText;
    try { const e = await res.json(); if (e && e.error) msg = e.error; } catch { /* keep status */ }
    if (res.status === 413) {
      // Typically the reverse proxy (nginx client_max_body_size, default 1m),
      // not Harlequin itself (64 MiB cap) — say so instead of a bare "413".
      msg = "file too large: the server or its reverse proxy rejected the upload (nginx client_max_body_size?)";
    }
    if (res.status === 401) setToken("");
    throw new Error(msg);
  }
  return res;
}

async function uploadDoc(file: File, title?: string, scope?: string, projectID?: number): Promise<Document> {
  const res = await uploadForm("/documents", file, title, scope, projectID);
  return (await res.json()) as Document;
}

// uploadDocAsync starts a background ingestion and returns the job id to poll.
async function uploadDocAsync(file: File, title?: string, scope?: string, projectID?: number): Promise<string> {
  const res = await uploadForm("/documents/async", file, title, scope, projectID);
  return ((await res.json()) as { job_id: string }).job_id;
}

export const api = {
  // auth / user
  login: (email: string, password: string) =>
    req<LoginResponse>("POST", "/auth/login", { email, password }),
  registrationEnabled: () =>
    req<{ enabled: boolean }>("GET", "/auth/registration"),
  register: (email: string, password: string) =>
    req<{ status: string; email: string }>("POST", "/auth/register", { email, password }),
  verify: (email: string, code: string) =>
    req<LoginResponse>("POST", "/auth/verify", { email, code }),
  logout: () => req<void>("POST", "/auth/logout"),
  me: () => req<User>("GET", "/me"),
  changePassword: (current: string, next: string) =>
    req<void>("POST", "/me/password", { current, new: next }),
  org: () => req<{ name: string }>("GET", "/org"),
  // Directory of all accounts (id + email only), for invite autocomplete.
  userDirectory: () => reqList<{ id: number; email: string }>("GET", "/users/directory"),
  // user management (owner only)
  // can_email: the server can e-mail sign-in details (SMTP configured).
  listUsers: () => req<{ users: User[] | null; can_email: boolean }>("GET", "/users"),
  createUser: (r: { email: string; password: string; role: string; send_email?: boolean }) =>
    req<User & { email_sent: boolean; email_error?: string }>("POST", "/users", r),
  updateUser: (id: number, r: { role?: string; password?: string; send_email?: boolean }) =>
    req<{ email_sent: boolean; email_error?: string }>("PATCH", `/users/${id}`, r),
  deleteUser: (id: number) => req<void>("DELETE", `/users/${id}`),

  // developer requests filed by the agent (developer-flagged accounts only)
  developerRequests: () => reqList<DeveloperRequest>("GET", "/developer/requests"),
  updateDeveloperRequest: (id: number, request: string) => req<void>("PUT", `/developer/requests/${id}`, { request }),
  deleteDeveloperRequest: (id: number) => req<void>("DELETE", `/developer/requests/${id}`),

  // sessions
  listSessions: (query = "") =>
    reqList<Session>("GET", "/sessions" + (query ? `?q=${q(query)}` : "")),
  createSession: (title: string, hat = "") =>
    req<Session>("POST", "/sessions", { title, hat }),
  getMessages: (id: number) => reqList<Message>("GET", `/sessions/${id}/messages`),
  deleteSession: (id: number) => req<void>("DELETE", withProject(`/sessions/${id}`)),
  renameSession: (id: number, title: string) =>
    req<void>("PATCH", withProject(`/sessions/${id}`), { title }),
  // A project session lives in the project db, so it has its own route.
  setSessionHat: (id: number, hat: string) =>
    req<void>("POST", activeProjectId ? `/projects/${activeProjectId}/sessions/${id}/hat` : `/sessions/${id}/hat`, { hat }),
  // Truncate a session to before its n-th user message (1-based); expect is
  // that message's text as shown (a guard against a stale view).
  rewindSession: (id: number, projectID: number, beforeUser: number, expect: string) =>
    req<{ removed_prompt: string }>("POST", `/sessions/${id}/rewind` + (projectID ? `?project=${projectID}` : ""), { before_user: beforeUser, expect }),
  clearSession: (id: number, projectID = 0) =>
    req<void>("POST", `/sessions/${id}/clear${projectID ? `?project=${projectID}` : ""}`),
  getContextBreakdown: (id: number, projectID = 0, model = "") => {
    const params = new URLSearchParams();
    if (projectID) params.set("project", String(projectID));
    if (model) params.set("model", model);
    const qs = params.toString();
    return req<ContextBreakdown>("GET", `/sessions/${id}/context${qs ? `?${qs}` : ""}`);
  },

  // hats
  listHats: () => reqList<Hat>("GET", "/hats"),
  getHat: (name: string) => req<Hat>("GET", `/hats/${q(name)}`),
  createHat: (name: string, description: string, scope: "personal" | "shared" = "personal") =>
    req<void>("POST", "/hats", { name, description, scope }),
  deleteHat: (name: string) => req<void>("DELETE", `/hats/${q(name)}`),
  getHatFiles: (name: string) => req<{ name: string; files: Record<string, string> }>("GET", `/hats/${q(name)}/files`),
  getHatFile: (name: string, path: string) =>
    req<{ content: string }>("GET", `/hats/${q(name)}/files/${qpath(path)}`),
  putHatFile: (name: string, path: string, content: string) =>
    req<void>("PUT", `/hats/${q(name)}/files/${qpath(path)}`, { content }),
  addHatSkill: (hat: string, skill: string) => req<void>("POST", `/hats/${q(hat)}/skills`, { skill }),
  setHatPromptEnabled: (hat: string, enabled: boolean) =>
    req<void>("POST", `/hats/${q(hat)}/prompt`, { enabled }),
  getSystemPromptTemplate: () => req<{ content: string }>("GET", "/system-prompt"),
  removeHatSkill: (hat: string, skill: string) => req<void>("DELETE", `/hats/${q(hat)}/skills/${q(skill)}`),

  // skills
  listSkills: () => reqList<SkillInfo>("GET", withProject("/skills")),
  getSkill: (name: string) => req<SkillFiles>("GET", withProject(`/skills/${q(name)}`)),
  putSkill: (name: string, scope: string, files: Record<string, string>) =>
    req<void>("PUT", withProject(`/skills/${q(name)}`), { name, scope, files }),
  resetSkill: (name: string, scope = "") =>
    req<void>("DELETE", withProject(`/skills/${q(name)}${scope ? `?scope=${q(scope)}` : ""}`)),
  publishSkill: (name: string) => req<void>("POST", `/skills/${q(name)}/publish`),
  createSkill: (name: string, description: string, scope = "") =>
    req<void>("POST", withProject("/skills"), { name, description, scope }),
  getSkillFile: (name: string, path: string) =>
    req<SkillFile>("GET", withProject(`/skills/${q(name)}/files/${qpath(path)}`)),
  putSkillFile: (name: string, path: string, scope: string, content: string) =>
    req<void>("PUT", withProject(`/skills/${q(name)}/files/${qpath(path)}`), { scope, content }),

  // memory
  listMemory: (scope = "", projectID = 0) =>
    reqList<Memory>("GET", "/memory" + (scope ? `?scope=${q(scope)}${projectID ? `&project=${projectID}` : ""}` : "")),
  findMemory: (query: string) => reqList<Memory>("GET", `/memory/find?q=${q(query)}`),
  searchMemory: (query: string, scope = "") =>
    reqList<SearchResult>("GET", `/memory/search?q=${q(query)}${scope ? `&scope=${q(scope)}` : ""}`),
  getMemory: (id: string) => req<Memory>("GET", `/memory/${q(id)}`),
  createMemory: (r: CreateMemoryRequest) => req<Memory>("POST", "/memory", r),
  updateMemory: (id: string, r: UpdateMemoryRequest, projectID = 0) =>
    req<Memory>("PATCH", `/memory/${q(id)}${projectID ? `?project=${projectID}` : ""}`, r),
  deleteMemory: (id: string, projectID = 0) =>
    req<void>("DELETE", `/memory/${q(id)}${projectID ? `?project=${projectID}` : ""}`),
  listMemoryConflicts: () => reqList<MemoryConflict>("GET", "/memory/conflicts"),
  resolveMemoryConflict: (id: string) => req<void>("POST", `/memory/conflicts/${q(id)}/resolve`),

  // documents
  listDocuments: (projectID = 0) =>
    reqList<Document>("GET", `/documents${projectID ? `?project=${projectID}` : ""}`),
  createDocument: (r: CreateDocumentRequest) => req<Document>("POST", "/documents", r),
  uploadDocument: (file: File, title?: string, scope?: string, projectID?: number) =>
    uploadDoc(file, title, scope, projectID),
  // Async ingestion: returns a job id; poll getIngestJob until finished.
  uploadDocumentAsync: (file: File, title?: string, scope?: string, projectID?: number) =>
    uploadDocAsync(file, title, scope, projectID),
  getIngestJob: (id: string) => req<IngestJobStatus>("GET", `/documents/jobs/${q(id)}`),
  deleteDocument: (id: number, scope = "", projectID = 0) => {
    const v = new URLSearchParams();
    if (scope) v.set("scope", scope);
    if (projectID) v.set("project", String(projectID));
    const qs = v.toString();
    return req<void>("DELETE", `/documents/${id}${qs ? `?${qs}` : ""}`);
  },
  // projectID > 0 also searches that project's corpus (member-checked).
  searchDocuments: (query: string, projectID = 0) =>
    reqList<SearchResult>("GET", `/documents/search?q=${q(query)}${projectID ? `&project=${projectID}` : ""}`),
  // alignDocuments compares two documents (scoped refs like "u.2") and returns
  // the full deterministic alignment for the side-by-side view.
  alignDocuments: (a: string, b: string, mode: string, minSimilarity = 0, projectID = 0) => {
    const v = new URLSearchParams({ a, b, mode });
    if (minSimilarity) v.set("min_similarity", String(minSimilarity));
    if (projectID) v.set("project", String(projectID));
    return req<AlignResult>("GET", `/documents/align?${v.toString()}`);
  },
  getDocChunk: (cid: string, projectID = 0) =>
    req<DocChunkInfo>("GET", `/documents/chunk/${q(cid)}${projectID ? `?project=${projectID}` : ""}`),
  // fetchDocumentFile returns the stored original as a Blob plus the server's
  // suggested filename (auth rides in the header; the caller turns the blob
  // into an object URL to open in a new window, or into a download).
  fetchDocumentFile: async (id: number, scope: string, projectID = 0): Promise<{ blob: Blob; filename: string }> => {
    const v = new URLSearchParams();
    if (scope) v.set("scope", scope);
    if (projectID) v.set("project", String(projectID));
    const res = await fetch(apiUrl(`/documents/${id}/file?${v}`), { headers: authHeaders() });
    if (!res.ok) throw new Error(`${res.status} ${res.statusText}`);
    const filename = /filename="([^"]*)"/.exec(res.headers.get("Content-Disposition") || "")?.[1] || "";
    return { blob: await res.blob(), filename };
  },
  // fetchTmpFile downloads a file from the user's tmp sandbox ("tmp://name.pdf").
  fetchTmpFile: async (ref: string): Promise<{ blob: Blob; filename: string }> => {
    const rel = ref.replace(/^tmp:\/\//, "");
    const res = await fetch(apiUrl(`/files/tmp/${rel.split("/").map(encodeURIComponent).join("/")}`), { headers: authHeaders() });
    if (!res.ok) {
      let msg = `${res.status} ${res.statusText}`;
      try { const e = await res.json(); if (e?.error) msg = e.error; } catch { /* keep status */ }
      throw new Error(msg);
    }
    const filename = /filename="?([^";]*)"?/.exec(res.headers.get("Content-Disposition") || "")?.[1] || rel.split("/").pop() || "download";
    return { blob: await res.blob(), filename };
  },
  // getDocumentContent returns a document's full indexed text (the Markdown
  // extracted from an upload, or a text document itself); fetchDocumentFile
  // returns the stored original.
  getDocumentContent: (id: number, scope: string, projectID = 0) => {
    const v = new URLSearchParams();
    if (scope) v.set("scope", scope);
    if (projectID) v.set("project", String(projectID));
    return req<{ content: string }>("GET", `/documents/${id}/content?${v.toString()}`);
  },

  // mcp
  listMCP: () => reqList<MCPServer>("GET", "/mcp"),
  getMCP: (scope: string, name: string) => req<MCPServer>("GET", "/mcp/server" + mcpRef(scope, name)),
  registerMCP: (r: RegisterMCPRequest) => req<void>("POST", "/mcp", r),
  updateMCP: (scope: string, name: string, r: RegisterMCPRequest) =>
    req<void>("PATCH", "/mcp/server" + mcpRef(scope, name), r),
  deleteMCP: (scope: string, name: string) => req<void>("DELETE", "/mcp/server" + mcpRef(scope, name)),
  testMCP: (scope: string, name: string) =>
    req<MCPTestResult>("POST", "/mcp/server/test" + mcpRef(scope, name)),
  // returnTo: same-origin path the OAuth callback redirects the browser back to.
  startMCPOAuth: (scope: string, name: string, returnTo = "") =>
    req<MCPAuthStartResult>("POST", "/mcp/server/oauth/start" + mcpRef(scope, name) + (returnTo ? "&return_to=" + q(returnTo) : "")),

  // cron
  listCron: () => reqList<CronJob>("GET", "/cron"),
  createCron: (r: CreateCronJobRequest) => req<CronJob>("POST", "/cron", r),
  getCron: (id: number) => req<CronJob>("GET", `/cron/${id}`),
  updateCron: (id: number, r: UpdateCronJobRequest) => req<CronJob>("PATCH", `/cron/${id}`, r),
  deleteCron: (id: number) => req<void>("DELETE", `/cron/${id}`),
  runCron: (id: number) => req<void>("POST", `/cron/${id}/run`),

  // telegram
  telegramStatus: () => req<{ enabled: boolean; linked: boolean }>("GET", "/telegram/link"),
  telegramLink: () => req<{ url: string; expires_in: number }>("POST", "/telegram/link"),
  telegramUnlink: () => req<void>("DELETE", "/telegram/link"),
  // config
  getConfig: async () => (await req<Record<string, string> | null>("GET", "/config")) ?? {},
  setConfig: (key: string, value: string) => req<void>("PUT", `/config/${q(key)}`, { value }),
  deleteConfig: (key: string) => req<void>("DELETE", `/config/${q(key)}`),

  // notifications
  listNotifications: () => reqList<Notification>("GET", "/notifications"),
  ackNotification: (id: number) => req<void>("POST", `/notifications/${id}/ack`),
  dismissNotification: (id: number) => req<void>("POST", `/notifications/${id}/dismiss`),
  broadcastAlert: (message: string) => req<void>("POST", "/alerts", { message }),

  // projects
  listProjects: () => reqList<Project>("GET", "/projects"),
  createProject: (name: string) => req<Project>("POST", "/projects", { name }),
  getProject: (id: number) => req<Project>("GET", `/projects/${id}`),
  // owner only: every project (member or not), join one, add a user by email
  adminProjects: () => reqList<Project>("GET", "/admin/projects"),
  adminProjectDocs: (id: number) => reqList<Document>("GET", `/admin/projects/${id}/documents`),
  adminJoinProject: (id: number) => req<void>("POST", `/admin/projects/${id}/join`),
  adminAddProjectMember: (id: number, email: string) => req<void>("POST", `/admin/projects/${id}/members`, { email }),
  inviteToProject: (id: number, email: string) => req<void>("POST", `/projects/${id}/invite`, { email }),
  removeProjectMember: (id: number, userID: number) => req<void>("DELETE", `/projects/${id}/members/${userID}`),
  // Move or copy a project document into another project the caller belongs to.
  transferProjectDoc: (id: number, docID: number, toProject: number, mode: "move" | "copy") =>
    req<{ doc_id: number }>("POST", `/projects/${id}/documents/${docID}/transfer`, { to_project: toProject, mode }),
  departProject: (id: number) => req<void>("POST", `/projects/${id}/depart`),
  deleteProject: (id: number, confirmName: string) =>
    req<void>("DELETE", `/projects/${id}?confirm=${encodeURIComponent(confirmName)}`),
  chatUnread: () => reqList<ChatUnreadProject>("GET", "/projects/chat/unread"),
  markChatRead: (projectID: number, lastID: number) => req<{ last_read_id: number }>("PUT", `/projects/${projectID}/chat/read`, { last_id: lastID }),
  listProjectInvites: () => reqList<ProjectInvite>("GET", "/projects/invites"),
  acceptInvite: (inviteID: number) => req<{ project_id: number }>("POST", `/projects/invites/${inviteID}/accept`),
  declineInvite: (inviteID: number) => req<void>("POST", `/projects/invites/${inviteID}/decline`),
  listProjectSessions: (id: number) => reqList<Session>("GET", `/projects/${id}/sessions`),
  assignSession: (projectID: number, sessionID: number) =>
    req<{ session_id: number }>("POST", `/projects/${projectID}/sessions/${sessionID}`),
  projectMessages: (projectID: number, sessionID: number) =>
    reqList<Message>("GET", `/projects/${projectID}/messages?sid=${sessionID}`),

  // audit log search + statistics (owner/admin); params: q, action, user (email), from/to (ISO), tz, limit
  auditSearch: (p: URLSearchParams) => reqList<AuditEntry>("GET", `/audit?${p}`),
  auditStats: (p: URLSearchParams) => req<AuditStats>("GET", `/audit/stats?${p}`),
  // misc
  usage: () => reqList<UsageRecord>("GET", "/usage"),
  // Per-day totals; tz is the viewer's UTC offset in minutes so days break at local midnight.
  usageUsers: (tz: number) => reqList<UsageUser>("GET", `/usage/users?tz=${tz}`),
  usageDaily: (tz: number) => reqList<UsageDay>("GET", `/usage/daily?tz=${tz}`),
  // Live connection counts: server-wide for owners/admins (scope "server"), else your own.
  usageLive: () =>
    req<{ scope: "server" | "user"; live: { sessions: number; connections: number; running_turns: number } }>("GET", "/usage/live"),
};
