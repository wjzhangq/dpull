package progress

import (
	"sync"
	"time"
)

// speedWindow is the recent throughput, not the average since the program
// started. A pause makes the rate fall, so a stalled transfer reads as 0.
type speedWindow struct {
	mu      sync.Mutex
	window  time.Duration
	samples []speedSample
	now     func() time.Time
}

type speedSample struct {
	at time.Time
	n  int64
}

func newSpeedWindow(window time.Duration) *speedWindow {
	if window <= 0 {
		window = 4 * time.Second
	}
	return &speedWindow{window: window}
}

func (w *speedWindow) clock() time.Time {
	w.mu.Lock()
	now := w.now
	w.mu.Unlock()
	if now != nil {
		return now()
	}
	return time.Now()
}

func (w *speedWindow) observe(n int64) {
	w.observeAt(w.clock(), n)
}

func (w *speedWindow) observeAt(at time.Time, n int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.samples = append(w.samples, speedSample{at: at, n: n})
	w.trim(at)
}

func (w *speedWindow) rate() float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if w.now != nil {
		now = w.now()
	}
	w.trim(now)
	if len(w.samples) == 0 {
		return 0
	}
	latest := w.samples[len(w.samples)-1]
	if latest.at.Before(now.Add(-w.window)) {
		return 0
	}
	base := w.samples[0]
	dt := now.Sub(base.at).Seconds()
	if dt < 0.05 {
		return 0
	}
	delta := latest.n - base.n
	if delta <= 0 {
		return 0
	}
	return float64(delta) / dt
}

// trim keeps the newest sample at or before the cutoff, plus everything after it.
func (w *speedWindow) trim(now time.Time) {
	cutoff := now.Add(-w.window)
	i := 0
	for i < len(w.samples)-1 && !w.samples[i+1].at.After(cutoff) {
		i++
	}
	if i > 0 {
		w.samples = w.samples[i:]
	}
}
