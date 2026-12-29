package downloader

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestWritePartDiskFullIsPermanent(t *testing.T) {
	// /dev/full answers every write with ENOSPC.
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	err := writePart("/dev/full", 1, bytes.NewReader(make([]byte, 4096)), 0, nil)
	var full *NoSpaceError
	if !errors.As(err, &full) {
		t.Fatalf("err = %v, want NoSpaceError", err)
	}
	if !strings.Contains(err.Error(), "run the same command again to resume") {
		t.Fatalf("message = %q", err)
	}
	if isRetryableError(err) {
		t.Fatal("a full disk must not be retried")
	}
}

func TestRetryStopsOnDiskFull(t *testing.T) {
	calls := 0
	err := RetryWithBackoff(func() error {
		calls++
		return &NoSpaceError{Path: "x", Err: errors.New("no space left on device")}
	}, 5)
	if calls != 1 || err == nil {
		t.Fatalf("calls = %d, err = %v", calls, err)
	}
}
