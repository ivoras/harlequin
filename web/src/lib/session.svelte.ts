// SessionController owns the live session WebSocket and all chat + alert state at
// app scope, so it survives view switches (no socket churn) and the alert box can
// live in the app shell. Components (App, Chat) are thin views over this singleton.
import { api, ApiError } from "./api";
import { SessionSocket } from "./ws";
import { SSE, NOTIFY_SESSION_TITLE } from "./types";
import type { Message, StreamEvent, Notification } from "./types";
import { get } from "svelte/store";
import { session, toast, lastModel, bumpDocs, bumpSessions, bumpInvites, wornHat, reasoningEffort } from "./stores";

export type Item =
  | { kind: "msg"; role: "user" | "assistant"; content: string; effort?: string } // effort: user turns
  | { kind: "thinking"; text: string }
  | { kind: "tool"; name: string; args: string; output: string; ms: number; done: boolean }
  | { kind: "ask"; question: string; options: string[] }
  | { kind: "stats"; text: string } // turn-end model/PP/TG/ctx summary
  | { kind: "error"; text: string } // turn failure, kept in the transcript
  | { kind: "summary"; text: string }; // the model sees text in place of everything above

// fmtk renders a token count compactly (11k / 100k).
function fmtk(n: number): string {
  return n >= 1000 ? `${Math.round(n / 1000)}k` : String(n);
}

// turnStats builds the turn-end summary line, mirroring the TUI's formatTiming:
// PP/TG rates + wall clock, then model (basename) and context usage.
function turnStats(ev: StreamEvent): string {
  const parts: string[] = [];
  const t = ev.timing;
  if (t) {
    const secs = (ms: number) => (ms / 1000).toFixed(2);
    const pp = t.pp_rate > 0 ? `${Math.round(t.pp_rate)} tok/s (${fmtk(t.prompt_tokens)} tok / ${secs(t.prefill_ms)}s)` : "—";
    const tg = t.tg_rate > 0 ? `${t.tg_rate.toFixed(1)} tok/s (${fmtk(t.completion_tokens)} tok / ${secs(t.decode_ms)}s)` : "—";
    parts.push(`⏱ PP ${pp} · TG ${tg} · ${secs(t.total_ms)}s total`);
  }
  if (ev.model) {
    const model = ev.model.split("/").pop() || ev.model;
    parts.push(ev.context_max ? `${model} · ${fmtk(ev.context_tokens || 0)}/${fmtk(ev.context_max)} ctx` : model);
  }
  return parts.join(" · ");
}

class SessionController {
  // Chat state (reset per session).
  items = $state<Item[]>([]);
  loading = $state(false);
  ppLabel = $state("");
  queue = $state<string[]>([]);
  reconnecting = $state(false);
  // The attached session doesn't exist in this workspace (deleted, moved, or a
  // personal id under a project). No socket is opened: retrying can't fix it.
  missing = $state(false);
  // Context-window use reported by the last finished turn (null until one
  // finishes in this session); drives the desktop composer's context meter.
  ctx = $state<{ model: string; tokens: number; max: number } | null>(null);
  // User-scoped alerts (persist across session switches, kept until dismissed).
  alerts = $state<Notification[]>([]);

  private socket: SessionSocket | null = null;
  private currentId = 0;
  // attachGen guards against overlapping attach() calls (even for the SAME
  // session id): while the history fetch is awaited there is no socket yet, so
  // a second attach could otherwise slip past the idempotence check and open a
  // second WebSocket — after which every event (and message) arrives twice.
  private attachGen = 0;
  private optimisticUser = 0; // user-message echoes to skip (rendered locally)
  private coldHistory: Message[] | null = null; // committed history awaiting the synced cut
  private streamingAssistant: Item | null = null;

  private projectID = 0; // non-zero when the active session belongs to a project

  // currentProjectID exposes the project the ATTACHED session actually belongs
  // to — authoritative for resolving refs found in that session's transcript,
  // unlike the global activeProject store, which tracks project-switcher UI
  // state and can drift out of sync with an already-open transcript (e.g. the
  // user switches projects while an older session's messages are still on
  // screen, or reattaches to a session via a stale/bookmarked URL).
  get currentProjectID(): number {
    return this.projectID;
  }

  // attach connects to session id (no-op if already attached). projectID > 0
  // attaches to a shared project session (history + WS under the project). Loads
  // committed history, then opens the socket so any in-flight turn replays and
  // continues live. Alerts are not reset — they are user-scoped.
  async attach(id: number, projectID = 0): Promise<void> {
    if (id === this.currentId && projectID === this.projectID && this.socket) return;
    const gen = ++this.attachGen;
    this.currentId = id;
    this.projectID = projectID;
    this.items = [];
    this.loading = false;
    this.optimisticUser = 0;
    this.streamingAssistant = null;
    this.queue = [];
    this.ctx = null;
    this.missing = false;
    this.reconnecting = false;
    this.socket?.close();
    this.socket = null;
    try {
      this.coldHistory = projectID > 0 ? await api.projectMessages(projectID, id) : await api.getMessages(id);
    } catch (e) {
      this.coldHistory = [];
      if (gen !== this.attachGen) return;
      if (e instanceof ApiError && e.status === 404) {
        this.missing = true;
        return;
      }
      toast((e as Error).message, "error");
    }
    if (gen !== this.attachGen) return; // a newer attach superseded this one
    this.socket = new SessionSocket(id, (ev) => this.onEvent(ev), (s) => (this.reconnecting = s === "reconnecting"), projectID);
    this.socket.open();
  }

  // detach tears down the connection (e.g. on logout).
  detach(): void {
    this.attachGen++; // invalidate any attach still awaiting its history fetch
    this.socket?.close();
    this.socket = null;
    this.currentId = 0;
    this.projectID = 0;
    this.items = [];
    this.alerts = [];
    this.queue = [];
    this.loading = false;
  }

  // clear wipes the current session's messages server-side and resets the
  // transcript — the next turn starts with a fresh context. Works for project
  // sessions too (the projectID routes the clear to the project database).
  async clear(): Promise<void> {
    if (!this.currentId) return;
    if (this.loading) {
      toast("a turn is in flight — stop it before /clear", "error");
      return;
    }
    try {
      await api.clearSession(this.currentId, this.projectID);
      this.items = [];
      this.streamingAssistant = null;
      this.ctx = null;
      toast("context cleared");
    } catch (e) {
      toast((e as Error).message, "error");
    }
  }

  // rewindTarget returns, for the transcript item at index i, the user message
  // a rewind would cut from: the item itself if it is a user message, else the
  // next user message after it (an agent turn is kept whole). null = nothing
  // to cut (e.g. the last agent turn).
  rewindTarget(i: number): { n: number; text: string } | null {
    let n = 0;
    for (let k = 0; k < this.items.length; k++) {
      const it = this.items[k];
      if (it.kind !== "msg" || it.role !== "user") continue;
      n++;
      if (k >= i) return { n, text: it.content };
    }
    return null;
  }

  // rewind cuts the session back to before rewindTarget(i) and reloads the
  // transcript. Resolves the removed user message's text (to edit and resend),
  // or null if nothing happened.
  async rewind(i: number): Promise<string | null> {
    const t = this.rewindTarget(i);
    if (!t || !this.currentId) return null;
    if (this.loading) {
      toast("a turn is in flight — stop it before rewinding", "error");
      return null;
    }
    try {
      const r = await api.rewindSession(this.currentId, this.projectID, t.n, t.text.slice(0, 200));
      const id = this.currentId, pid = this.projectID;
      this.currentId = 0; // force a fresh attach: reload the now-shorter history
      await this.attach(id, pid);
      toast("rewound");
      return r.removed_prompt;
    } catch (e) {
      toast((e as Error).message, "error");
      return null;
    }
  }

  // rewindWithConfirm asks first (warning when the session is shared), then
  // rewinds. isUser: the item is a user message (removed too, text returned).
  async rewindWithConfirm(i: number, isUser: boolean): Promise<string | null> {
    const shared = this.projectID ? " This is a shared project session: it changes for every member." : "";
    const what = isUser ? "this message and everything after it" : "everything after this reply";
    if (!confirm(`Rewind the session? This removes ${what}.${shared}`)) return null;
    return this.rewind(i);
  }

  // editable: item i is the last user message and nothing answered it (the
  // turn failed, was stopped, or the session was rewound to it).
  editable(i: number): boolean {
    const it = this.items[i];
    if (this.loading || !it || it.kind !== "msg" || it.role !== "user") return false;
    return !this.items.slice(i + 1).some((x) => x.kind === "msg" || x.kind === "ask");
  }

  // resubmit replaces the editable message i with text and runs the turn again.
  // The server cuts it like a rewind; the transcript is trimmed locally instead
  // of reattaching, which would wipe the new optimistic message on "synced".
  async resubmit(i: number, text: string): Promise<boolean> {
    const t = this.rewindTarget(i);
    const s = text.trim();
    if (!t || !s || !this.editable(i) || !this.socket) return false;
    const gen = this.attachGen;
    try {
      await api.rewindSession(this.currentId, this.projectID, t.n, t.text.slice(0, 200));
    } catch (e) {
      toast((e as Error).message, "error");
      return false;
    }
    if (gen !== this.attachGen) return false; // switched sessions meanwhile
    this.items.splice(i);
    this.sendText(s);
    return true;
  }

  // send is the composer entry point: queue while a turn is in flight, else start.
  send(text: string): void {
    const t = text.trim();
    if (!t || !this.currentId || !this.socket) return;
    if (this.loading) {
      this.queue.push(t);
      return;
    }
    this.sendText(t);
  }

  removeQueued(i: number): void {
    this.queue.splice(i, 1);
  }

  stop(): void {
    this.socket?.interrupt();
    this.loading = false;
  }

  dismissAlert(a: Notification): void {
    this.alerts = this.alerts.filter((x) => x.id !== a.id);
    api.ackNotification(a.id);
  }

  runAlert(a: Notification): void {
    this.dismissAlert(a);
    if (a.prompt && this.socket && !this.loading) this.sendText(a.prompt);
  }

  // exportTranscript downloads the current session transcript as Markdown.
  exportTranscript(): void {
    const parts: string[] = [];
    for (const it of this.items) {
      if (it.kind === "msg") parts.push(`## ${it.role === "user" ? "You" : "Assistant"}\n\n${it.content}`);
      else if (it.kind === "tool") parts.push(`> **tool ${it.name}** — ${it.output}`);
      else if (it.kind === "thinking") parts.push(`_thinking:_ ${it.text}`);
      else if (it.kind === "ask") parts.push(`## Assistant asked\n\n${it.question}`);
    }
    const blob = new Blob([parts.join("\n\n") + "\n"], { type: "text/markdown" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `harlequin-session-${this.currentId || "x"}.md`;
    a.click();
    URL.revokeObjectURL(url);
  }

  private sendText(text: string): void {
    const effort = get(reasoningEffort);
    this.items.push({ kind: "msg", role: "user", content: text, effort });
    this.optimisticUser++; // skip the server's echo of this prompt
    this.loading = true;
    this.streamingAssistant = null;
    this.socket?.submit(text, effort);
  }

  private getAssistant(): Item {
    if (!this.streamingAssistant) {
      this.items.push({ kind: "msg", role: "assistant", content: "" });
      this.streamingAssistant = this.items[this.items.length - 1];
    }
    return this.streamingAssistant;
  }

  private onEvent(ev: StreamEvent): void {
    switch (ev.type) {
      case SSE.Synced: {
        // Cold resume: render committed history (trimmed to before the in-flight
        // turn when running); the replayed buffer reconstructs that turn.
        if (this.coldHistory) {
          const through = ev.committed_through || 0;
          const msgs = ev.running ? this.coldHistory.filter((m) => m.id <= through) : this.coldHistory;
          this.items = msgs.flatMap(toItems);
          this.loading = !!ev.running;
          this.streamingAssistant = null;
          this.coldHistory = null;
        }
        break;
      }
      case SSE.UserMessage: {
        if (this.optimisticUser > 0) {
          this.optimisticUser--;
        } else {
          this.items.push({ kind: "msg", role: "user", content: ev.text || "", effort: ev.reasoning_effort });
          this.loading = true;
          this.streamingAssistant = null;
        }
        break;
      }
      case SSE.PromptProgress: {
        const total = ev.prompt_total || 0;
        if (total > 0) {
          const pct = Math.floor(((ev.prompt_processed || 0) * 100) / total);
          const label = ev.source ? `${ev.source}: processing prompt` : "Processing prompt";
          this.ppLabel = `${label} ${pct}% (${ev.prompt_processed}/${total} tok)`;
        }
        break;
      }
      case SSE.Token: {
        this.ppLabel = "";
        const a = this.getAssistant();
        if (a.kind === "msg") a.content += ev.text || "";
        break;
      }
      case SSE.Thinking: {
        this.ppLabel = "";
        let last = this.items.at(-1);
        if (!last || last.kind !== "thinking") {
          this.items.push({ kind: "thinking", text: "" });
          last = this.items.at(-1);
        }
        if (last && last.kind === "thinking") last.text += ev.thinking || "";
        break;
      }
      case SSE.ToolCall:
        this.streamingAssistant = null; // a fresh assistant bubble follows the tool
        this.items.push({ kind: "tool", name: ev.tool_name || "tool", args: ev.tool_args || "", output: "", ms: 0, done: false });
        break;
      case SSE.ToolResult:
        this.ppLabel = "";
        for (let i = this.items.length - 1; i >= 0; i--) {
          const it = this.items[i];
          if (it.kind === "tool" && !it.done) {
            it.output = ev.output || "";
            it.ms = ev.duration_ms || 0;
            it.done = true;
            break;
          }
        }
        break;
      case SSE.AskUser:
        this.items.push({ kind: "ask", question: ev.text || "", options: ev.options || [] });
        break;
      case SSE.Notification: {
        const n = ev.notification;
        if (!n) break;
        if (n.kind === NOTIFY_SESSION_TITLE) {
          if (n.session_id === this.currentId) session.update((s) => ({ ...s, title: n.title }));
          api.ackNotification(n.id);
        } else if (!n.auto_run) {
          // Passive notification: persistent alert box (deduped), kept until dismissed.
          if (!this.alerts.some((a) => a.id === n.id)) this.alerts.push(n);
          if (n.kind?.startsWith("project-invite:")) bumpInvites();
        }
        // auto_run notifications are left for a client that runs them.
        break;
      }
      case SSE.SessionsChanged:
        bumpSessions();
        break;
      case SSE.HatChanged: {
        // Another client/member (or the agent's wear_hat) changed this session's hat.
        const h = ev.hat_change;
        if (h && h.session_id === this.currentId && (h.project_id ?? 0) === this.projectID) wornHat.set(h.hat);
        break;
      }
      case SSE.Status:
        this.ppLabel = ev.text || "";
        break;
      case SSE.SlowLLM:
        this.items.push({ kind: "stats", text: ev.text || "" }); // muted line, like the turn stats
        break;
      case SSE.ContextSummarized: {
        // One divider: before the newest kept_turns user messages (a replay of
        // the event, or a newer summary, replaces the old one).
        this.ppLabel = "";
        this.items = this.items.filter((it) => it.kind !== "summary");
        let left = ev.kept_turns || 1;
        let at = 0; // fewer user messages shown than kept: all of it is kept
        for (let i = this.items.length - 1; i >= 0; i--) {
          const it = this.items[i];
          if (it.kind === "msg" && it.role === "user" && --left === 0) {
            at = i;
            break;
          }
        }
        this.items.splice(at, 0, { kind: "summary", text: ev.text || "" });
        break;
      }
      case SSE.StepReset: {
        // The failed step's unfinished thinking/text (everything after the last
        // tool or user item) is re-streamed from scratch.
        while (this.items.length) {
          const l = this.items[this.items.length - 1];
          if (l.kind === "thinking" || (l.kind === "msg" && l.role === "assistant")) this.items.pop();
          else break;
        }
        this.streamingAssistant = null;
        break;
      }
      case SSE.DocumentsChanged:
        bumpDocs();
        break;
      case SSE.Error:
        // Keep the failure in the transcript (like the TUI's error block) so
        // the reason survives the transient toast.
        this.items.push({ kind: "error", text: ev.error || "error" });
        this.streamingAssistant = null;
        toast(ev.error || "error", "error");
        break;
      case SSE.Done: {
        if (ev.model) {
          lastModel.set(ev.model);
          this.ctx = { model: ev.model, tokens: ev.context_tokens || 0, max: ev.context_max || 0 };
        }
        // Turn-end stats live inline in the transcript (like the TUI), not in
        // a separate element below the composer.
        const stats = turnStats(ev);
        if (stats) this.items.push({ kind: "stats", text: stats });
        this.loading = false;
        this.ppLabel = "";
        this.streamingAssistant = null;
        if (this.queue.length > 0) {
          const next = this.queue.shift()!;
          this.sendText(next);
        }
        break;
      }
    }
  }
}

function toItems(m: Message): Item[] {
  if (m.role === "user" || m.role === "assistant") {
    return m.content ? [{ kind: "msg", role: m.role, content: m.content, effort: m.reasoning_effort }] : [];
  }
  if (m.role === "error") {
    return [{ kind: "error", text: m.content }];
  }
  if (m.role === "tool") {
    return [{ kind: "tool", name: m.name || "tool", args: "", output: m.content, ms: 0, done: true }];
  }
  if (m.role === "summary") {
    return [{ kind: "summary", text: m.content }];
  }
  return [];
}

// The app-wide singleton.
export const sc = new SessionController();
