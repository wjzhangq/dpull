package progress

import (
	"fmt"
	"sync"
	"time"

	"github.com/docker/go-units"
)

// PlainTracker prints one overall line instead of a row per layer.
type PlainTracker struct {
	mu        sync.Mutex
	blobs     map[string]*blobProgress
	meter     *meter
	totalSize int64
	lastPrint time.Time
}

type blobProgress struct {
	digest     string
	size       int64
	downloaded int64
	index      int
	total      int
	live       bool
}

// NewPlainTracker creates a new plain text progress tracker.
func NewPlainTracker(totalSize int64) *PlainTracker {
	return &PlainTracker{
		blobs:     make(map[string]*blobProgress),
		meter:     newMeter(4 * time.Second),
		totalSize: totalSize,
	}
}

// AddBlob registers a blob for tracking.
func (t *PlainTracker) AddBlob(digest string, size int64, index, total int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.blobs[digest] = &blobProgress{
		digest: digest,
		size:   size,
		index:  index,
		total:  total,
	}
}

// UpdateBlob refreshes the single overall line.
func (t *PlainTracker) UpdateBlob(digest string, downloaded int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if blob, ok := t.blobs[digest]; ok {
		blob.downloaded = downloaded
		blob.live = true
	}
	t.meter.set(digest, downloaded, true)
	if time.Since(t.lastPrint) < 200*time.Millisecond {
		return
	}
	t.lastPrint = time.Now()
	t.printOverall(false)
}

// CompleteBlob counts a finished blob. Cached layers are included in the
// total without a line each; a layer transferred in this run prints once.
func (t *PlainTracker) CompleteBlob(digest string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	blob, ok := t.blobs[digest]
	size := int64(0)
	live := false
	if ok {
		size = blob.size
		live = blob.live
		blob.downloaded = size
	}
	t.meter.set(digest, size, false)
	if !live {
		return
	}
	fmt.Printf("\n[%d/%d] %s complete (%s)\n",
		blob.index,
		blob.total,
		ShortLabel(digest),
		units.HumanSize(float64(size)),
	)
	t.printOverall(true)
}

// SetTotal updates the total size for a blob.
func (t *PlainTracker) SetTotal(digest string, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if blob, ok := t.blobs[digest]; ok {
		blob.size = total
	}
}

// Wait ends the current overall line.
func (t *PlainTracker) Wait() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.lastPrint.IsZero() {
		fmt.Println()
	}
}

// Summary returns overall progress summary.
func (t *PlainTracker) Summary() string {
	return t.line()
}

func (t *PlainTracker) printOverall(force bool) {
	if !force && t.lastPrint.IsZero() {
		return
	}
	fmt.Print("\r" + t.line())
}

func (t *PlainTracker) line() string {
	done := t.meter.downloaded()
	speed := t.meter.rate()
	pct := 0.0
	if t.totalSize > 0 {
		pct = float64(done) / float64(t.totalSize) * 100
	}
	text := fmt.Sprintf("total %5.1f%%  %s / %s  %s",
		pct,
		units.HumanSize(float64(done)),
		units.HumanSize(float64(t.totalSize)),
		speedText(speed),
	)
	if eta := etaText(done, t.totalSize, speed); eta != "" {
		text += "  ETA " + eta
	}
	return text
}
