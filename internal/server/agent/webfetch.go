package agent

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/server/sessionlog"
	"github.com/ivoras/harlequin/internal/server/webfetch"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// webFetchDescription is the tool description advertised to the model.
const webFetchDescription = `
- Fetches a web page from a given URL and analyzes it with AI using a prompt.
- Input: a valid URL (auto-upgrades HTTP→HTTPS) and a prompt describing desired info.
- Fetches, converts HTML to markdown, summarizes large results.
- Returns the AI model’s response about the page content.
- If the answer is expected to be present LITERALLY on the page (a price, date, code, ID, amount), prefer WebFetchGrep — it greps the raw HTML with a regex and returns the exact matching text, with no AI in the loop.
- 15-minute cache for repeated URLs.
- Redirects: tool tells you if URL changed; call again with new URL.
- Pagination: if a listing spans multiple pages (next/"page 2" links), fetch each page and combine — don't answer from page 1 alone.
`

const (
	// webFetchDefaultPrompt is used when the caller passes an empty prompt.
	webFetchDefaultPrompt = "Extract raw facts from this scraped web page."
	// webFetchSystemPrompt is the simplified system prompt for the analysis call.
	// It leads with "answer directly from the content" because small analysis
	// models otherwise get distracted into spurious tool calls (re-fetching or
	// recomputing a value that is already on the page).
	webFetchSystemPrompt = "You extract information from scraped web pages. FIRST read the page content and check whether it already answers the question. If it does, reply with the answer immediately and do NOT call any tools. Only when the answer is NOT in the content should you follow a relevant link by calling WebFetch with that URL (prefer same-site links, be deliberate not exhaustive, and stop once you can answer). Never call the calculator to re-derive, invert, or restate a value that is already given on the page — return that value as-is; use the calculator only for arithmetic the question genuinely requires and that the page does not already provide. If neither the page nor the worthwhile links it points to contain the answer, say so plainly."
	// webFetchExtractPrompt is the system prompt for extraction-only mode (no
	// tools): the model must answer purely from the supplied content. Used when
	// WebFetchTools is off (recommended for small aux models).
	webFetchExtractPrompt = "You extract information from a scraped web page. Read the page content and answer the question directly and concisely using only what is in that content. Return values exactly as they appear — do not convert, invert, recompute, or reformat them. If the content does not contain the answer, say so plainly."
	// webFetchMaxDepth bounds nested WebFetch calls made by the analysis model.
	webFetchMaxDepth = 2
	// webFetchMaxSteps bounds the analysis tool-calling loop per fetch.
	webFetchMaxSteps = 4
	// webFetchMaxContent caps how much markdown is sent to the analysis model.
	webFetchMaxContent = 60000
)

// webFetchToolDef is the shared tool definition (advertised to both the main
// agent and the analysis model).
func webFetchToolDef() llm.Tool {
	return fnTool("WebFetch", webFetchDescription, map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url":    map[string]any{"type": "string", "format": "uri", "description": "The URL to fetch content from"},
			"prompt": map[string]any{"type": "string", "description": "The prompt to run on the fetched content"},
		},
		"required":             []string{"url", "prompt"},
		"additionalProperties": false,
	})
}

// withTruncatedNote appends a note to a tool result when the fetched page was
// cut at the fetcher's size cap, so the model knows what's past it is missing.
// Appended, not prepended: an "error:" result must keep its prefix.
func withTruncatedNote(out string, truncated bool) string {
	if !truncated {
		return out
	}
	return out + fmt.Sprintf("\n\n[Note: the page is larger than %d MiB and was cut off there; anything past that point is missing.]", webfetch.MaxBodyMiB)
}

// webFetchEntry registers the WebFetch tool when a fetcher is configured.
func (a *Agent) webFetchEntry() toolEntry {
	return toolEntry{
		def: webFetchToolDef(),
		handler: func(ctx context.Context, rc *runContext, args map[string]any) (string, error) {
			return a.webFetch(ctx, rc, args, 0, map[string]bool{})
		},
	}
}

// webFetch fetches the URL, converts it to markdown, and runs the analysis model
// over it. depth bounds recursive WebFetch calls issued by the analysis model;
// seen records the URLs already fetched in this chain so the analysis model can't
// recurse back into a page it has already retrieved.
func (a *Agent) webFetch(ctx context.Context, rc *runContext, args map[string]any, depth int, seen map[string]bool) (string, error) {
	if a.WebFetcher == nil {
		return "error: web fetching is not enabled on this server", nil
	}
	rawURL, _ := args["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "error: url is required", nil
	}
	key := normalizeURL(rawURL)
	if seen[key] {
		a.logEvent(ctx, rc, sessionlog.TypeWebFetch, map[string]any{
			"url": rawURL, "depth": depth, "ok": false, "skipped": "already_seen",
		})
		log.Printf("webfetch: skipping already-seen URL %s (depth=%d)", rawURL, depth)
		return fmt.Sprintf("error: %s was already fetched in this WebFetch chain; use the content already provided instead of fetching it again", rawURL), nil
	}
	seen[key] = true
	prompt, _ := args["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		prompt = webFetchDefaultPrompt
	}

	fetchStart := time.Now()
	res, err := a.WebFetcher.Fetch(ctx, rawURL)
	fetchDur := time.Since(fetchStart)
	fetchMS := fetchDur.Milliseconds()
	if err != nil {
		a.logEvent(ctx, rc, sessionlog.TypeWebFetch, map[string]any{
			"url": rawURL, "depth": depth, "ok": false,
			"error": err.Error(), "fetch_ms": fetchMS,
		})
		log.Printf("webfetch: GET %s failed after %s (depth=%d): %v", rawURL, fmtDur(fetchDur), depth, err)
		return fmt.Sprintf("error: failed to fetch %s: %v", rawURL, err), nil
	}
	a.logEvent(ctx, rc, sessionlog.TypeWebFetch, map[string]any{
		"url": rawURL, "final_url": res.FinalURL, "depth": depth, "ok": true,
		"cached": res.Cached, "fetch_ms": fetchMS, "via_zyte": res.ViaZyte,
		"bytes": len(res.Markdown), "title": res.Title, "truncated": res.Truncated,
	})
	target := rawURL
	if res.FinalURL != "" && res.FinalURL != rawURL {
		target = rawURL + " -> " + res.FinalURL // show redirect/upgrade only when it changed
	}
	log.Printf("webfetch: GET %s (cached=%v, %s, %d bytes, depth=%d)",
		target, res.Cached, fmtDur(fetchDur), len(res.Markdown), depth)

	// A redirect can land on a different URL; record it too so the analysis model
	// can't re-fetch the resolved page under its final address.
	if res.FinalURL != "" {
		seen[normalizeURL(res.FinalURL)] = true
	}

	content := res.Markdown
	if len(content) > webFetchMaxContent {
		content = content[:webFetchMaxContent] + "\n\n[content truncated]"
	}

	out, err := a.analyzeWeb(ctx, rc, webFetchLabel, prompt, res, content, depth, seen)
	return withTruncatedNote(out, res.Truncated), err
}

// webDelegateLabel labels a delegated analysis call: source is the user-facing
// SSE Source (lets the client tell which tool spawned the sub-call), delegate is
// the stable machine tag recorded in trajectory logs.
type webDelegateLabel struct {
	source   string
	delegate string
}

var (
	webFetchLabel     = webDelegateLabel{source: "WebFetch", delegate: "web_fetch"}
	webFetchDOMLabel  = webDelegateLabel{source: "WebFetchDOM", delegate: "web_fetch_dom"}
	webFetchGrepLabel = webDelegateLabel{source: "WebFetchGrep", delegate: "web_fetch_grep"}
)

// analyzeWeb runs the small, fast analysis model over the fetched content. The
// model is given WebFetch, WebFetchDOM, and calculator; nested fetches are
// executed up to webFetchMaxDepth so it can follow a link if needed. label
// identifies the originating tool (WebFetch vs WebFetchDOM) for progress events
// and logs.
func (a *Agent) analyzeWeb(ctx context.Context, rc *runContext, label webDelegateLabel, prompt string, res webfetch.Result, content string, depth int, seen map[string]bool) (string, error) {
	var userMsg strings.Builder
	userMsg.WriteString(prompt)
	userMsg.WriteString("\n\nURL: ")
	userMsg.WriteString(res.FinalURL)
	if res.Title != "" {
		userMsg.WriteString("\nTitle: ")
		userMsg.WriteString(res.Title)
	}
	userMsg.WriteString("\n\n--- BEGIN PAGE CONTENT (Markdown) ---\n")
	userMsg.WriteString(content)
	userMsg.WriteString("\n--- END PAGE CONTENT ---")

	// Tool-augmented analysis (follow links via WebFetch/WebFetchDOM, calculator
	// for arithmetic) suits a capable model. A small aux model gets distracted by
	// the tools — re-fetching or recomputing a value already on the page — so
	// extraction-only mode (no tools, a lean prompt) is far more reliable for it;
	// it just answers from the content. Toggled by WebFetchTools (config).
	sysPrompt := webFetchExtractPrompt
	calc := a.calculatorEntry()
	var tools []llm.Tool
	if a.WebFetchTools {
		sysPrompt = webFetchSystemPrompt
		tools = []llm.Tool{webFetchToolDef(), webFetchDOMToolDef(), calc.def}
	}
	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: sysPrompt},
		{Role: llm.RoleUser, Content: userMsg.String()},
	}

	var lastText string
	for step := range webFetchMaxSteps {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		a.logEvent(ctx, rc, sessionlog.TypeDelegatedLLMRequest, map[string]any{
			"delegate": label.delegate, "model": a.WebFetchModel, "system": webFetchSystemPrompt,
			"prompt": prompt, "url": res.FinalURL, "content_chars": len(content),
			"depth": depth, "delegate_step": step + 1,
		})
		callStart := time.Now()
		// Surface this delegated call's prefill progress to the client, labeled so
		// it reads as the WebFetch sub-call rather than the user's own prompt.
		// Throttle to ~every 5% (reset per call), mirroring the main turn loop.
		lastPPPct := -1
		onProgress := func(pp *llm.PromptProgress) {
			if rc == nil || rc.emit == nil {
				return
			}
			// `processed` already includes the cached prefix, so discount cache on
			// both sides to measure real work 0→100% (see agent.go run loop).
			total := pp.Total - pp.Cache
			if total <= 0 {
				return
			}
			done := max(pp.Processed-pp.Cache, 0)
			pct := done * 100 / total
			if pct >= lastPPPct+5 || done >= total {
				lastPPPct = pct
				rc.emit(types.StreamEvent{
					Type:            types.SSEPromptProgress,
					Source:          label.source,
					PromptProcessed: done,
					PromptTotal:     total,
				})
			}
		}
		text, toolCalls, err := a.completeOnceProgress(ctx, llm.ChatRequest{
			Model:           a.WebFetchModel,
			Messages:        msgs,
			Tools:           tools,
			Temperature:     new(a.WebFetchTemperature),
			DisableThinking: true, // a tiny reasoning aux model must answer, not think
		}, onProgress)
		callDur := time.Since(callStart)
		callMS := callDur.Milliseconds()
		model := a.WebFetchModel
		if model == "" {
			model = "default"
		}
		if err != nil {
			a.logEvent(ctx, rc, sessionlog.TypeDelegatedLLMResponse, map[string]any{
				"delegate": label.delegate, "model": a.WebFetchModel, "depth": depth,
				"delegate_step": step + 1, "duration_ms": callMS, "error": err.Error(),
			})
			log.Printf("webfetch: delegated LLM (%s) step %d failed after %s: %v", model, step+1, fmtDur(callDur), err)
			return fmt.Sprintf("error: analysis model failed: %v", err), nil
		}
		a.logEvent(ctx, rc, sessionlog.TypeDelegatedLLMResponse, map[string]any{
			"delegate": label.delegate, "model": a.WebFetchModel, "depth": depth,
			"delegate_step": step + 1, "duration_ms": callMS,
			"content": text, "tool_calls": logToolCalls(toolCalls),
		})
		if len(toolCalls) > 0 {
			log.Printf("webfetch: delegated LLM (%s) step %d took %s (depth=%d, %d tool call(s): %s)",
				model, step+1, fmtDur(callDur), depth, len(toolCalls), formatToolCalls(toolCalls))
		} else {
			log.Printf("webfetch: delegated LLM (%s) step %d took %s (depth=%d, 0 tool calls)",
				model, step+1, fmtDur(callDur), depth)
		}
		lastText = text
		if len(toolCalls) == 0 {
			return text, nil
		}
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: text, ToolCalls: toolCalls})
		for _, tc := range toolCalls {
			var out string
			switch tc.Function.Name {
			case "WebFetch":
				// Bound nested fetching; calculator and other non-fetch tools are
				// unaffected by the depth limit.
				if depth >= webFetchMaxDepth {
					out = "error: nested WebFetch depth limit reached; do not fetch more pages, answer from the content already provided"
				} else {
					out, _ = a.webFetch(ctx, rc, parseToolArgs(tc.Function.Arguments), depth+1, seen)
				}
			case "WebFetchDOM":
				if depth >= webFetchMaxDepth {
					out = "error: nested fetch depth limit reached; do not fetch more pages, answer from the content already provided"
				} else {
					out, _ = a.webFetchDOM(ctx, rc, parseToolArgs(tc.Function.Arguments), depth+1, seen)
				}
			case "calculator":
				out, _ = calc.handler(ctx, rc, parseToolArgs(tc.Function.Arguments))
			default:
				out = fmt.Sprintf("error: unknown tool %q", tc.Function.Name)
			}
			msgs = append(msgs, llm.Message{Role: llm.RoleTool, Content: out, ToolCallID: tc.ID, Name: tc.Function.Name})
		}
	}
	if strings.TrimSpace(lastText) != "" {
		return lastText, nil
	}
	// The model exhausted its step budget while only ever calling tools (never
	// emitting an answer) — returning "" here would hand the main agent an empty
	// result. Do one final, tool-less completion so it must answer from what it
	// has already gathered.
	a.logEvent(ctx, rc, sessionlog.TypeDelegatedLLMRequest, map[string]any{
		"delegate": label.delegate, "model": a.WebFetchModel, "depth": depth,
		"delegate_step": webFetchMaxSteps + 1, "final": true,
	})
	text, _, err := a.completeOnceProgress(ctx, llm.ChatRequest{
		Model:           a.WebFetchModel,
		Messages:        append(msgs, llm.Message{Role: llm.RoleUser, Content: "Answer the original question now from the information already gathered above. Do not call any more tools."}),
		Temperature:     new(a.WebFetchTemperature),
		DisableThinking: true,
	}, nil)
	if err != nil {
		log.Printf("webfetch: final tool-less completion failed: %v", err)
		return "error: the analysis model kept calling tools without answering; try a narrower prompt or call WebFetch instead", nil
	}
	if strings.TrimSpace(text) == "" {
		return "error: the analysis model kept calling tools without answering; try a narrower prompt or call WebFetch instead", nil
	}
	return text, nil
}

// normalizeURL canonicalizes a URL for "already seen" comparison: lowercased
// scheme/host, no fragment, and no trailing slash on the path. Falls back to the
// lowercased raw string if it doesn't parse.
func normalizeURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	if u.Path == "/" {
		u.Path = ""
	} else {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return u.String()
}

// formatToolCalls renders tool calls as "name(args), name(args)" for one-line
// logging, truncating each call's arguments to keep the line readable.
func formatToolCalls(calls []llm.ToolCall) string {
	parts := make([]string, 0, len(calls))
	for _, tc := range calls {
		parts = append(parts, tc.Function.Name+"("+truncateArgs(tc.Function.Arguments, 200)+")")
	}
	return strings.Join(parts, ", ")
}

func truncateArgs(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ") // collapse whitespace/newlines
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// fmtDur renders a duration for logs: minutes+seconds once it reaches a minute
// (e.g. "4m13s"), seconds with millis above a second ("1.235s"), else plain ms.
func fmtDur(d time.Duration) string {
	switch {
	case d >= time.Minute:
		return d.Round(time.Second).String()
	case d >= time.Second:
		return d.Round(time.Millisecond).String()
	default:
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
}

// completeOnce runs a single non-streaming-from-the-caller's-view completion,
// draining the provider stream and returning the assistant text and tool calls.
func (a *Agent) completeOnce(ctx context.Context, req llm.ChatRequest) (string, []llm.ToolCall, error) {
	return a.completeOnceProgress(ctx, req, nil)
}

// completeOnceProgress is completeOnce with an optional callback for the
// provider's live prompt-processing chunks (llama.cpp return_progress), letting
// a delegated call (e.g. WebFetch analysis) surface its prefill progress.
func (a *Agent) completeOnceProgress(ctx context.Context, req llm.ChatRequest, onProgress func(*llm.PromptProgress)) (string, []llm.ToolCall, error) {
	stream, err := a.Provider.Chat(ctx, req)
	if err != nil {
		return "", nil, err
	}
	var text strings.Builder
	var toolCalls []llm.ToolCall
	for chunk := range stream {
		if chunk.Err != nil {
			return "", nil, chunk.Err
		}
		if chunk.PromptProgress != nil {
			if onProgress != nil {
				onProgress(chunk.PromptProgress)
			}
			continue
		}
		text.WriteString(chunk.TextDelta)
		if chunk.Done {
			toolCalls = chunk.ToolCalls
		}
	}
	return text.String(), toolCalls, nil
}
