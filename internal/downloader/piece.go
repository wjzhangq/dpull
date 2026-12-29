package downloader

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wjzhangq/dpull/internal/diskspace"
)

// URLResolver provides fresh download URLs (handles presigned URL expiry)
type URLResolver interface {
	Get(ctx context.Context) (string, error)
}

// PieceDownloader downloads a single piece with Range requests
type PieceDownloader struct {
	client     *http.Client
	maxRetries int
}

// NewPieceDownloader creates a piece downloader
func NewPieceDownloader(client *http.Client, maxRetries int) *PieceDownloader {
	return &PieceDownloader{
		client:     client,
		maxRetries: maxRetries,
	}
}

// DownloadPiece downloads a single piece to a .part file at the given offset.
// onWrite reports how many bytes of this attempt are on disk so far.
// Returns ErrURLExpired if the URL returns 403/401 (caller should refresh and retry).
func (d *PieceDownloader) DownloadPiece(ctx context.Context, urlResolver URLResolver, dest string, offset, size int64, onWrite func(int64)) error {
	return RetryWithBackoff(func() error {
		// Get fresh URL (handles expiry)
		url, err := urlResolver.Get(ctx)
		if err != nil {
			return fmt.Errorf("resolve URL: %w", err)
		}

		// Range request
		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			return fmt.Errorf("create request: %w", err)
		}

		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+size-1))
		decorateRequest(urlResolver, req)

		resp, err := d.client.Do(req)
		if err != nil {
			return fmt.Errorf("request: %w", err)
		}
		defer resp.Body.Close()

		// Handle presigned URL expiry
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return ErrURLExpired
		}

		// Handle rate limiting
		if resp.StatusCode == http.StatusTooManyRequests {
			return ErrRateLimited
		}

		// Accept both 206 (partial content) and 200 (full content)
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			return fmt.Errorf("unexpected status %d: %s", resp.StatusCode, body)
		}

		// Open .part file for writing at offset
		f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE, 0644)
		if err != nil {
			return fmt.Errorf("open dest: %w", err)
		}
		defer f.Close()

		if _, err := f.Seek(offset, 0); err != nil {
			return fmt.Errorf("seek: %w", err)
		}

		// Write response body
		written, err := copyReporting(f, resp.Body, 0, onWrite)
		if err != nil {
			return fmt.Errorf("write piece: %w", noSpace(dest, err))
		}

		if written != size {
			return fmt.Errorf("incomplete write: %d/%d bytes", written, size)
		}
		// Durability before the caller marks this piece in the bitfield.
		if err := f.Sync(); err != nil {
			return fmt.Errorf("sync piece: %w", noSpace(dest, err))
		}

		return nil
	}, d.maxRetries)
}

// DownloadSingleConnection downloads without splitting (for small blobs or when Range not supported)
func (d *PieceDownloader) DownloadSingleConnection(ctx context.Context, urlResolver URLResolver, dest string, expectedSize int64, onWrite func(int64)) error {
	partPath := dest + ".part"
	return RetryWithBackoff(func() error {
		resumeOffset, err := partResumeOffset(partPath, expectedSize)
		if err != nil {
			return err
		}
		// bytes=N- does not overlap a blob of length N. Registries answer
		// 416 invalid range: failed to overlap, and retrying the same
		// Range cannot succeed. A part that already has every byte is done.
		if expectedSize > 0 && resumeOffset == expectedSize {
			return renamePart(partPath, dest)
		}
		// Count bytes already on disk before the request, so a resume does
		// not look like a stall and the next samples measure new data.
		if onWrite != nil {
			onWrite(resumeOffset)
		}

		url, err := urlResolver.Get(ctx)
		if err != nil {
			return fmt.Errorf("resolve URL: %w", err)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return fmt.Errorf("create request: %w", err)
		}

		if resumeOffset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", resumeOffset))
		}
		decorateRequest(urlResolver, req)

		resp, err := d.client.Do(req)
		if err != nil {
			return fmt.Errorf("request: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return ErrURLExpired
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			return ErrRateLimited
		}

		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			return restartAfterRejectedRange(partPath, resumeOffset, resp)
		}

		// If server doesn't support range, start over
		if resumeOffset > 0 && resp.StatusCode == http.StatusOK {
			resumeOffset = 0
		}

		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			return fmt.Errorf("unexpected status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		if err := writePart(partPath, resumeOffset, resp.Body, expectedSize, onWrite); err != nil {
			return err
		}
		return renamePart(partPath, dest)
	}, d.maxRetries)
}

// partResumeOffset is how many leading bytes of partPath can be kept.
// A part longer than the blob is discarded: resuming past EOF is a 416.
func partResumeOffset(partPath string, expectedSize int64) (int64, error) {
	info, err := os.Stat(partPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("stat part: %w", err)
	}
	size := info.Size()
	if expectedSize > 0 && size > expectedSize {
		if err := os.Remove(partPath); err != nil && !os.IsNotExist(err) {
			return 0, fmt.Errorf("remove oversized part: %w", err)
		}
		return 0, nil
	}
	return size, nil
}

// restartAfterRejectedRange drops a part whose Range the server refused.
// The same request would 416 again, so the next attempt starts at byte 0.
// A 416 with no Range is not a resume problem and is not retried.
func restartAfterRejectedRange(partPath string, resumeOffset int64, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	msg := strings.TrimSpace(string(body))
	if resumeOffset == 0 {
		return &statusFailure{status: resp.StatusCode, body: msg}
	}
	if err := os.Remove(partPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove part after 416: %w", err)
	}
	return fmt.Errorf("unexpected status %d: %s", resp.StatusCode, msg)
}

type statusFailure struct {
	status int
	body   string
}

func (e *statusFailure) Error() string {
	return fmt.Sprintf("unexpected status %d: %s", e.status, e.body)
}

func (e *statusFailure) Permanent() bool {
	return e.status == http.StatusRequestedRangeNotSatisfiable
}

// writePart copies body into the part file. The handle is closed before
// return: Windows rejects renaming a file that is still open.
func writePart(partPath string, resumeOffset int64, body io.Reader, expectedSize int64, onWrite func(int64)) (err error) {
	f, err := os.OpenFile(partPath, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("open dest: %w", err)
	}
	defer func() {
		cerr := f.Close()
		if err == nil && cerr != nil {
			err = fmt.Errorf("close: %w", cerr)
		}
	}()

	if resumeOffset > 0 {
		if _, seekErr := f.Seek(resumeOffset, 0); seekErr != nil {
			return fmt.Errorf("seek: %w", seekErr)
		}
	} else if truncErr := f.Truncate(0); truncErr != nil {
		return fmt.Errorf("truncate: %w", truncErr)
	}

	written, copyErr := copyReporting(f, body, resumeOffset, onWrite)
	if copyErr != nil {
		return fmt.Errorf("write: %w", noSpace(partPath, copyErr))
	}
	totalWritten := resumeOffset + written
	if expectedSize > 0 && totalWritten != expectedSize {
		return fmt.Errorf("incomplete download: %d/%d bytes", totalWritten, expectedSize)
	}
	if syncErr := f.Sync(); syncErr != nil {
		return fmt.Errorf("sync: %w", noSpace(partPath, syncErr))
	}
	return nil
}

// NoSpaceError is a blob write that ran out of disk. It is not retried:
// the pieces already on disk stay recorded, so the same command resumes
// once space has been freed.
type NoSpaceError struct {
	Path string
	Err  error
}

func (e *NoSpaceError) Error() string {
	return fmt.Sprintf("disk full while writing %s (%v); free some space and run the same command again to resume", e.Path, e.Err)
}

func (e *NoSpaceError) Unwrap() error { return e.Err }

// Permanent stops RetryWithBackoff: the disk will not empty on its own.
func (e *NoSpaceError) Permanent() bool { return true }

func noSpace(path string, err error) error {
	if diskspace.IsNoSpace(err) {
		return &NoSpaceError{Path: path, Err: err}
	}
	return err
}

const (
	progressBytes = 256 << 10
	progressEvery = 200 * time.Millisecond
)

// copyReporting copies src to dst. report receives base plus the bytes
// copied so far, sampled while the body arrives rather than only at the end.
func copyReporting(dst io.Writer, src io.Reader, base int64, report func(int64)) (int64, error) {
	if report == nil {
		return io.Copy(dst, src)
	}
	pw := &progressWriter{dst: dst, base: base, report: report, last: time.Now()}
	n, err := io.Copy(pw, src)
	report(base + n)
	return n, err
}

type progressWriter struct {
	dst      io.Writer
	base     int64
	n        int64
	reported int64
	last     time.Time
	report   func(int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.dst.Write(b)
	if n > 0 {
		p.n += int64(n)
		now := time.Now()
		if p.n-p.reported >= progressBytes || now.Sub(p.last) >= progressEvery {
			p.reported = p.n
			p.last = now
			p.report(p.base + p.n)
		}
	}
	return n, err
}

func renamePart(partPath, dest string) error {
	if err := os.Rename(partPath, dest); err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// decorateRequest adds registry auth when the resolver is serving the blob
// directly. Presigned CDN URLs must not receive that header.
func decorateRequest(resolver URLResolver, req *http.Request) {
	type decorator interface {
		Decorate(*http.Request)
	}
	if d, ok := resolver.(decorator); ok {
		d.Decorate(req)
	}
}
