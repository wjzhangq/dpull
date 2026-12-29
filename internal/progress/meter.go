package progress

import (
	"sync"
	"time"
)

// meter sums per-blob progress. The first value seen for a blob is a
// baseline (already on disk) and does not count as throughput.
type meter struct {
	mu    sync.Mutex
	cur   map[string]int64
	sum   int64
	speed *speedWindow
}

func newMeter(window time.Duration) *meter {
	return &meter{
		cur:   make(map[string]int64),
		speed: newSpeedWindow(window),
	}
}

func (m *meter) set(id string, n int64, live bool) int64 {
	if n < 0 {
		n = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, seen := m.cur[id]
	m.cur[id] = n
	m.sum += n - prev
	if m.sum < 0 {
		m.sum = 0
	}
	if live && seen && n > prev {
		m.speed.observe(m.sum)
	}
	return m.sum
}

func (m *meter) downloaded() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sum
}

func (m *meter) rate() float64 {
	return m.speed.rate()
}
