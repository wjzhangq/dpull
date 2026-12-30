package main

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/validate"
	"github.com/wjzhangq/dpull/internal/diskspace"
	"github.com/wjzhangq/dpull/internal/store"
)

// uploadGate wraps an in-memory registry. While limit is non-negative it
// refuses every blob upload after the first limit, which stops a push half
// way; uploads counts the blobs the registry accepted.
type uploadGate struct {
	next    http.Handler
	limit   atomic.Int64
	uploads atomic.Int64
	mu      sync.Mutex
	pushed  map[string]bool
}

func (g *uploadGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d := r.URL.Query().Get("digest")
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/blobs/uploads/") && d != "" {
		if lim := g.limit.Load(); lim >= 0 && g.uploads.Load() >= lim {
			http.Error(w, `{"errors":[{"code":"DENIED","message":"upload refused by test"}]}`, http.StatusForbidden)
			return
		}
		g.uploads.Add(1)
		g.mu.Lock()
		g.pushed[d] = true
		g.mu.Unlock()
	}
	g.next.ServeHTTP(w, r)
}

func serveTarget(t *testing.T) (string, *uploadGate) {
	t.Helper()
	g := &uploadGate{next: registry.New(registry.Logger(log.New(io.Discard, "", 0))), pushed: map[string]bool{}}
	g.limit.Store(-1)
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), g
}

// pushWith runs dpull --push against a fresh cache from an empty working
// directory and returns the error of the run.
func pushWith(t *testing.T, cache, image, platformFlag string, all bool, target string) error {
	t.Helper()
	saved := []any{platform, allPlatforms, outputFormat, outputPath, cacheDir, plainHTTP, progressMode, keepCache, force, continueFlag, outputName, pushRef, pushPlainHTTP, pushInsecure, jobs}
	t.Cleanup(func() {
		platform = saved[0].(string)
		allPlatforms = saved[1].(bool)
		outputFormat = saved[2].(string)
		outputPath = saved[3].(string)
		cacheDir = saved[4].(string)
		plainHTTP = saved[5].(bool)
		progressMode = saved[6].(string)
		keepCache = saved[7].(bool)
		force = saved[8].(bool)
		continueFlag = saved[9].(bool)
		outputName = saved[10].(string)
		pushRef = saved[11].(string)
		pushPlainHTTP = saved[12].(bool)
		pushInsecure = saved[13].(bool)
		jobs = saved[14].(int)
	})
	platform, allPlatforms, outputFormat, outputPath = platformFlag, all, formatDocker, ""
	cacheDir = cache
	plainHTTP, progressMode = true, "none"
	keepCache, force, continueFlag, outputName = false, false, false, ""
	pushRef, pushPlainHTTP, pushInsecure = target, true, false
	// One blob at a time, so an interrupted push stops at a known point.
	jobs = 1
	return runPull(rootCmd, []string{image})
}

func headDigest(t *testing.T, ref string) v1.Hash {
	t.Helper()
	r, err := name.ParseReference(ref, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := remote.Head(r)
	if err != nil {
		t.Fatalf("head %s: %v", ref, err)
	}
	return desc.Digest
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("push-only run wrote %s", e.Name())
	}
}

func cachedBlobs(t *testing.T, cache string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(cache, "blobs", "sha256"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestPushSinglePlatformKeepsManifestDigest(t *testing.T) {
	image, _, want := serveMultiPlatform(t)
	target, _ := serveTarget(t)
	work := t.TempDir()
	t.Chdir(work)
	cache := filepath.Join(t.TempDir(), "cache")

	// No tag on the target: the source tag v1 is used.
	if err := pushWith(t, cache, image, "linux/arm/v7", false, target+"/proj/multi"); err != nil {
		t.Fatalf("push: %v", err)
	}

	if got := headDigest(t, target+"/proj/multi:v1"); got != want["linux/arm/v7"] {
		t.Fatalf("pushed digest %s, source %s", got, want["linux/arm/v7"])
	}
	r, _ := name.ParseReference(target+"/proj/multi:v1", name.Insecure)
	img, err := remote.Image(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := validate.Image(img); err != nil {
		t.Fatalf("validate: %v", err)
	}
	assertEmptyDir(t, work)
	if n := cachedBlobs(t, cache); n != 0 {
		t.Errorf("%d blobs left in the cache after a push-only run", n)
	}
}

func TestPushAllPlatformsKeepsIndexDigest(t *testing.T) {
	image, src, want := serveMultiPlatform(t)
	target, _ := serveTarget(t)
	t.Chdir(t.TempDir())
	ref := target + "/proj/multi:all"

	if err := pushWith(t, filepath.Join(t.TempDir(), "cache"), image, "", true, ref); err != nil {
		t.Fatalf("push: %v", err)
	}

	srcDigest, err := src.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if got := headDigest(t, ref); got != srcDigest {
		t.Fatalf("pushed index %s, source %s", got, srcDigest)
	}
	r, _ := name.ParseReference(ref, name.Insecure)
	idx, err := remote.Index(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := validate.Index(idx); err != nil {
		t.Fatalf("validate: %v", err)
	}
	got := manifestDigests(t, idx)
	for p, d := range want {
		if got[p] != d {
			t.Errorf("%s: pushed %s, source %s", p, got[p], d)
		}
	}
}

func TestPushRerunAfterInterruptSkipsExistingLayers(t *testing.T) {
	image, _, _ := serveMultiPlatform(t)
	target, gate := serveTarget(t)
	t.Chdir(t.TempDir())
	cache := filepath.Join(t.TempDir(), "cache")
	ref := target + "/proj/multi:v1"

	// The image is a config and two layers; the registry accepts one upload
	// and then refuses the rest.
	gate.limit.Store(1)
	if err := pushWith(t, cache, image, "linux/amd64", false, ref); err == nil {
		t.Fatal("push succeeded although the registry refused uploads")
	}
	first := gate.uploads.Load()
	if first != 1 {
		t.Fatalf("first run uploaded %d blobs, want 1", first)
	}
	if cachedBlobs(t, cache) == 0 {
		t.Fatal("a failed push released the cache")
	}

	gate.limit.Store(-1)
	if err := pushWith(t, cache, image, "linux/amd64", false, ref); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	// Three blobs in all: the rerun uploads only the two the first run missed.
	if again := gate.uploads.Load() - first; again != 2 {
		t.Fatalf("rerun uploaded %d blobs, want 2", again)
	}
	r, _ := name.ParseReference(ref, name.Insecure)
	img, err := remote.Image(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := validate.Image(img); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestResumeInterruptedPushOnlyPushes(t *testing.T) {
	image, _, want := serveMultiPlatform(t)
	target, gate := serveTarget(t)
	work := t.TempDir()
	t.Chdir(work)
	cache := filepath.Join(t.TempDir(), "cache")
	ref := target + "/proj/multi:v1"
	t.Cleanup(func() { resumeWritesFile = false })

	gate.limit.Store(1)
	if err := pushWith(t, cache, image, "linux/amd64", false, ref); err == nil {
		t.Fatal("push succeeded although the registry refused uploads")
	}
	taskID := generateTaskID(image, "linux/amd64")
	task, err := store.LoadTask(filepath.Join(cache, "tasks", taskID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	wantPush := store.PushInfo{Ref: ref, PlainHTTP: true, NoOutput: true}
	if task.Push == nil || *task.Push != wantPush {
		t.Fatalf("task push = %+v, want %+v", task.Push, wantPush)
	}

	// A new process: none of the push flags are set.
	pushRef, pushPlainHTTP, pushInsecure, platform = "", false, false, ""
	gate.limit.Store(-1)
	if err := runResume(resumeCmd, []string{taskID}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got := headDigest(t, ref); got != want["linux/amd64"] {
		t.Fatalf("pushed digest %s, source %s", got, want["linux/amd64"])
	}
	assertEmptyDir(t, work)
	if n := cachedBlobs(t, cache); n != 0 {
		t.Errorf("%d blobs left in the cache after the push finished", n)
	}
}

func TestRestorePush(t *testing.T) {
	saved := []any{pushRef, pushInsecure, pushPlainHTTP, outputPath, resumeWritesFile}
	t.Cleanup(func() {
		pushRef, pushInsecure, pushPlainHTTP = saved[0].(string), saved[1].(bool), saved[2].(bool)
		outputPath, resumeWritesFile = saved[3].(string), saved[4].(bool)
	})
	reset := func() { pushRef, pushInsecure, pushPlainHTTP, outputPath, resumeWritesFile = "", false, false, "", false }

	// A task file written before push settings were recorded resumes as before.
	reset()
	restorePush(nil)
	if pushRef != "" || pushOnly() {
		t.Fatalf("old task: pushRef = %q, pushOnly = %v", pushRef, pushOnly())
	}

	reset()
	restorePush(&store.PushInfo{Ref: "harbor.local/p/x:1", Insecure: true, NoOutput: true})
	if pushRef != "harbor.local/p/x:1" || !pushInsecure || pushPlainHTTP || !pushOnly() {
		t.Fatalf("push-only task: ref %q insecure %v plain %v pushOnly %v", pushRef, pushInsecure, pushPlainHTTP, pushOnly())
	}
	if _, kind := outputTarget("x:1", "linux/amd64", formatDocker); kind != diskspace.OutputNone {
		t.Fatalf("push-only task output kind = %v, want OutputNone", kind)
	}

	// The run also wrote a file with -o: resume still writes one.
	reset()
	restorePush(&store.PushInfo{Ref: "harbor.local/p/x:1", PlainHTTP: true})
	if pushRef == "" || !pushPlainHTTP || pushOnly() {
		t.Fatalf("push with -o task: ref %q plain %v pushOnly %v", pushRef, pushPlainHTTP, pushOnly())
	}
	if p := pushSettings(); p == nil || p.NoOutput {
		t.Fatalf("push with -o task recorded as %+v", p)
	}
}

func TestPushRejectsDigestTarget(t *testing.T) {
	image, _, _ := serveMultiPlatform(t)
	target, gate := serveTarget(t)
	t.Chdir(t.TempDir())
	err := pushWith(t, filepath.Join(t.TempDir(), "cache"), image, "linux/amd64", false, target+"/proj/multi@sha256:"+strings.Repeat("a", 64))
	if err == nil || !strings.Contains(err.Error(), "not a digest") {
		t.Fatalf("err = %v", err)
	}
	if gate.uploads.Load() != 0 {
		t.Fatal("rejected target still received uploads")
	}
}

func TestPushOnlyNeedsNoArtifactSpace(t *testing.T) {
	savedRef, savedOut := pushRef, outputPath
	t.Cleanup(func() { pushRef, outputPath = savedRef, savedOut })

	pushRef, outputPath = "harbor.local/proj/nginx:1.27", ""
	if _, kind := outputTarget("nginx:1.27", "linux/amd64", formatDocker); kind != diskspace.OutputNone {
		t.Fatalf("push-only output kind = %v, want OutputNone", kind)
	}
	outputPath = "nginx.tar"
	if _, kind := outputTarget("nginx:1.27", "linux/amd64", formatDocker); kind != diskspace.OutputCopy {
		t.Fatalf("push with -o output kind = %v, want OutputCopy", kind)
	}
}
