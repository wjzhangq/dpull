package archive

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wjzhangq/dpull/internal/ref"
	"github.com/wjzhangq/dpull/internal/registry"
)

const (
	// AnnotationRefName is the OCI annotation that skopeo (oci:DIR:TAG) and
	// docker load use to find an image in index.json.
	AnnotationRefName = "org.opencontainers.image.ref.name"
	// AnnotationImageName is the full image name ctr import and docker 25+
	// give the imported image.
	AnnotationImageName = "io.containerd.image.name"

	ociLayoutFile = `{"imageLayoutVersion":"1.0.0"}`
)

// OCIImage is one platform image of an OCI layout. Its manifest is copied
// from the cache byte for byte, so the manifest digest does not change.
type OCIImage struct {
	ManifestDigest    string
	ManifestMediaType string
	// Platform is recorded on the index.json entry of a single-platform
	// layout; nil omits it.
	Platform *registry.Platform
	// Blobs lists the config and layer digests the manifest references.
	Blobs []string
}

// OCILayout describes an OCI image layout to write.
type OCILayout struct {
	Images []OCIImage
	// Index is the raw image index of a multi-platform layout. index.json
	// then points at it, and it lists every image. When nil, Images holds
	// exactly one image and index.json points at its manifest.
	Index          []byte
	IndexMediaType string
	// Name is the image reference recorded in the annotations.
	Name string
	// BlobPath returns the cached file holding a blob.
	BlobPath func(digest string) string
}

// IsOCIArchivePath reports whether dest names an oci-archive tar rather
// than a layout directory.
func IsOCIArchivePath(dest string) bool {
	return strings.HasSuffix(strings.ToLower(dest), ".tar")
}

// OCIOutputPath is the default output of an OCI layout: the docker-archive
// name without ".tar", i.e. a directory.
func OCIOutputPath(canonical, platform string) string {
	return strings.TrimSuffix(GenerateOutputPath(canonical, platform), ".tar")
}

// WriteOCI writes the layout to dest: an oci-archive tar when dest ends in
// ".tar", otherwise a directory. Blobs going to a directory are hard-linked
// from the cache when possible, so they take no extra space; releasing the
// cache afterwards leaves the output intact.
func WriteOCI(l *OCILayout, dest string) error {
	index, blobs, err := l.plan()
	if err != nil {
		return err
	}
	if IsOCIArchivePath(dest) {
		return writeOCITar(dest, index, blobs, l)
	}
	return writeOCIDir(dest, index, blobs, l)
}

// ociBlob is a blob of the layout: a cached file, or inline data for the
// nested index when it is not in the cache.
type ociBlob struct {
	digest string
	data   []byte
}

// plan builds index.json and lists the blobs to write, each once.
func (l *OCILayout) plan() ([]byte, []ociBlob, error) {
	if len(l.Images) == 0 {
		return nil, nil, fmt.Errorf("oci layout: no images")
	}
	if l.Index == nil && len(l.Images) != 1 {
		return nil, nil, fmt.Errorf("oci layout: %d images need an image index", len(l.Images))
	}
	var blobs []ociBlob
	seen := map[string]bool{}
	add := func(b ociBlob) {
		if !seen[b.digest] {
			seen[b.digest] = true
			blobs = append(blobs, b)
		}
	}

	var top ociDescriptor
	if l.Index != nil {
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256(l.Index))
		mediaType := l.IndexMediaType
		if mediaType == "" {
			mediaType = registry.MediaTypeOCIIndex
		}
		top = ociDescriptor{MediaType: mediaType, Digest: digest, Size: int64(len(l.Index))}
		add(ociBlob{digest: digest, data: l.Index})
	} else {
		img := l.Images[0]
		info, err := os.Stat(l.BlobPath(img.ManifestDigest))
		if err != nil {
			return nil, nil, fmt.Errorf("manifest %s: %w", img.ManifestDigest, err)
		}
		mediaType := img.ManifestMediaType
		if mediaType == "" {
			mediaType = registry.MediaTypeOCIManifest
		}
		top = ociDescriptor{MediaType: mediaType, Digest: img.ManifestDigest, Size: info.Size(), Platform: img.Platform}
	}
	top.Annotations = ociAnnotations(l.Name)

	for _, img := range l.Images {
		add(ociBlob{digest: img.ManifestDigest})
		for _, d := range img.Blobs {
			add(ociBlob{digest: d})
		}
	}

	index, err := json.MarshalIndent(ociIndex{
		SchemaVersion: 2,
		MediaType:     registry.MediaTypeOCIIndex,
		Manifests:     []ociDescriptor{top},
	}, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("marshal index.json: %w", err)
	}
	return index, blobs, nil
}

type ociIndex struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Manifests     []ociDescriptor `json:"manifests"`
}

type ociDescriptor struct {
	MediaType   string             `json:"mediaType"`
	Digest      string             `json:"digest"`
	Size        int64              `json:"size"`
	Platform    *registry.Platform `json:"platform,omitempty"`
	Annotations map[string]string  `json:"annotations,omitempty"`
}

// ociAnnotations names the image for skopeo, ctr and docker. The ref name
// is the tag alone, as the OCI image layout spec recommends.
func ociAnnotations(name string) map[string]string {
	if name == "" {
		return nil
	}
	out := map[string]string{AnnotationImageName: name}
	r, err := ref.Parse(name)
	if err != nil {
		return out
	}
	if r.Registry == "index.docker.io" {
		r.Registry = "docker.io"
	}
	out[AnnotationImageName] = r.String()
	if r.Tag != "" && !r.IsDigest() {
		out[AnnotationRefName] = r.Tag
	}
	return out
}

func writeOCIDir(dir string, index []byte, blobs []ociBlob, l *OCILayout) error {
	blobDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0755); err != nil {
		return fmt.Errorf("create %s: %w", blobDir, err)
	}
	for _, b := range blobs {
		dst := filepath.Join(blobDir, stripAlgo(b.digest))
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if b.data != nil {
			if err := writeFileAtomic(dst, b.data); err != nil {
				return err
			}
			continue
		}
		if err := linkOrCopy(l.BlobPath(b.digest), dst); err != nil {
			return fmt.Errorf("write blob %s: %w", b.digest, err)
		}
	}
	if err := writeFileAtomic(filepath.Join(dir, "oci-layout"), []byte(ociLayoutFile)); err != nil {
		return err
	}
	// index.json last: a layout interrupted earlier has no entry point.
	return writeFileAtomic(filepath.Join(dir, "index.json"), index)
}

func writeOCITar(dest string, index []byte, blobs []ociBlob, l *OCILayout) error {
	tmp := dest + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("create tar: %w", err)
	}
	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(tmp)
		}
	}()
	tw := tar.NewWriter(f)
	if err := writeTarDir(tw, "blobs/"); err != nil {
		return err
	}
	if err := writeTarDir(tw, "blobs/sha256/"); err != nil {
		return err
	}
	if err := writeTarEntry(tw, "oci-layout", []byte(ociLayoutFile)); err != nil {
		return fmt.Errorf("write oci-layout: %w", err)
	}
	if err := writeTarEntry(tw, "index.json", index); err != nil {
		return fmt.Errorf("write index.json: %w", err)
	}
	for _, b := range blobs {
		name := "blobs/sha256/" + stripAlgo(b.digest)
		if b.data != nil {
			err = writeTarEntry(tw, name, b.data)
		} else {
			err = writeTarFile(tw, name, l.BlobPath(b.digest))
		}
		if err != nil {
			return fmt.Errorf("write blob %s: %w", b.digest, err)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close tar: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close tar: %w", err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("rename tar: %w", err)
	}
	ok = true
	return nil
}

func writeTarDir(tw *tar.Writer, name string) error {
	return tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0755})
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// linkOrCopy hard-links src to dst, copying when the two are on different
// file systems or links are not supported.
func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	} else if errors.Is(err, os.ErrNotExist) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
