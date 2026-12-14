package ocrvision

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ivoras/harlequin/internal/server/llm"
)

type fakeProvider struct{ fail bool }

func (fakeProvider) Name() string { return "fake" }
func (f fakeProvider) Chat(_ context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	ch := make(chan llm.Chunk, 2)
	if f.fail {
		ch <- llm.Chunk{Err: errors.New("boom")}
	} else {
		ch <- llm.Chunk{TextDelta: "page:" + string(req.Messages[0].Images[0].Data)}
		ch <- llm.Chunk{Done: true}
	}
	close(ch)
	return ch, nil
}

// render "rasterises" page i of a 3-page document as its letter.
func render(_ []byte, _ int, pages []int) ([][]byte, error) {
	var out [][]byte
	for _, p := range pages {
		out = append(out, []byte{"abc"[p]})
	}
	return out, nil
}

// Only the asked pages are read, in order; any page error fails the call.
func TestPagesReadsTheGivenPages(t *testing.T) {
	r := &Reader{Provider: fakeProvider{}, Model: "m", Render: render}
	texts, err := r.Pages(context.Background(), "x.pdf", nil, []int{0, 2})
	if err != nil || strings.Join(texts, "|") != "page:a|page:c" {
		t.Fatalf("texts=%q err=%v", texts, err)
	}
	r.Provider = fakeProvider{fail: true}
	if _, err := r.Pages(context.Background(), "x.pdf", nil, []int{1}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err=%v", err)
	}
}

func TestOrgContextAndPrompt(t *testing.T) {
	if OrgContext("Acme", "  ") != "" {
		t.Fatal("no description must give no context")
	}
	if got := OrgContext("Acme", "Računovodstveni servis."); got != "Organisation: Acme. Računovodstveni servis." {
		t.Fatalf("got %q", got)
	}
	var seen atomic.Value
	r := &Reader{Provider: promptSpy{&seen}, Model: "m", Context: "CTX", Render: render}
	if _, err := r.Pages(context.Background(), "x.pdf", nil, []int{0}); err != nil || !strings.HasPrefix(seen.Load().(string), "CTX Transcribe") {
		t.Fatalf("prompt %q err=%v", seen.Load(), err)
	}
}

type promptSpy struct{ seen *atomic.Value }

func (promptSpy) Name() string { return "spy" }
func (p promptSpy) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	p.seen.Store(req.Messages[0].Content)
	return fakeProvider{}.Chat(ctx, req)
}
