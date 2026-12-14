package agent

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/server/sessionlog"
	"github.com/ivoras/harlequin/internal/shared/types"
)

const (
	// summaryTriggerPct: a request still over this share of the chat model's
	// window after stubbing and trimming gets its oldest turns summarised.
	summaryTriggerPct = 80
	// summaryMsgChars / summaryToolChars cap each message and each tool call or
	// result in the transcript the aux model reads.
	summaryMsgChars  = 8000
	summaryToolChars = 1500
)

// summarySystemPrompt follows the shape of Claude Code's compaction prompt:
// fixed sections, the user's own words kept, corrections called out, and the
// state where the summarised part ends.
const summarySystemPrompt = `You compress the older part of a long conversation between a user and an AI assistant (including the assistant's tool calls) into a summary. The assistant will read your summary instead of those messages, and the newest turns follow it unchanged, so the summary must let it carry on without asking the user to repeat anything.

Write these sections, in this order, with these headings:

1. Requests and intent: every task the user asked for, in order, what they wanted exactly, and how far each got (done, partly done, abandoned).
2. User's messages: every message the user wrote, in order. Quote short ones word for word; for long ones (pasted tables, documents) quote the instruction and describe the pasted data in one line.
3. Corrections and rules: everything the user said was wrong, how it was fixed, and every standing rule or preference they set (formats, fonts, naming, what to check, what never to do). Mark these clearly: the assistant must not repeat a corrected mistake.
4. Facts and figures: names, dates, amounts, account numbers, totals, reconciliation results and other facts established, exactly as written.
5. Documents and files: every document or file used or produced, with its id or path exactly as written (e.g. u.12, p3.40, tmp://report.xlsx), and what it contains or was used for.
6. Skills and memory: skills that were loaded (their tools must be loaded again to be used) and skills or memories the assistant created or changed.
7. Open work: unfinished tasks, open questions, and what was being worked on when this part of the conversation ends.

Drop small talk and the step-by-step mechanics of tool calls, but keep their results. Write in the language the user writes in. Be complete rather than short: at most about 5000 words. When you are given an earlier summary, merge it with the new part into one summary with the same sections: keep its content (and its list of user messages), and add to it. Reply with only the summary.`

// sessionSummary is the part of a session's history the model sees as a summary:
// history[:from] is covered by text.
type sessionSummary struct {
	history []types.Message
	from    int
	text    string
}

// loadSessionSummary reads the summary in use (see session.CurrentSummary).
func (a *Agent) loadSessionSummary(ctx context.Context, rc *runContext, history []types.Message) *sessionSummary {
	s := &sessionSummary{history: history}
	if sum, from, err := a.Sessions.CurrentSummary(ctx, rc.sessDB, rc.sessionID, history); err == nil && sum != nil {
		s.from, s.text = from, sum.Text
	}
	return s
}

// withSummary appends the summary to the system prompt.
func withSummary(systemPrompt, summary string) string {
	if summary == "" {
		return systemPrompt
	}
	return systemPrompt + "\n\n# Earlier conversation (summary)\n" +
		"The oldest part of this conversation was replaced by the summary below to fit the context window. The user still sees those messages, but you do not: details not in the summary (earlier tool results, document contents) are gone from your view. Re-read documents or re-run tools when you need them, and say so rather than guess.\n\n" +
		summary
}

// summaryCut is the index of the user message that starts the turns to keep
// whole: the newest keepTurns turns or, if that leaves nothing to summarise,
// only the current one. -1 when there is nothing before it to summarise.
func summaryCut(history []types.Message, from, keepTurns int) int {
	var users []int
	for i := from; i < len(history); i++ {
		if history[i].Role == llm.RoleUser {
			users = append(users, i)
		}
	}
	for _, k := range []int{max(keepTurns, 1), 1} {
		if n := len(users) - k; n >= 0 && users[n] > from {
			return users[n]
		}
	}
	return -1
}

// summarizeOldTurns replaces the turns before the kept ones with an aux-model
// summary (merged with any earlier one), stores it on the session, notifies the
// user, and returns msgs rebuilt on it. msgs must be [system] +
// modelHistory(s.history[s.from:]) + this turn's newer messages. false when
// there is nothing to summarise or the aux model failed (the turn goes on).
func (a *Agent) summarizeOldTurns(ctx context.Context, rc *runContext, s *sessionSummary, msgs []llm.Message, systemPrompt string) ([]llm.Message, bool) {
	cut := summaryCut(s.history, s.from, a.CompactKeepTurns)
	if cut < 0 {
		return msgs, false
	}
	part := s.history[s.from:cut]
	text := s.text
	chunks := transcriptChunks(part, a.summaryChunkTokens())
	defer rc.emit(types.StreamEvent{Type: types.SSEStatus}) // clear the progress line, whatever happens
	for i, chunk := range chunks {
		label := "Summarizing earlier conversation"
		if len(chunks) > 1 {
			label += fmt.Sprintf(" (part %d of %d)", i+1, len(chunks))
		}
		next, err := a.summarizeChunk(ctx, text, chunk, label, rc.emit)
		if err != nil || strings.TrimSpace(next) == "" {
			log.Printf("agent: session %d: summarising %d messages failed: %v", rc.sessionID, len(part), err)
			return msgs, false
		}
		text = strings.TrimSpace(next)
	}
	through := s.history[cut-1].ID
	if err := a.Sessions.AddSummary(ctx, rc.sessDB, rc.sessionID, through, text, a.BackgroundModel); err != nil {
		log.Printf("agent: session %d: storing summary: %v", rc.sessionID, err)
		return msgs, false
	}
	dropped := len(modelHistory(part)) // modelHistory splits cleanly at a user message
	out := append([]llm.Message{{Role: llm.RoleSystem, Content: withSummary(systemPrompt, text)}}, msgs[1+dropped:]...)
	s.from, s.text = cut, text

	before, after := llm.EstimateMessagesTokens(msgs, nil), llm.EstimateMessagesTokens(out, nil)
	log.Printf("agent: session %d summarised %d messages (through id %d), ~%d -> ~%d tokens", rc.sessionID, len(part), through, before, after)
	a.logEvent(ctx, rc, sessionlog.TypeContextSummarized, map[string]any{
		"messages": len(part), "through": through, "summary_chars": len(text), "tokens_before": before, "tokens_after": after,
	})
	kept := 0
	for _, m := range s.history[cut:] {
		if m.Role == llm.RoleUser {
			kept++
		}
	}
	rc.emit(types.StreamEvent{Type: types.SSEContextSummarized, Text: text, KeptTurns: kept})
	if a.Notify != nil {
		_, _ = a.Notify.Create(ctx, rc.userDB, types.Notification{
			Title: "Conversation summarized",
			Description: "This conversation grew too long for the AI model's context window, even after the usual trimming of old tool output, " +
				"so its oldest part was replaced by a summary. The full conversation is still saved and visible to you, but the assistant now works " +
				"from the summary: details from that part may be lost, and its answers about earlier work may be less accurate. " +
				"Starting a new conversation for a new task avoids this.",
		})
	}
	return out, true
}

// summaryChunkTokens is how much transcript one aux call reads: half the aux
// model's window, leaving room for the running summary and the answer.
func (a *Agent) summaryChunkTokens() int {
	if a.ContextMax != nil {
		if w := a.ContextMax(a.BackgroundModel); w > 0 {
			return w / 2
		}
	}
	return 64000
}

// summarizeChunk streams one aux call, reporting its progress as status events
// headed by label (see summaryProgress).
func (a *Agent) summarizeChunk(ctx context.Context, summary, chunk, label string, emit EmitFunc) (string, error) {
	user := "Conversation part to summarise:\n\n" + chunk
	if summary != "" {
		user = "Summary of the conversation before this part:\n\n" + summary + "\n\n---\n\n" + user + "\n\nWrite the updated summary, covering both."
	}
	req := llm.ChatRequest{
		Model: a.BackgroundModel,
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: summarySystemPrompt},
			{Role: llm.RoleUser, Content: user},
		},
		Temperature: new(0.2),
	}
	p := &summaryProgress{label: label, tokens: llm.EstimateMessagesTokens(req.Messages, nil), start: time.Now()}
	if a.PrefillRate != nil {
		if rate := a.PrefillRate(a.BackgroundModel); rate > 0 {
			p.eta = time.Duration(float64(p.tokens) / rate * float64(time.Second))
		}
	}
	p.emit = func(s string) { emit(types.StreamEvent{Type: types.SSEStatus, Text: s}) }
	p.update("reading", 0)
	stop := make(chan struct{})
	var ticking sync.WaitGroup
	defer func() { close(stop); ticking.Wait() }() // no status may land after the caller's clear
	ticking.Add(1)
	go func() { // the countdown and the word count move between stream chunks too
		defer ticking.Done()
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				p.flush()
			}
		}
	}()

	stream, err := a.Provider.Chat(ctx, req)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for c := range stream {
		if c.Err != nil {
			return "", c.Err
		}
		switch {
		case c.TextDelta != "":
			text.WriteString(c.TextDelta)
			p.update("writing", len(strings.Fields(text.String())))
		case c.ThinkingDelta != "" && text.Len() == 0:
			p.update("thinking", 0)
		}
	}
	return text.String(), nil
}

// summaryProgress renders a summary call's progress line: reading (counting
// down the estimate from the model's recent prefill speed), thinking (elapsed),
// writing (words so far). A phase change is sent at once; the ticker sends
// countdown and word-count changes.
type summaryProgress struct {
	mu           sync.Mutex
	emit         func(string)
	label        string
	tokens       int
	eta          time.Duration // 0 = no estimate
	start, since time.Time     // call start; current phase start
	phase        string
	words        int
	sent         string
}

func (p *summaryProgress) update(phase string, words int) {
	p.mu.Lock()
	changed := phase != p.phase
	if changed {
		p.phase, p.since = phase, time.Now()
	}
	p.words = words
	p.mu.Unlock()
	if changed {
		p.flush()
	}
}

func (p *summaryProgress) flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.render(time.Now()); s != p.sent {
		p.sent = s
		p.emit(s)
	}
}

func (p *summaryProgress) render(now time.Time) string {
	var what string
	switch p.phase {
	case "reading":
		what = fmt.Sprintf("reading ~%dk tokens", (p.tokens+500)/1000)
		if p.eta > 0 {
			if left := p.eta - now.Sub(p.start); left > 0 {
				what += ", about " + roughDuration(left) + " left"
			} else {
				what += ", taking longer than estimated"
			}
		}
	case "thinking":
		what = "thinking (" + roughDuration(now.Sub(p.since)) + ")"
	default:
		what = fmt.Sprintf("writing the summary, %d words", p.words)
	}
	return p.label + ": " + what + "…"
}

// roughDuration: 5-second steps under a minute, whole minutes (rounded up) above.
func roughDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", max(5, int(d.Seconds()+4)/5*5))
	}
	return fmt.Sprintf("%d min", int((d+time.Minute-1)/time.Minute))
}

// transcriptChunks renders msgs as plain text, split into pieces of at most
// about maxTokens (a single oversized message is its own piece).
func transcriptChunks(msgs []types.Message, maxTokens int) []string {
	clip := func(s string, n int) string { return strings.ToValidUTF8(truncate(s, n), "") }
	var chunks []string
	var b strings.Builder
	tokens := 0
	for _, m := range msgs {
		var line string
		switch m.Role {
		case llm.RoleUser:
			line = "User: " + clip(m.Content, summaryMsgChars)
		case llm.RoleAssistant:
			if m.Content != "" {
				line = "Assistant: " + clip(m.Content, summaryMsgChars) + "\n"
			}
			for _, tc := range m.ToolCalls {
				line += fmt.Sprintf("Assistant called %s(%s)\n", tc.Name, clip(tc.Arguments, summaryToolChars))
			}
		case llm.RoleTool:
			line = fmt.Sprintf("Result of %s: %s", m.Name, clip(m.Content, summaryToolChars))
		default:
			line = "Error: " + clip(m.Content, summaryToolChars)
		}
		n := llm.EstimateTextTokens(line)
		if tokens > 0 && tokens+n > maxTokens {
			chunks, tokens = append(chunks, b.String()), 0
			b.Reset()
		}
		b.WriteString(strings.TrimRight(line, "\n") + "\n\n")
		tokens += n
	}
	if b.Len() > 0 {
		chunks = append(chunks, b.String())
	}
	return chunks
}
