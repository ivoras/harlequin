# Harlequin

![Harlequin in action](docs/web_ui.png)

Harlequin is an AI harness for boring office work. It does not aim to land on the Moon, solve cancer, or achieve sentience. The ideal Harlequin user is:

* Not a developer / programmer
* Works with a lot of documents of different "normal" types - contracts, invoices, rules and regulations, that need to be cross-checked
* Lets IT manage their computer
* Just tries to get on with their lives

Harlequin has a bit of an "enterprise"-y architecture. Instead of executing a full harness on the user's machine, users run lightweight clients that connect to the server, which does all the work. The server can be self-hosted, or you can try the official public server. The server is user-aware, has access roles, differentiates between user-specific data, shared (e.g. company-wide) data, and per-project data. It has "system admins can perform memory surgery" as a first-class feature. It can reach out to do web search, document analysis and synthesis, and has a proactive memory system. All this is also available with small LLMs, because the author believes that (currently) most useful AI systems are ones with smart tooling and verbose skills, rather than those that stuff all data into huge contexts and just say "go do stuff" as a prompt. It doesn't use, or care about your local CLI tools, instead favouring server-side reproducibility and security isolation. Harlequin is not a coding agent harness, and doesn't try to be omnipotent. It's not aiming for AGI, it's aiming to be the Ship Computer from Star Trek.

# How to install

The main part of Harlequin is `harlequin-server` and for now you'll have to build it yourself. You can point a coding agent at this readme file and it will probably do the right thing. To configure it, you'll need an OpenAI-compatible LLM provider, which could be a local model, or one of the many service providers out there. Harlequin has been tested with:

- Opper
- OpenRouter
- OpenAI

It's perfectly capable of playing nicely with specific requirements such as EU-based data retention rules, as long as you install it on an EU server and connect it to an EU-compliant LLM provider.

## What it does

- **Multi-user** — email-identified accounts, owner/admin/user roles, email-code
  self-registration, per-user usage accounting, audit log. Owners manage
  accounts, browse every project and search the audit log from the web UI's
  Settings; owners/admins see server-wide LLM cost with a per-user breakdown.
- **Server-side data** — everything lives server-side: personal (user) data,
  project data, and company-global data. Clients are thin clients, with no
  data storage, and *no local data access by default*.
- **Server-side sessions** — chats live on the server and stream over WebSockets;
  disconnect mid-answer, reconnect from any client, and messages typed while the
  agent is busy queue up. Sessions are auto-titled, exportable, clearable, and can be
  rewound to any earlier message. Users see the same real-time LLM stream/chat when
  connected with multiple clients. Long conversations are compacted automatically
  (old, large tool results are stubbed, then earlier turns' reasoning and long
  tool-call arguments are trimmed) to keep cost down; a conversation that still
  outgrows the model's window has its oldest turns summarised (the user is told,
  and the transcript marks where the summary applies). Users pick the chat
  model's reasoning effort (low / medium / high) per message; the choice is
  remembered, and each turn records the effort it ran at.
- **Layered memory** — personal / shared (org) / project [scopes](docs/SCOPES.md) with structured
  attribute *slots*, automatic conflict detection, and write-time rules that keep
  an attribute from living in two scopes at once. Harlequin data isn't just a big
  bunch of MD files fed into RAG, there's an overlay of key-value pairs with structured
  naming (like `company.address`) to aid both machine-readability and user understanding.
  Memories are picked up automatically from chat turns and from uploaded documents
  (a few lasting facts per document, kept in the document's own scope and linked to it).
- **Documents (RAG)** — upload PDF, Word, Excel, PowerPoint, OpenDocument, RTF,
  EPUB, text or images into any scope. Scanned PDFs are OCRed, and each document
  gets a one-line description in the organisation's language.
  - *Search and citations*: hybrid FTS5 + vector retrieval with inline, clickable
    citations; clicking one opens the document scrolled to the cited passage.
  - *Analysis*: the shipped skills align two documents (`align_docs`) for
    version or topical comparison and verify quoted claims against their sources.
  - *Reports*: the agent saves its reports as searchable documents with pinned
    citations, rendered in the web UI.
  - *Editing*: the agent edits documents in place on request (replace / diff /
    append / insert, with one-step undo). Uploaded `.docx`/`.xlsx` files are
    changed inside the original file, so their formatting and formulas are kept.
  - *New files*: Excel workbooks from tables, and PDF and Word documents
    (reports, letters, tables) typeset from Markdown or HTML.
  - *Spreadsheets of any size*: questions about Excel/CSV data are answered by
    SQL over every row on the server (`query_sheet`), not by the model reading
    the file; account codes keep their leading zeros. Several files (and the
    tables in PDF/Word files) are joined, reconciled and stacked in one query;
    loaded files are cached on disk for a week.
  - *XML*: e-invoices, bank statements and other XML files are read field by
    field (`query_xml`).
  - *PDF pages*: cut, split and merge pages of existing PDFs.
  - *Sharing*: e-mail documents as attachments; copy and concatenate documents
    server-side (see [docs/TOOLS.md](docs/TOOLS.md)).
  - Document lists in the web UI update live when documents are added, edited
    or removed.
- **Projects** — shared workspaces (members, sessions, documents, memories, live
  per-project chatroom). Search can span *all* projects a user belongs to, with
  project-qualified references (`p3.17`) that stay valid anywhere, or they can
  be limited to per-project only. By default owners and admins see and can use
  **every** project as if they were members (set `server.admins_see_all_projects: false`
  in `server.yaml` to limit them to projects they have actually joined; ordinary users
  are never affected). See [docs/PROJECTS.md](docs/PROJECTS.md).
- **Skills & hats** — reusable instruction/script bundles resolved across
  scopes, and **hats**: working modes (for example *analyst* for comparing
  documents, *researcher* for the outside world) that add a role to the system
  prompt and can overlay their own variants of skills. Organisations define
  shared hats, users can make personal ones; the hat you last wore stays on for
  new sessions, scheduled jobs can wear one, and you can just ask the agent to
  put one on. Someone wearing a hat of certain skills can participate in
  multiple projects with those highly specific skills.
- **LLM Tools** — WebFetch/WebFetchDOM/WebFetchGrep (page analysis, structural
  extraction, raw-HTML grep), MarkdownFetch (full, unsummarised URL or document → Markdown via
  Docling), file writing and editing (`write_file`, `edit_doc`), WebSearch (Brave Search API), sandboxed
  JavaScript (`run_js`), an exact-decimal calculator (for money), cron scheduling, `send_email` (Markdown or a
  saved document, mailed as plain text + rendered HTML; needs `email.smtp_host`),
  and any MCP server the user registers.
- **Automation** — per-user cron jobs (JS or agent-turn), background memory
  extraction, notifications delivered in-app, by email, or via Telegram.
- **Two clients** — a terminal UI, and a web app with a desktop workspace layout
  (sidebar, chat, side panel, command palette, drag-and-drop uploads, unread
  team-chat indicator, light/dark themes) plus a touch-first mobile layout at `/m/`.
- **JavaScript VM by default** — JS code executes in a sandboxed JS VM
  directly on the server (no Node.js dependency), either called directly
  by the user with the `run_js` tool, *or* as templated JS code
  [within skill files](https://raw.githubusercontent.com/ivoras/harlequin/refs/heads/master/skills/example-greeter/SKILL.md).

## What it does not do

- **It's not a coding agent** — it doesn't operate on code repos.

## Tech

A client-server AI agent harness written in Go. A REST + WebSocket **server** communicates with LLMs,
stores data in SQLite (FTS5 + vector search), runs an agentic tool-calling loop, and manages
skills. Chat sessions live on the server (a goroutine per active session) and stream over a
WebSocket, so a client can disconnect mid-turn and reconnect later to resume. A beautiful Bubble
Tea **TUI client** and a **web UI** (desktop layout at `/`, mobile layout at `/m/`) talk to it. Multi-user, organisation-aware. All
harness data stored in SQLite database files, not as scattered markdown file trees.

See [AGENTS.md](AGENTS.md) for a high-level architecture overview, and
[docs/user_guide.md](docs/user_guide.md) for day-to-day usage.

## Build prerequisites

Harlequin uses CGO (for `mattn/go-sqlite3` + `sqlite-vec`) and the SQLite FTS5 build tag.
You need:

- Go 1.25+
- A C toolchain (`gcc`/`clang`) (e.g. `apt install build-essential`)

**No system `libsqlite3-dev` is required.** Compile-time SQLite headers are vendored
under `third_party/sqlite/` (aligned with the `go-sqlite3` embedded engine). The
Makefile sets `CGO_CFLAGS=-Ithird_party/sqlite/include` automatically.

```sh
make build          # builds the web UI and both binaries into ./bin (CGO_ENABLED=1 -tags sqlite_fts5)
make build-server
make build-client
```

`make build` also builds the web UI (needs Node 20+) and embeds it in the server
binary; `make build-server` alone embeds whatever is in `web/dist` (nothing, on a
fresh checkout).

To refresh vendored headers after upgrading `github.com/mattn/go-sqlite3`:

```sh
make vendor-sqlite
```

If you invoke `go build` directly (without `make`), set the include path:

```sh
CGO_ENABLED=1 CGO_CFLAGS="-I$(pwd)/third_party/sqlite/include" go build -tags sqlite_fts5 ./...
```

The first build is slow because it compiles the bundled `sqlite-vec` C extension; later
builds are cached.

## Configuration

Both binaries read a YAML config file plus a `.env` file. YAML holds non-secret structure;
`.env` holds secrets, and environment variables override YAML. The server refuses to start
when `server.yaml` holds a secret itself (a password, key or token value, credentials in a
URL): name the `.env` variable in the matching `*_env` key instead (e.g. `smtp_password_env`).
Skill and prompt templates can read the non-secret settings with `ctx.config("section.key")`.

- Server: copy `configs/server.example.yaml` and `.env.example`.
- Client: copy `configs/client.example.yaml`. Client config lives at
  `~/.config/harlequin/client.yaml` by default.

### Models: suites, fallback, outages

`server.yaml` defines the models in `model_suites` and selects one with `model_suite`
(required). A suite names the three roles: **chat** (drives the conversation), **aux**
(small/fast model for web-page analysis, session titles, document descriptions and
memory conflict checks; omit it to reuse chat) and **embed**
(embeddings). The example config ships `local` (llama.cpp lineup), `openrouter` and
`deepseek` (hosted). Everything about a model is declared next to its name: `price`,
`context_window`, `local: true` (a model served on this machine, so background LLM work
waits for live turns) and, for chat, a `fallback_model`. The server logs the active
suite, providers and fallback model at startup (`models:` lines).

Reasoning models: `reasoning_effort` (e.g. `"high"`) is passed to the model when set.
For the chat model it is only the default: once a user picks low, medium or high in a
client, their pick is sent with their chat turns instead (to the fallback model too).
The model's earlier reasoning is sent back with the conversation (some models, such as
DeepSeek V4, need it when they use tools); set `pass_reasoning: false` for a model whose
API rejects it. Likewise the provider data attached to tool calls (Gemini's thought
signatures, which help it reason across tool steps) is stored and sent back; set
`pass_signatures: false` for a model whose API rejects it. `fallback_reasoning_effort` /
`fallback_pass_reasoning` / `fallback_pass_signatures` do the same for the fallback
model. Some hosts silently ignore reasoning sent back; that is harmless.

Transient LLM failures (network errors, HTTP 429/5xx, a stream cut off mid-answer) are
retried automatically with backoff. If the chat model stays unreachable, the server
switches to its `fallback_model` (a model on the same endpoint; give it a
`fallback_context_window`, since a conversation too long for it is not sent and the turn
errors instead). When a turn does fail, the error is saved in the session, so it is
visible in every client, including after a reload.

Switching the *embedding* model changes vector dimensions and requires a one-time
rebuild:

```sh
./bin/harlequin-server reindex-vectors --config server.yaml
```

See [docs/embedders_comparison.md](docs/embedders_comparison.md) for measured
retrieval quality of local vs hosted embedding models (including a
Croatian↔English cross-lingual check).

### Server `.env` secrets

The server loads `.env` from the working directory on startup (via `godotenv`). At minimum
you must set:

| Variable | Required | Purpose |
|----------|----------|---------|
| `JWT_SECRET` | **yes** | Signing key for issued API tokens; use a long random string |

Depending on your LLM/embeddings setup, you may also need:

| Variable | When needed |
|----------|-------------|
| `LLM_API_KEY` | Remote chat providers (e.g. OpenRouter), unless the provider's `api_key_env` in YAML points elsewhere |
| `OPENROUTER_API_KEY` | When using OpenRouter and `api_key_env: OPENROUTER_API_KEY` in `server.yaml` |
| `EMBED_API_KEY` | Remote embeddings endpoint, if it requires authentication |

Optional:

| Variable | Purpose |
|----------|---------|
| `HARLEQUIN_DB_PATH` | Override SQLite database path (default: `<data_dir>/harlequin.db`) |
| `BRAVE_API_KEY` | Enables the agent's `WebSearch` tool (Brave Search API); empty = tool disabled |
| `ZYTE_API_KEY` | Zyte API: fallback for `WebFetch` on bot-protected sites, and the fetcher `MarkdownFetch` uses for web pages |
| `TELEGRAM_BOT_TOKEN` | Telegram bot: chatting with Harlequin over Telegram and notification delivery (see [docs/telegram.md](docs/telegram.md)) |
| `SMTP_PASSWORD` | SMTP auth for registration-code emails (see Self-registration) |
| `HARLEQUIN_SECRET_KEY` | 32-byte AES key (hex or base64) encrypting MCP credentials at rest; see [docs/mcp.md](docs/mcp.md) |

Local llama.cpp / embedding servers usually need no API keys — leave those variables empty.
Never commit `.env`; only `.env.example` belongs in git.

### Running the server

```sh
cp .env.example .env                          # fill in secrets
cp configs/server.example.yaml server.yaml    # adjust LLM/embeddings endpoints
./bin/harlequin-server --config server.yaml
```

On first start the server creates its SQLite databases and seeds the baked-in skills into
the shared database (your later edits to them are preserved across upgrades). Accounts are
identified by **email address**. Create the first
user — make it an **owner**, the highest role:

```sh
./bin/harlequin-server createuser --config server.yaml --owner --password secret owner@example.com
```

#### Roles

There are three roles, highest privilege first: **owner** (everything, and the
only role that manages user accounts), **admin** (organisation-wide content:
shared memories, documents and skills, hats, audit log, other users' usage) and
**user** (their own data and the projects they belong to). The full breakdown is
in [docs/USERS.md](docs/USERS.md).

Create further users with `createuser` (`--owner`, `--admin`, or neither for a
plain user), or — once a server is running — as an owner from **Settings → Users**
in the desktop web UI (create, change role, reset password, delete). What each
role may write per scope is in [docs/SCOPES.md](docs/SCOPES.md#roles).

#### Passwords and other server commands

Change a user's password (revokes their existing API tokens):

```sh
./bin/harlequin-server changepassword alice@example.com --config server.yaml --password newsecret
```

Users can also change their own password in the desktop web UI (**Settings → Login**).

Other subcommands (`./bin/harlequin-server help` lists them all; a subcommand
must come before any flags):

| Subcommand | Purpose |
|------------|---------|
| `listusers` | List accounts |
| `deleteuser <email>` | Delete an account |
| `reindex-vectors` | Rebuild vector tables after changing the embedding model |
| `rederive-doc-memories [--dry-run] [--delete-auto-shared]` | Re-run document → memory extraction over existing documents |
| `reingest-doc (--shared \| --project <id> \| --user <email>) <doc id>...` | Re-extract uploaded documents from their stored files with the current pipeline (e.g. scans uploaded before page OCR); text replaced in place, ids and citations kept |
| `backfill-slot-keys` | Re-embed every memory slot key (one-time upgrade step) |
| `print-trajectory <file.jsonl>` | Pretty-print a session log |

#### Scopes

Memories, documents and skills live in a **personal**, **shared**
(organisation) or **project** scope. How they're stored, searched, written and
overlaid by hats is described in [docs/SCOPES.md](docs/SCOPES.md).

#### Running as a systemd service

A production-ready unit file with install instructions in its header lives at
[docs/harlequin-server.service](docs/harlequin-server.service): dedicated
service user, secrets via `EnvironmentFile=.env`, restart-on-failure, and a
hardened sandbox (read-only system, only the data directory writable). In
short:

```sh
sudo cp docs/harlequin-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now harlequin-server
journalctl -u harlequin-server -f
```

The unit assumes a deployment under `/opt/harlequin` (binary, `server.yaml`,
`.env`, `data/`); adjust paths in one place at the top if you deploy elsewhere.
If your models are served locally by llama.cpp, add `After=`/`Wants=` entries
for those units (noted in the file).

Each finished LLM call logs one `llm[<provider>]: done model=… prompt=… cached=…
completion=… ttft_ms=… total_ms=… cost_usd=… ok=… ttft_avg_1h_ms=… ttft_avg_1h_n=…`
line (`-1` = not reported; the last two are the average first-token wait of that
provider's previous calls in the last hour and how many calls it covers). When a
call's wait is over 1.5x that average (and at least 5 s, with at least 5 calls to
compare against), the user is told in the chat, at most once per turn, that the
AI is responding slowly.
`scripts/munin/harlequin_llm` is a munin plugin that graphs these (calls,
tokens, latency, prompt-cache hit rate, provider-reported cost); install
instructions are at the top of the script.

#### Self-registration

Users can also create their own (role `user`) accounts from the TUI or web UI.
Registration is a two-step, email-verified flow:

1. **Register** — submit an email + password; the server emails a 6-digit magic
   code (valid 15 minutes) and holds the signup as *pending* until it's verified.
2. **Verify** — submit the code; the account is created and you're logged in.

In the TUI, type `register` at the email prompt. In the web UI, use **Create an
account** on the sign-in screen.

Self-registration is controlled by `auth.allow_registration` (default `true`; set
`false` to require owner-created accounts). Code delivery uses the `email` SMTP
settings — when `smtp_host` is empty the code is written to the **server console
log** instead, so the flow works in development without a mail server:

```yaml
auth:
  allow_registration: true
email:
  smtp_host: smtp.example.com   # empty -> code is logged to the console
  smtp_port: 587                # 465 = implicit TLS; otherwise STARTTLS
  smtp_username: ""
  smtp_password_env: SMTP_PASSWORD  # env var holding the password (set it in .env / the environment)
  from: ""                      # "Name <addr>" or a bare address; defaults to smtp_username
```

The same settings power the agent's `send_email` tool, which is available only
when `smtp_host` is set. It sends one message per call as `multipart/alternative`
(the Markdown as the plain-text part, a rendered HTML part), with replies going
to the requesting user, limited to 20 messages per user per hour.

### Running the client

```sh
./bin/harlequin --config ~/.config/harlequin/client.yaml
```

On first run the TUI prompts for the server URL and your credentials, then stores the issued
API token in the client config. `--session <id>` resumes an existing session instead of
starting a new one.

The TUI client uses truecolor RGB when available (`COLORTERM=truecolor` or equivalent);
older terminals get automatic downgrades to 256-color or 16-color via Lip Gloss and Bubble Tea.

## Interfaces

An **interface** is the medium a user talks to the agent through. Each session (a
chat and its logged trajectory) is tied to exactly one interface, recorded
together with its **API** — the transport the request arrived over:

| Interface | API | Notes |
|-----------|-----|-------|
| `TUI` | `REST` | the built-in text user interface (TUI) client |
| `Web` | `REST` | the browser SPA (see Web UI below) |
| `Telegram` | `Telegram` | a Telegram bot users chat with from a linked private chat; setup in [docs/telegram.md](docs/telegram.md) |
| `Cron` | `Cron` | internal: scheduled jobs that start an agent turn |

Because the REST + WebSocket API is shared by different clients, a REST client **announces
which interface it is** via the `X-Harlequin-Interface` header (the TUI sends
`TUI`).

Per-user settings a new interface needs live in a generic **`config`** table in
each user's database (key/value). For example, `telegram.chat_id` is the chat
Telegram notifications go to (set automatically when the user links their chat
to the bot). Manage it from the TUI:

```
/config                              list your config
/config set telegram.chat_id 12345   send Telegram notifications to this chat
/config del telegram.chat_id         remove it
```

## Web UI

A static browser client lives in [`web/`](web/) (Svelte 5 + Vite). It uses the same
REST + WebSocket API as the TUI and announces itself as the `Web` interface. One build
produces two layouts over shared code:

- **Desktop** at `/` — a conventional AI-workspace layout: a left sidebar (workspace /
  project switcher, navigation, the workspace's files and sessions), the chat in the
  middle, and a resizable right panel (project team chat, document viewer, session and
  context details). Command palette (`Ctrl/⌘+K`), drag-and-drop file upload anywhere in
  the window, and a light/dark theme that follows the OS.
- **Mobile** at `/m/` — the touch-first layout (four main tabs plus **More**, a sessions drawer with the workspace selector, bottom sheets).

Phones opening `/` are redirected to `/m/` automatically; either UI has a link to the
other, and an explicit choice is remembered per browser. Both keep the session and
project in the URL (`?s=<session>&p=<project>`), so a link opens the same session in
either layout.

`make build` embeds the built UI in the server binary, which then serves it at `/`
(same origin as the API — no CORS) with nothing to configure. To serve it from disk
instead — handy in development, where `make web-build` alone then updates the UI
without recompiling the server — set `web.dir`:

```sh
make web-build                       # -> web/dist (needs Node 20+)
```

```yaml
# server.yaml
server:
  web:
    dir: "./web/dist"
```

Set `server.org_name` (default `Unnamed`) to show your organisation's name next to the
brand in the web UI and on the login screen.
`server.org_language` (an ISO 639 code such as `hr`; default `en`) is the organisation's
main language: the one-line descriptions the server writes for uploaded documents are in it.
`server.org_description` is a short description of the organisation, given to the vision
model as context when it OCRs scanned PDFs.
`server.org_system_prompt` is text appended to the system prompt of every model call
(chat, background and delegated calls alike): house rules, terminology, tone.

Now `http://<host>:<addr>/` serves the app and `…/api/v1/…` the API. With `web.dir`
empty the embedded UI is served (none, if the binary was built without one).

**Development:** `make web-dev` runs Vite with hot reload (desktop at
`http://localhost:5173/`, mobile at `…/m/`); it proxies `/api` to the server (set
`VITE_API_BASE`, default `http://127.0.0.1:8890`).

**Behind nginx (production):** serve the static build and reverse-proxy the API.
The chat stream is a WebSocket (`…/api/v1/sessions/{id}/ws`) sharing the `/api/`
prefix with ordinary REST calls, so the proxy must forward the upgrade headers —
but only for requests that actually carry an `Upgrade` header. The standard idiom
is a `map` (in the `http {}` context) that yields `Connection: upgrade` for
WebSocket requests and `Connection: close` for the plain REST ones; sending a
static `Connection: upgrade` on every `/api/` request is wrong and breaks regular
requests on some setups.

```nginx
# http {} context (alongside other top-level directives, not inside server{}):
# pick the Connection header value based on whether the request is a WebSocket
# upgrade. Referenced as $connection_upgrade below.
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 80;
    server_name harlequin.example.com;

    root /srv/harlequin/web/dist;
    index index.html;

    # SPA: fall back to the right page's index.html for client-side routes
    # (desktop at /, mobile at /m/).
    location / {
        try_files $uri /index.html;
    }
    location = /m { return 301 /m/; }
    location /m/ {
        try_files $uri /m/index.html;
    }

    # API + WebSocket chat stream (same /api/ prefix; the map handles both).
    location /api/ {
        client_max_body_size 64m;  # match the server's document-upload cap (nginx default is 1m -> 413 on uploads)
        proxy_pass http://127.0.0.1:8890;
        proxy_http_version 1.1;                          # required for WebSockets
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;          # forward the WS upgrade
        proxy_set_header Connection $connection_upgrade; # upgrade only for WS, else close
        proxy_buffering off;            # stream tokens immediately
        proxy_read_timeout 1h;          # long-lived turns / idle sessions (keep the socket open)
        proxy_send_timeout 1h;
    }
}
```

For TLS (`wss://`), terminate HTTPS on the same `server` block (the SPA uses the
page's scheme, so an `https://` page automatically opens `wss://`); `proxy_pass`
still targets the plaintext local server. With nginx serving the static files,
the server's own copy of the UI is simply never requested.

## Layout

```
cmd/harlequin-server   server binary
cmd/harlequin          TUI client binary
internal/server/...    server packages
internal/client/...    client packages
internal/shared/types  REST DTOs shared by client and server
internal/server/db/migrations  embedded SQL migrations (system/shared/user/project)
web                    browser SPA (Svelte 5 + Vite)
skills                 baked-in skills (embedded into the server binary, seeded into the shared DB)
hats                   baked-in hats (embedded and seeded the same way)
third_party/sqlite     vendored sqlite3.h (compile-time; see third_party/sqlite/README.md)
```

## Security notes

- All JavaScript (skill `<?js ?>` templating, the `run_js` tool, skill-defined tools) runs in a
  sandboxed [goja](https://github.com/dop251/goja) VM (ES5.1-compatible, with much of ES6): no
  filesystem, no network (except an allow-listed `fetch`), a hard execution timeout, and an
  output-size cap.
- Session logs under `<data_dir>/sessions/` are plaintext and may contain sensitive conversation
  content. A background task deletes them — along with transient per-user tmp dumps — older than
  `data_retention_days` (default **7**; set **0** to keep forever) every hour. Configure redaction
  in the `sessions:` config block.
- Logins, user management, new and cleared sessions, document uploads, memory writes and
  deletes, and skill, hat and project changes are written to an audit log; owners search it
  in **Settings → Audit**.
- To power invite autocomplete, any signed-in user can list all account emails via the user
  directory endpoint — set `auth.user_directory: false` if org addresses should not be
  enumerable.


# Running with llama.cpp local models

`scripts/llm_for_harlequin.py` launches and monitors the three llama.cpp servers Harlequin uses (chat, a tiny auxiliary model for delegate work like WebFetch analysis, and the embedding model), auto-restarting any that crash. It prints a live terminal dashboard with per-server status, memory usage, and token throughput sparklines, and lets you pause refresh or restart individual servers with a keypress.

![llm_for_harlequin.py dashboard](docs/llm_for_harlequin.png)

To start the servers by hand instead, these are example command lines for the chat model
and the embedding model:

```sh
llama-server -m Qwen3.6-35B-A3B-IQ4_XS-3.53bpw.gguf --port 2234 --host 0.0.0.0 --metrics -c 120000 --timeout 3600 -ctk q8_0 -ctv q8_0 --kv-unified --batch-size 4096 -np 2 --presence-penalty 0.5 --repeat-penalty 1.05 --temperature 0.6 --min_p 0.05 --top_p 0.95 --reasoning-budget 3000 --chat-template-kwargs '{"preserve_thinking": true}' --spec-type ngram-mod --spec-ngram-mod-n-match 24 --spec-ngram-mod-n-min 48 --spec-ngram-mod-n-max 64
```

```sh
llama-server -m granite-embedding-311M-multilingual-r2-Q8_0.gguf --embeddings -c 768 --port 2235
```

# Word document creation (optional)

The agent's `create_word` tool converts Markdown or HTML into a `.docx` with
headless LibreOffice. It needs **LibreOffice** (`apt install libreoffice-writer`;
`soffice` on the server's `PATH`, or set `documents.word_soffice`) and
**bubblewrap** (`apt install bubblewrap`; LibreOffice only ever runs inside its
sandbox, with no network and no access to the host's files). At startup the
server logs `create_word is unavailable: …` when either is missing, and the tool
then tells the user that Word creation is not set up. The same systemd
requirements as PDF creation below apply.

# PDF creation (optional)

The agent's `create_pdf` tool typesets Markdown or HTML into a PDF with headless Chrome.
It needs two programs on the server:

- **bubblewrap** (`bwrap`; `apt install bubblewrap`) — Chrome is only ever run
  inside its sandbox, with no network and no access to the host's files.
- **chrome-headless-shell** — download the `chrome-headless-shell` build for
  your platform from [Chrome for Testing](https://googlechromelabs.github.io/chrome-for-testing/),
  unpack it (e.g. to `/opt/chrome-headless-shell`) and put the executable on the
  server's `PATH` (`ln -s /opt/chrome-headless-shell/chrome-headless-shell /usr/local/bin/`),
  or point `documents.pdf_chrome` at it. On Debian/Ubuntu it also needs
  `libatk1.0-0t64 libatk-bridge2.0-0t64 libxdamage1 libasound2t64 libatspi2.0-0t64`
  and a font package such as `fonts-dejavu`.

Nothing else is configured. At startup the server logs `create_pdf is
unavailable: …` when either program is missing; the tool then tells the user
that PDF creation is not set up. Chrome's own sandbox is disabled
(`--no-sandbox`) because AppArmor on current Ubuntu denies it; bubblewrap is the
boundary. A hardened systemd unit has to leave room for it, as
`docs/harlequin-server.service` does: no `RestrictNamespaces=`, `AF_NETLINK` in
`RestrictAddressFamilies=` (else "Failed to create NETLINK_ROUTE socket") and
`ProtectKernelTunables=no` (else "Can't mount proc").

# Running Docling (optional PDF/DOCX conversion)

PDF and DOCX uploads normally go through pure-Go extractors (PDFium via wasm for PDF; a
minimal DOCX reader). For higher-fidelity conversion — better handling of tables, multi-column
layout, and scanned/OCR'd pages — Harlequin can instead route these uploads through
[Docling](https://github.com/docling-project/docling), IBM's document-conversion toolkit, run
as a local HTTP service ([docling-serve](https://github.com/docling-project/docling-serve)).
This is entirely optional: if it's not configured, or the request fails, Harlequin falls back
to the built-in extractors automatically.

Install and run it (CPU-only; see the docling-serve docs for GPU images):

```sh
pip install "docling-serve[ui]"
docling-serve run
```

By default docling-serve listens on `http://127.0.0.1:5001` (its `/ui` path serves a small
web UI for ad-hoc testing). Point Harlequin at it in `server.yaml`:

```yaml
documents:
  docling:
    base_url: "http://127.0.0.1:5001"
    timeout: "5m"    # per-conversion bound; the built-in extractor takes over if this expires
```

Large or scanned PDFs can take a while to convert on CPU — Harlequin uses docling-serve's
async conversion endpoint and polls for completion, so slow conversions don't block the
request beyond the configured `timeout`.

**Scanned PDFs.** With `fast: true` (the default) docling skips OCR, so a PDF made of page
images yields no text. Harlequin then retries that file once with OCR on, so scans work
without any setting. Optionally, a vision model can do this OCR instead — better layout
(rows stay aligned) on photographed receipts, at a per-page cost, and the pages are sent to
that model's provider. Set `vision_model_for_ocr: true` at the top of `server.yaml` and give
the active model suite a `vision` model:

```yaml
vision_model_for_ocr: true
model_suites:
  opper:
    vision: {base_url: "https://api.opper.ai/v3/compat", model: "alibaba:eu/qwen3-vl-plus", api_key_env: "OPPER_API_KEY"}
```

The vision model reads each page that came out with (almost) no text — under 30 characters,
so a scan carrying a typed note, stamp or page number is still read — and its text replaces
that page's. If the vision model fails, docling's own OCR runs as the last fallback. At most
30 pages of a document are read, and only with docling as the converter.

### Legacy Office files (.doc, .xls, .xlsb, .ppt, .ods)

docling-serve needs LibreOffice to read these, and its container does not include it, so
Harlequin converts them itself: if `soffice` is on the server's `PATH`, an uploaded
`.doc`/`.xls`/`.xlsb`/`.ppt`/`.ods` is upgraded to `.docx`/`.xlsx`/`.pptx` by headless LibreOffice
and then ingested like any modern Office file (the original is kept as the downloadable
file). On Debian/Ubuntu:

```sh
sudo apt-get install --no-install-recommends libreoffice-core libreoffice-writer libreoffice-calc libreoffice-impress
```

Without LibreOffice these uploads are sent to the converter as-is, which fails unless it has
LibreOffice itself. Spreadsheets (`.xlsx`, `.xls`, `.ods`) are converted the same way: one
`## Sheet i of n: name` heading per sheet followed by its tables.

## xberg, an alternative document converter

[xberg](https://github.com/xberg-io/xberg) fills the same role as Docling — layout analysis,
table structure, OCR — with a Rust core instead of a Python service, which makes it
considerably lighter to run alongside local models. Harlequin speaks to its HTTP server, so
no cgo or native library is involved:

```sh
xberg serve --host 127.0.0.1 --port 8000
```

```yaml
documents:
  xberg:
    base_url: "http://127.0.0.1:8000"
    timeout: "5m"
    fast: true     # no OCR, no layout models; set false for OCR + layout-driven Markdown
```

Only one converter runs at a time: if both `xberg` and `docling` are configured, xberg wins
and the server logs that it ignored the other. Everything else is unchanged — the same
fallback to the built-in extractors on failure, and the same page mapping, so chunks from
PDFs keep their page citations.

Which one extracts your documents better is an empirical question, so decide it on your own
files before switching:

```sh
go run ./cmd/extracttest -both docs/*.pdf
```

That runs every configured converter over each file in both fast and full-quality modes and
reports timing, recovered structure, page-mapping validity, and how far the two disagree.
See `cmd/AGENTS.md`.
