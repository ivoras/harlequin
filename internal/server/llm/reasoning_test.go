package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Per-model options shape the request: reasoning_effort is sent when set (a
// request's own effort replaces it; neither is sent with DisableThinking), and earlier reasoning and tool-call signatures
// (extra_content) go back unless dropped. A streamed signature is kept on the
// returned tool call.
func TestModelOptionsInRequest(t *testing.T) {
	const sig = `{"google":{"thought_signature":"AY89"}}`
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","extra_content":`+sig+`,"function":{"name":"calc","arguments":""}}]}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	p := NewOpenAICompatible("chat", srv.URL, "", "keep")
	p.SetModelOptions(map[string]ModelOptions{"keep": {ReasoningEffort: "high"}, "drop": {DropReasoning: true, DropSignatures: true}})
	msgs := []Message{{Role: RoleUser, Content: "q"}, {Role: RoleAssistant, Content: "a", ReasoningContent: "why",
		ToolCalls: []ToolCall{{ID: "c0", Type: "function", Function: FunctionCall{Name: "calc"}, ExtraContent: json.RawMessage(sig)}}}}
	send := func(req ChatRequest) (effort, reasoning, extra any) {
		t.Helper()
		ch, err := p.Chat(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		for c := range ch {
			if c.Done && (len(c.ToolCalls) != 1 || string(c.ToolCalls[0].ExtraContent) != sig) {
				t.Fatalf("streamed tool calls = %+v", c.ToolCalls)
			}
		}
		m := got["messages"].([]any)[1].(map[string]any)
		return got["reasoning_effort"], m["reasoning_content"], m["tool_calls"].([]any)[0].(map[string]any)["extra_content"]
	}
	if e, r, x := send(ChatRequest{Model: "keep", Messages: msgs}); e != "high" || r != "why" || x == nil {
		t.Fatalf("keep: effort=%v reasoning=%v extra=%v", e, r, x)
	}
	if e, _, _ := send(ChatRequest{Model: "keep", Messages: msgs, ReasoningEffort: "low"}); e != "low" {
		t.Fatalf("request effort did not replace the configured one: %v", e)
	}
	if e, _, _ := send(ChatRequest{Model: "keep", Messages: msgs, ReasoningEffort: "low", DisableThinking: true}); e != nil {
		t.Fatalf("DisableThinking still sent effort %v", e)
	}
	if e, r, x := send(ChatRequest{Model: "drop", Messages: msgs}); e != nil || r != nil || x != nil {
		t.Fatalf("drop: effort=%v reasoning=%v extra=%v", e, r, x)
	}
	if msgs[1].ReasoningContent != "why" || msgs[1].ToolCalls[0].ExtraContent == nil {
		t.Fatal("dropping changed the caller's messages")
	}
}
