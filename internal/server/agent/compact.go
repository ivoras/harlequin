package agent

import (
	"fmt"
	"strings"

	"github.com/ivoras/harlequin/internal/server/llm"
)

const (
	// compactMinChars: tool results (and tool-call arguments) shorter than this
	// are not worth eliding.
	compactMinChars = 600
	// elidedPrefix starts every stub.
	elidedPrefix = "[older tool result omitted to save context"
)

// compactStats describes what the newest request point of a replay did; Total
// counts every stubbed result and trimmed message in the returned prompt.
type compactStats struct {
	Elided, Trimmed, CharsFreed, TokensBefore, TokensAfter, Total int
}

// compactHistory is context compaction: it returns msgs with old tool results
// replaced by short stubs (tier 1) and, when that is not enough, assistant
// messages of earlier turns trimmed (tier 2: reasoning cleared, signatures
// dropped, long tool-call arguments replaced by a small JSON stub). Only those
// fields change: ToolCallID/Name and call ids stay, so every tool call still has
// its result and providers accept the request. msgs is not modified (the result
// is a copy when anything changed). Tier 2 leaves the newest keepTurns turns
// whole (at least the current one: a provider may validate its signatures, and
// the model is still using its own reasoning there).
//
// It is a stateless replay of the whole conversation, not a check of the
// current size: it walks msgs and, at every point where a request was sent (just
// before each assistant message, and at the end), applies the rule "over
// threshold tokens -> compact the oldest items until at 60% of the threshold".
// Each step and each turn (which reloads the full messages from the session
// store) therefore repeats the decisions of the ones before it and only ever
// adds stubs at the newest point. That keeps the prompt prefix byte-stable for
// provider-side caching; re-deciding from the current size alone would move the
// cut-off every turn.
//
// Any change to an earlier message costs a cache miss on the whole prompt, so a
// point changes something only when it is worth it: when it gets back to the
// target, or frees at least a tenth of the threshold at once. Without that, a
// conversation stuck over the threshold (nothing old left to cut) would stub the
// newest eligible result at every step and pay full price for every request.
//
// At each point the newest keep tool results stay whole, and so do the results
// of the step that just ran: the model has not read those yet.
func compactHistory(msgs []llm.Message, tools []llm.Tool, threshold, keep, keepTurns int) ([]llm.Message, compactStats) {
	st := compactStats{}
	if threshold <= 0 {
		return msgs, st
	}
	if keep < 0 {
		keep = 0
	}
	keepTurns = max(keepTurns, 1)
	target, minBatch := threshold*6/10, threshold/10
	est := llm.EstimateMessagesTokens(nil, tools)
	out := msgs
	copied := false
	var results, calls []int     // tool / assistant messages so far, oldest first
	nextResult, nextCall := 0, 0 // the ones before are done (compacted or not worth it)
	var turns []int              // len(calls) at each user message: where each turn's calls start
	lastAsst := -1
	point := func() {
		st.Elided, st.Trimmed, st.CharsFreed, st.TokensBefore = 0, 0, 0, est
		if est > threshold {
			type cut struct {
				i int
				m llm.Message
			}
			var plan []cut
			e := est
			try := func(i int, m llm.Message) {
				plan = append(plan, cut{i, m})
				e -= llm.EstimateMessageTokens(out[i]) - llm.EstimateMessageTokens(m)
			}
			limit := len(results) - keep
			for limit > 0 && results[limit-1] > lastAsst { // this step's results: unread
				limit--
			}
			r := nextResult
			for ; r < limit && e > target; r++ {
				if m, ok := stubResult(out[results[r]]); ok {
					try(results[r], m)
				}
			}
			callsBefore := 0 // calls of the turns older than the newest keepTurns
			if len(turns) >= keepTurns {
				callsBefore = turns[len(turns)-keepTurns]
			}
			c := nextCall
			for ; c < callsBefore && e > target; c++ {
				if m, ok := trimCall(out[calls[c]]); ok {
					try(calls[c], m)
				}
			}
			if len(plan) > 0 && (e <= target || est-e >= minBatch) {
				if !copied {
					out, copied = append([]llm.Message(nil), msgs...), true
				}
				for _, p := range plan {
					st.CharsFreed += msgChars(out[p.i]) - msgChars(p.m)
					if p.m.Role == llm.RoleTool {
						st.Elided++
					} else {
						st.Trimmed++
					}
					out[p.i] = p.m
				}
				st.Total += len(plan)
				est, nextResult, nextCall = e, r, c
			}
		}
		st.TokensAfter = est
	}
	for i, m := range msgs {
		switch m.Role {
		case llm.RoleAssistant:
			point()
			lastAsst = i
			calls = append(calls, i)
		case llm.RoleUser:
			turns = append(turns, len(calls))
		}
		est += llm.EstimateMessageTokens(m)
		if m.Role == llm.RoleTool {
			results = append(results, i)
		}
	}
	point()
	return out, st
}

// stubResult replaces a large tool result with a stub; false when it is too
// small or already one.
func stubResult(m llm.Message) (llm.Message, bool) {
	if len(m.Content) < compactMinChars || strings.HasPrefix(m.Content, elidedPrefix) {
		return m, false
	}
	m.Content = fmt.Sprintf("%s: %d characters. Call the tool again if you need it.]", elidedPrefix, len(m.Content))
	return m, true
}

// trimCall clears an assistant message's reasoning and its tool calls'
// signatures and long arguments (the stub stays valid JSON: providers parse
// arguments); false when there is nothing to trim.
func trimCall(m llm.Message) (llm.Message, bool) {
	changed := m.ReasoningContent != ""
	m.ReasoningContent = ""
	var tcs []llm.ToolCall
	for j, tc := range m.ToolCalls {
		long := len(tc.Function.Arguments) >= compactMinChars
		if len(tc.ExtraContent) == 0 && !long {
			continue
		}
		if tcs == nil {
			tcs = append([]llm.ToolCall(nil), m.ToolCalls...)
		}
		tcs[j].ExtraContent = nil
		if long {
			tcs[j].Function.Arguments = fmt.Sprintf(`{"omitted":"older arguments, %d characters"}`, len(tc.Function.Arguments))
		}
	}
	if tcs != nil {
		m.ToolCalls, changed = tcs, true
	}
	return m, changed
}

func msgChars(m llm.Message) int {
	n := len(m.Content) + len(m.ReasoningContent)
	for _, tc := range m.ToolCalls {
		n += len(tc.Function.Arguments) + len(tc.ExtraContent)
	}
	return n
}
