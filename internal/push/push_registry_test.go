package push

import (
	"context"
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
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// cacheImage writes img's manifest, config and layers into a directory laid
// out like the dpull cache and returns its Source.
func cacheImage(t *testing.T, img v1.Image) *Source {
	t.Helper()
	dir := t.TempDir()
	blobPath := func(d string) string { return filepath.Join(dir, strings.TrimPrefix(d, "sha256:")) }
	write := func(d v1.Hash, data []byte) {
		if err := os.WriteFile(blobPath(d.String()), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := img.RawManifest()
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := img.Digest()
	write(digest, raw)
	cfg, _ := img.RawConfigFile()
	cfgName, _ := img.ConfigName()
	write(cfgName, cfg)
	layers, _ := img.Layers()
	for _, l := range layers {
		d, _ := l.Digest()
		rc, err := l.Compressed()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		write(d, data)
	}
	mt, _ := img.MediaType()
	return &Source{
		Images:   []Image{{ManifestDigest: digest.String(), ManifestMediaType: string(mt)}},
		BlobPath: blobPath,
	}
}

func TestPushCountsLayers(t *testing.T) {
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	img, err := random.Image(2048, 3)
	if err != nil {
		t.Fatal(err)
	}
	src := cacheImage(t, img)
	want, _ := img.Digest()

	tag, err := ParseTarget(host+"/proj/img:v1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Push(context.Background(), tag, src, Options{})
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if res.Digest != want.String() || res.Pushed != 3 || res.Existing != 0 || res.Layers != 3 {
		t.Fatalf("first push = %+v, want digest %s and 3 uploaded", res, want)
	}
	desc, err := remote.Head(tag)
	if err != nil || desc.Digest != want {
		t.Fatalf("head = %v, %v; want %s", desc, err, want)
	}

	// The manifest is on the target now, so the whole image is skipped and
	// every layer counts as already there.
	res, err = Push(context.Background(), tag, src, Options{})
	if err != nil {
		t.Fatalf("second push: %v", err)
	}
	if res.Pushed != 0 || res.Existing != 3 {
		t.Fatalf("second push = %+v, want 3 already on target", res)
	}

	// A second tag in another repository shares the blobs; remote mounts or
	// finds them, and nothing is uploaded again.
	other, _ := name.NewTag(host+"/other/img:v1", name.Insecure)
	res, err = Push(context.Background(), other, src, Options{})
	if err != nil {
		t.Fatalf("push to other repository: %v", err)
	}
	if res.Pushed+res.Existing+res.Mounted != 3 {
		t.Fatalf("other repository = %+v", res)
	}
}
