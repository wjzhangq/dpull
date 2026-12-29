package progress

import (
	"fmt"
	"sync"
	"time"

	"github.com/docker/go-units"
	"github.com/vbauerster/mpb/v8"
	"github.com/vbauerster/mpb/v8/decor"
)

// maxLayerBars limits how many layer rows share the screen with the total.
// A manifest with a hundred layers otherwise fills the terminal, and the
// layers that are actually moving are discarded.
const maxLayerBars = 8

// BarTracker displays one pinned total and the layers downloading right now.
type BarTracker struct {
	mu        sync.Mutex
	container *mpb.Progress
	totalBar  *mpb.Bar
	totalSize int64
	bars      map[string]*mpb.Bar
	meta      map[string]blobMeta
	meter     *meter
}

type blobMeta struct {
	size  int64
	index int
	total int
}

// NewBarTracker creates a new progress bar tracker.
func NewBarTracker(totalSize int64) *BarTracker {
	t := &BarTracker{
		container: mpb.New(
			mpb.WithWidth(64),
			mpb.PopCompletedMode(),
		),
		totalSize: totalSize,
		bars:      make(map[string]*mpb.Bar),
		meta:      make(map[string]blobMeta),
		meter:     newMeter(4 * time.Second),
	}
	if totalSize <= 0 {
		return t
	}
	t.totalBar = t.container.AddBar(totalSize,
		mpb.BarPriority(0),
		mpb.BarNoPop(),
		mpb.PrependDecorators(
			decor.Name("total", decor.WCSyncSpace),
			decor.Counters(decor.SizeB1024(0), "%6.1f / %6.1f", decor.WCSyncSpace),
		),
		mpb.AppendDecorators(
			decor.NewPercentage("%d", decor.WCSyncSpace),
			decor.Any(func(decor.Statistics) string {
				return " " + speedText(t.meter.rate())
			}),
			decor.Any(func(s decor.Statistics) string {
				eta := etaText(s.Current, s.Total, t.meter.rate())
				if eta == "" {
					return ""
				}
				return " ETA " + eta
			}),
		),
	)
	return t
}

// AddBlob records a layer. The row is created when bytes start moving,
// so completed and pending layers do not fill the terminal.
func (t *BarTracker) AddBlob(digest string, size int64, index, total int) {
	if t.container == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.meta[digest] = blobMeta{size: size, index: index, total: total}
}

// UpdateBlob updates progress for a specific blob.
func (t *BarTracker) UpdateBlob(digest string, downloaded int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	sum := t.meter.set(digest, downloaded, true)
	t.paint(sum)

	meta, ok := t.meta[digest]
	if !ok || meta.size <= 0 {
		return
	}
	if downloaded >= meta.size {
		t.finishLayer(digest, meta.size)
		return
	}
	t.ensureBar(digest, meta)
	if bar := t.bars[digest]; bar != nil {
		bar.SetCurrent(downloaded)
	}
}

// CompleteBlob marks a blob as complete. Bytes already saved before this
// run are counted in the total, but not as current speed.
func (t *BarTracker) CompleteBlob(digest string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	meta := t.meta[digest]
	sum := t.meter.set(digest, meta.size, false)
	t.paint(sum)
	t.finishLayer(digest, meta.size)
}

// SetTotal sets the total size for a blob (for late initialization).
func (t *BarTracker) SetTotal(digest string, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	meta := t.meta[digest]
	meta.size = total
	t.meta[digest] = meta
	if bar := t.bars[digest]; bar != nil && total > 0 {
		bar.SetTotal(total, false)
	}
}

// Wait waits until the bars stop. A finished download completes the total
// line. An interrupted one is shut down so Wait cannot block on a layer
// that never reached its size.
func (t *BarTracker) Wait() {
	if t.container == nil {
		return
	}
	if t.totalBar != nil && t.totalSize > 0 && t.meter.downloaded() >= t.totalSize {
		t.totalBar.SetCurrent(t.totalSize)
		t.container.Wait()
		return
	}
	t.container.Shutdown()
}

// Summary returns a progress summary.
func (t *BarTracker) Summary() string {
	done := t.meter.downloaded()
	speed := t.meter.rate()
	pct := 0.0
	if t.totalSize > 0 {
		pct = float64(done) / float64(t.totalSize) * 100
	}
	eta := etaText(done, t.totalSize, speed)
	if eta == "" {
		eta = "calculating..."
	}
	return fmt.Sprintf("%.1f%% (%s / %s) at %s, ETA %s",
		pct,
		units.HumanSize(float64(done)),
		units.HumanSize(float64(t.totalSize)),
		speedText(speed),
		eta,
	)
}

// paint moves the pinned total. The last byte is left until Wait so the
// bar does not complete, and stop refreshing speed, while data is still moving.
func (t *BarTracker) paint(sum int64) {
	if t.totalBar == nil {
		return
	}
	if t.totalSize > 0 && sum >= t.totalSize {
		sum = t.totalSize - 1
	}
	if sum < 0 {
		sum = 0
	}
	t.totalBar.SetCurrent(sum)
}

func (t *BarTracker) ensureBar(digest string, meta blobMeta) {
	if t.bars[digest] != nil || len(t.bars) >= maxLayerBars {
		return
	}
	label := fmt.Sprintf("[%d/%d] %s", meta.index, meta.total, ShortLabel(digest))
	t.bars[digest] = t.container.AddBar(meta.size,
		mpb.BarPriority(1),
		mpb.PrependDecorators(
			decor.Name(label, decor.WCSyncSpace),
			decor.Counters(decor.SizeB1024(0), "%6.1f / %6.1f"),
		),
		mpb.AppendDecorators(
			decor.NewPercentage("%d", decor.WCSyncSpace),
		),
	)
}

func (t *BarTracker) finishLayer(digest string, size int64) {
	bar := t.bars[digest]
	if bar == nil || size <= 0 {
		return
	}
	bar.SetCurrent(size)
	delete(t.bars, digest)
}
