package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ivoras/harlequin/internal/server/config"
	"github.com/ivoras/harlequin/internal/server/jsrun"
	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/server/notify"
	"github.com/ivoras/harlequin/internal/server/session"
	"github.com/ivoras/harlequin/internal/server/skills"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// history builds user, then n (assistant tool call, tool result of size chars) pairs.
func history(n, size int) []llm.Message {
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "sys"}, {Role: llm.RoleUser, Content: "go"}}
	for i := range n {
		id := fmt.Sprintf("c%d", i)
		msgs = append(msgs,
			llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: id}}},
			llm.Message{Role: llm.RoleTool, ToolCallID: id, Name: "t", Content: strings.Repeat("x", size)})
	}
	return msgs
}

func stubbed(m llm.Message) bool { return strings.HasPrefix(m.Content, elidedPrefix) }

func TestCompactHistory(t *testing.T) {
	msgs := history(10, 8000) // ~20k tokens
	if out, st := compactHistory(msgs, nil, 1_000_000, 3, 2); st.Total != 0 || &out[0] != &msgs[0] {
		t.Fatalf("under threshold must not change anything: %+v", st)
	}
	out, st := compactHistory(msgs, nil, 12000, 3, 2)
	if st.Total == 0 || st.TokensAfter > 12000 {
		t.Fatalf("stats %+v", st)
	}
	if stubbed(msgs[3]) {
		t.Fatal("input slice was modified")
	}
	// Oldest results are elided first, the newest keep=3 stay whole, and every
	// tool message keeps its call id (pairing stays valid).
	tools := 0
	for i, m := range out {
		if m.Role != llm.RoleTool {
			continue
		}
		tools++
		if m.ToolCallID != msgs[i].ToolCallID || m.Name != "t" {
			t.Fatalf("tool message %d lost its pairing", i)
		}
	}
	if tools != 10 || !stubbed(out[3]) {
		t.Fatalf("tools=%d first=%q", tools, out[3].Content)
	}
	for _, m := range out[len(out)-6:] { // the newest 3 results (and their calls)
		if stubbed(m) {
			t.Fatal("a protected result was elided")
		}
	}
	// A second pass over the compacted history changes nothing.
	if _, st2 := compactHistory(out, nil, 12000, 3, 2); st2.Total != 0 {
		t.Fatalf("second pass elided %d more", st2.Total)
	}
}

// The replay is what keeps the prompt prefix cacheable: compacting a longer
// history (a later step, or a later turn that reloaded the full results) makes
// the same decisions for the part already sent, and adds stubs only now and
// then (hysteresis), not at every request: also when the target is out of
// reach, where each change must free at least a tenth of the threshold.
func TestCompactHistoryIsStableAsTheConversationGrows(t *testing.T) {
	outOfReach := history(60, 1000) // ~250 tokens a step, behind a prompt bigger than the threshold
	outOfReach[1].Content = strings.Repeat("u", 60000)
	for _, tc := range []struct {
		name       string
		msgs       []llm.Message
		maxSize    int // 0: unbounded
		maxChanged int // per this many requests
	}{
		// ~2k tokens/step against 4.8k of slack: a new cut-off every 2-3 steps.
		{"target reachable", history(60, 8000), 12000 + 2100, 2},
		// A stub frees ~225 tokens; changing the prefix for each would miss the
		// cache at every step.
		{"target out of reach", outOfReach, 0, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prev []llm.Message
			requests, changed := 0, 0
			for end := 2; end <= len(tc.msgs); end += 2 { // each request: history up to a tool result
				out, st := compactHistory(tc.msgs[:end], nil, 12000, 3, 2)
				requests++
				rewrote := false
				for i, m := range prev {
					if m.Content != out[i].Content {
						if stubbed(m) || !stubbed(out[i]) {
							t.Fatalf("request ending at %d rewrote message %d other than by stubbing it", end, i)
						}
						rewrote = true
					}
				}
				if rewrote != (st.Elided > 0) {
					t.Fatalf("request ending at %d: prefix changed=%v but stats say %+v", end, rewrote, st)
				}
				if rewrote {
					changed++
					if st.TokensAfter > 12000*6/10 && st.TokensBefore-st.TokensAfter < 1200 {
						t.Fatalf("request ending at %d changed the prefix to free only %+v", end, st)
					}
				}
				if size := llm.EstimateMessagesTokens(out, nil); tc.maxSize > 0 && size > tc.maxSize {
					t.Fatalf("request ending at %d is ~%d tokens (threshold 12000)", end, size)
				}
				prev = out
			}
			if changed == 0 || changed > requests/tc.maxChanged {
				t.Fatalf("prefix changed in %d of %d requests", changed, requests)
			}
		})
	}
}

// When stubbing results is not enough, assistant messages of earlier turns lose
// their reasoning, signatures and long arguments (still valid JSON, same call
// ids); the newest keepTurns turns stay whole.
func TestCompactHistoryTrimsEarlierTurns(t *testing.T) {
	big := strings.Repeat("r", 8000)
	args := `{"code":"` + strings.Repeat("a", 4000) + `"}`
	sig := json.RawMessage(`{"google":{"thought_signature":"` + strings.Repeat("s", 2000) + `"}}`)
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "sys"}}
	var starts []int // each turn's user message
	// ~3.5k tokens a step: turn a (4 steps) alone does not get 28k down to the
	// 7.2k target, so a keepTurns that is ignored shows as a trimmed turn b.
	for _, tn := range []struct {
		prompt string
		steps  int
	}{{"a", 4}, {"b", 2}, {"c", 2}} {
		starts = append(starts, len(msgs))
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: tn.prompt})
		for i := range tn.steps {
			id := fmt.Sprintf("%s%d", tn.prompt, i)
			msgs = append(msgs,
				llm.Message{Role: llm.RoleAssistant, ReasoningContent: big, ToolCalls: []llm.ToolCall{{ID: id, Function: llm.FunctionCall{Name: "run_js", Arguments: args}, ExtraContent: sig}}},
				llm.Message{Role: llm.RoleTool, ToolCallID: id, Name: "run_js", Content: "ok"}) // too small to stub
		}
	}
	for _, keepTurns := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(keepTurns), func(t *testing.T) {
			protected := starts[len(starts)-keepTurns]
			out, st := compactHistory(msgs, nil, 12000, 0, keepTurns)
			if (st.Total == 0) != (keepTurns == 3) {
				t.Fatalf("stats %+v", st)
			}
			if msgs[2].ReasoningContent != big {
				t.Fatal("input slice was modified")
			}
			for i, m := range out {
				if m.Role != llm.RoleAssistant {
					continue
				}
				tc := m.ToolCalls[0]
				if tc.ID != msgs[i].ToolCalls[0].ID || !json.Valid([]byte(tc.Function.Arguments)) {
					t.Fatalf("message %d: call %+v", i, tc)
				}
				trimmed := m.ReasoningContent == "" && tc.ExtraContent == nil && len(tc.Function.Arguments) < compactMinChars
				if i > protected && (m.ReasoningContent != big || tc.Function.Arguments != args || tc.ExtraContent == nil) {
					t.Fatalf("message %d of a protected turn was trimmed", i)
				}
				if i == 2 && !trimmed && keepTurns < 3 { // the oldest goes first
					t.Fatalf("oldest call kept %+v", m)
				}
			}
			if _, st2 := compactHistory(out, nil, 12000, 0, keepTurns); st2.Total != 0 {
				t.Fatalf("second pass trimmed %d more", st2.Total)
			}
		})
	}
}

// Results of the step that just ran are never stubbed, however many there are:
// the model has not read them yet.
func TestCompactHistoryKeepsUnreadResults(t *testing.T) {
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "sys"}, {Role: llm.RoleUser, Content: "go"}}
	step := func() {
		var calls []llm.ToolCall
		for i := range 12 {
			calls = append(calls, llm.ToolCall{ID: fmt.Sprintf("c%d-%d", len(msgs), i)})
		}
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, ToolCalls: calls})
		for _, c := range calls {
			msgs = append(msgs, llm.Message{Role: llm.RoleTool, ToolCallID: c.ID, Name: "t", Content: strings.Repeat("x", 8000)})
		}
	}
	step() // 12 parallel results, ~24k tokens, keep is only 2
	if _, st := compactHistory(msgs, nil, 12000, 2, 2); st.Total != 0 {
		t.Fatalf("stubbed %d results the model never saw", st.Total)
	}
	first := len(msgs)
	step()
	out, st := compactHistory(msgs, nil, 12000, 2, 2)
	if st.Total != 12 {
		t.Fatalf("the first step's results should now be stubbed: %+v", st)
	}
	for _, m := range out[first:] {
		if stubbed(m) {
			t.Fatal("stubbed a result of the step that just ran")
		}
	}
}

func TestCompactLeavesSmallResultsAndDisabled(t *testing.T) {
	if _, st := compactHistory(history(10, 100), nil, 1, 0, 2); st.Total != 0 {
		t.Fatal("results under the minimum size must stay")
	}
	if _, st := compactHistory(history(10, 8000), nil, 0, 0, 2); st.Total != 0 {
		t.Fatal("threshold 0 disables compaction")
	}
}

func TestCompactionConfigDefaultsAndWindowCap(t *testing.T) {
	var c config.CompactionConfig
	if c.Threshold() != 150000 || c.Keep() != 8 || c.KeepTurns() != 2 {
		t.Fatalf("defaults %d/%d/%d", c.Threshold(), c.Keep(), c.KeepTurns())
	}
	off := false
	if (config.CompactionConfig{Enabled: &off}).Threshold() != 0 || !c.Summarization() ||
		(config.CompactionConfig{Enabled: &off}).Summarization() || (config.CompactionConfig{SummarizationEnabled: &off}).Summarization() {
		t.Fatal("enabled:false must give 0 and no summarization; summarization defaults to on")
	}
	a := &Agent{CompactThreshold: 150000}
	if a.compactThreshold(0) != 150000 || a.compactThreshold(1048576) != 150000 || a.compactThreshold(100000) != 60000 {
		t.Fatalf("cap: %d %d %d", a.compactThreshold(0), a.compactThreshold(1048576), a.compactThreshold(100000))
	}
}

// recordingProvider calls run_js (big output) for `calls` steps, then answers,
// recording each request's messages.
type recordingProvider struct {
	calls int
	reqs  *[][]llm.Message
}

func (recordingProvider) Name() string { return "rec" }
func (p recordingProvider) Chat(_ context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	*p.reqs = append(*p.reqs, append([]llm.Message(nil), req.Messages...))
	ch := make(chan llm.Chunk, 2)
	if len(*p.reqs) <= p.calls {
		ch <- llm.Chunk{Done: true, Model: "fake", ToolCalls: []llm.ToolCall{{
			ID: fmt.Sprintf("c%d", len(*p.reqs)), Function: llm.FunctionCall{Name: "run_js", Arguments: fmt.Sprintf(`{"code":"println(('y'+%d).repeat(3000))"}`, len(*p.reqs))}, // distinct args and output, or the repeat guard stops the turn
		}}}
	} else {
		ch <- llm.Chunk{TextDelta: "done"}
		ch <- llm.Chunk{Done: true, Model: "fake"}
	}
	close(ch)
	return ch, nil
}

// Inside the real step loop, once the prompt passes the threshold, old tool
// results are stubbed in the requests the provider sees, the request size stays
// bounded, and the stored session keeps the full results.
func TestRunCompactsOldToolResultsInTheStepLoop(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := storage.New(dir, filepath.Join(dir, "harlequin.db"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	sessions := session.NewStore()
	var reqs [][]llm.Message
	a := &Agent{
		Provider: recordingProvider{calls: 12, reqs: &reqs}, Storage: mgr, Sessions: sessions, MaxSteps: 20,
		Runner:           jsrun.New(jsrun.Options{}),
		Skills:           skills.NewManager(mgr.Shared, fstest.MapFS{}, jsrun.New(jsrun.Options{}), nil),
		CompactThreshold: 150000, CompactKeep: 2,
		// The window (so the 60% cap: 12000) is known before the first call.
		ContextMax: func(model string) int {
			if model != "" && model != "fake" {
				t.Errorf("ContextMax(%q)", model)
			}
			return 20000
		},
	}
	var sessID int64
	_ = mgr.WithUser(ctx, 1, func(udb *sql.DB) error {
		s, err := sessions.Create(ctx, udb, 1, "t", "", types.APIREST, types.InterfaceWeb)
		sessID = s.ID
		return err
	})
	if err := a.Run(ctx, 0, sessID, 1, "u@x", types.RoleUser, "", "", "go", "", func(types.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	turn1 := len(reqs)
	// A second turn reloads the full results from the store and must stub them
	// again exactly as the first turn did.
	if err := a.Run(ctx, 0, sessID, 1, "u@x", types.RoleUser, "", "", "more", "", func(types.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != turn1+1 {
		t.Fatalf("second turn made %d requests", len(reqs)-turn1)
	}
	for r := 1; r < len(reqs); r++ {
		for i, m := range reqs[r-1] {
			if i == 0 || m.Content == stepLimitNudge {
				continue // system prompt; last-step nudge
			}
			got := reqs[r][i]
			if strings.HasPrefix(m.Content, got.Content) && !stubbed(m) {
				continue // the step-budget note is this turn's context only
			}
			if got.Content != m.Content && (stubbed(m) || !stubbed(got)) {
				t.Fatalf("request %d rewrote message %d of the previous request", r, i)
			}
		}
	}
	if n := len(reqs[turn1]); stubbed(reqs[turn1][n-1]) || reqs[turn1][n-1].Content != "more" {
		t.Fatalf("second turn's request ends with %q", reqs[turn1][n-1].Content)
	}
	last := reqs[turn1-1]
	elided, whole := 0, 0
	for _, m := range last {
		if m.Role == llm.RoleTool {
			if strings.HasPrefix(m.Content, elidedPrefix) {
				elided++
			} else {
				whole++
			}
		}
	}
	size := llm.EstimateMessagesTokens(last, nil)
	if elided == 0 || whole < 2 || size > 12000*2 {
		t.Fatalf("elided=%d whole=%d tokens=%d (threshold 12000)", elided, whole, size)
	}
	_ = mgr.WithUser(ctx, 1, func(udb *sql.DB) error {
		msgs, _ := sessions.Messages(ctx, udb, sessID)
		for _, m := range msgs {
			if m.Role == llm.RoleTool && strings.HasPrefix(m.Content, elidedPrefix) {
				t.Error("the stored session must keep full tool results")
			}
		}
		return nil
	})
}

// summaryProvider answers chat requests with "ok" (recording them) and aux
// requests with a numbered summary.
type summaryProvider struct {
	chats *[][]llm.Message
	aux   *int
}

func (summaryProvider) Name() string { return "sum" }
func (p summaryProvider) Chat(_ context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	text := "ok"
	if req.Model == "aux" {
		*p.aux++
		text = fmt.Sprintf("SUMMARY-%d", *p.aux)
	} else {
		*p.chats = append(*p.chats, req.Messages)
	}
	ch := make(chan llm.Chunk, 2)
	ch <- llm.Chunk{TextDelta: text}
	ch <- llm.Chunk{Done: true, Model: "fake"}
	close(ch)
	return ch, nil
}

// When a compacted request is still over 80% of the window, the turns before
// the newest keep_turns become a stored aux-model summary in the system prompt:
// later turns reuse it, the stored messages stay, the user is notified, and a
// session cleared past the summary no longer gets it.
func TestRunSummarizesOldTurnsPastTheWindow(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := storage.New(dir, filepath.Join(dir, "harlequin.db"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	sessions := session.NewStore()
	notes := notify.NewStore()
	var chats [][]llm.Message
	aux := 0
	a := &Agent{
		Provider: summaryProvider{chats: &chats, aux: &aux}, Storage: mgr, Sessions: sessions, MaxSteps: 5,
		Runner:           jsrun.New(jsrun.Options{}),
		Skills:           skills.NewManager(mgr.Shared, fstest.MapFS{}, jsrun.New(jsrun.Options{}), nil),
		CompactThreshold: 150000, CompactKeep: 8, CompactKeepTurns: 2, Summarize: true,
		BackgroundModel: "aux", Notify: notes,
		ContextMax: func(model string) int {
			if model == "aux" {
				return 1_000_000
			}
			return 75000 // summarise past 60000; each prompt below is ~15000, the tools ~7000
		},
	}
	var sessID int64
	withUser := func(f func(udb *sql.DB)) {
		_ = mgr.WithUser(ctx, 1, func(udb *sql.DB) error { f(udb); return nil })
	}
	withUser(func(udb *sql.DB) {
		s, err := sessions.Create(ctx, udb, 1, "t", "", types.APIREST, types.InterfaceWeb)
		if err != nil {
			t.Fatal(err)
		}
		sessID = s.ID
	})
	var events []types.StreamEvent
	run := func(prompt string) []llm.Message {
		t.Helper()
		if err := a.Run(ctx, 0, sessID, 1, "u@x", types.RoleUser, "", "", prompt, "", func(e types.StreamEvent) { events = append(events, e) }); err != nil {
			t.Fatal(err)
		}
		return chats[len(chats)-1]
	}
	sees := func(req []llm.Message, s string) bool {
		return slices.ContainsFunc(req, func(m llm.Message) bool { return strings.Contains(m.Content, s) })
	}
	prompts := []string{strings.Repeat("a", 60000), strings.Repeat("b", 60000), strings.Repeat("c", 60000), strings.Repeat("d", 60000)}
	for _, p := range prompts[:3] {
		run(p)
	}
	if aux != 0 {
		t.Fatalf("summarised under 80%% of the window (%d aux calls)", aux)
	}
	req := run(prompts[3])
	if aux != 1 || !strings.Contains(req[0].Content, "SUMMARY-1") || sees(req, prompts[0]) || sees(req, prompts[1]) || !sees(req, prompts[2]) || !sees(req, prompts[3]) {
		t.Fatalf("aux=%d; request after summarising: system has summary=%v", aux, strings.Contains(req[0].Content, "SUMMARY-1"))
	}
	if !slices.ContainsFunc(events, func(e types.StreamEvent) bool {
		return e.Type == types.SSEContextSummarized && e.Text == "SUMMARY-1" && e.KeptTurns == 2
	}) {
		t.Fatal("no context_summarized event keeping 2 turns")
	}
	// Progress: reading, then writing, then cleared.
	var status []string
	for _, e := range events {
		if e.Type == types.SSEStatus {
			status = append(status, e.Text)
		}
	}
	if len(status) < 3 || !strings.HasPrefix(status[0], "Summarizing earlier conversation: reading") ||
		!slices.ContainsFunc(status, func(s string) bool { return strings.Contains(s, "writing the summary, 1 words") }) || status[len(status)-1] != "" {
		t.Fatalf("status events %q", status)
	}
	withUser(func(udb *sql.DB) {
		// The listing keeps every message and marks the summary right after the
		// second turn's reply.
		msgs, _ := sessions.MessagesWithSummary(ctx, udb, sessID)
		if len(msgs) != 9 || msgs[4].Role != types.RoleSummary || msgs[4].Content != "SUMMARY-1" || msgs[4].ID != msgs[3].ID || msgs[5].Content != prompts[2] {
			t.Fatalf("listing: %d messages, [4] = %s %q", len(msgs), msgs[4].Role, msgs[4].Content)
		}
		if pending, _ := notes.ListPending(ctx, udb, types.InterfaceWeb); len(pending) != 1 {
			t.Fatalf("%d notifications", len(pending))
		}
	})
	if req := run("hi"); aux != 1 || !strings.Contains(req[0].Content, "SUMMARY-1") || sees(req, prompts[1]) {
		t.Fatalf("the next turn must reuse the stored summary (aux=%d)", aux)
	}
	withUser(func(udb *sql.DB) { _, _ = sessions.ClearMessages(ctx, udb, sessID) })
	if req := run("fresh"); strings.Contains(req[0].Content, "SUMMARY") {
		t.Fatal("a cleared session kept the summary of its deleted messages")
	}
}

// The reading estimate counts down from the prefill speed, then admits it is
// late; with no measured speed there is no estimate.
func TestSummaryProgressLine(t *testing.T) {
	start := time.Unix(1000, 0)
	for _, tc := range []struct {
		eta, at time.Duration
		phase   string
		want    string
	}{
		{90 * time.Second, 0, "reading", "S: reading ~420k tokens, about 2 min left…"},
		{90 * time.Second, 62 * time.Second, "reading", "S: reading ~420k tokens, about 30 s left…"},
		{90 * time.Second, 95 * time.Second, "reading", "S: reading ~420k tokens, taking longer than estimated…"},
		{0, 0, "reading", "S: reading ~420k tokens…"},
		{0, 12 * time.Second, "thinking", "S: thinking (15 s)…"},
	} {
		p := &summaryProgress{label: "S", tokens: 420_000, eta: tc.eta, start: start, since: start, phase: tc.phase}
		if got := p.render(start.Add(tc.at)); got != tc.want {
			t.Errorf("%s at %s: %q", tc.phase, tc.at, got)
		}
	}
}
