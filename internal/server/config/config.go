// Package config loads and validates the Harlequin server configuration from a
// YAML file plus a .env file. Secrets live in environment variables and override
// any structural values from YAML.
package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ivoras/harlequin/internal/server/email"
	"github.com/ivoras/harlequin/internal/server/secrets"
	"github.com/joho/godotenv"
	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration that unmarshals from YAML strings like "2s" (or
// an empty string, which means zero).
type Duration time.Duration

// UnmarshalYAML parses a duration string.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	s := value.Value
	if s == "" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

// MarshalYAML writes the duration as server.yaml spells it ("30m"), so View
// shows that rather than nanoseconds.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Config is the full server configuration.
type Config struct {
	Server  ServerConfig `yaml:"server"`
	DataDir string       `yaml:"data_dir"`
	// DataRetentionDays deletes aged-out on-disk data — session trajectory logs
	// and transient per-user tmp dumps — older than this many days. Unset
	// defaults to 7; explicit 0 keeps data forever (disables the sweeps).
	DataRetentionDays *int `yaml:"data_retention_days"`
	// ModelSuite selects the active named bundle from ModelSuites. When set, the
	// suite's chat/aux/embed roles populate Providers, Routing, Embeddings, and
	// the WebFetch model — so a deployment switches its whole model lineup by
	// changing one name. When empty, the legacy top-level Providers/Routing/
	// Embeddings below are used as-is.
	ModelSuite string `yaml:"model_suite"`
	// VisionModelForOCR: OCR the PDF pages that have (almost) no text in
	// docling's fast mode with the suite's `vision` model instead of docling's
	// own OCR (which stays the fallback if the vision model fails). Default false.
	VisionModelForOCR   bool                    `yaml:"vision_model_for_ocr"`
	ModelSuites         map[string]ModelSuite   `yaml:"model_suites"`
	Providers           []ProviderConfig        `yaml:"-"` // built from the active model suite
	Routing             RoutingConfig           `yaml:"-"` // built from the active model suite
	AuxModel            string                  `yaml:"-"` // suite's aux model (WebFetch, titles, doc descriptions, memory judging); "" = use chat
	ChatReasoningEffort string                  `yaml:"-"` // chat model's reasoning_effort: a chat turn's effort until the user picks one
	Prices              map[string]Price        `yaml:"prices"`
	ContextWindows      map[string]int          `yaml:"context_windows"` // model id -> max input tokens
	ModelOptions        map[string]ModelOptions `yaml:"-"`               // model id -> request options, from the active model suite
	Embeddings          EmbeddingsConfig        `yaml:"-"`               // built from the active model suite
	Documents           DocumentsConfig         `yaml:"documents"`
	Agent               AgentConfig             `yaml:"agent"`
	Memory              MemoryConfig            `yaml:"memory"`
	Sessions            SessionsConfig          `yaml:"sessions"`
	MCP                 MCPConfig               `yaml:"mcp"`
	Auth                AuthConfig              `yaml:"auth"`
	Email               email.Config            `yaml:"email"`
	Telegram            TelegramConfig          `yaml:"telegram"`
	WebSearch           WebSearchConfig         `yaml:"web_search"`

	// Secrets, populated from the environment (not YAML).
	JWTSecret string `yaml:"-"`
	DBPath    string `yaml:"-"`
	// SecretKey is the 32-byte AES master key for encrypting credentials at
	// rest (MCP header secrets and OAuth tokens), decoded from the base64
	// HARLEQUIN_SECRET_KEY env var. Nil when unset; features needing it fail closed.
	SecretKey []byte `yaml:"-"`
	// ZyteAPIKey enables the Zyte API fallback for WebFetch (and the sandbox
	// fetch()), from the ZYTE_API_KEY env var. Empty disables it.
	ZyteAPIKey string `yaml:"-"`
}

// WebSearchConfig configures the agent's WebSearch tool (Brave Search API).
// The key is read from the env var named by APIKeyEnv (default BRAVE_API_KEY,
// like the other *_env secrets); an empty key disables the tool entirely (it
// is not offered to the model). APIBase overrides the API host (tests).
type WebSearchConfig struct {
	APIKeyEnv string `yaml:"api_key_env"`
	APIBase   string `yaml:"api_base"`

	// APIKey is resolved from APIKeyEnv at load time.
	APIKey string `yaml:"-"`
}

// TelegramConfig configures the Telegram bot: the chat surface and notification
// delivery. The bot token is read from the env var named by BotTokenEnv (like a
// provider api key); empty disables Telegram. APIBase overrides the Bot API
// host (tests).
type TelegramConfig struct {
	BotTokenEnv string `yaml:"bot_token_env"`
	APIBase     string `yaml:"api_base"`

	// BotToken is resolved from BotTokenEnv at load time.
	BotToken string `yaml:"-"`
}

// AuthConfig controls authentication-related policy.
type AuthConfig struct {
	// AllowRegistration enables the public self-registration endpoints
	// (/auth/register + /auth/verify). Pointer so an omitted key defaults to
	// enabled; set false to require owner-created accounts only.
	AllowRegistration *bool `yaml:"allow_registration"`
	// UserDirectory enables GET /users/directory (all accounts' id + email,
	// readable by any authenticated user — powers invite autocomplete). Pointer
	// so an omitted key defaults to enabled; set false if org email addresses
	// should not be enumerable by regular users.
	UserDirectory *bool `yaml:"user_directory"`
}

// UserDirectoryValue reports whether the user directory endpoint is enabled
// (default true).
func (a AuthConfig) UserDirectoryValue() bool {
	return a.UserDirectory == nil || *a.UserDirectory
}

// AllowRegistrationValue reports whether self-registration is enabled (default true).
func (a AuthConfig) AllowRegistrationValue() bool {
	return a.AllowRegistration == nil || *a.AllowRegistration
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Addr string `yaml:"addr"`
	// OrgName is the organisation name shown next to the brand in the web UI
	// (default "Unnamed").
	OrgName string `yaml:"org_name"`
	// OrgDescription is a sentence or two about the organisation, in whatever
	// language its documents use. Given to the vision OCR model as context
	// (names, language); empty = none.
	OrgDescription string `yaml:"org_description"`
	// OrgSystemPrompt is appended to the system prompt of every LLM call
	// (chat, aux, delegated, extraction); empty = none.
	OrgSystemPrompt string `yaml:"org_system_prompt"`
	// OrgLanguage is the organisation's main language as a BCP 47 / ISO 639
	// code ("en", "hr", ...). Default "en".
	OrgLanguage string `yaml:"org_language"`
	// OrgLLMMarkupPercent raises every LLM cost the API shows to users by this
	// percentage (5 = +5%). Applied only on the way out; recorded costs are
	// untouched. Default 0; must not be negative.
	OrgLLMMarkupPercent float64 `yaml:"org_llm_markup_percent"`
	// AdminsSeeAllProjects lets owner and admin accounts see and use every
	// project as if they were a member of it (nil = default true).
	AdminsSeeAllProjects *bool `yaml:"admins_see_all_projects"`
	// Web optionally serves the static browser SPA at / (same origin as the API).
	Web WebUIConfig `yaml:"web"`
}

// AdminsSeeAllProjectsValue reports whether owners/admins see every project (default true).
func (s ServerConfig) AdminsSeeAllProjectsValue() bool {
	return s.AdminsSeeAllProjects == nil || *s.AdminsSeeAllProjects
}

// WebUIConfig controls serving the static web UI from the server.
type WebUIConfig struct {
	// Dir is the filesystem path to the built SPA (e.g. "./web/dist"). Empty
	// disables serving (e.g. when nginx serves the static files instead).
	Dir string `yaml:"dir"`
}

// ModelSuite is a named bundle of the three model roles a deployment runs: the
// chat model that drives conversation, a small aux model for delegate work
// (WebFetch/WebFetchDOM analysis, titles, document descriptions, memory
// judging), and the embedding model. Selecting a suite
// (Config.ModelSuite) swaps all three — endpoints, models, keys, and params — at
// once. See resolveModelSuite for how it expands into providers/embeddings.
type ModelSuite struct {
	Chat  ModelSpec `yaml:"chat"`
	Aux   ModelSpec `yaml:"aux"`
	Embed ModelSpec `yaml:"embed"`
	// Vision is an image-capable model for OCR of scanned PDFs, used only when
	// the top-level vision_model_for_ocr is true. Omitted = no vision OCR.
	Vision ModelSpec `yaml:"vision"`
}

// ModelSpec configures one model role within a ModelSuite. The embed-only fields
// (Dim/QueryPrefix/DocPrefix) are ignored for chat/aux; ReturnProgress/
// ContextWindow/Temperature are ignored for embed.
type ModelSpec struct {
	BaseURL        string   `yaml:"base_url"`
	Model          string   `yaml:"model"`
	APIKeyEnv      string   `yaml:"api_key_env"`
	ContextWindow  int      `yaml:"context_window"`
	ReturnProgress bool     `yaml:"return_progress"`
	Temperature    *float64 `yaml:"temperature"`
	// Local marks a model served on this machine (llama.cpp): background LLM work
	// then waits for live turns instead of running alongside them.
	Local bool `yaml:"local"`
	// Vision (chat role): the model accepts image input. Default: true for
	// hosted models, false for Local ones (text-only llama.cpp setups).
	Vision *bool `yaml:"vision"`
	// Price is the model's cost, for usage accounting (a top-level `prices:` entry
	// for the same model overrides it).
	Price *Price `yaml:"price"`
	// Fallback* (chat role): a model on the same endpoint tried when this one is
	// unreachable after retries. Its context window is checked before use (a
	// longer conversation is not sent to it).
	FallbackModel         string `yaml:"fallback_model"`
	FallbackContextWindow int    `yaml:"fallback_context_window"`
	FallbackPrice         *Price `yaml:"fallback_price"`
	// ReasoningEffort is sent to the model as reasoning_effort ("low", "high",
	// "max", …; what a model accepts varies). Empty = not sent (the model's
	// default).
	ReasoningEffort string `yaml:"reasoning_effort"`
	// PassReasoning sends the model's earlier reasoning back with the history
	// (reasoning_content on assistant messages). Default true; DeepSeek V4
	// needs it in tool-calling conversations. Set false for a model whose API
	// rejects the field.
	PassReasoning *bool `yaml:"pass_reasoning"`
	// PassSignatures sends tool calls' provider data (extra_content, e.g.
	// Gemini's thought signatures) back with the history. Default true; Gemini
	// reasons better across tool steps with it. Set false for a model whose API
	// rejects the field.
	PassSignatures *bool `yaml:"pass_signatures"`
	// The same three for the fallback model (chat role).
	FallbackReasoningEffort string `yaml:"fallback_reasoning_effort"`
	FallbackPassReasoning   *bool  `yaml:"fallback_pass_reasoning"`
	FallbackPassSignatures  *bool  `yaml:"fallback_pass_signatures"`
	// Tools (aux role only) offers the WebFetch analysis model tools to follow
	// links / compute. Default enabled; set false for a small aux that answers
	// purely from the fetched content (extraction-only). See WebFetchConfig.Tools.
	Tools *bool `yaml:"tools"`
	// Embedding-model conventions (embed role only).
	Dim         int    `yaml:"dim"`
	QueryPrefix string `yaml:"query_prefix"`
	DocPrefix   string `yaml:"doc_prefix"`
}

// ProviderConfig describes one chat LLM provider.
type ProviderConfig struct {
	Name          string `yaml:"name"`
	BaseURL       string `yaml:"base_url"`
	Model         string `yaml:"model"`
	APIKeyEnv     string `yaml:"api_key_env"`
	ContextWindow int    `yaml:"context_window"` // max input tokens for this provider's model
	// ReturnProgress asks the provider for live prompt-processing progress
	// (llama.cpp's `return_progress`: streamed `prompt_progress` events before the
	// first token). Only enable for llama.cpp servers; other backends may reject
	// the unknown request field.
	ReturnProgress bool `yaml:"return_progress"`
	// Local: served on this machine (see ModelSpec.Local).
	Local bool `yaml:"-"`

	// APIKey is resolved from APIKeyEnv at load time.
	APIKey string `yaml:"-"`
}

// RoutingConfig controls provider selection and fallback.
type RoutingConfig struct {
	DefaultProvider string            `yaml:"default_provider"`
	FallbackOrder   []string          `yaml:"fallback_order"`
	ModelRules      map[string]string `yaml:"model_rules"`
	// FallbackModel is tried (on the default provider) when the primary model is
	// unreachable after retries — e.g. a different model on the same gateway.
	// Add its context_windows and prices entries. Empty = no model fallback.
	FallbackModel string `yaml:"fallback_model"`
}

// ModelOptions are a model's request settings (see ModelSpec.ReasoningEffort
// PassReasoning, PassSignatures).
type ModelOptions struct {
	ReasoningEffort string
	PassReasoning   bool
	PassSignatures  bool
}

// Price is the per-1K-token cost for a model.
type Price struct {
	PromptPer1K     float64 `yaml:"prompt_per_1k"`
	CompletionPer1K float64 `yaml:"completion_per_1k"`
}

// EmbeddingsConfig is the dedicated embeddings provider.
type EmbeddingsConfig struct {
	BaseURL   string `yaml:"base_url"`
	Model     string `yaml:"model"`
	Dim       int    `yaml:"dim"`
	APIKeyEnv string `yaml:"api_key_env"`
	// Prompt conventions of the embedding model. Asymmetric retrieval models
	// prepend an instruction to queries (and sometimes a tag to documents);
	// e.g. snowflake-arctic-embed wants query_prefix "query: " and no doc
	// prefix. Leave both empty for symmetric models (raw text both sides).
	QueryPrefix string `yaml:"query_prefix"`
	DocPrefix   string `yaml:"doc_prefix"`
	// Local: the embed model is served on this machine (from the model suite).
	Local bool `yaml:"-"`

	APIKey string `yaml:"-"`
}

// DocumentsConfig selects the document chunker for RAG ingestion.
type DocumentsConfig struct {
	// Chunker is "overlap" (mechanical rune windows, the default) or "semadj"
	// (adjacent-sentence semantic chunking).
	Chunker string `yaml:"chunker"`
	// SemAdjGate is the adjacent-sentence cosine-distance cut threshold for
	// "semadj" (model-specific; snowflake-arctic ~0.43). Ignored otherwise.
	SemAdjGate float64 `yaml:"semadj_gate"`
	// MaxChunkRunes caps a chunk so it fits the embedding server's physical
	// batch. Must stay under the embedding server's ubatch token limit.
	MaxChunkRunes int `yaml:"max_chunk_runes"`
	// MinSentences avoids singleton chunks under "semadj".
	MinSentences int `yaml:"min_sentences"`
	// EmbedConcurrency is how many embedding requests an ingestion keeps in
	// flight. 0 = automatic: 10 for a hosted embed model, 1 for a `local: true`
	// one (a single local server gains nothing from parallel requests).
	EmbedConcurrency int `yaml:"embed_concurrency"`
	// FTS5Weight is the RRF weight of the FTS5 lexical arm in document search
	// (the dense arm is fixed at 1.0). >1 favours exact-token matches. Default 1.
	FTS5Weight float64 `yaml:"fts5_weight"`
	// FTS5ScoreGatePct gates the FTS5 arm: only the strongest FTS5 hits — those
	// at or above this score percentile per query — enter the fusion, so weak
	// lexical matches do not pollute paraphrase queries. 90 keeps the top decile;
	// 0 disables gating (keep all). Range 0-99.
	FTS5ScoreGatePct int `yaml:"fts5_score_gate_pct"`
	// PDFChrome is the headless Chrome executable the create_pdf tool prints
	// with (inside a bubblewrap sandbox). Empty = "chrome-headless-shell" on
	// PATH; when it is not installed the tool reports that PDF creation is
	// unavailable.
	PDFChrome string `yaml:"pdf_chrome"`
	// WordSoffice is the LibreOffice executable the create_word tool converts
	// with (inside a bubblewrap sandbox). Empty = "soffice" on PATH; when it is
	// not installed the tool reports that Word creation is unavailable.
	WordSoffice string `yaml:"word_soffice"`
	// Docling, when base_url is set, converts PDF/DOCX uploads to structured
	// Markdown via a docling-serve instance (layout analysis, tables, OCR). Any
	// failure falls back to the built-in pure-Go extractors.
	Docling DoclingConfig `yaml:"docling"`
	// Xberg is an alternative converter with the same role as Docling, backed by
	// an xberg server (https://github.com/xberg-io/xberg) instead of
	// docling-serve. When both are configured Xberg wins. Compare them on real
	// documents with cmd/extracttest before switching.
	Xberg XbergConfig `yaml:"xberg"`
}

// DoclingConfig points at an optional docling-serve document converter.
type DoclingConfig struct {
	BaseURL string `yaml:"base_url"` // e.g. "http://127.0.0.1:5001"; empty disables
	// Timeout bounds one conversion (default 5m — layout models are per-page).
	Timeout Duration `yaml:"timeout"`
	// Fast trades quality for speed: disables OCR and uses the dlparse_v2 PDF
	// backend (docling CLI --no-ocr --pdf-backend=dlparse_v2). Much faster on
	// digital-native PDFs; scanned/image pages extract nothing. Pointer so an
	// omitted key defaults to enabled; set false for full-quality conversion.
	Fast *bool `yaml:"fast"`
}

// FastValue reports whether fast conversion is enabled (default true).
func (d DoclingConfig) FastValue() bool {
	return d.Fast == nil || *d.Fast
}

// XbergConfig points at an optional xberg document converter.
type XbergConfig struct {
	BaseURL string `yaml:"base_url"` // e.g. "http://127.0.0.1:8000"; empty disables
	// Timeout bounds one conversion (default 5m — layout and OCR run per page).
	Timeout Duration `yaml:"timeout"`
	// Fast trades quality for speed: disables OCR and skips layout detection.
	// Much faster on digital-native documents; scanned pages extract nothing and
	// complex layouts lose structure. Pointer so an omitted key defaults to
	// enabled; set false for full-quality conversion.
	Fast *bool `yaml:"fast"`
}

// FastValue reports whether fast conversion is enabled (default true).
func (x XbergConfig) FastValue() bool {
	return x.Fast == nil || *x.Fast
}

// AgentConfig controls the agent loop and JS sandbox.
type AgentConfig struct {
	MaxSteps           int      `yaml:"max_steps"`
	Temperature        *float64 `yaml:"temperature"` // chat LLM sampling; default 0.2
	SkillRenderTimeout Duration `yaml:"skill_render_timeout"`
	JSToolTimeout      Duration `yaml:"js_tool_timeout"`
	JSOutputCap        int      `yaml:"js_output_cap"`
	// JSFetchAllowlist restricts the legacy GET-only fetch() to these hosts. When
	// WebFetch is enabled the sandbox fetch() instead routes through the web
	// fetcher (any public host, SSRF-guarded) and this list is ignored.
	JSFetchAllowlist []string `yaml:"js_fetch_allowlist"`
	// WebFetch enables/configures the WebFetch tool (fetch a URL, convert to
	// Markdown, analyse with a small model).
	WebFetch WebFetchConfig `yaml:"web_fetch"`
	// ReportTiming shows per-turn model operation timing (PP/TG/clock) in chat.
	ReportTiming bool `yaml:"report_timing"`
	// SkillToolsUpfront offers every visible skill's own tools on every turn.
	// Default false: a skill's tools are offered once the session has loaded it.
	SkillToolsUpfront bool `yaml:"skill_tools_upfront"`
	// AutoTitle controls the background task that titles idle, generically-named
	// sessions using the default LLM.
	AutoTitle AutoTitleConfig `yaml:"auto_title"`
	// Compaction keeps long agent turns from resending an ever-growing prompt.
	Compaction CompactionConfig `yaml:"compaction"`
}

// CompactionConfig controls context compaction: past ThresholdTokens the
// oldest large tool results are replaced with short stubs, then earlier turns'
// reasoning and long tool-call arguments are trimmed (see
// agent.compactHistory). The threshold is separate from the model's window
// because with a 1M window "near the limit" is far too late: every call
// resends the prompt, and a cache miss on a 600k prompt costs real money.
type CompactionConfig struct {
	// Enabled defaults to true when omitted.
	Enabled *bool `yaml:"enabled"`
	// ThresholdTokens is the request size that triggers compaction (default 150000).
	ThresholdTokens int `yaml:"threshold_tokens"`
	// SummarizationEnabled (default true) lets the aux model summarise the
	// oldest turns when, after stubbing and trimming, a request is still over
	// 80% of the chat model's window.
	SummarizationEnabled *bool `yaml:"summarization_enabled"`
	// KeepToolResults is how many of the newest tool results stay intact (default 8).
	KeepToolResults int `yaml:"keep_tool_results"`
	// TurnsToKeep is how many of the newest turns (the current one included)
	// keep their reasoning and tool-call arguments whole (default 2, at least 1).
	TurnsToKeep int `yaml:"keep_turns"`
}

// Threshold returns the trigger size in tokens, 0 when compaction is disabled.
func (c CompactionConfig) Threshold() int {
	if c.Enabled != nil && !*c.Enabled {
		return 0
	}
	if c.ThresholdTokens > 0 {
		return c.ThresholdTokens
	}
	return 150000
}

// Keep returns how many newest tool results are never elided.
func (c CompactionConfig) Keep() int {
	if c.KeepToolResults > 0 {
		return c.KeepToolResults
	}
	return 8
}

// Summarization reports whether summarization is on (off too when compaction
// as a whole is disabled).
func (c CompactionConfig) Summarization() bool {
	return (c.Enabled == nil || *c.Enabled) && (c.SummarizationEnabled == nil || *c.SummarizationEnabled)
}

// KeepTurns returns how many newest turns are never trimmed.
func (c CompactionConfig) KeepTurns() int {
	if c.TurnsToKeep > 0 {
		return c.TurnsToKeep
	}
	return 2
}

// AutoTitleConfig controls the background session auto-titler.
type AutoTitleConfig struct {
	// Enabled turns the auto-titler on (default true when omitted).
	Enabled *bool `yaml:"enabled"`
}

// EnabledValue reports whether the auto-titler runs (default true).
func (a AutoTitleConfig) EnabledValue() bool {
	return a.Enabled == nil || *a.Enabled
}

// WebFetchConfig controls the WebFetch tool.
type WebFetchConfig struct {
	// Enabled exposes the WebFetch tool to the model. Pointer so an omitted
	// config key defaults to enabled (see EnabledValue); set false to disable.
	Enabled *bool `yaml:"enabled"`
	// Model is the small, fast model used to analyse fetched content. Empty uses
	// the provider's default model.
	Model string `yaml:"model"`
	// Temperature for the content-analysis call. Low for consistent extraction;
	// pointer so an omitted key defaults via TemperatureValue (0.1).
	Temperature *float64 `yaml:"temperature"`
	// Tools offers the analysis model WebFetch/WebFetchDOM/calculator (follow
	// links, compute). Pointer so an omitted key defaults to enabled; set false
	// for a small aux model that gets distracted into spurious tool calls, so it
	// answers purely from the fetched content (extraction-only).
	Tools *bool `yaml:"tools"`
	// AllowPrivate permits fetching loopback/private/link-local addresses. Off by
	// default as an SSRF guard.
	AllowPrivate bool `yaml:"allow_private"`
}

// ToolsEnabledValue reports whether the WebFetch analysis model gets tools
// (default true).
func (w WebFetchConfig) ToolsEnabledValue() bool {
	return w.Tools == nil || *w.Tools
}

// EnabledValue reports whether the WebFetch tool is exposed (default true).
func (w WebFetchConfig) EnabledValue() bool {
	return w.Enabled == nil || *w.Enabled
}

// TemperatureValue returns the content-analysis sampling temperature (default 0.1).
func (w WebFetchConfig) TemperatureValue() float64 {
	if w.Temperature != nil {
		return *w.Temperature
	}
	return 0.1
}

// TemperatureValue returns the configured chat temperature (default 0.2).
func (a AgentConfig) TemperatureValue() float64 {
	if a.Temperature != nil {
		return *a.Temperature
	}
	return 0.2
}

// MemoryConfig controls memory behaviour.
type MemoryConfig struct {
	AutoExtract        bool     `yaml:"auto_extract"`
	DefaultTTL         Duration `yaml:"default_ttl"`
	ConflictCheck      *bool    `yaml:"conflict_check"` // default true when unset
	ConflictCandidates int      `yaml:"conflict_candidates"`
	// SlotSearchWeight is the RRF weight of the slot-key leg in memory search
	// (0 disables it). Default 1.0. See docs/memory_experiment_key_slots.md.
	SlotSearchWeight *float64 `yaml:"slot_search_weight"`
	// FTSWeight is the RRF weight of the FTS lexical leg (default 1.0).
	FTSWeight *float64 `yaml:"fts_weight"`
	// VectorWeight is the RRF weight of the content-vector leg (default 1.0).
	VectorWeight *float64 `yaml:"vector_weight"`
	// ExtractFromDocuments runs memory extraction over the text of an imported
	// document (in addition to indexing it for RAG), so uploads distill durable
	// facts. Pointer so an omitted key defaults to enabled; set false to make
	// document import RAG-only.
	ExtractFromDocuments *bool `yaml:"extract_from_documents"`
	// SearchMaxDistance drops vector/slot search candidates whose cosine distance
	// to the query exceeds this, so an unrelated query returns few/no results
	// instead of padding to the limit. Range [0,2]; default 0.2. 0 disables the
	// cutoff (the FTS leg is unaffected — it only matches real token hits).
	SearchMaxDistance *float64 `yaml:"search_max_distance"`
}

// ConflictCheckEnabled reports whether post-write conflict detection runs.
func (m MemoryConfig) ConflictCheckEnabled() bool {
	if m.ConflictCheck != nil {
		return *m.ConflictCheck
	}
	return true
}

// SlotSearchWeightValue returns the slot-key search-leg weight (default 1.0).
func (m MemoryConfig) SlotSearchWeightValue() float64 {
	if m.SlotSearchWeight != nil {
		return *m.SlotSearchWeight
	}
	return 1.0
}

// FTSWeightValue returns the FTS search-leg RRF weight (default 1.0).
func (m MemoryConfig) FTSWeightValue() float64 {
	if m.FTSWeight != nil {
		return *m.FTSWeight
	}
	return 1.0
}

// VectorWeightValue returns the content-vector search-leg RRF weight (default 1.0).
func (m MemoryConfig) VectorWeightValue() float64 {
	if m.VectorWeight != nil {
		return *m.VectorWeight
	}
	return 1.0
}

// ExtractFromDocumentsEnabled reports whether imported documents also feed memory
// extraction (default true).
func (m MemoryConfig) ExtractFromDocumentsEnabled() bool {
	return m.ExtractFromDocuments == nil || *m.ExtractFromDocuments
}

// SearchMaxDistanceValue returns the cosine-distance cutoff for vector/slot
// search candidates (default 0.2; 0 disables it).
func (m MemoryConfig) SearchMaxDistanceValue() float64 {
	if m.SearchMaxDistance != nil {
		return *m.SearchMaxDistance
	}
	return 0.2
}

// SessionsConfig controls JSONL trajectory (session) logging and the lifetime of
// live (server-side) sessions.
type SessionsConfig struct {
	// Enabled turns trajectory JSONL logging on (default true when omitted).
	Enabled   *bool    `yaml:"enabled"`
	Dir       string   `yaml:"dir"`
	LogTokens bool     `yaml:"log_tokens"`
	Redact    []string `yaml:"redact"`
	// IdleTimeout is how long a live session goroutine may sit with no connected
	// client and no running turn before it exits. Default 30m.
	IdleTimeout Duration `yaml:"idle_timeout"`
}

// IdleTimeoutValue returns the live-session idle timeout (default 30m).
func (s SessionsConfig) IdleTimeoutValue() time.Duration {
	if s.IdleTimeout.D() <= 0 {
		return 30 * time.Minute
	}
	return s.IdleTimeout.D()
}

// EnabledValue reports whether trajectory logs are written (default true).
func (s SessionsConfig) EnabledValue() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// DataRetentionDaysValue returns how long to keep aged-out on-disk data — session
// logs and per-user tmp dumps (default 7; 0 = forever).
func (c Config) DataRetentionDaysValue() int {
	if c.DataRetentionDays == nil {
		return 7
	}
	return *c.DataRetentionDays
}

// MCPConfig controls the MCP (Model Context Protocol) client: whether external
// MCP servers may be registered and used as tool sources, and connection tuning.
type MCPConfig struct {
	// Enabled turns the MCP client on. Default false.
	Enabled bool `yaml:"enabled"`
	// AllowUserServers lets ordinary users register their own (user-scope) MCP
	// servers. Shared-scope servers are always admin-only. Default true.
	AllowUserServers *bool `yaml:"allow_user_servers"`
	// SessionIdle closes an idle pooled MCP session after this duration (default 5m).
	SessionIdle Duration `yaml:"session_idle"`
	// ToolsCacheTTL caches a server's tools/list for this long (default 5m).
	ToolsCacheTTL Duration `yaml:"tools_cache_ttl"`
	// OAuthCallbackBaseURL is the externally reachable base URL of this server,
	// used to build the OAuth redirect URI (e.g. "https://harlequin.example.com").
	// Optional: when empty, the URL the user reached the server through
	// (honouring X-Forwarded-Proto/Host) is used.
	OAuthCallbackBaseURL string `yaml:"oauth_callback_base_url"`
}

// AllowUserServersValue reports whether users may register user-scope servers (default true).
func (m MCPConfig) AllowUserServersValue() bool {
	if m.AllowUserServers == nil {
		return true
	}
	return *m.AllowUserServers
}

// SessionIdleValue returns the idle session timeout (default 5m).
func (m MCPConfig) SessionIdleValue() time.Duration {
	if m.SessionIdle.D() <= 0 {
		return 5 * time.Minute
	}
	return m.SessionIdle.D()
}

// ToolsCacheTTLValue returns the tools/list cache TTL (default 5m).
func (m MCPConfig) ToolsCacheTTLValue() time.Duration {
	if m.ToolsCacheTTL.D() <= 0 {
		return 5 * time.Minute
	}
	return m.ToolsCacheTTL.D()
}

// Load reads the YAML config at path, loads .env (if present), resolves secrets,
// applies defaults, and validates.
func Load(path string) (*Config, error) {
	// Load .env first so env vars are available. Ignore "not found".
	_ = godotenv.Load()

	cfg := &Config{}
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		if err := yaml.Unmarshal(raw, cfg); err != nil {
			return nil, fmt.Errorf("parse config: %w", err)
		}
		var legacy map[string]any
		if yaml.Unmarshal(raw, &legacy) == nil {
			for _, k := range []string{"providers", "routing", "embeddings"} {
				if _, ok := legacy[k]; ok {
					return nil, fmt.Errorf("config: top-level %q is no longer supported; define the chat/aux/embed models in model_suites and select one with model_suite", k)
				}
			}
		}
		if err := rejectInlineSecrets(raw); err != nil {
			return nil, err
		}
	}

	if err := cfg.resolveModelSuite(); err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	cfg.resolveSecrets()

	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// resolveModelSuite expands the active named model suite into the provider,
// routing, embeddings, and web-fetch settings the rest of the server consumes,
// so the runtime wiring is identical whether a suite or the legacy explicit form
// is used. No-op when ModelSuite is empty (legacy path). The chat role becomes
// the default provider; a distinct aux role becomes a second provider that the
// WebFetch model routes to (an aux identical to chat — same endpoint+model, e.g.
// one hosted model serving both — just reuses the chat provider).
func (c *Config) resolveModelSuite() error {
	if c.ModelSuite == "" {
		return nil
	}
	suite, ok := c.ModelSuites[c.ModelSuite]
	if !ok {
		return fmt.Errorf("model_suite %q is not defined in model_suites", c.ModelSuite)
	}
	chat := suite.Chat
	if chat.BaseURL == "" || chat.Model == "" {
		return fmt.Errorf("model_suite %q: chat needs base_url and model", c.ModelSuite)
	}
	if suite.Embed.BaseURL == "" || suite.Embed.Model == "" {
		return fmt.Errorf("model_suite %q: embed needs base_url and model", c.ModelSuite)
	}

	providers := []ProviderConfig{{
		Name: "chat", BaseURL: chat.BaseURL, Model: chat.Model, APIKeyEnv: chat.APIKeyEnv,
		ContextWindow: chat.ContextWindow, ReturnProgress: chat.ReturnProgress, Local: chat.Local,
	}}
	rules := map[string]string{}
	webFetchModel := "" // empty => WebFetch uses the default (chat) provider/model

	aux := suite.Aux
	if aux.BaseURL != "" && aux.Model != "" && (aux.BaseURL != chat.BaseURL || aux.Model != chat.Model) {
		providers = append(providers, ProviderConfig{
			Name: "aux", BaseURL: aux.BaseURL, Model: aux.Model, APIKeyEnv: aux.APIKeyEnv,
			ContextWindow: aux.ContextWindow, ReturnProgress: aux.ReturnProgress, Local: aux.Local,
		})
		rules[aux.Model] = "aux"
		webFetchModel = aux.Model
	}

	vis := suite.Vision
	if c.VisionModelForOCR {
		if vis.BaseURL == "" || vis.Model == "" {
			return fmt.Errorf("vision_model_for_ocr is true but model_suite %q has no vision model (base_url and model)", c.ModelSuite)
		}
		providers = append(providers, ProviderConfig{
			Name: "vision", BaseURL: vis.BaseURL, Model: vis.Model, APIKeyEnv: vis.APIKeyEnv,
			ContextWindow: vis.ContextWindow, Local: vis.Local,
		})
		rules[vis.Model] = "vision"
	}

	c.Providers = providers
	c.Routing = RoutingConfig{DefaultProvider: "chat", FallbackOrder: []string{"chat"}, ModelRules: rules, FallbackModel: chat.FallbackModel}

	// Per-model prices and context windows live next to the model; explicit
	// top-level `prices:` / `context_windows:` entries win.
	if c.Prices == nil {
		c.Prices = map[string]Price{}
	}
	if c.ContextWindows == nil {
		c.ContextWindows = map[string]int{}
	}
	for _, m := range []struct {
		model string
		price *Price
		ctx   int
	}{
		{chat.Model, chat.Price, chat.ContextWindow},
		{aux.Model, aux.Price, aux.ContextWindow},
		{vis.Model, vis.Price, vis.ContextWindow},
		{suite.Embed.Model, suite.Embed.Price, 0},
		{chat.FallbackModel, chat.FallbackPrice, chat.FallbackContextWindow},
	} {
		if m.model == "" {
			continue
		}
		if _, ok := c.Prices[m.model]; !ok && m.price != nil {
			c.Prices[m.model] = *m.price
		}
		if _, ok := c.ContextWindows[m.model]; !ok && m.ctx > 0 {
			c.ContextWindows[m.model] = m.ctx
		}
	}
	c.ModelOptions = map[string]ModelOptions{}
	for _, m := range []struct {
		model, effort string
		pass, sigs    *bool
	}{
		{chat.Model, chat.ReasoningEffort, chat.PassReasoning, chat.PassSignatures},
		{aux.Model, aux.ReasoningEffort, aux.PassReasoning, aux.PassSignatures},
		{vis.Model, vis.ReasoningEffort, vis.PassReasoning, vis.PassSignatures},
		{chat.FallbackModel, chat.FallbackReasoningEffort, chat.FallbackPassReasoning, chat.FallbackPassSignatures},
	} {
		if _, ok := c.ModelOptions[m.model]; m.model != "" && !ok {
			c.ModelOptions[m.model] = ModelOptions{ReasoningEffort: m.effort,
				PassReasoning: m.pass == nil || *m.pass, PassSignatures: m.sigs == nil || *m.sigs}
		}
	}

	c.Embeddings.BaseURL = suite.Embed.BaseURL
	c.Embeddings.Model = suite.Embed.Model
	c.Embeddings.APIKeyEnv = suite.Embed.APIKeyEnv
	if suite.Embed.Dim > 0 {
		c.Embeddings.Dim = suite.Embed.Dim
	}
	c.Embeddings.QueryPrefix = suite.Embed.QueryPrefix
	c.Embeddings.DocPrefix = suite.Embed.DocPrefix
	c.Embeddings.Local = suite.Embed.Local

	c.Agent.WebFetch.Model = webFetchModel
	c.AuxModel = webFetchModel
	c.ChatReasoningEffort = chat.ReasoningEffort
	if chat.Temperature != nil {
		c.Agent.Temperature = chat.Temperature
	}
	if aux.Temperature != nil {
		c.Agent.WebFetch.Temperature = aux.Temperature
	}
	if aux.Tools != nil {
		c.Agent.WebFetch.Tools = aux.Tools
	}
	return nil
}

func (c *Config) applyDefaults() {
	if strings.TrimSpace(c.Server.OrgName) == "" {
		c.Server.OrgName = "Unnamed"
	}
	if c.Server.OrgLanguage = strings.TrimSpace(c.Server.OrgLanguage); c.Server.OrgLanguage == "" {
		c.Server.OrgLanguage = "en"
	}
	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	if c.Agent.MaxSteps == 0 {
		c.Agent.MaxSteps = 8
	}
	if c.Agent.SkillRenderTimeout == 0 {
		c.Agent.SkillRenderTimeout = Duration(2 * time.Second)
	}
	if c.Agent.JSToolTimeout == 0 {
		c.Agent.JSToolTimeout = Duration(10 * time.Second)
	}
	if c.Agent.JSOutputCap == 0 {
		c.Agent.JSOutputCap = 64 * 1024
	}
	if c.Embeddings.Dim == 0 {
		c.Embeddings.Dim = 1536
	}
	if c.Sessions.Dir == "" {
		c.Sessions.Dir = filepath.Join(c.DataDir, "sessions")
	}
	if c.Memory.ConflictCandidates == 0 {
		c.Memory.ConflictCandidates = 8
	}
}

func (c *Config) resolveSecrets() {
	c.JWTSecret = os.Getenv("JWT_SECRET")
	c.ZyteAPIKey = os.Getenv("ZYTE_API_KEY")

	c.DBPath = os.Getenv("HARLEQUIN_DB_PATH")
	if c.DBPath == "" {
		c.DBPath = filepath.Join(c.DataDir, "harlequin.db")
	}

	if s := os.Getenv("HARLEQUIN_SECRET_KEY"); s != "" {
		if key, err := secrets.DecodeKey(s); err == nil {
			c.SecretKey = key
		} else {
			log.Printf("config: ignoring invalid HARLEQUIN_SECRET_KEY: %v", err)
		}
	}

	for i := range c.Providers {
		if env := c.Providers[i].APIKeyEnv; env != "" {
			c.Providers[i].APIKey = os.Getenv(env)
		}
		// Fall back to the generic LLM_API_KEY if none specified.
		if c.Providers[i].APIKey == "" {
			c.Providers[i].APIKey = os.Getenv("LLM_API_KEY")
		}
	}

	if env := c.Embeddings.APIKeyEnv; env != "" {
		c.Embeddings.APIKey = os.Getenv(env)
	}
	if c.Embeddings.APIKey == "" {
		c.Embeddings.APIKey = os.Getenv("EMBED_API_KEY")
	}

	if env := c.Email.PasswordEnv; env != "" {
		c.Email.Password = os.Getenv(env)
	}

	if env := c.WebSearch.APIKeyEnv; env != "" {
		c.WebSearch.APIKey = os.Getenv(env)
	}
	if c.WebSearch.APIKey == "" {
		c.WebSearch.APIKey = os.Getenv("BRAVE_API_KEY")
	}

	if env := c.Telegram.BotTokenEnv; env != "" {
		c.Telegram.BotToken = os.Getenv(env)
	}
}

// UnpricedModels lists the hosted models this config calls that have no entry in
// Prices. Their cost is recorded as 0 unless the provider reports one, so the
// usage totals silently under-count; the server warns about them at startup.
// Local models (no per-token cost) are skipped.
func (c *Config) UnpricedModels() []string {
	var out []string
	seen := map[string]bool{}
	add := func(model string, local bool) {
		if model == "" || local || seen[model] {
			return
		}
		seen[model] = true
		if _, ok := c.Prices[model]; !ok {
			out = append(out, model)
		}
	}
	chatLocal := false
	for _, p := range c.Providers {
		add(p.Model, p.Local)
		if p.Name == c.Routing.DefaultProvider {
			chatLocal = p.Local
		}
	}
	add(c.Routing.FallbackModel, chatLocal)
	add(c.Embeddings.Model, c.Embeddings.Local)
	sort.Strings(out)
	return out
}

func (c *Config) validate() error {
	if m := c.Server.OrgLLMMarkupPercent; m < 0 || m > 1000 || m != m {
		return fmt.Errorf("server.org_llm_markup_percent must be between 0 and 1000, got %v", m)
	}
	if c.JWTSecret == "" {
		return fmt.Errorf("JWT_SECRET must be set (in .env or environment)")
	}
	if c.ModelSuite == "" {
		return fmt.Errorf("model_suite must name an entry of model_suites")
	}
	for _, p := range c.Providers {
		if p.Name == "" || p.BaseURL == "" || p.Model == "" {
			return fmt.Errorf("provider %q is missing name/base_url/model", p.Name)
		}
	}
	if c.Embeddings.BaseURL == "" || c.Embeddings.Model == "" {
		return fmt.Errorf("embeddings base_url and model must be set")
	}
	return nil
}

// SessionsDir returns the resolved sessions directory.
func (c *Config) SessionsDir() string {
	if c.Sessions.Dir != "" {
		return c.Sessions.Dir
	}
	return filepath.Join(c.DataDir, "sessions")
}

// HatsDir returns the legacy on-disk hats directory, now only read by the
// one-time import into the shared database.
func (c *Config) HatsDir() string {
	return filepath.Join(c.DataDir, "hats")
}

// ProviderByName returns the provider config with the given name, or nil.
func (c *Config) ProviderByName(name string) *ProviderConfig {
	for i := range c.Providers {
		if c.Providers[i].Name == name {
			return &c.Providers[i]
		}
	}
	return nil
}

// OCRVisionModel is the model that OCRs scanned PDFs, or "" when
// vision_model_for_ocr is off.
func (c *Config) OCRVisionModel() string {
	if !c.VisionModelForOCR {
		return ""
	}
	return c.ModelSuites[c.ModelSuite].Vision.Model
}

// ChatVision reports whether the active chat model accepts images.
func (c *Config) ChatVision() bool {
	chat := c.ModelSuites[c.ModelSuite].Chat
	if chat.Vision != nil {
		return *chat.Vision
	}
	return !chat.Local
}

// DocEmbedConcurrency resolves Documents.EmbedConcurrency (see its doc).
func (c *Config) DocEmbedConcurrency() int {
	switch {
	case c.Documents.EmbedConcurrency > 0:
		return c.Documents.EmbedConcurrency
	case c.Embeddings.Local:
		return 1
	}
	return 10
}
