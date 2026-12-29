package diskspace

import (
	"fmt"
	"strings"

	"github.com/docker/go-units"
)

// Output says how the finished artifact uses disk relative to the cache.
// Callers pick the kind for their output format; Compute turns it into bytes.
type Output int

const (
	// OutputCopy writes a full copy of every blob: a docker-archive tar or
	// an OCI archive tar.
	OutputCopy Output = iota
	// OutputLink renames or hard-links blobs into place, as an OCI layout
	// directory or mpull's files do. It costs nothing on the cache's disk
	// and a full copy on any other disk.
	OutputLink
	// OutputNone writes no local artifact, as a push-only run does.
	OutputNone
)

// ArtifactBytes is the space the artifact takes beyond the cache.
func ArtifactBytes(out Output, total int64, sameDevice bool) int64 {
	switch out {
	case OutputCopy:
		return total
	case OutputLink:
		if sameDevice {
			return 0
		}
		return total
	default:
		return 0
	}
}

const minMargin = 512 << 20

// Margin is the headroom kept on top of n bytes: 5% of n, at least 512 MB.
// Nothing is needed, so no margin either, when n is zero.
func Margin(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if m := n / 20; m > minMargin {
		return m
	}
	return minMargin
}

// Request describes one pull.
type Request struct {
	Total      int64 // bytes of every blob the artifact holds
	Downloaded int64 // bytes of Total already in the cache
	Largest    int64 // size of the largest blob
	Output     Output
	// KeepCache keeps blobs after the artifact is written, which rules out
	// deleting each blob once it is in the tar.
	KeepCache bool
}

// Disk is a directory and the bytes free on its file system.
type Disk struct {
	Path string
	Free int64
}

// Requirement is what one disk must hold.
type Requirement struct {
	Path string
	Need int64
	Free int64
}

// OK reports whether the disk has room.
func (r Requirement) OK() bool { return r.Need <= r.Free }

// Plan is the outcome of Compute.
type Plan struct {
	// Disks has one entry when the cache and output share a file system
	// (or there is no output), otherwise the cache disk then the output disk.
	Disks []Requirement
	// LowSpace means the full artifact does not fit next to the cache, but
	// it does when each blob is deleted from the cache once written to the
	// tar. Disks already reflects that smaller need.
	LowSpace bool
}

// Compute works out how much space a pull needs on each disk. The cache
// needs the bytes still to download; the output needs ArtifactBytes. Each
// disk also keeps Margin of headroom.
func Compute(req Request, cache, output Disk, sameDevice bool) Plan {
	remaining := req.Total - req.Downloaded
	if remaining < 0 {
		remaining = 0
	}
	artifact := ArtifactBytes(req.Output, req.Total, sameDevice)

	if !sameDevice && artifact > 0 {
		return Plan{Disks: []Requirement{
			{Path: cache.Path, Need: withMargin(remaining), Free: cache.Free},
			{Path: output.Path, Need: withMargin(artifact), Free: output.Free},
		}}
	}

	r := Requirement{Path: cache.Path, Need: withMargin(remaining + artifact), Free: cache.Free}
	plan := Plan{Disks: []Requirement{r}}
	if r.OK() || req.Output != OutputCopy || req.KeepCache || artifact == 0 {
		return plan
	}
	// Writing the tar while deleting each blob it has taken peaks at the
	// full cache plus the largest blob, present in both places at once.
	low := withMargin(remaining + req.Largest)
	if low <= cache.Free {
		plan.Disks[0].Need = low
		plan.LowSpace = true
	}
	return plan
}

func withMargin(n int64) int64 { return n + Margin(n) }

// Err returns a *ShortError for the first disk without room, or nil.
func (p Plan) Err() error {
	for _, d := range p.Disks {
		if !d.OK() {
			return &ShortError{Path: d.Path, Need: d.Need, Free: d.Free}
		}
	}
	return nil
}

// ShortError is a disk that cannot hold what a pull needs.
type ShortError struct {
	Path string
	Need int64
	Free int64
}

func (e *ShortError) Error() string {
	return fmt.Sprintf("not enough disk space on %s: need %s, %s available", e.Path, Size(e.Need), Size(e.Free))
}

// WithHints appends one suggestion per line to err.
func WithHints(err error, hints ...string) error {
	if len(hints) == 0 {
		return err
	}
	return fmt.Errorf("%w\n  try: %s", err, strings.Join(hints, "\n       "))
}

// ParseSize reads a size such as "100G" or "512MiB" in 1024-based units.
// An empty string or "0" means no limit and returns 0.
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	n, err := units.RAMInBytes(s)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", s, err)
	}
	if n < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n, nil
}

// Cache is the blob cache that FitCache trims.
type Cache interface {
	CacheUsage() (int64, error)
	Evict(need int64, protect []string) (int64, error)
}

// FitCache makes room so that adding need bytes keeps the cache within max
// bytes, evicting least recently used blobs not in protect. A max of zero
// or less means no limit. It returns the bytes evicted, and an error when
// the cache would still exceed max.
func FitCache(c Cache, max, need int64, protect []string) (int64, error) {
	if max <= 0 {
		return 0, nil
	}
	used, err := c.CacheUsage()
	if err != nil {
		return 0, err
	}
	over := used + need - max
	if over <= 0 {
		return 0, nil
	}
	freed, err := c.Evict(over, protect)
	if err != nil {
		return freed, fmt.Errorf("evict cache: %w", err)
	}
	if freed < over {
		return freed, fmt.Errorf("cache.max_size is %s: the cache holds %s after evicting %s and this pull adds %s",
			Size(max), Size(used-freed), Size(freed), Size(need))
	}
	return freed, nil
}
