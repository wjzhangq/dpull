package downloader_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/wjzhangq/dpull/internal/downloader"
	"github.com/wjzhangq/dpull/internal/ref"
	"github.com/wjzhangq/dpull/internal/registry"
	"github.com/wjzhangq/dpull/internal/store"
)

// A registry that answers HEAD with 200 and GET with a redirect to a CDN on
// another host, as Docker Hub does, must yield the blob in ranged pieces.
func TestDownloadBlobThroughRegistryRedirect(t *testing.T) {
	blob := bytes.Repeat([]byte("0123456789abcdef"), 512)

	var mu sync.Mutex
	var cdnAuth, cdnRanges []string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cdnAuth = append(cdnAuth, r.Header.Get("Authorization"))
		cdnRanges = append(cdnRanges, r.Header.Get("Range"))
		mu.Unlock()
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(blob))
	}))
	defer cdn.Close()
	cdnURL := strings.Replace(cdn.URL, "127.0.0.1", "localhost", 1)

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/":
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		default:
			http.Redirect(w, r, cdnURL+"/blob", http.StatusTemporaryRedirect)
		}
	}))
	defer reg.Close()

	client := registry.NewClient(
		registry.WithPlainHTTP(true),
		registry.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: "tok"})),
	)
	r := &ref.Reference{Registry: strings.TrimPrefix(reg.URL, "http://"), Namespace: "library", Name: "busybox"}
	resolver := registry.NewBlobURLResolver(client, r, "sha256:abc")

	dl := downloader.New(
		downloader.WithHTTPClient(client.BlobHTTPClient()),
		downloader.WithConnections(4),
		downloader.WithMinSplitSize(1024),
		downloader.WithMaxRetries(1),
	)
	dest := filepath.Join(t.TempDir(), "blob")
	state := &store.BlobState{Digest: "sha256:abc", Size: int64(len(blob)), State: "pending"}
	if err := dl.DownloadBlob(context.Background(), resolver, dest, int64(len(blob)), state, nil, nil); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, blob) {
		t.Fatalf("downloaded %d bytes, want %d matching", len(got), len(blob))
	}
	ranged := 0
	for i, a := range cdnAuth {
		if a != "" {
			t.Fatalf("CDN request %d carried Authorization %q", i, a)
		}
		if cdnRanges[i] != "" {
			ranged++
		}
	}
	if ranged < 2 {
		t.Fatalf("CDN saw %d ranged requests, want the blob split into pieces", ranged)
	}
}
