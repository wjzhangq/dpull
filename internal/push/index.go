package push

import (
	"bytes"
	"fmt"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// cachedIndex is a v1.ImageIndex whose RawManifest is the cached index
// unchanged. Every manifest it lists must be one of images.
type cachedIndex struct {
	raw       []byte
	digest    v1.Hash
	mediaType types.MediaType
	manifest  *v1.IndexManifest
	images    map[v1.Hash]v1.Image
}

func newCachedIndex(raw []byte, mediaType string, images map[v1.Hash]v1.Image) (*cachedIndex, error) {
	m, err := v1.ParseIndexManifest(bytesReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse index: %w", err)
	}
	for _, d := range m.Manifests {
		if _, ok := images[d.Digest]; !ok {
			return nil, fmt.Errorf("index lists %s, which is not cached", d.Digest)
		}
	}
	mt := types.MediaType(mediaType)
	if mt == "" {
		mt = m.MediaType
	}
	if mt == "" {
		mt = types.OCIImageIndex
	}
	return &cachedIndex{raw: raw, digest: sha256Digest(raw), mediaType: mt, manifest: m, images: images}, nil
}

func (i *cachedIndex) MediaType() (types.MediaType, error)       { return i.mediaType, nil }
func (i *cachedIndex) Digest() (v1.Hash, error)                  { return i.digest, nil }
func (i *cachedIndex) Size() (int64, error)                      { return int64(len(i.raw)), nil }
func (i *cachedIndex) IndexManifest() (*v1.IndexManifest, error) { return i.manifest, nil }
func (i *cachedIndex) RawManifest() ([]byte, error)              { return i.raw, nil }

func (i *cachedIndex) Image(h v1.Hash) (v1.Image, error) {
	img, ok := i.images[h]
	if !ok {
		return nil, fmt.Errorf("image %s is not cached", h)
	}
	return img, nil
}

func (i *cachedIndex) ImageIndex(h v1.Hash) (v1.ImageIndex, error) {
	return nil, fmt.Errorf("nested index %s is not supported", h)
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
