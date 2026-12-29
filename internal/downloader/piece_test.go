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
