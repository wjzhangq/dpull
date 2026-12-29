package progress

import (
	"testing"
	"time"
)

func TestSpeedWindowRatesRecentBytes(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	now := start
	w := newSpeedWindow(4 * time.Second)
	w.now = func() time.Time { return now }

	w.observe(0)
	now = now.Add(time.Second)
	w.observe(1000)
	now = now.Add(time.Second)
	w.observe(3000)

	got := w.rate()
	// From the first sample to now is 2s and 3000 bytes.
	if got < 1400 || got > 1600 {
		t.Fatalf("rate = %v, want about 1500 B/s", got)
	}

	now = now.Add(10 * time.Second)
	if got := w.rate(); got != 0 {
		t.Fatalf("stalled rate = %v, want 0", got)
	}
}

func TestMeterBaselineIsNotThroughput(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	now := start
	m := newMeter(4 * time.Second)
	m.speed.now = func() time.Time { return now }

	if got := m.set("cached", 5_000, false); got != 5_000 {
		t.Fatalf("downloaded = %d", got)
	}
	// Already-on-disk bytes must not look like a burst of speed.
	if got := m.rate(); got != 0 {
		t.Fatalf("baseline rate = %v", got)
	}

	now = now.Add(time.Second)
	m.set("layer", 0, true)
	now = now.Add(time.Second)
	m.set("layer", 2000, true)
	now = now.Add(time.Second)
	got := m.set("layer", 4000, true)
	if got != 9_000 {
		t.Fatalf("downloaded = %d, want 9000", got)
	}
	rate := m.rate()
	if rate < 1800 || rate > 2200 {
		t.Fatalf("rate = %v, want about 2000 B/s", rate)
	}
}
