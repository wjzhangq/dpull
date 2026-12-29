package store

import (
	"os"
	"path/filepath"
	"testing"
)

const v1ImageTask = `{
  "task_id": "abc",
  "version": 1,
  "canonical": "docker.io/library/nginx:1.27",
  "platform": "linux/amd64",
  "manifest_digest": "sha256:man",
  "config_digest": "sha256:cfg",
  "mirror": {"endpoint": "", "path": ""},
  "total_size": 30,
  "blobs": [
    {"digest": "sha256:l1", "size": 10, "state": "complete", "verified": true},
    {"digest": "sha256:empty", "size": 5, "state": "pending", "verified": false},
    {"digest": "sha256:l2", "size": 10, "state": "pending", "verified": false},
    {"digest": "sha256:empty", "size": 5, "state": "complete", "verified": true}
  ]
}`

const v1ModelTask = `{
  "task_id": "m",
  "version": 1,
  "canonical": "hf/org/model",
  "platform": "model",
  "manifest_digest": "fingerprint",
  "config_digest": "",
  "mirror": {"endpoint": "huggingface.co", "path": "org/model"},
  "total_size": 8,
  "blobs": [
    {"digest": "sha256:same", "path": "a.bin", "size": 4, "state": "complete", "verified": true},
    {"digest": "sha256:same", "path": "b.bin", "size": 4, "state": "pending", "verified": false}
  ]
}`

func loadFixture(t *testing.T, body string) (*TaskState, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "task.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	task, err := LoadTask(path)
	if err != nil {
		t.Fatal(err)
	}
	return task, path
}

func TestMigrateV1ImageTask(t *testing.T) {
	task, path := loadFixture(t, v1ImageTask)
	if task.Version != TaskVersion {
		t.Fatalf("version = %d", task.Version)
	}
	if len(task.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(task.Images))
	}
	img := task.Images[0]
	if img.Platform != "linux/amd64" || img.ManifestDigest != "sha256:man" || img.ConfigDigest != "sha256:cfg" {
		t.Fatalf("image = %+v", img)
	}
	wantLayers := []string{"sha256:l1", "sha256:empty", "sha256:l2", "sha256:empty"}
	if len(img.Layers) != len(wantLayers) {
		t.Fatalf("layers = %v", img.Layers)
	}
	for i, l := range wantLayers {
		if img.Layers[i] != l {
			t.Fatalf("layers = %v, want %v", img.Layers, wantLayers)
		}
	}
	if len(task.Blobs) != 3 {
		t.Fatalf("blobs = %+v, want 3 deduplicated", task.Blobs)
	}
	if b := task.Blobs[1]; b.Digest != "sha256:empty" || b.State != "complete" || !b.Verified {
		t.Fatalf("repeated layer kept the less complete state: %+v", b)
	}
	if task.ManifestDigest != "sha256:man" || task.Platform != "linux/amd64" {
		t.Fatal("v1 fields must stay for older readers")
	}

	if err := task.Save(path); err != nil {
		t.Fatal(err)
	}
	again, err := LoadTask(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Version != TaskVersion || len(again.Images) != 1 || len(again.Blobs) != 3 {
		t.Fatalf("saved task did not round-trip: %+v", again)
	}

	want := map[string]bool{"sha256:l1": true, "sha256:empty": true, "sha256:l2": true, "sha256:cfg": true, "sha256:man": true}
	got := task.BlobDigests()
	if len(got) != len(want) {
		t.Fatalf("BlobDigests = %v", got)
	}
	for _, d := range got {
		if !want[d] {
			t.Fatalf("BlobDigests = %v", got)
		}
	}
}

func TestMigrateV1ModelTaskKeepsFileOrder(t *testing.T) {
	task, _ := loadFixture(t, v1ModelTask)
	if task.Version != TaskVersion {
		t.Fatalf("version = %d", task.Version)
	}
	if len(task.Images) != 0 {
		t.Fatal("model task must not get images")
	}
	if len(task.Blobs) != 2 || task.Blobs[1].Path != "b.bin" {
		t.Fatalf("model blobs must stay one per file: %+v", task.Blobs)
	}
	if got := task.BlobDigests(); len(got) != 1 || got[0] != "sha256:same" {
		t.Fatalf("BlobDigests = %v; the fingerprint is not a blob", got)
	}
}

func TestNewTaskIsCurrentVersion(t *testing.T) {
	if v := NewTaskState("x", "c", "linux/amd64").Version; v != TaskVersion {
		t.Fatalf("version = %d", v)
	}
}
