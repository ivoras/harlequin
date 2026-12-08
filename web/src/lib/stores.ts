import { writable } from "svelte/store";
import type { User, Project } from "./types";
import { api, setActiveProject } from "./api";

// The signed-in user (null = logged out).
export const user = writable<User | null>(null);

// The active project (null = working on personal sessions). When set, the session
// list shows the project's sessions and the chatroom side-pane appears.
export const activeProject = writable<Project | null>(null);
// Mirror the active project into the API client so project-scope-aware
// endpoints (skills) carry ?project=.
activeProject.subscribe((p) => setActiveProject(p?.id ?? 0));

// Set by /project: each UI opens its project management (desktop the
// workspace switcher, mobile the Projects tab) and resets it.
export const projectSheet = writable<boolean>(false);

// Which top-level view is shown (chat + management panels). "files" is
// desktop-only (the mobile UI splits it across documents/projects).
export type View =
  | "chat" | "skills" | "hats" | "memory" | "documents" | "projects"
  | "mcp" | "cron" | "config" | "usage" | "context" | "files";
export const view = writable<View>("chat");

// The active session shown in the header (title is auto-updated by the
// server's auto-titler via a session-title notification).
export const session = writable<{ id: number; title: string }>({ id: 0, title: "" });

// The model reported by the most recent turn's SSEDone event, so the /context
// panel can size the context window against the model actually in use without
// a round trip.
export const lastModel = writable<string>("");

// The hat worn by the active session ("" = none). Shown as a header chip with
// a take-off button; kept in sync on wear/off and session switches.
export const wornHat = writable<string>("");

// Reasoning effort sent with prompts: the user's saved pick, else the server's
// default for the chat model ("" until loaded; the server then applies it).
export const reasoningEffort = writable<string>("");

// Transient toast notifications.
export type Toast = { id: number; text: string; kind: "info" | "error" };
export const toasts = writable<Toast[]>([]);
let tid = 0;
export function toast(text: string, kind: "info" | "error" = "info"): void {
  const id = ++tid;
  toasts.update((t) => [...t, { id, text, kind }]);
  setTimeout(() => toasts.update((t) => t.filter((x) => x.id !== id)), 6000);
}

// Organisation name from server config (empty until loaded / on older servers).
export const orgName = writable<string>("");
export async function loadOrgName() {
  try {
    orgName.set((await api.org()).name);
  } catch {
    /* cosmetic; ignore */
  }
}

// Bumped (debounced) when the server reports that a visible document was created,
// updated or deleted — by the agent, another client or another project member —
// so views holding a document list reload. Own-UI actions reload directly.
export const docsVersion = writable<number>(0);
let docsBump: ReturnType<typeof setTimeout> | undefined;
// Bumped when a project invitation arrives or is answered, so invitation
// lists (workspace switcher, Projects page, mobile sheet) reload.
export const invitesVersion = writable<number>(0);
export function bumpInvites(): void {
  invitesVersion.update((n) => n + 1);
}
// Bumped when the server reports a session list change (auto-title arrived).
export const sessionsVersion = writable<number>(0);
export function bumpSessions(): void {
  sessionsVersion.update((n) => n + 1);
}
export function bumpDocs(): void {
  clearTimeout(docsBump);
  docsBump = setTimeout(() => docsVersion.update((n) => n + 1), 300);
}
