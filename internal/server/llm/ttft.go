package llm

import (
	"sync"
	"time"
)

const (
	// ttftWindow is how far back the "usual wait" average looks.
	ttftWindow = time.Hour
	// slowWaitFactor: a first-token wait above this many times the usual one
	// counts as the provider being slow.
	slowWaitFactor = 1.5
	// slowMinSamples / slowMinWait keep the notice honest: a lone sample is no
	// baseline, and 1.5x of a sub-second average is not something to tell users.
	slowMinSamples = 5
	slowMinWait    = 5 * time.Second
)

// ttftTracker keeps the first-token waits of one provider's calls over the last
// ttftWindow. Safe for concurrent use.
type ttftTracker struct {
	mu      sync.Mutex
	samples []ttftSample
}

type ttftSample struct {
	at   time.Time
	wait time.Duration
}

// avg returns the mean wait and sample count over the window ending at now,
// pruning older samples. Call it before add so a call is judged against the
// calls before it.
func (t *ttftTracker) avg(now time.Time) (time.Duration, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := 0
	for i < len(t.samples) && now.Sub(t.samples[i].at) > ttftWindow {
		i++
	}
	t.samples = t.samples[i:]
	if len(t.samples) == 0 {
		return 0, 0
	}
	var sum time.Duration
	for _, s := range t.samples {
		sum += s.wait
	}
	return sum / time.Duration(len(t.samples)), len(t.samples)
}

func (t *ttftTracker) add(now time.Time, wait time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.samples = append(t.samples, ttftSample{now, wait})
}

// isSlowWait reports whether wait is unusually long against the recent average.
func isSlowWait(wait, avg time.Duration, n int) bool {
	return n >= slowMinSamples && wait >= slowMinWait && float64(wait) > slowWaitFactor*float64(avg)
}
