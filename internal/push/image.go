package push

import (
	"fmt"
	"io"
	"os"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/wjzhangq/dpull/internal/progress"
)

// cachedImage is a partial.CompressedImageCore over the cache. RawManifest
// returns the cached bytes unchanged.
type cachedImage struct {
	digest    v1.Hash
	raw       []byte
	mediaType types.MediaType
	manifest  *v1.Manifest
	layers    map[string]v1.Descriptor
	blobPath  func(string) string
	tracker   progress.Tracker
}

func newCachedImage(img Image, blobPath func(string) string, tracker progress.Tracker) (*cachedImage, error) {
	raw, err := os.ReadFile(blobPath(img.ManifestDigest))
	if err != nil {
		return nil, fmt.Errorf("read cached manifest %s: %w", img.ManifestDigest, err)
	}
	digest := sha256Digest(raw)
	if digest.String() != img.ManifestDigest {
		return nil, fmt.Errorf("cached manifest %s has digest %s", img.ManifestDigest, digest)
	}
	m, err := v1.ParseManifest(bytesReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", img.ManifestDigest, err)
	}
	mt := types.MediaType(img.ManifestMediaType)
	if mt == "" {
		mt = m.MediaType
	}
	if mt == "" {
		mt = types.OCIManifestSchema1
	}
	ci := &cachedImage{
		digest:    digest,
		raw:       raw,
		mediaType: mt,
		manifest:  m,
		layers:    map[string]v1.Descriptor{},
		blobPath:  blobPath,
		tracker:   tracker,
	}
	for _, l := range m.Layers {
		ci.layers[l.Digest.String()] = l
	}
	return ci, nil
}

func (c *cachedImage) image() (v1.Image, error) {
	return partial.CompressedToImage(c)
}

func (c *cachedImage) RawConfigFile() ([]byte, error) {
	d := c.manifest.Config.Digest.String()
	data, err := os.ReadFile(c.blobPath(d))
	if err != nil {
		return nil, fmt.Errorf("read cached config %s: %w", d, err)
	}
	return data, nil
}

func (c *cachedImage) MediaType() (types.MediaType, error) { return c.mediaType, nil }

func (c *cachedImage) RawManifest() ([]byte, error) { return c.raw, nil }

func (c *cachedImage) LayerByDigest(h v1.Hash) (partial.CompressedLayer, error) {
	if h == c.manifest.Config.Digest {
		return &cachedLayer{desc: c.manifest.Config, path: c.blobPath(h.String())}, nil
	}
	desc, ok := c.layers[h.String()]
	if !ok {
		return nil, fmt.Errorf("layer %s is not in manifest %s", h, c.digest)
	}
	return &cachedLayer{desc: desc, path: c.blobPath(h.String()), tracker: c.tracker}, nil
}

// cachedLayer streams a cached blob and reports the bytes read to tracker.
type cachedLayer struct {
	desc    v1.Descriptor
	path    string
	tracker progress.Tracker
}

func (l *cachedLayer) Digest() (v1.Hash, error)            { return l.desc.Digest, nil }
func (l *cachedLayer) Size() (int64, error)                { return l.desc.Size, nil }
func (l *cachedLayer) MediaType() (types.MediaType, error) { return l.desc.MediaType, nil }

func (l *cachedLayer) Compressed() (io.ReadCloser, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, fmt.Errorf("open cached blob %s: %w", l.desc.Digest, err)
	}
	if l.tracker == nil {
		return f, nil
	}
	// A retried upload reopens the blob, so each reader counts from zero.
	return &countingReader{rc: f, digest: l.desc.Digest.String(), tracker: l.tracker}, nil
}

type countingReader struct {
	rc      io.ReadCloser
	digest  string
	n       int64
	tracker progress.Tracker
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.rc.Read(p)
	if n > 0 {
		r.n += int64(n)
		r.tracker.UpdateBlob(r.digest, r.n)
	}
	return n, err
}

func (r *countingReader) Close() error { return r.rc.Close() }
