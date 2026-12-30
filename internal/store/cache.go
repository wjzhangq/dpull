package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// PutBlob writes data as the blob digest (e.g. a raw manifest or index).
// It fails when data does not hash to digest. An existing blob is kept and
// its mtime refreshed, so LRU eviction sees it as recently used.
func (s *Store) PutBlob(digest string, data []byte) error {
	digest = normalizeDigest(digest)
	if got := sha256Hex(data); "sha256:"+got != digest {
		return fmt.Errorf("put blob %s: content hashes to sha256:%s", digest, got)
	}
	path := s.BlobPath(digest)
	if s.BlobExists(digest) {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".put-*")
	if err != nil {
		return fmt.Errorf("put blob: %w", err)
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("put blob: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("put blob: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("put blob: %w", err)
	}
	return nil
}

// ReadBlob returns the content of a cached blob.
func (s *Store) ReadBlob(digest string) ([]byte, error) {
	return os.ReadFile(s.BlobPath(digest))
}

// CacheUsage returns the bytes held in the blob cache, partial downloads
// included.
func (s *Store) CacheUsage() (int64, error) {
	files, err := s.blobFiles()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, f := range files {
		total += f.size
	}
	return total, nil
}

// ReleaseTask removes a task and the cached blobs only it references.
// Blobs that any other task references stay. It returns the bytes freed and
// an error wrapping os.ErrNotExist when the task does not exist.
func (s *Store) ReleaseTask(taskID string) (int64, error) {
	task, err := LoadTask(s.TaskPath(taskID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("task %s: %w", taskID, os.ErrNotExist)
		}
		return 0, err
	}
	tasks, err := s.ListTasks()
	if err != nil {
		return 0, err
	}
	shared := map[string]bool{}
	for _, other := range tasks {
		if other.TaskID == taskID {
			continue
		}
		for _, d := range other.BlobDigests() {
			shared[d] = true
		}
	}

	var freed int64
	for _, d := range task.BlobDigests() {
		if shared[d] {
			continue
		}
		freed += s.fileSize(s.BlobPath(d)) + s.fileSize(s.BlobPath(d)+".part")
		if err := s.RemoveBlob(d); err != nil {
			return freed, err
		}
	}
	if err := s.RemoveTask(taskID); err != nil {
		return freed, err
	}
	return freed, nil
}

// Evict deletes least recently modified cache files until at least need
// bytes are freed or nothing evictable is left. Blobs referenced by an
// unfinished or assembling task, and digests in protect, are never evicted. Evicting a
// layer of a finished task marks it pending again so a later run
// re-downloads it. It returns the bytes freed.
func (s *Store) Evict(need int64, protect []string) (int64, error) {
	if need <= 0 {
		return 0, nil
	}
	tasks, err := s.ListTasks()
	if err != nil {
		return 0, err
	}
	keep := map[string]bool{}
	for _, d := range protect {
		keep[normalizeDigest(d)] = true
	}
	var finished []*TaskState
	for _, t := range tasks {
		if !t.Done() || t.Stage == StageAssembling {
			for _, d := range t.BlobDigests() {
				keep[d] = true
			}
		} else {
			finished = append(finished, t)
		}
	}

	files, err := s.blobFiles()
	if err != nil {
		return 0, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mtime.Before(files[j].mtime) })

	var freed int64
	evicted := map[string]bool{}
	for _, f := range files {
		if freed >= need {
			break
		}
		if keep[f.digest] {
			continue
		}
		if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
			return freed, fmt.Errorf("evict %s: %w", f.digest, err)
		}
		freed += f.size
		evicted[f.digest] = true
	}

	for _, t := range finished {
		changed := false
		for i := range t.Blobs {
			if evicted[normalizeDigest(t.Blobs[i].Digest)] {
				t.Blobs[i].reset()
				changed = true
			}
		}
		if changed {
			if err := t.Save(s.TaskPath(t.TaskID)); err != nil {
				return freed, err
			}
		}
	}
	return freed, nil
}

// ReconcileTask marks pending every blob the task records as complete whose
// file is no longer in the cache (evicted, or deleted by an older build's
// cleanup), so the next run downloads it again. Model "link" entries are
// left alone. It reports whether anything changed; the caller saves.
func (s *Store) ReconcileTask(t *TaskState) bool {
	changed := false
	for i := range t.Blobs {
		b := &t.Blobs[i]
		if b.State != "complete" || b.Digest == "link" || s.BlobExists(b.Digest) {
			continue
		}
		b.reset()
		changed = true
	}
	return changed
}

func (b *BlobState) reset() {
	b.State = "pending"
	b.Verified = false
	b.Bitfield = ""
	b.PieceSize = 0
	b.Pieces = 0
}

type blobFile struct {
	path   string
	digest string
	size   int64
	mtime  time.Time
}

// blobFiles lists the files in the blob directory. digest is the file's
// blob with any ".part" or temp suffix removed.
func (s *Store) blobFiles() ([]blobFile, error) {
	dir := filepath.Join(s.cacheDir, "blobs", "sha256")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read blobs dir: %w", err)
	}
	var out []blobFile
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		name := e.Name()
		if i := strings.IndexByte(name, '.'); i >= 0 {
			name = name[:i]
		}
		out = append(out, blobFile{
			path:   filepath.Join(dir, e.Name()),
			digest: "sha256:" + name,
			size:   info.Size(),
			mtime:  info.ModTime(),
		})
	}
	return out, nil
}

func (s *Store) fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
