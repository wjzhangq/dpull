package main

import (
	"archive/tar"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/validate"
	"github.com/wjzhangq/dpull/internal/archive"
)

type testPlatform struct {
	arch, variant string
}

var testPlatforms = []testPlatform{{"amd64", ""}, {"arm64", "v8"}, {"arm", "v7"}}

// serveMultiPlatform pushes a three-platform index to an in-memory
// registry and returns its reference, the index and each platform's
// manifest digest keyed by "os/arch[/variant]".
func serveMultiPlatform(t *testing.T) (string, v1.ImageIndex, map[string]v1.Hash) {
	t.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	image := strings.TrimPrefix(srv.URL, "http://") + "/test/multi:v1"

	var adds []mutate.IndexAddendum
	digests := map[string]v1.Hash{}
	for _, p := range testPlatforms {
		img, err := random.Image(4096, 2)
		if err != nil {
			t.Fatal(err)
		}
		cf, err := img.ConfigFile()
		if err != nil {
			t.Fatal(err)
		}
		cf = cf.DeepCopy()
		cf.OS, cf.Architecture, cf.Variant = "linux", p.arch, p.variant
		if img, err = mutate.ConfigFile(img, cf); err != nil {
			t.Fatal(err)
		}
		d, err := img.Digest()
		if err != nil {
			t.Fatal(err)
		}
		key := "linux/" + p.arch
		if p.variant != "" {
			key += "/" + p.variant
		}
		digests[key] = d
		adds = append(adds, mutate.IndexAddendum{
			Add: img,
			Descriptor: v1.Descriptor{
				Platform: &v1.Platform{OS: "linux", Architecture: p.arch, Variant: p.variant},
			},
		})
	}
	idx := mutate.AppendManifests(empty.Index, adds...)
	r, err := name.ParseReference(image)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(r, idx); err != nil {
		t.Fatal(err)
	}
	return image, idx, digests
}

// pullWith runs dpull with the given settings against a fresh cache.
func pullWith(t *testing.T, image, platformFlag string, all bool, format, output string) {
	t.Helper()
	saved := []any{platform, allPlatforms, outputFormat, outputPath, cacheDir, plainHTTP, progressMode, keepCache, force, continueFlag, outputName}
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
	})
	platform, allPlatforms, outputFormat, outputPath = platformFlag, all, format, output
	cacheDir = filepath.Join(t.TempDir(), "cache")
	plainHTTP, progressMode = true, "none"
	keepCache, force, continueFlag, outputName = false, false, false, ""
	if err := runPull(rootCmd, []string{image}); err != nil {
		t.Fatalf("pull: %v", err)
	}
}

// nestedIndex opens the layout at dir, checks index.json names the image,
// and returns the image index it points at.
func nestedIndex(t *testing.T, dir, tag string) (v1.Hash, v1.ImageIndex) {
	t.Helper()
	top, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	im, err := top.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(im.Manifests) != 1 {
		t.Fatalf("index.json lists %d entries", len(im.Manifests))
	}
	desc := im.Manifests[0]
	if desc.Annotations[archive.AnnotationRefName] != tag || desc.Annotations[archive.AnnotationImageName] == "" {
		t.Fatalf("annotations = %v", desc.Annotations)
	}
	nested, err := top.ImageIndex(desc.Digest)
	if err != nil {
		t.Fatalf("open nested index %s: %v", desc.Digest, err)
	}
	if err := validate.Index(nested); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return desc.Digest, nested
}

func manifestDigests(t *testing.T, idx v1.ImageIndex) map[string]v1.Hash {
	t.Helper()
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]v1.Hash{}
	for _, m := range im.Manifests {
		out[m.Platform.String()] = m.Digest
	}
	return out
}

func TestPullAllPlatformsOCILayoutKeepsDigests(t *testing.T) {
	image, src, want := serveMultiPlatform(t)
	out := filepath.Join(t.TempDir(), "multi")

	pullWith(t, image, "", true, "oci", out)

	indexDigest, nested := nestedIndex(t, out, "v1")
	srcDigest, err := src.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if indexDigest != srcDigest {
		t.Fatalf("index digest %s, source %s", indexDigest, srcDigest)
	}
	got := manifestDigests(t, nested)
	if len(got) != len(want) {
		t.Fatalf("platforms = %v", got)
	}
	for p, d := range want {
		if got[p] != d {
			t.Errorf("%s: digest %s, source %s", p, got[p], d)
		}
	}
}

func TestPullPlatformListToTarSwitchesToOCIArchive(t *testing.T) {
	image, _, want := serveMultiPlatform(t)
	out := filepath.Join(t.TempDir(), "out.tar")

	// --format stays docker: two platforms switch the output to oci.
	pullWith(t, image, "linux/arm64,linux/amd64", false, "docker", out)

	dir := t.TempDir()
	untar(t, out, dir)
	_, nested := nestedIndex(t, dir, "v1")
	got := manifestDigests(t, nested)
	if len(got) != 2 || got["linux/amd64"] != want["linux/amd64"] || got["linux/arm64/v8"] != want["linux/arm64/v8"] {
		t.Fatalf("platforms = %v, source %v", got, want)
	}
}

func TestPullSinglePlatformOCIPointsAtManifest(t *testing.T) {
	image, _, want := serveMultiPlatform(t)
	out := filepath.Join(t.TempDir(), "single")

	pullWith(t, image, "linux/arm/v7", false, "oci", out)

	top, err := layout.ImageIndexFromPath(out)
	if err != nil {
		t.Fatal(err)
	}
	im, err := top.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	desc := im.Manifests[0]
	if len(im.Manifests) != 1 || desc.Digest != want["linux/arm/v7"] {
		t.Fatalf("index.json = %+v, want %s", im.Manifests, want["linux/arm/v7"])
	}
	if desc.Platform == nil || desc.Platform.String() != "linux/arm/v7" {
		t.Fatalf("platform = %v", desc.Platform)
	}
	img, err := top.Image(desc.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := validate.Image(img); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func untar(t *testing.T, path, dir string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(dir, filepath.FromSlash(hdr.Name))
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(dst, 0755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}
