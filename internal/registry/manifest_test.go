package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wjzhangq/dpull/internal/ref"
)

const armManifest = `{"schemaVersion":2,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","size":3,"digest":"sha256:c"},"layers":[]}`

func indexBody(armDigest string) string {
	return `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":1,"digest":"sha256:amd","platform":{"os":"linux","architecture":"amd64"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":1,"digest":"` + armDigest + `","platform":{"os":"linux","architecture":"arm","variant":"v7"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":1,"digest":"sha256:att","platform":{"os":"unknown","architecture":"unknown"}}]}`
}

func testRegistry(t *testing.T, manifests map[string]string) (*Client, *ref.Reference) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		ref := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		body, ok := manifests[ref]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.Contains(body, `"manifests"`) {
			w.Header().Set("Content-Type", MediaTypeOCIIndex)
		} else {
			w.Header().Set("Content-Type", MediaTypeOCIManifest+"; charset=utf-8")
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	r, err := ref.Parse(strings.TrimPrefix(srv.URL, "http://") + "/lib/app:1")
	if err != nil {
		t.Fatal(err)
	}
	return NewClient(WithPlainHTTP(true)), r
}

func TestGetManifestVariantKeepsRawBytes(t *testing.T) {
	armDigest := sha256Digest([]byte(armManifest))
	index := indexBody(armDigest)
	client, r := testRegistry(t, map[string]string{"1": index, armDigest: armManifest})

	m, err := client.GetManifest(context.Background(), r, "linux/arm/v7")
	if err != nil {
		t.Fatal(err)
	}
	if m.Digest != armDigest || m.Platform != "linux/arm/v7" {
		t.Fatalf("selected %s %s", m.Digest, m.Platform)
	}
	if string(m.Raw) != armManifest || m.MediaType != MediaTypeOCIManifest {
		t.Fatalf("raw/media type not kept: %q %s", m.Raw, m.MediaType)
	}
	if m.Index == nil || string(m.Index.Raw) != index || m.Index.Digest != sha256Digest([]byte(index)) {
		t.Fatal("index bytes not kept")
	}

	idx, single, err := client.GetIndex(context.Background(), r)
	if err != nil || single != nil {
		t.Fatalf("GetIndex = %v, %v", single, err)
	}
	if got := strings.Join(idx.Platforms(), ","); got != "linux/amd64,linux/arm/v7" {
		t.Fatalf("platforms = %s", got)
	}
}

func TestGetIndexSingleManifest(t *testing.T) {
	client, r := testRegistry(t, map[string]string{"1": armManifest})
	idx, m, err := client.GetIndex(context.Background(), r)
	if err != nil || idx != nil || m == nil {
		t.Fatalf("GetIndex = %v, %v, %v", idx, m, err)
	}
	if m.Digest != sha256Digest([]byte(armManifest)) || m.MediaType != MediaTypeOCIManifest {
		t.Fatalf("manifest = %s %s", m.Digest, m.MediaType)
	}
}

func TestGetPlatformManifestRejectsDigestMismatch(t *testing.T) {
	client, r := testRegistry(t, map[string]string{"1": indexBody("sha256:bad"), "sha256:bad": armManifest})
	if _, err := client.GetManifest(context.Background(), r, "linux/arm/v7"); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("err = %v", err)
	}
}
