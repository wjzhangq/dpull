package downloader

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wjzhangq/dpull/internal/store"
)

type staticURL string

func (s staticURL) Get(context.Context) (string, error) { return string(s), nil }

func TestSingleConnectionFinishesFullPartWithoutRange(t *testing.T) {
	payload := []byte("config-blob-already-on-disk")
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(payload))
	}))
	t.Cleanup(srv.Close)

	dest := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(dest+".part", payload, 0o644); err != nil {
		t.Fatal(err)
	}

	err := NewPieceDownloader(srv.Client(), 2).DownloadSingleConnection(
		context.Background(), staticURL(srv.URL), dest, int64(len(payload)), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatalf("server requests = %d, want 0 (a full .part must not send Range)", requests)
	}
	assertFile(t, dest, payload)
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatalf("part file still present: %v", err)
	}
}

func TestSingleConnectionDownloadRenamesClosedFile(t *testing.T) {
	payload := []byte("small-config")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(payload))
	}))
	t.Cleanup(srv.Close)

	dest := filepath.Join(t.TempDir(), "blob")
	err := NewPieceDownloader(srv.Client(), 1).DownloadSingleConnection(
		context.Background(), staticURL(srv.URL), dest, int64(len(payload)), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	assertFile(t, dest, payload)
}

func TestSingleConnectionResumesPartial(t *testing.T) {
	payload := []byte("0123456789abcdef")
	var gotRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(payload))
	}))
	t.Cleanup(srv.Close)

	dest := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(dest+".part", payload[:6], 0o644); err != nil {
		t.Fatal(err)
	}

	err := NewPieceDownloader(srv.Client(), 1).DownloadSingleConnection(
		context.Background(), staticURL(srv.URL), dest, int64(len(payload)), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotRange != "bytes=6-" {
		t.Fatalf("Range = %q, want bytes=6-", gotRange)
	}
	assertFile(t, dest, payload)
}

func TestSingleConnectionRestartsAfter416(t *testing.T) {
	payload := []byte("0123456789")
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if raw := r.Header.Get("Range"); raw != "" {
			calls = append(calls, raw)
			http.Error(w, "invalid range: failed to overlap", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		calls = append(calls, "full")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)

	dest := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(dest+".part", payload[:4], 0o644); err != nil {
		t.Fatal(err)
	}

	err := NewPieceDownloader(srv.Client(), 2).DownloadSingleConnection(
		context.Background(), staticURL(srv.URL), dest, int64(len(payload)), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != "bytes=4-" || calls[1] != "full" {
		t.Fatalf("calls = %v, want [bytes=4- full]", calls)
	}
	assertFile(t, dest, payload)
}

func TestSingleConnectionDiscardsOversizedPart(t *testing.T) {
	payload := []byte("abcdef")
	var gotRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(payload))
	}))
	t.Cleanup(srv.Close)

	dest := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(dest+".part", []byte("abcdefghij"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := NewPieceDownloader(srv.Client(), 1).DownloadSingleConnection(
		context.Background(), staticURL(srv.URL), dest, int64(len(payload)), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotRange != "" {
		t.Fatalf("Range = %q, want a full download", gotRange)
	}
	assertFile(t, dest, payload)
}

func TestCopyReportingSamplesWhileCopying(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 1<<20)
	var got []int64
	n, err := copyReporting(io.Discard, bytes.NewReader(payload), 5, func(v int64) {
		got = append(got, v)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("copied = %d", n)
	}
	if len(got) < 2 {
		t.Fatalf("reports = %d, want samples before the copy finishes", len(got))
	}
	if got[len(got)-1] != int64(len(payload))+5 {
		t.Fatalf("last report = %d", got[len(got)-1])
	}
}

func assertFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

func TestEmptyPartSuffixWritesInPlace(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789"), 100)
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(payload))
	}))
	t.Cleanup(srv.Close)

	for _, minSplit := range []int64{1 << 20, 100} {
		ranges = nil
		dest := filepath.Join(t.TempDir(), "img.part1")
		if err := os.WriteFile(dest, payload[:300], 0o644); err != nil {
			t.Fatal(err)
		}
		d := New(
			WithHTTPClient(srv.Client()),
			WithConnections(4),
			WithMinSplitSize(minSplit),
			WithPartSuffix(""),
		)
		state := &store.BlobState{Size: int64(len(payload)), State: "pending"}
		if err := d.DownloadBlob(context.Background(), staticURL(srv.URL), dest, int64(len(payload)), state, nil, nil); err != nil {
			t.Fatalf("minSplit %d: %v", minSplit, err)
		}
		assertFile(t, dest, payload)
		if state.State != "complete" {
			t.Fatalf("minSplit %d: state = %q", minSplit, state.State)
		}
		if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
			t.Fatalf("minSplit %d: unexpected .part file: %v", minSplit, err)
		}
		if minSplit > int64(len(payload)) && (len(ranges) != 1 || ranges[0] != "bytes=300-") {
			t.Fatalf("single connection should resume in place, ranges = %q", ranges)
		}
	}
}
