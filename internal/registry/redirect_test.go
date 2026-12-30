package registry

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/wjzhangq/dpull/internal/ref"
)

const testToken = "registry-token"

// cdnServer serves blob bytes and records the headers of each request.
type cdnServer struct {
	*httptest.Server
	mu    sync.Mutex
	auth  []string
	rng   []string
	blob  []byte
	paths []string
}

func newCDN(t *testing.T, blob []byte) *cdnServer {
	c := &cdnServer{blob: blob}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		c.rng = append(c.rng, r.Header.Get("Range"))
		c.paths = append(c.paths, r.URL.Path)
		c.mu.Unlock()
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(c.blob))
	}))
	t.Cleanup(c.Close)
	return c
}

// otherHost rewrites a 127.0.0.1 test URL to localhost so it is a different host.
func otherHost(u string) string {
	return strings.Replace(u, "127.0.0.1", "localhost", 1)
}

// newRegistry answers like Docker Hub: HEAD on a blob is 200, GET redirects to cdn.
// headStatus overrides the HEAD answer, e.g. 401 as public.ecr.aws does.
func newRegistry(t *testing.T, cdnURL string, headStatus int) (*httptest.Server, *ref.Reference) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(headStatus)
			return
		}
		http.Redirect(w, r, cdnURL+"/blob?X-Amz-Date=20990101T000000Z&X-Amz-Expires=600", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	r := &ref.Reference{
		Registry:  strings.TrimPrefix(srv.URL, "http://"),
		Namespace: "library",
		Name:      "busybox",
		Tag:       "1.36",
	}
	return srv, r
}

func testClient() *Client {
	return NewClient(
		WithPlainHTTP(true),
		WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: testToken})),
	)
}

func TestBlobResolverUsesGETRedirectWhenHEADIs200(t *testing.T) {
	cdn := newCDN(t, []byte("config"))
	cdnURL := otherHost(cdn.URL)
	_, r := newRegistry(t, cdnURL, http.StatusOK)

	resolver := NewBlobURLResolver(testClient(), r, "sha256:abc")
	got, err := resolver.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, cdnURL+"/blob?") {
		t.Fatalf("resolved %q, want the CDN location", got)
	}

	req, _ := http.NewRequest(http.MethodGet, got, nil)
	resolver.Decorate(req)
	if h := req.Header.Get("Authorization"); h != "" {
		t.Fatalf("CDN request carries Authorization %q", h)
	}
}

func TestBlobResolverHandlesHEAD401(t *testing.T) {
	cdn := newCDN(t, []byte("config"))
	cdnURL := otherHost(cdn.URL)
	_, r := newRegistry(t, cdnURL, http.StatusUnauthorized)

	got, err := NewBlobURLResolver(testClient(), r, "sha256:abc").Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, cdnURL+"/blob?") {
		t.Fatalf("resolved %q, want the CDN location", got)
	}
}

func TestBlobResolverDirectBlobKeepsAuth(t *testing.T) {
	var gotRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		gotRange = r.Header.Get("Range")
		w.Header().Set("Content-Range", "bytes 0-0/6")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("c"))
	}))
	defer srv.Close()
	r := &ref.Reference{Registry: strings.TrimPrefix(srv.URL, "http://"), Namespace: "library", Name: "busybox"}

	resolver := NewBlobURLResolver(testClient(), r, "sha256:abc")
	got, err := resolver.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotRange != "bytes=0-0" {
		t.Fatalf("resolve request Range = %q, want bytes=0-0", gotRange)
	}
	if !strings.HasPrefix(got, srv.URL+"/v2/") {
		t.Fatalf("resolved %q, want the registry URL", got)
	}
	req, _ := http.NewRequest(http.MethodGet, got, nil)
	resolver.Decorate(req)
	if h := req.Header.Get("Authorization"); h != "Bearer "+testToken {
		t.Fatalf("direct request Authorization = %q", h)
	}
}

func TestBlobClientRedirectKeepsRangeDropsCrossHostAuth(t *testing.T) {
	cdn := newCDN(t, []byte("0123456789"))
	srv, r := newRegistry(t, otherHost(cdn.URL), http.StatusOK)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v2/"+r.Repo()+"/blobs/sha256:abc", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Range", "bytes=2-5")
	resp, err := testClient().BlobHTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusPartialContent || string(body) != "2345" {
		t.Fatalf("status %d body %q", resp.StatusCode, body)
	}
	if cdn.auth[0] != "" {
		t.Fatalf("CDN received Authorization %q", cdn.auth[0])
	}
	if cdn.rng[0] != "bytes=2-5" {
		t.Fatalf("CDN received Range %q", cdn.rng[0])
	}
}

func TestBlobClientRedirectKeepsSameHostAuth(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusTemporaryRedirect)
			return
		}
		auth = r.Header.Get("Authorization")
	}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/old", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := testClient().BlobHTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if auth != "Bearer "+testToken {
		t.Fatalf("same-host redirect Authorization = %q", auth)
	}
}

func TestGetConfigFollowsRedirect(t *testing.T) {
	cdn := newCDN(t, []byte(`{"architecture":"amd64","os":"linux"}`))
	_, r := newRegistry(t, otherHost(cdn.URL), http.StatusOK)

	cfg, err := testClient().GetConfig(r, "sha256:abc")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Architecture != "amd64" {
		t.Fatalf("config = %+v", cfg)
	}
	if cdn.auth[0] != "" {
		t.Fatalf("CDN received Authorization %q", cdn.auth[0])
	}
}
