package store

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// putTestBlob caches content and returns its digest.
func putTestBlob(t *testing.T, st *Store, content string) string {
	t.Helper()
	d := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content)))
	if err := st.PutBlob(d, []byte(content)); err != nil {
		t.Fatal(err)
	}
	return d
}

func setMtime(t *testing.T, st *Store, digest string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(st.BlobPath(digest), at, at); err != nil {
		t.Fatal(err)
	}
}

// saveImageTask saves a single-platform image task. done marks every layer
// complete and verified.
func saveImageTask(t *testing.T, st *Store, id, manifest, config string, layers []string, done bool) *TaskState {
	t.Helper()
	task := NewTaskState(id, "example.com/"+id, "linux/amd64")
	task.ManifestDigest = manifest
	task.ConfigDigest = config
	task.Images = []ImageState{{Platform: "linux/amd64", ManifestDigest: manifest, ConfigDigest: config, Layers: layers}}
	for _, l := range layers {
		b := BlobState{Digest: l, Size: st.BlobSize(l), State: "pending"}
		if done {
			b.State, b.Verified = "complete", true
		}
		task.Blobs = append(task.Blobs, b)
		task.TotalSize += b.Size
	}
	task.Blobs = DedupBlobs(task.Blobs)
	if err := task.Save(st.TaskPath(id)); err != nil {
		t.Fatal(err)
	}
	return task
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestReleaseTaskKeepsSharedBlobs(t *testing.T) {
	st := newTestStore(t)
	base := putTestBlob(t, st, "shared base layer")
	onlyA := putTestBlob(t, st, "layer of a")
	onlyB := putTestBlob(t, st, "layer of b")
	cfgA := putTestBlob(t, st, "config a")
	cfgB := putTestBlob(t, st, "config b")
	manA := putTestBlob(t, st, "manifest a")
	manB := putTestBlob(t, st, "manifest b")
	saveImageTask(t, st, "a", manA, cfgA, []string{base, onlyA}, true)
	saveImageTask(t, st, "b", manB, cfgB, []string{base, onlyB}, false)

	freed, err := st.ReleaseTask("a")
	if err != nil {
		t.Fatal(err)
	}
	want := int64(len("layer of a") + len("config a") + len("manifest a"))
	if freed != want {
		t.Fatalf("freed = %d, want %d", freed, want)
	}
	for _, d := range []string{onlyA, cfgA, manA} {
		if st.BlobExists(d) {
			t.Fatalf("blob %s of the released task is still cached", d)
		}
	}
	for _, d := range []string{base, onlyB, cfgB, manB} {
		if !st.BlobExists(d) {
			t.Fatalf("blob %s of the other task was deleted", d)
		}
	}
	if st.TaskExists("a") || !st.TaskExists("b") {
		t.Fatal("wrong task file removed")
	}

	if _, err := st.ReleaseTask("b"); err != nil {
		t.Fatal(err)
	}
	if st.BlobExists(base) {
		t.Fatal("the last task holding the shared blob is gone, the blob must go too")
	}
}

func TestReleaseTaskRemovesPartFiles(t *testing.T) {
	st := newTestStore(t)
	d := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("whole")))
	if err := os.WriteFile(st.BlobPath(d)+".part", []byte("who"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := NewTaskState("p", "example.com/p", "linux/amd64")
	task.Blobs = []BlobState{{Digest: d, Size: 5, State: "downloading"}}
	if err := task.Save(st.TaskPath("p")); err != nil {
		t.Fatal(err)
	}
	freed, err := st.ReleaseTask("p")
	if err != nil || freed != 3 {
		t.Fatalf("freed = %d, %v", freed, err)
	}
	if _, err := os.Stat(st.BlobPath(d) + ".part"); !os.IsNotExist(err) {
		t.Fatal(".part file kept")
	}
}

func TestReleaseTaskMissing(t *testing.T) {
	st := newTestStore(t)
	if _, err := st.ReleaseTask("nope"); !os.IsNotExist(unwrapAll(err)) {
		t.Fatalf("err = %v, want not-exist", err)
	}
}

func unwrapAll(err error) error {
	for {
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return err
		}
		err = u.Unwrap()
	}
}

func TestReleaseTaskModelFilesShareDigest(t *testing.T) {
	st := newTestStore(t)
	d := putTestBlob(t, st, "weights")
	for _, id := range []string{"m1", "m2"} {
		task := NewTaskState(id, "hf/model", ModelPlatform)
		task.ManifestDigest = "0123abcd"
		task.Blobs = []BlobState{
			{Digest: d, Path: "a.bin", Size: 7, State: "complete", Verified: true},
			{Digest: "link", Path: "b.bin", State: "complete", Verified: true},
		}
		if err := task.Save(st.TaskPath(id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.ReleaseTask("m1"); err != nil {
		t.Fatal(err)
	}
	if !st.BlobExists(d) {
		t.Fatal("file shared with another mpull task was deleted")
	}
}

func TestCacheUsage(t *testing.T) {
	st := newTestStore(t)
	putTestBlob(t, st, "12345")
	d := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("x")))
	if err := os.WriteFile(st.BlobPath(d)+".part", []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := st.CacheUsage()
	if err != nil || got != 8 {
		t.Fatalf("CacheUsage = %d, %v; want 8", got, err)
	}
}

func TestEvictOldestFirstAndProtectsUnfinished(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	orphanOld := putTestBlob(t, st, "orphan old")
	orphanNew := putTestBlob(t, st, "orphan new")
	pending := putTestBlob(t, st, "layer of unfinished task")
	pinned := putTestBlob(t, st, "protected by caller")
	finishedLayer := putTestBlob(t, st, "layer of finished task")
	finishedCfg := putTestBlob(t, st, "finished config")
	finishedMan := putTestBlob(t, st, "finished manifest")

	saveImageTask(t, st, "unfinished", "", "", []string{pending}, false)
	saveImageTask(t, st, "finished", finishedMan, finishedCfg, []string{finishedLayer}, true)

	ages := map[string]time.Duration{
		pending: 10, pinned: 9, orphanOld: 8, finishedLayer: 7,
		finishedCfg: 6, finishedMan: 5, orphanNew: 1,
	}
	for d, hours := range ages {
		setMtime(t, st, d, now.Add(-hours*time.Hour))
	}

	freed, err := st.Evict(1, []string{pinned})
	if err != nil {
		t.Fatal(err)
	}
	if freed != int64(len("orphan old")) || st.BlobExists(orphanOld) {
		t.Fatalf("freed %d; the oldest evictable blob must go first", freed)
	}
	if !st.BlobExists(pending) || !st.BlobExists(pinned) {
		t.Fatal("evicted a protected blob")
	}

	freed, err = st.Evict(1<<20, []string{pinned})
	if err != nil {
		t.Fatal(err)
	}
	want := int64(len("orphan new") + len("layer of finished task") + len("finished config") + len("finished manifest"))
	if freed != want {
		t.Fatalf("freed = %d, want %d", freed, want)
	}
	if !st.BlobExists(pending) || !st.BlobExists(pinned) {
		t.Fatal("evicted a protected blob")
	}

	task, err := LoadTask(st.TaskPath("finished"))
	if err != nil {
		t.Fatal(err)
	}
	if b := task.Blobs[0]; b.State != "pending" || b.Verified {
		t.Fatalf("evicted layer still marked %s verified=%v", b.State, b.Verified)
	}
	if task.Progress() >= 1 {
		t.Fatal("task with an evicted layer still reports complete")
	}
}

func TestEvictPartialOfUnfinishedTaskKept(t *testing.T) {
	st := newTestStore(t)
	d := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("big")))
	if err := os.WriteFile(st.BlobPath(d)+".part", []byte("bi"), 0o644); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(filepath.Dir(st.BlobPath(d)), fmt.Sprintf("%x.part", sha256.Sum256([]byte("gone"))))
	if err := os.WriteFile(stray, []byte("xyz"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := NewTaskState("u", "example.com/u", "linux/amd64")
	task.TotalSize = 3
	task.Blobs = []BlobState{{Digest: d, Size: 3, State: "downloading"}}
	if err := task.Save(st.TaskPath("u")); err != nil {
		t.Fatal(err)
	}
	freed, err := st.Evict(100, nil)
	if err != nil || freed != 3 {
		t.Fatalf("freed = %d, %v; want only the stray partial", freed, err)
	}
	if _, err := os.Stat(st.BlobPath(d) + ".part"); err != nil {
		t.Fatal("partial download of an unfinished task was evicted")
	}
}

func TestReconcileTaskResetsMissingBlobs(t *testing.T) {
	st := newTestStore(t)
	kept := putTestBlob(t, st, "still here")
	task := NewTaskState("r", "example.com/r", "linux/amd64")
	task.Blobs = []BlobState{
		{Digest: kept, Size: 10, State: "complete", Verified: true},
		{Digest: "sha256:gone", Size: 4, State: "complete", Verified: true},
	}
	if !st.ReconcileTask(task) {
		t.Fatal("expected a change")
	}
	if task.Blobs[0].State != "complete" || task.Blobs[1].State != "pending" || task.Blobs[1].Verified {
		t.Fatalf("blobs = %+v", task.Blobs)
	}
	if st.ReconcileTask(task) {
		t.Fatal("second pass must be a no-op")
	}
}

func TestPutBlobRejectsWrongDigest(t *testing.T) {
	st := newTestStore(t)
	d := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("a")))
	if err := st.PutBlob(d, []byte("b")); err == nil {
		t.Fatal("expected a digest mismatch")
	}
	if st.BlobExists(d) {
		t.Fatal("mismatched content was cached")
	}
}

func TestEvictFinishedTaskWhoseTotalIncludesConfig(t *testing.T) {
	st := newTestStore(t)
	layer := putTestBlob(t, st, "layer of finished pull")
	cfg := putTestBlob(t, st, "config of finished pull")
	task := saveImageTask(t, st, "pulled", "", cfg, []string{layer}, true)
	task.TotalSize += st.BlobSize(cfg)
	if err := task.Save(st.TaskPath("pulled")); err != nil {
		t.Fatal(err)
	}

	freed, err := st.Evict(1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	if freed == 0 || st.BlobExists(layer) {
		t.Fatalf("freed %d; a finished task's layer must be evictable", freed)
	}
}

func TestEvictKeepsAssemblingTask(t *testing.T) {
	st := newTestStore(t)
	layer := putTestBlob(t, st, "layer being written to a tar")
	task := saveImageTask(t, st, "assembling", "", "", []string{layer}, true)
	task.Stage = StageAssembling
	if err := task.Save(st.TaskPath("assembling")); err != nil {
		t.Fatal(err)
	}

	if freed, err := st.Evict(1<<20, nil); err != nil || freed != 0 || !st.BlobExists(layer) {
		t.Fatalf("freed=%d err=%v; an assembling task's blobs must stay", freed, err)
	}
}
