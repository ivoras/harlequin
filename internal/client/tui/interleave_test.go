package tui

import (
	"testing"

	clientcfg "github.com/ivoras/harlequin/internal/client/config"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// Reasoning, answer text, and tool calls should land in the transcript in the
// order they occurred, not collapse into separate sections.
func TestStreamEventsInterleaveChronologically(t *testing.T) {
	m := &Model{cfg: &clientcfg.Config{ShowThinking: true}, styles: newStyles(), width: 80}

	events := []types.StreamEvent{
		{Type: types.SSEThinking, Thinking: "let me check the page"},
		{Type: types.SSEToken, Text: "Looking it up."},
		{Type: types.SSEToolCall, ToolName: "WebFetch", ToolArgs: `{"url":"x"}`},
		{Type: types.SSEToolResult, Output: "rate=0.85"},
		{Type: types.SSEThinking, Thinking: "now compute"},
		{Type: types.SSEToken, Text: "It costs 8.5 EUR."},
	}
	for _, ev := range events {
		m.handleStreamEvent(ev)
	}
	m.flushStreaming() // what streamEndMsg does at turn end

	var got []string
	for _, b := range m.blocks {
		got = append(got, b.role)
	}
	want := []string{"thinking", "assistant", "tool", "tool", "thinking", "assistant"}
	if len(got) != len(want) {
		t.Fatalf("block roles = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("block roles = %v, want %v", got, want)
		}
	}
	// Pre-tool reasoning must come before the tool block; post-tool after it.
	if m.blocks[0].text != "let me check the page" || m.blocks[4].text != "now compute" {
		t.Fatalf("thinking text misplaced: %q / %q", m.blocks[0].text, m.blocks[4].text)
	}
}

// A context summary is one divider, placed before the newest kept user
// messages; a later one (or a replay) replaces it.
func TestContextSummaryDividerPlacement(t *testing.T) {
	m := &Model{cfg: &clientcfg.Config{}, styles: newStyles(), width: 80}
	for _, r := range []string{"user", "assistant", "user", "assistant", "user"} {
		m.blocks = append(m.blocks, roleBlock{role: r, text: r})
	}
	for _, tc := range []struct{ kept, at int }{{2, 2}, {1, 4}, {9, 0}} {
		m.handleStreamEvent(types.StreamEvent{Type: types.SSEContextSummarized, Text: "S", KeptTurns: tc.kept})
		n, at := 0, -1
		for i, b := range m.blocks {
			if b.role == "summary" {
				n, at = n+1, i
			}
		}
		if n != 1 || at != tc.at || len(m.blocks) != 6 {
			t.Fatalf("kept %d: %d dividers, at %d of %d blocks", tc.kept, n, at, len(m.blocks))
		}
	}
}
