package taskcli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/wjzhangq/dpull/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func putBlob(t *testing.T, st *store.Store, content string) string {
	t.Helper()
	d := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content)))
	if err := st.PutBlob(d, []byte(content)); err != nil {
		t.Fatal(err)
	}
	return d
}

func saveTask(t *testing.T, st *store.Store, id, canonical, platform string, blobs ...store.BlobState) *store.TaskState {
	t.Helper()
	task := store.NewTaskState(id, canonical, platform)
	task.Blobs = blobs
	for _, b := range blobs {
		task.TotalSize += b.Size
	}
	if err := task.Save(st.TaskPath(id)); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestPrintTableAlignsColumns(t *testing.T) {
	cols := []Column[string]{
		{Header: "NAME", Width: 6, MaxWidth: 6, Value: func(s string) string { return s }},
		{Header: "LEN", Width: 4, Right: true, Value: func(s string) string { return fmt.Sprint(len(s)) }},
		{Header: "TAIL", Value: func(s string) string { return "x" }},
	}
	var buf bytes.Buffer
	PrintTable(&buf, []string{"ab", "abcdefghij"}, cols)
	want := "NAME     LEN  TAIL\n" +
		"------------------\n" +
		"ab         2  x\n" +
		"abc...    10  x\n"
	if buf.String() != want {
		t.Errorf("got\n%s\nwant\n%s", buf.String(), want)
	}
}

func TestPrintTableGrowsToWidestCell(t *testing.T) {
	cols := []Column[string]{
		{Header: "N", Width: 2, Value: func(s string) string { return s }},
		{Header: "END", Value: func(s string) string { return "x" }},
	}
	var buf bytes.Buffer
	PrintTable(&buf, []string{"a", "abcd"}, cols)
	want := "N     END\n" +
		"---------\n" +
		"a     x\n" +
		"abcd  x\n"
	if buf.String() != want {
		t.Errorf("got\n%s\nwant\n%s", buf.String(), want)
	}
}

func TestPrintTasksEmpty(t *testing.T) {
	var buf bytes.Buffer
	PrintTasks(&buf, nil, []TaskColumn{IDColumn})
	if buf.String() != "No tasks found.\n" {
		t.Errorf("got %q", buf.String())
	}
}

func TestCountColumnAndProgress(t *testing.T) {
	task := store.NewTaskState("t1", "hf://a/b@main", store.ModelPlatform)
	task.TotalSize = 10
	task.Blobs = []store.BlobState{
		{Digest: "link", State: "complete", Verified: true},
		{Digest: "sha256:aa", Size: 10, State: "pending"},
	}
	if got := CountColumn("FILES").Value(task); got != "1/2" {
		t.Errorf("done = %q", got)
	}
	if got := ProgressColumn.Value(task); got != "0.0%" {
		t.Errorf("progress = %q", got)
	}
}

func TestPercentFinishedImageTask(t *testing.T) {
	// TotalSize counts the config blob, which Blobs does not track.
	task := store.NewTaskState("img", "docker.io/library/alpine:3", "linux/amd64")
	task.TotalSize = 110
	task.Blobs = []store.BlobState{{Digest: "sha256:aa", Size: 100, State: "complete", Verified: true}}
	if got := ProgressColumn.Value(task); got != "100.0%" {
		t.Errorf("finished = %q", got)
	}
	task.Blobs[0].State = "downloading"
	task.Blobs[0].Verified = false
	if got := Percent(task); got != "0.0%" {
		t.Errorf("unfinished = %q", got)
	}
}

func TestRemoveMultiPlatformImageTask(t *testing.T) {
	st := newStore(t)
	index := putBlob(t, st, "index")
	var manifests, configs []string
	for _, p := range []string{"amd64", "arm64"} {
		manifests = append(manifests, putBlob(t, st, "manifest "+p))
		configs = append(configs, putBlob(t, st, "config "+p))
	}
	shared := putBlob(t, st, "base layer")
	amd := putBlob(t, st, "amd64 layer")
	arm := putBlob(t, st, "arm64 layer")

	task := store.NewTaskState("multi", "docker.io/library/nginx:1.27", "all")
	task.Format = "oci"
	task.IndexDigest = index
	task.ManifestDigest, task.ConfigDigest = manifests[0], configs[0]
	task.Images = []store.ImageState{
		{Platform: "linux/amd64", ManifestDigest: manifests[0], ConfigDigest: configs[0], Layers: []string{shared, amd}},
		{Platform: "linux/arm64", ManifestDigest: manifests[1], ConfigDigest: configs[1], Layers: []string{shared, arm}},
	}
	for _, d := range []string{shared, amd, arm} {
		task.Blobs = append(task.Blobs, store.BlobState{Digest: d, Size: st.BlobSize(d), State: "complete", Verified: true})
	}
	if err := task.Save(st.TaskPath("multi")); err != nil {
		t.Fatal(err)
	}
	other := store.NewTaskState("single", "docker.io/library/nginx:1.27", "linux/amd64")
	other.Blobs = []store.BlobState{{Digest: shared, State: "complete", Verified: true}}
	if err := other.Save(st.TaskPath("single")); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Remove(st, RemoveOptions{IDs: []string{"multi"}, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	if !st.BlobExists(shared) {
		t.Error("layer shared with another task was removed")
	}
	for _, d := range append(append([]string{index, amd, arm}, manifests...), configs...) {
		if st.BlobExists(d) {
			t.Errorf("blob %s of the removed task was kept", d)
		}
	}
}

func TestBlobStatus(t *testing.T) {
	bf := store.NewBitfield(4)
	bf.Set(0)
	cases := []struct {
		blob store.BlobState
		want string
	}{
		{store.BlobState{State: "complete", Verified: true}, "complete"},
		{store.BlobState{}, "pending"},
		{store.BlobState{State: "complete"}, "complete"},
		{store.BlobState{State: "downloading", Size: 4096, PieceSize: 1024, Pieces: 4, Bitfield: bf.ToHex()}, "downloading 1.024kB (1/4 pieces)"},
	}
	for _, c := range cases {
		if got := BlobStatus(c.blob); got != c.want {
			t.Errorf("BlobStatus(%+v) = %q, want %q", c.blob, got, c.want)
		}
	}
}

func TestLookup(t *testing.T) {
	st := newStore(t)
	saveTask(t, st, "aaa", "hf://a/b@main", store.ModelPlatform)
	saveTask(t, st, "bbb", "hf://a/b@dev", store.ModelPlatform)
	byPrefix := func(task *store.TaskState, key string) bool { return strings.HasPrefix(task.Canonical, key) }

	if task, err := Lookup(st, "bbb", byPrefix); err != nil || task.TaskID != "bbb" {
		t.Fatalf("by id: %v %v", task, err)
	}
	if task, err := Lookup(st, "hf://a/b@main", byPrefix); err != nil || task.TaskID != "aaa" {
		t.Fatalf("by name: %v %v", task, err)
	}
	if _, err := Lookup(st, "hf://a/b", byPrefix); err == nil || !strings.Contains(err.Error(), "matches 2 tasks") {
		t.Fatalf("ambiguous: %v", err)
	}
	if _, err := Lookup(st, "nope", byPrefix); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing: %v", err)
	}
}

func TestRemoveKeepsSharedBlobs(t *testing.T) {
	st := newStore(t)
	shared := putBlob(t, st, "{}")
	own := putBlob(t, st, "weights")
	saveTask(t, st, "full", "hf://a/b@main", store.ModelPlatform,
		store.BlobState{Digest: shared, Path: "config.json", Size: 2, State: "complete", Verified: true},
		store.BlobState{Digest: own, Path: "weights.bin", Size: 7, State: "complete", Verified: true})
	saveTask(t, st, "json", "hf://a/b@main", store.ModelPlatform,
		store.BlobState{Digest: shared, Path: "config.json", Size: 2, State: "complete", Verified: true})

	var out, errOut bytes.Buffer
	err := Remove(st, RemoveOptions{
		IDs:    []string{"full", "gone"},
		Name:   func(task *store.TaskState) string { return "N:" + task.Canonical },
		Stdout: &out,
		Stderr: &errOut,
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.TaskExists("full") || !st.TaskExists("json") {
		t.Fatal("wrong tasks removed")
	}
	if !st.BlobExists(shared) {
		t.Error("shared blob was removed")
	}
	if st.BlobExists(own) {
		t.Error("unshared blob was kept")
	}
	if want := "Removed task: full (N:hf://a/b@main), freed 7B\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
	if !strings.Contains(errOut.String(), "task not found: gone") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestRemoveAllHonorsKeep(t *testing.T) {
	st := newStore(t)
	saveTask(t, st, "m1", "hf://a/b@main", store.ModelPlatform)
	saveTask(t, st, "img", "docker.io/library/alpine:3", "linux/amd64")
	var out bytes.Buffer
	err := Remove(st, RemoveOptions{All: true, Keep: (*store.TaskState).IsModel, Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	if st.TaskExists("m1") || !st.TaskExists("img") {
		t.Fatalf("m1 exists=%v img exists=%v", st.TaskExists("m1"), st.TaskExists("img"))
	}

	out.Reset()
	if err := Remove(st, RemoveOptions{All: true, Keep: (*store.TaskState).IsModel, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "No tasks to remove.\n" {
		t.Errorf("got %q", out.String())
	}
	if err := Remove(st, RemoveOptions{Stdout: &out, Stderr: &out}); err == nil {
		t.Error("no ids and no --all was accepted")
	}
}
