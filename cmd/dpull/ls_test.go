package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wjzhangq/dpull/internal/store"
	"github.com/wjzhangq/dpull/internal/taskcli"
)

func TestTaskColumnsPlatformAndFormat(t *testing.T) {
	multi := store.NewTaskState("multi", "docker.io/library/nginx:1.27", allPlatformsKey)
	multi.Format = formatOCI
	multi.TotalSize = 30
	multi.Images = []store.ImageState{{Platform: "linux/amd64"}, {Platform: "linux/arm64"}}
	multi.Blobs = []store.BlobState{{Digest: "sha256:aa", Size: 20, State: "complete", Verified: true}}

	single := store.NewTaskState("single", "docker.io/library/alpine:3", "linux/arm/v7")
	single.Images = []store.ImageState{{Platform: "linux/arm/v7"}}

	var buf bytes.Buffer
	taskcli.PrintTasks(&buf, []*store.TaskState{multi, single}, taskColumns)
	lines := strings.Split(buf.String(), "\n")
	for i, want := range [][]string{
		{"multi", "2 platforms", "oci", "1/1", "100.0%"},
		{"single", "linux/arm/v7", "docker", "0/0", "0.0%"},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i+2], w) {
				t.Errorf("row %d missing %q:\n%s", i, w, buf.String())
			}
		}
	}
}
