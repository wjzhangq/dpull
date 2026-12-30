package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wjzhangq/dpull/internal/store"
)

func TestLookupModelTask(t *testing.T) {
	st, err := store.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for id, canonical := range map[string]string{
		"hfmain": "hf://Qwen/Tiny@main",
		"msmain": "ms://Qwen/Tiny@master",
	} {
		if err := store.NewTaskState(id, canonical, store.ModelPlatform).Save(st.TaskPath(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.NewTaskState("img", "docker.io/library/alpine:3", "linux/amd64").Save(st.TaskPath("img")); err != nil {
		t.Fatal(err)
	}

	for key, want := range map[string]string{
		"hfmain":                "hfmain",
		"Qwen/Tiny":             "hfmain",
		"Qwen/Tiny@main":        "hfmain",
		"hf://Qwen/Tiny@main":   "hfmain",
		"ms:Qwen/Tiny":          "msmain",
		"ms:Qwen/Tiny@master":   "msmain",
		"ms://Qwen/Tiny@master": "msmain",
	} {
		task, err := lookupModelTask(st, key)
		if err != nil || task.TaskID != want {
			t.Errorf("lookup %q = %v, %v; want %s", key, task, err, want)
		}
	}
	if _, err := lookupModelTask(st, "img"); err == nil {
		t.Error("image task accepted")
	}
	if _, err := lookupModelTask(st, "docker.io/library/alpine:3"); err == nil {
		t.Error("image task matched by name")
	}
}

func TestPrintTaskFilesOldTask(t *testing.T) {
	task := store.NewTaskState("old", "hf://Qwen/Tiny@main", store.ModelPlatform)
	task.Blobs = []store.BlobState{{Digest: "sha256:aa", Path: "config.json", Size: 2, State: "complete", Verified: true}}
	var buf bytes.Buffer
	printTaskFiles(&buf, task)
	for _, want := range []string{"Model:    Qwen/Tiny@main", "Output:   -", "Include:  -", "Files:    1/1", "config.json"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in\n%s", want, buf.String())
		}
	}
}
