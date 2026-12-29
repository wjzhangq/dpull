package archive

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/wjzhangq/dpull/internal/registry"
)

type fakeCache struct {
	dir string
}

func newFakeCache(t *testing.T) *fakeCache {
	return &fakeCache{dir: t.TempDir()}
}

func (c *fakeCache) put(t *testing.T, data []byte) string {
	t.Helper()
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	if err := os.WriteFile(c.path(digest), data, 0644); err != nil {
		t.Fatal(err)
	}
	return digest
}

func (c *fakeCache) path(digest string) string {
	return filepath.Join(c.dir, stripAlgo(digest))
}

// putImage caches a config, layers and a manifest whose bytes use an
// unusual key order and spacing, so any re-encoding would change its digest.
func (c *fakeCache) putImage(t *testing.T, arch string) OCIImage {
	t.Helper()
	config := c.put(t, []byte(fmt.Sprintf(`{"architecture":%q,"os":"linux","rootfs":{"type":"layers"}}`, arch)))
	shared := c.put(t, []byte("shared base layer"))
	own := c.put(t, []byte("layer for "+arch))
	manifest := c.put(t, []byte(fmt.Sprintf(`{ "schemaVersion": 2,
  "layers": [{"digest":%q,"size":1},{"digest":%q,"size":1}],
  "config": {"digest":%q,"size":1}, "mediaType": "application/vnd.oci.image.manifest.v1+json" }`, shared, own, config)))
	return OCIImage{
		ManifestDigest:    manifest,
		ManifestMediaType: registry.MediaTypeOCIManifest,
		Blobs:             []string{config, shared, own},
	}
}

func readIndexJSON(t *testing.T, data []byte) ociIndex {
	t.Helper()
	var idx ociIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("index.json: %v", err)
	}
	return idx
}

// checkBlobs asserts every file under blobs/sha256 hashes to its name.
func checkBlobs(t *testing.T, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		if want := filepath.Base(name); fmt.Sprintf("%x", sha256.Sum256(data)) != want {
			t.Errorf("blob %s has digest sha256:%x", name, sha256.Sum256(data))
		}
	}
}

func readDirBlobs(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "blobs", "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, "blobs", "sha256", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out["blobs/sha256/"+e.Name()] = data
	}
	return out
}

func TestWriteOCIDirSinglePlatform(t *testing.T) {
	cache := newFakeCache(t)
	img := cache.putImage(t, "arm64")
	img.Platform = &registry.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}
	dest := filepath.Join(t.TempDir(), "nginx_1.27")
	layout := &OCILayout{Images: []OCIImage{img}, Name: "nginx:1.27", BlobPath: cache.path}

	if err := WriteOCI(layout, dest); err != nil {
		t.Fatal(err)
	}

	marker, err := os.ReadFile(filepath.Join(dest, "oci-layout"))
	if err != nil || string(marker) != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatalf("oci-layout = %q, %v", marker, err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	idx := readIndexJSON(t, data)
	if len(idx.Manifests) != 1 {
		t.Fatalf("index.json lists %d entries", len(idx.Manifests))
	}
	top := idx.Manifests[0]
	if top.Digest != img.ManifestDigest || top.MediaType != registry.MediaTypeOCIManifest {
		t.Fatalf("index.json entry = %+v", top)
	}
	if top.Platform == nil || top.Platform.Architecture != "arm64" || top.Platform.Variant != "v8" {
		t.Fatalf("platform = %+v", top.Platform)
	}
	if top.Annotations[AnnotationRefName] != "1.27" || top.Annotations[AnnotationImageName] != "docker.io/library/nginx:1.27" {
		t.Fatalf("annotations = %v", top.Annotations)
	}

	blobs := readDirBlobs(t, dest)
	checkBlobs(t, blobs)
	if len(blobs) != 4 {
		t.Fatalf("wrote %d blobs, want manifest + config + 2 layers", len(blobs))
	}
	if int64(len(blobs["blobs/sha256/"+stripAlgo(img.ManifestDigest)])) != top.Size {
		t.Fatalf("manifest size %d does not match descriptor", top.Size)
	}
	// Blobs are hard links to the cache, so the cache can be released.
	src, _ := os.Stat(cache.path(img.ManifestDigest))
	dst, _ := os.Stat(filepath.Join(dest, "blobs", "sha256", stripAlgo(img.ManifestDigest)))
	if !os.SameFile(src, dst) {
		t.Error("manifest blob was copied, not hard-linked")
	}
	if err := os.RemoveAll(cache.dir); err != nil {
		t.Fatal(err)
	}
	checkBlobs(t, readDirBlobs(t, dest))
}

func TestWriteOCIArchiveMultiPlatform(t *testing.T) {
	cache := newFakeCache(t)
	amd := cache.putImage(t, "amd64")
	arm := cache.putImage(t, "arm64")
	index := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":1,"platform":{"architecture":"amd64","os":"linux"}},{"mediaType":%q,"digest":%q,"size":1,"platform":{"architecture":"arm64","os":"linux"}}]}`,
		registry.MediaTypeOCIIndex, registry.MediaTypeOCIManifest, amd.ManifestDigest, registry.MediaTypeOCIManifest, arm.ManifestDigest))
	indexDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(index))
	dest := filepath.Join(t.TempDir(), "out.tar")
	layout := &OCILayout{
		Images:         []OCIImage{amd, arm},
		Index:          index,
		IndexMediaType: registry.MediaTypeOCIIndex,
		Name:           "ghcr.io/foo/bar:v1",
		BlobPath:       cache.path,
	}

	if err := WriteOCI(layout, dest); err != nil {
		t.Fatal(err)
	}

	files := map[string][]byte{}
	var names []string
	f, err := os.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if _, dup := files[hdr.Name]; dup {
			t.Fatalf("duplicate tar entry %s", hdr.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = data
	}
	if _, err := os.Stat(dest + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temporary tar left behind")
	}

	if string(files["oci-layout"]) != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatalf("oci-layout = %q (entries %v)", files["oci-layout"], names)
	}
	idx := readIndexJSON(t, files["index.json"])
	if len(idx.Manifests) != 1 {
		t.Fatalf("index.json lists %d entries", len(idx.Manifests))
	}
	top := idx.Manifests[0]
	if top.Digest != indexDigest || top.MediaType != registry.MediaTypeOCIIndex || top.Size != int64(len(index)) || top.Platform != nil {
		t.Fatalf("index.json entry = %+v", top)
	}
	if top.Annotations[AnnotationRefName] != "v1" || top.Annotations[AnnotationImageName] != "ghcr.io/foo/bar:v1" {
		t.Fatalf("annotations = %v", top.Annotations)
	}

	blobs := map[string][]byte{}
	for name, data := range files {
		if filepath.Dir(name) == "blobs/sha256" {
			blobs[name] = data
		}
	}
	checkBlobs(t, blobs)
	// index + 2 manifests + 2 configs + 1 shared layer + 2 own layers
	if len(blobs) != 8 {
		keys := make([]string, 0, len(blobs))
		for k := range blobs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		t.Fatalf("wrote %d blobs: %v", len(blobs), keys)
	}
	for _, d := range []string{indexDigest, amd.ManifestDigest, arm.ManifestDigest} {
		if _, ok := blobs["blobs/sha256/"+stripAlgo(d)]; !ok {
			t.Errorf("missing blob %s", d)
		}
	}
}

func TestWriteOCIRejectsSeveralImagesWithoutIndex(t *testing.T) {
	cache := newFakeCache(t)
	layout := &OCILayout{
		Images:   []OCIImage{cache.putImage(t, "amd64"), cache.putImage(t, "arm64")},
		BlobPath: cache.path,
	}
	if err := WriteOCI(layout, filepath.Join(t.TempDir(), "x")); err == nil {
		t.Fatal("expected an error")
	}
}

func TestOCIAnnotationsDigestRef(t *testing.T) {
	got := ociAnnotations("nginx@sha256:" + fmt.Sprintf("%064x", 1))
	if _, ok := got[AnnotationRefName]; ok {
		t.Fatalf("digest reference got a ref name: %v", got)
	}
	if got[AnnotationImageName] == "" {
		t.Fatal("missing image name")
	}
}

func TestOCIOutputPath(t *testing.T) {
	if got := OCIOutputPath("docker.io/library/nginx:1.27", "linux/arm64"); got != "nginx_1.27_arm64" {
		t.Fatalf("got %s", got)
	}
	if !IsOCIArchivePath("out.TAR") || IsOCIArchivePath("out") {
		t.Fatal("IsOCIArchivePath")
	}
}
