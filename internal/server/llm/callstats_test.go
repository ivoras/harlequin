package llm

import (
	"errors"
	"testing"
	"time"
)

func TestFormatCallStats(t *testing.T) {
	c := 0.00012
	u := &Usage{PromptTokens: 100, CompletionTokens: 7, Cost: &c}
	u.PromptTokensDetails = &struct {
		CachedTokens int `json:"cached_tokens"`
	}{CachedTokens: 60}
	got := formatCallStats("chat", "m/x", u, 1500*time.Millisecond, 400*time.Millisecond, true, nil, 250*time.Millisecond, 3)
	want := "llm[chat]: done model=m/x prompt=100 cached=60 completion=7 ttft_ms=400 total_ms=1500 cost_usd=0.00012 ok=true ttft_avg_1h_ms=250 ttft_avg_1h_n=3"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	got = formatCallStats("chat", "m", nil, time.Second, 0, false, errors.New("x"), 0, 0)
	want = "llm[chat]: done model=m prompt=-1 cached=-1 completion=-1 ttft_ms=-1 total_ms=1000 cost_usd=-1 ok=false ttft_avg_1h_ms=0 ttft_avg_1h_n=0"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestIsSlowWait(t *testing.T) {
	s := time.Second
	for _, c := range []struct {
		name      string
		wait, avg time.Duration
		n         int
		want      bool
	}{
		{"well above average", 20 * s, 6 * s, 10, true},
		{"within 1.5x", 8 * s, 6 * s, 10, false},
		{"too few samples", 20 * s, 6 * s, 4, false},
		{"fast provider, tiny absolute wait", 2 * s, 500 * time.Millisecond, 10, false},
	} {
		if got := isSlowWait(c.wait, c.avg, c.n); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	var tr ttftTracker
	t0 := time.Now()
	tr.add(t0, 2*s)
	tr.add(t0.Add(30*time.Minute), 4*s)
	if a, n := tr.avg(t0.Add(45 * time.Minute)); a != 3*s || n != 2 {
		t.Fatalf("avg %v n=%d", a, n)
	}
	if a, n := tr.avg(t0.Add(80 * time.Minute)); a != 4*s || n != 1 { // first sample aged out
		t.Fatalf("after window: avg %v n=%d", a, n)
	}
}
