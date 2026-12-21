// Package llm defines the chat LLM Provider interface and an OpenAI-compatible
// streaming implementation that works with both llama.cpp and OpenRouter.
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Role constants.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
	// RoleError marks a stored turn failure: shown to the user, never sent to a model.
	RoleError = "error"
)

// Message is a single chat message in OpenAI format.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
	// ReasoningContent is an assistant message's reasoning, sent back so the
	// model sees its earlier thinking (DeepSeek V4 requires it in tool-calling
	// conversations). Dropped for models with pass_reasoning: false.
	ReasoningContent string `json:"reasoning_content,omitempty"`
	// Images are sent with the message as vision input (user messages only).
	// Never persisted or logged: the agent re-derives them each turn from the
	// message's attachment references.
	Images []Image `json:"-"`
}

// Image is one inline image for a vision-capable model.
type Image struct {
	Mime string
	Data []byte
}

// MarshalJSON emits OpenAI content parts (text + image_url data URIs) when the
// message carries images, and the plain string form otherwise.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	if len(m.Images) == 0 {
		return json.Marshal(plain(m))
	}
	parts := []map[string]any{{"type": "text", "text": m.Content}}
	for _, im := range m.Images {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{
			"url": "data:" + im.Mime + ";base64," + base64.StdEncoding.EncodeToString(im.Data)}})
	}
	return json.Marshal(struct {
		plain
		Content []map[string]any `json:"content"`
	}{plain(m), parts})
}

// ToolCall is an OpenAI-style tool call.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
	// ExtraContent is the provider's opaque per-call data (Gemini's
	// {"google":{"thought_signature":…}}), sent back verbatim with the history.
	// Dropped for models with pass_signatures: false.
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

// FunctionCall holds the called function name and raw JSON arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Tool is a tool definition advertised to the model.
type Tool struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
}

// FunctionDefinition describes a callable function.
type FunctionDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ChatRequest is a chat completion request.
type ChatRequest struct {
	Model       string
	Messages    []Message
	Tools       []Tool
	Temperature *float64 // omitted when nil (provider default)
	// DisableThinking turns off a reasoning model's chain-of-thought for this
	// call (llama.cpp: chat_template_kwargs.enable_thinking=false). Used for
	// delegate calls like WebFetch analysis, where a tiny reasoning model would
	// otherwise spend its whole budget thinking and return no answer.
	DisableThinking bool
	// UseFallback sends the request straight to the router's fallback model,
	// skipping the primary (set by the agent after repeated mid-stream failures).
	UseFallback bool
	// ReasoningEffort, when set, replaces the model's configured effort for
	// this call (the user's pick for a chat turn).
	ReasoningEffort string
}

// Ptr returns a pointer to v (for optional request fields).
//
//go:fix inline
func Ptr(v float64) *float64 { return new(v) }

// Usage holds token accounting from a completion.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// PromptTokensDetails carries cache info when the provider reports it
	// (OpenAI/OpenRouter style); used to discount cached prefill in timing.
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	// Cost is the provider-reported call cost in USD (Opper, OpenRouter), nil if absent.
	Cost *float64 `json:"cost,omitempty"`
}

// CachedPromptTokens returns the number of prompt tokens served from cache, or 0.
func (u *Usage) CachedPromptTokens() int {
	if u == nil || u.PromptTokensDetails == nil {
		return 0
	}
	return u.PromptTokensDetails.CachedTokens
}

// Timings holds server-reported model operation timing (llama.cpp `timings`
// object). prompt_n counts tokens actually evaluated, excluding KV-cache hits,
// so PP derived from it is accurate even when the session is cached.
type Timings struct {
	PromptN            int     `json:"prompt_n"`
	PromptMS           float64 `json:"prompt_ms"`
	PromptPerSecond    float64 `json:"prompt_per_second"`
	PredictedN         int     `json:"predicted_n"`
	PredictedMS        float64 `json:"predicted_ms"`
	PredictedPerSecond float64 `json:"predicted_per_second"`
}

// PromptProgress is llama.cpp's live prompt-processing progress, emitted before
// the first token when `return_progress` is requested. total = total prompt
// tokens, cache = tokens reused from the KV cache, processed = absolute prefill
// position, which already INCLUDES the cached prefix (it starts at cache and
// climbs to total). So real work done = processed - cache, work to do =
// total - cache, and percent = (processed - cache) / (total - cache). Dividing
// raw processed by (total - cache) over-counts and can exceed 100%.
type PromptProgress struct {
	Total     int `json:"total"`
	Cache     int `json:"cache"`
	Processed int `json:"processed"`
	TimeMS    int `json:"time_ms"`
}

// Chunk is a streamed piece of a completion.
type Chunk struct {
	// TextDelta is incremental assistant text (final response).
	TextDelta string
	// ThinkingDelta is incremental model reasoning/thinking text, normalized from
	// provider-specific fields (reasoning_content, thinking, etc.).
	ThinkingDelta string
	// ToolCalls is set on the final chunk if the model requested tools.
	ToolCalls []ToolCall
	// Usage is set on the final chunk when reported.
	Usage *Usage
	// Timings is set on the final chunk when the provider reports server-side
	// model operation timing (llama.cpp).
	Timings *Timings
	// PromptProgress is set on a pre-generation progress chunk (llama.cpp
	// `return_progress`); such chunks carry no text/tool calls and are not Done.
	PromptProgress *PromptProgress
	// Provider/Model that served this response.
	Provider string
	Model    string
	// Done marks the terminal chunk.
	Done bool
	// TTFTMS (terminal chunk) is ms from request to the first delta of any kind,
	// tool calls included; -1 if none arrived.
	TTFTMS int64
	// SlowWait (terminal chunk) is set when TTFTMS was well above this
	// provider's average over the last hour: the provider is being slow.
	SlowWait bool
	// Err carries a streaming error.
	Err error
}

// Provider is a chat LLM backend.
type Provider interface {
	Name() string
	Chat(ctx context.Context, req ChatRequest) (<-chan Chunk, error)
}

// WithModel returns p with requests that name no model sent to model; p itself
// when model is empty.
func WithModel(p Provider, model string) Provider {
	if model == "" {
		return p
	}
	return modelProvider{p, model}
}

type modelProvider struct {
	Provider
	model string
}

func (m modelProvider) Chat(ctx context.Context, req ChatRequest) (<-chan Chunk, error) {
	if req.Model == "" {
		req.Model = m.model
	}
	return m.Provider.Chat(ctx, req)
}

// OpenAICompatible talks to any OpenAI-compatible /chat/completions endpoint.
type OpenAICompatible struct {
	name           string
	baseURL        string
	apiKey         string
	model          string
	local          bool // served on this machine (see Local)
	client         *http.Client
	ppAvg          *ppTracker  // rolling prompt-processing rate, drives the dynamic timeout
	ttftAvg        ttftTracker // first-token waits of the last hour, for the slow-provider notice
	returnProgress bool        // request llama.cpp prompt-processing progress events
	modelOpts      map[string]ModelOptions
}

// ModelOptions are per-model request settings from the model suite.
type ModelOptions struct {
	// ReasoningEffort is sent as reasoning_effort when set ("low", "high", …).
	ReasoningEffort string
	// DropReasoning leaves earlier reasoning out of the messages sent (the
	// default is to send it back).
	DropReasoning bool
	// DropSignatures leaves tool calls' extra_content out of the messages sent.
	DropSignatures bool
}

// SetModelOptions sets the per-model options, keyed by model id.
func (p *OpenAICompatible) SetModelOptions(m map[string]ModelOptions) { p.modelOpts = m }

// NewOpenAICompatible constructs a provider. defaultModel is used when a request
// does not specify one.
func NewOpenAICompatible(name, baseURL, apiKey, defaultModel string) *OpenAICompatible {
	return &OpenAICompatible{
		name:    name,
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		model:   defaultModel,
		// No fixed client timeout: each call gets a dynamic per-request deadline
		// via context (see Chat / requestTimeout).
		client: &http.Client{},
		ppAvg:  newPPTracker(),
	}
}

// SetReturnProgress enables requesting llama.cpp prompt-processing progress
// (the `return_progress` extension). Leave off for non-llama.cpp backends.
func (p *OpenAICompatible) SetReturnProgress(v bool) { p.returnProgress = v }

// Name returns the provider name.
func (p *OpenAICompatible) Name() string { return p.name }

// Model returns the provider's default model.
func (p *OpenAICompatible) Model() string { return p.model }

// Local reports whether this is a locally-served model (model spec `local:
// true`). Local inference shares this machine's compute, so concurrent requests
// degrade each other; hosted APIs do not.
func (p *OpenAICompatible) Local() bool { return p.local }

// SetLocal marks the provider as served on this machine.
func (p *OpenAICompatible) SetLocal(v bool) { p.local = v }

type streamRequest struct {
	Model              string         `json:"model"`
	Messages           []Message      `json:"messages"`
	Tools              []Tool         `json:"tools,omitempty"`
	Stream             bool           `json:"stream"`
	StreamOpts         streamOpt      `json:"stream_options"`
	Temperature        *float64       `json:"temperature,omitempty"`
	ReturnProgress     bool           `json:"return_progress,omitempty"`
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
	ReasoningEffort    string         `json:"reasoning_effort,omitempty"`
}

type streamOpt struct {
	IncludeUsage bool `json:"include_usage"`
}

// Chat streams a completion. Returns a channel of chunks; the final chunk has Done=true.
func (p *OpenAICompatible) Chat(ctx context.Context, req ChatRequest) (<-chan Chunk, error) {
	model := req.Model
	if model == "" {
		model = p.model
	}
	var templateKwargs map[string]any
	opts := p.modelOpts[model]
	effort := opts.ReasoningEffort
	if req.ReasoningEffort != "" {
		effort = req.ReasoningEffort
	}
	if req.DisableThinking {
		templateKwargs = map[string]any{"enable_thinking": false}
		effort = ""
	}
	msgs := req.Messages
	if opts.DropReasoning {
		msgs = withoutReasoning(msgs)
	}
	if opts.DropSignatures {
		msgs = withoutSignatures(msgs)
	}
	body, err := json.Marshal(streamRequest{
		Model:              model,
		Messages:           msgs,
		Tools:              req.Tools,
		Stream:             true,
		StreamOpts:         streamOpt{IncludeUsage: true},
		Temperature:        req.Temperature,
		ReturnProgress:     p.returnProgress,
		ChatTemplateKwargs: templateKwargs,
		ReasoningEffort:    effort,
	})
	if err != nil {
		return nil, err
	}

	// Dynamic idle timeout: the call is cancelled only if the stream goes
	// quiet for ppTimeoutMultiplier x the predicted prompt-processing time —
	// the longest legitimately silent phase (hosted providers send nothing
	// until the first token). A long generation keeps re-arming the watchdog
	// chunk by chunk, so it is never killed by a whole-call deadline.
	estTokens := EstimateMessagesTokens(req.Messages, req.Tools)
	timeout := p.requestTimeout(estTokens)
	callCtx, cancel := context.WithCancel(ctx)
	wd := newIdleWatchdog(timeout, cancel)
	fail := func() {
		wd.stop()
		cancel()
	}

	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		fail()
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	start := time.Now()
	resp, err := p.client.Do(httpReq)
	if err != nil {
		if wd.expired() {
			err = fmt.Errorf("provider %s: no response within idle timeout %s: %w", p.name, timeout.Round(time.Second), err)
		}
		fail()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		fail()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &HTTPStatusError{Provider: p.name, Code: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	log.Printf("llm[%s]: model %s, ~%d prompt tokens, idle timeout %s (avg PP %.0f tok/s)",
		p.name, model, estTokens, timeout.Round(time.Second), p.ppAvg.avg())

	out := make(chan Chunk, 32)
	go p.readStream(resp, model, out, start, cancel, wd)
	return out, nil
}

type sseChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta        jsonDelta `json:"delta"`
		FinishReason *string   `json:"finish_reason"`
	} `json:"choices"`
	Usage          *Usage          `json:"usage"`
	Timings        *Timings        `json:"timings"`
	PromptProgress *PromptProgress `json:"prompt_progress"`
	Error          *streamError    `json:"error"`
}

// streamError is a provider error delivered inside a 200 SSE stream (e.g.
// OpenRouter). Without surfacing it the agent sees an empty completion and
// silently stops — so it must become a real error.
type streamError struct {
	Message  string `json:"message"`
	Code     any    `json:"code"`
	Type     string `json:"type"`
	Metadata any    `json:"metadata"`
}

func (e *streamError) String() string {
	if e == nil {
		return ""
	}
	s := e.Message
	if s == "" {
		s = e.Type
	}
	if e.Code != nil {
		s = fmt.Sprintf("%s (code %v)", s, e.Code)
	}
	return s
}

// jsonDelta captures content, tool_calls, and any provider-specific thinking
// fields via a two-pass decode (structured fields + raw map for extensions).
type jsonDelta struct {
	Content   string `json:"content"`
	ToolCalls []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
		ExtraContent json.RawMessage `json:"extra_content"`
	} `json:"tool_calls"`
	extra map[string]any
}

func (d *jsonDelta) UnmarshalJSON(data []byte) error {
	type alias jsonDelta
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*d = jsonDelta(a)
	_ = json.Unmarshal(data, &d.extra)
	return nil
}

func (p *OpenAICompatible) readStream(resp *http.Response, model string, out chan<- Chunk, start time.Time, cancel context.CancelFunc, wd *idleWatchdog) {
	defer cancel() // release the call context once the stream is fully drained
	defer wd.stop()
	defer resp.Body.Close()
	defer close(out)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	// Accumulate tool calls by index across deltas.
	toolAcc := map[int]*ToolCall{}
	var order []int
	var usage *Usage
	var timings *Timings
	var firstContentAt time.Time // first token, for the wall-clock PP fallback
	var firstDeltaAt time.Time   // first delta of any kind (incl. tool calls), for the stats line
	resolvedModel := model

	flush := func(streamErr error) {
		p.recordPP(usage, timings, start, firstContentAt)
		// Judge this call against the hour before it, then add it to the window.
		now := time.Now()
		avg, avgN := p.ttftAvg.avg(now)
		wait := firstDeltaAt.Sub(start)
		slow := streamErr == nil && !firstDeltaAt.IsZero() && isSlowWait(wait, avg, avgN)
		if streamErr == nil && !firstDeltaAt.IsZero() {
			p.ttftAvg.add(now, wait)
		}
		logCallStats(p.name, resolvedModel, usage, start, firstDeltaAt, streamErr, avg, avgN)
		calls := make([]ToolCall, 0, len(order))
		for _, idx := range order {
			calls = append(calls, *toolAcc[idx])
		}
		ttft := int64(-1)
		if !firstDeltaAt.IsZero() {
			ttft = firstDeltaAt.Sub(start).Milliseconds()
		}
		out <- Chunk{ToolCalls: calls, Usage: usage, Timings: timings, Provider: p.name, Model: resolvedModel, Done: true, Err: streamErr, TTFTMS: ttft, SlowWait: slow}
	}

	for scanner.Scan() {
		wd.touch()
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			flush(nil)
			return
		}
		var c sseChunk
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			continue
		}
		if c.Error != nil {
			// Provider returned an error inside a 200 stream — surface it instead
			// of ending the turn empty.
			flush(fmt.Errorf("provider %s: %s", p.name, c.Error.String()))
			return
		}
		if c.Model != "" {
			resolvedModel = c.Model
		}
		if c.Usage != nil {
			usage = c.Usage
		}
		if c.Timings != nil {
			timings = c.Timings
		}
		if c.PromptProgress != nil {
			// Pre-generation progress; carries no content. Forward as-is and let
			// the caller throttle/render.
			out <- Chunk{PromptProgress: c.PromptProgress, Provider: p.name, Model: model}
		}
		if len(c.Choices) > 0 && firstDeltaAt.IsZero() {
			firstDeltaAt = time.Now()
		}
		for _, ch := range c.Choices {
			if thinking := normalizeThinking(ch.Delta.extra); thinking != "" {
				if firstContentAt.IsZero() {
					firstContentAt = time.Now()
				}
				out <- Chunk{ThinkingDelta: thinking, Provider: p.name, Model: model}
			}
			if ch.Delta.Content != "" {
				if firstContentAt.IsZero() {
					firstContentAt = time.Now()
				}
				out <- Chunk{TextDelta: ch.Delta.Content, Provider: p.name, Model: model}
			}
			for _, tc := range ch.Delta.ToolCalls {
				acc, ok := toolAcc[tc.Index]
				if !ok {
					acc = &ToolCall{Type: "function"}
					toolAcc[tc.Index] = acc
					order = append(order, tc.Index)
				}
				if tc.ID != "" {
					acc.ID = tc.ID
				}
				if tc.Function.Name != "" {
					acc.Function.Name = tc.Function.Name
				}
				acc.Function.Arguments += tc.Function.Arguments
				if len(tc.ExtraContent) > 0 && string(tc.ExtraContent) != "null" {
					acc.ExtraContent = tc.ExtraContent
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		if wd.expired() {
			err = fmt.Errorf("provider %s: stream stalled — no data for %s (idle timeout)", p.name, wd.gap.Round(time.Second))
		}
		flush(err)
		return
	}
	flush(nil)
}

// logCallStats writes one key=value line per finished LLM call (parsed by the
// munin plugin; keep the keys stable). ttft_ms is -1 when no delta arrived;
// token fields and cost_usd are -1 when the provider didn't report them.
// ttft_avg_1h_ms/_n are the mean first-token wait (and its sample count) of this
// provider's previous calls in the last hour, excluding this one; 0/0 = none.
func logCallStats(provider, model string, u *Usage, start, firstDelta time.Time, streamErr error, avg time.Duration, avgN int) {
	log.Print(formatCallStats(provider, model, u, time.Since(start), firstDelta.Sub(start), !firstDelta.IsZero(), streamErr, avg, avgN))
}

func formatCallStats(provider, model string, u *Usage, total, ttft time.Duration, haveTTFT bool, streamErr error, ttftAvg time.Duration, ttftAvgN int) string {
	prompt, cached, completion := -1, -1, -1
	cost := -1.0
	if u != nil {
		prompt, cached, completion = u.PromptTokens, u.CachedPromptTokens(), u.CompletionTokens
		if u.Cost != nil {
			cost = *u.Cost
		}
	}
	ttftMS := int64(-1)
	if haveTTFT {
		ttftMS = ttft.Milliseconds()
	}
	return fmt.Sprintf("llm[%s]: done model=%s prompt=%d cached=%d completion=%d ttft_ms=%d total_ms=%d cost_usd=%.8g ok=%t ttft_avg_1h_ms=%d ttft_avg_1h_n=%d",
		provider, model, prompt, cached, completion, ttftMS, total.Milliseconds(), cost, streamErr == nil,
		ttftAvg.Milliseconds(), ttftAvgN)
}

// withoutReasoning returns msgs with every ReasoningContent cleared (a copy
// only when there is something to clear).
func withoutReasoning(msgs []Message) []Message {
	var out []Message
	for i, m := range msgs {
		if m.ReasoningContent == "" {
			continue
		}
		if out == nil {
			out = append([]Message(nil), msgs...)
		}
		out[i].ReasoningContent = ""
	}
	if out == nil {
		return msgs
	}
	return out
}

// withoutSignatures returns msgs with tool calls' extra_content removed,
// copying only what it changes (the caller's slices stay intact).
func withoutSignatures(msgs []Message) []Message {
	var out []Message
	for i, m := range msgs {
		if !slices.ContainsFunc(m.ToolCalls, func(tc ToolCall) bool { return len(tc.ExtraContent) > 0 }) {
			continue
		}
		if out == nil {
			out = append([]Message(nil), msgs...)
		}
		tcs := append([]ToolCall(nil), m.ToolCalls...)
		for j := range tcs {
			tcs[j].ExtraContent = nil
		}
		out[i].ToolCalls = tcs
	}
	if out == nil {
		return msgs
	}
	return out
}
