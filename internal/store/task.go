package store

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// TaskVersion is the task file format written by this build.
const TaskVersion = 2

// ModelPlatform marks an mpull task. Its Blobs are one per file, in file
// order, and may repeat a digest; it has no Images.
const ModelPlatform = "model"

// StageAssembling marks a task whose tar is being written in low-space
// mode, deleting each blob once the tar holds it. A blob deleted that way
// is pending again, so a failed run downloads it again on retry.
const StageAssembling = "assembling"

// TaskState represents the persistent state of a download task.
// Save and Mutate serialize writers so concurrent piece updates cannot
// persist a stale bitfield.
//
// For image tasks, Blobs is the deduplicated union of every image's layers,
// and Images records each platform's manifest and layer order. Platform,
// ManifestDigest and ConfigDigest mirror Images[0] so older builds can still
// read the file. Platform is what the pull asked for: one platform, a sorted
// comma-separated list, or "all". For mpull tasks, ManifestDigest is the
// file-list fingerprint.
type TaskState struct {
	mu             sync.Mutex   `json:"-"`
	TaskID         string       `json:"task_id"`
	Version        int          `json:"version"`
	Canonical      string       `json:"canonical"`
	Platform       string       `json:"platform"`
	ManifestDigest string       `json:"manifest_digest"`
	ConfigDigest   string       `json:"config_digest"`
	IndexDigest    string       `json:"index_digest,omitempty"`
	Images         []ImageState `json:"images,omitempty"`
	Format         string       `json:"format,omitempty"` // dpull output format of the last run: docker or oci
	Output         string       `json:"output,omitempty"`
	Includes       []string     `json:"includes,omitempty"`
	Excludes       []string     `json:"excludes,omitempty"`
	Stage          string       `json:"stage,omitempty"`
	Push           *PushInfo    `json:"push,omitempty"`
	Mirror         MirrorInfo   `json:"mirror"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
	TotalSize      int64        `json:"total_size"`
	Blobs          []BlobState  `json:"blobs"`
}

// ImageState is one platform of an image task. The raw manifest is cached
// as the blob ManifestDigest. Layers lists layer digests in manifest order
// (a digest may repeat); their download state lives in TaskState.Blobs.
type ImageState struct {
	Platform          string   `json:"platform"`
	ManifestDigest    string   `json:"manifest_digest"`
	ManifestMediaType string   `json:"manifest_media_type,omitempty"`
	ConfigDigest      string   `json:"config_digest"`
	ConfigSize        int64    `json:"config_size,omitempty"`
	Layers            []string `json:"layers"`
}

// MirrorInfo holds mirror configuration used for this task
type MirrorInfo struct {
	Endpoint string `json:"endpoint"`
	Path     string `json:"path"`
}

// PushInfo is the --push target and options of the last dpull run, kept so
// resume can finish the push. NoOutput marks a run that only pushes and
// writes no file.
type PushInfo struct {
	Ref       string `json:"ref"`
	Insecure  bool   `json:"insecure,omitempty"`
	PlainHTTP bool   `json:"plain_http,omitempty"`
	NoOutput  bool   `json:"no_output,omitempty"`
}

// BlobState tracks download state for a single blob.
// Path is set for model files. Docker layers leave it empty.
type BlobState struct {
	Digest    string `json:"digest"`
	Path      string `json:"path,omitempty"`
	Size      int64  `json:"size"`
	PieceSize int64  `json:"piece_size,omitempty"`
	Pieces    int    `json:"pieces,omitempty"`
	Bitfield  string `json:"bitfield,omitempty"` // Hex string
	State     string `json:"state"`              // "pending", "downloading", "complete"
	Verified  bool   `json:"verified"`
}

// NewTaskState creates a new task state
func NewTaskState(taskID, canonical, platform string) *TaskState {
	now := time.Now()
	return &TaskState{
		TaskID:    taskID,
		Version:   TaskVersion,
		Canonical: canonical,
		Platform:  platform,
		CreatedAt: now,
		UpdatedAt: now,
		Blobs:     []BlobState{},
	}
}

// Save atomically writes the task state to disk.
// Uses tmp → fsync → rename to stay durable across a crash.
func (t *TaskState) Save(path string) error {
	return t.Mutate(path, nil)
}

// Mutate applies fn and then persists the task. fn runs under the task lock;
// it must not call Save or Mutate.
func (t *TaskState) Mutate(path string, fn func()) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if fn != nil {
		fn()
	}
	if path == "" {
		return nil
	}
	return t.saveLocked(path)
}

func (t *TaskState) saveLocked(path string) error {
	t.UpdatedAt = time.Now()

	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal task: %w", err)
	}

	// Write to temporary file
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}

	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("write temp file: %w", err)
	}

	// Flush to disk before rename
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("sync temp file: %w", err)
	}

	f.Close()

	// Atomic rename
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("rename temp file: %w", err)
	}

	return nil
}

// LoadTask loads a task state from disk
func LoadTask(path string) (*TaskState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read task file: %w", err)
	}

	var task TaskState
	if err := json.Unmarshal(data, &task); err != nil {
		return nil, fmt.Errorf("parse task file: %w", err)
	}
	task.migrate()

	return &task, nil
}

// migrate upgrades a v1 task in memory; the next Save persists it.
// A v1 image task becomes a single-platform v2 task whose Blobs are
// deduplicated, keeping the furthest-along state of a repeated layer.
func (t *TaskState) migrate() {
	if t.Version >= TaskVersion {
		return
	}
	t.Version = TaskVersion
	if t.IsModel() || t.ManifestDigest == "" {
		return
	}
	layers := make([]string, len(t.Blobs))
	for i, b := range t.Blobs {
		layers[i] = b.Digest
	}
	t.Images = []ImageState{{
		Platform:       t.Platform,
		ManifestDigest: t.ManifestDigest,
		ConfigDigest:   t.ConfigDigest,
		Layers:         layers,
	}}
	t.Blobs = DedupBlobs(t.Blobs)
}

// IsModel reports an mpull task.
func (t *TaskState) IsModel() bool {
	return t.Platform == ModelPlatform
}

// DedupBlobs returns blobs with each digest once, in first-seen order. When
// a digest repeats, the copy with the most downloaded bytes wins.
func DedupBlobs(blobs []BlobState) []BlobState {
	out := make([]BlobState, 0, len(blobs))
	at := make(map[string]int, len(blobs))
	for _, b := range blobs {
		i, ok := at[b.Digest]
		if !ok {
			at[b.Digest] = len(out)
			out = append(out, b)
			continue
		}
		if b.BytesDownloaded() > out[i].BytesDownloaded() {
			out[i] = b
		}
	}
	return out
}

// BlobDigests lists every cached blob the task references: layers, config
// and raw manifest of each image, and the raw index. Model files with no
// content ("link") are omitted. Digests carry the "sha256:" prefix.
func (t *TaskState) BlobDigests() []string {
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		if d == "" || d == "link" {
			return
		}
		d = normalizeDigest(d)
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	for _, b := range t.Blobs {
		add(b.Digest)
	}
	if !t.IsModel() {
		add(t.ConfigDigest)
		add(t.IndexDigest)
		for _, img := range t.Images {
			add(img.ManifestDigest)
			add(img.ConfigDigest)
			for _, l := range img.Layers {
				add(l)
			}
		}
	}
	return out
}

// BlobIndex returns the index in Blobs of digest, or -1.
func (t *TaskState) BlobIndex(digest string) int {
	digest = normalizeDigest(digest)
	for i, b := range t.Blobs {
		if normalizeDigest(b.Digest) == digest {
			return i
		}
	}
	return -1
}

func normalizeDigest(d string) string {
	if strings.Contains(d, ":") {
		return d
	}
	return "sha256:" + d
}

// BytesDownloaded reports durable progress for one blob.
// A short final piece is counted at its real length, so the total cannot
// exceed the blob size.
func (b BlobState) BytesDownloaded() int64 {
	if b.State == "complete" && b.Verified {
		return b.Size
	}
	if b.Pieces <= 0 || b.PieceSize <= 0 || b.Bitfield == "" {
		return 0
	}
	bf := NewBitfield(b.Pieces)
	if err := bf.FromHex(b.Bitfield); err != nil {
		return 0
	}
	return CoveredBytes(bf, b.PieceSize, b.Size)
}

// Done reports whether every blob of the task is downloaded. Progress
// cannot say this for image tasks: TotalSize includes the config blob,
// which Blobs does not track.
func (t *TaskState) Done() bool {
	if len(t.Blobs) == 0 {
		return false
	}
	for _, b := range t.Blobs {
		if b.State != "complete" {
			return false
		}
	}
	return true
}

// Progress returns download progress as a fraction [0, 1]
func (t *TaskState) Progress() float64 {
	if t.TotalSize == 0 {
		return 0
	}

	var downloaded int64
	for _, blob := range t.Blobs {
		downloaded += blob.BytesDownloaded()
	}
	if downloaded > t.TotalSize {
		downloaded = t.TotalSize
	}
	return float64(downloaded) / float64(t.TotalSize)
}
