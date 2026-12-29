package archive

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// References indexes blobs stored in existing image tars, so a pull can copy
// layers it already has instead of downloading them again.
//
// An entry is matched by name: <hex>, <hex>.tar.gz, <hex>.json or
// blobs/sha256/<hex>. That covers tars written by dpull and OCI archives.
// docker save stores layers uncompressed, so their digests never equal the
// registry's compressed layer digests and nothing in them matches.
type References struct {
	blobs map[string]refBlob
}

type refBlob struct {
	file   string
	offset int64
	size   int64
}

// OpenReferences indexes the given tar files. Only headers are read.
func OpenReferences(files []string) (*References, error) {
	r := &References{blobs: make(map[string]refBlob)}
	for _, file := range files {
		if err := r.index(file); err != nil {
			return nil, fmt.Errorf("reference %s: %w", file, err)
		}
	}
	return r, nil
}

// Len is the number of distinct blobs found.
func (r *References) Len() int {
	if r == nil {
		return 0
	}
	return len(r.blobs)
}

func (r *References) index(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()

	// *os.File is an io.Seeker, so tar skips entry bodies without reading them.
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		hexDigest := entryDigest(hdr.Name)
		if hexDigest == "" {
			continue
		}
		offset, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		key := "sha256:" + hexDigest
		if _, ok := r.blobs[key]; !ok {
			r.blobs[key] = refBlob{file: file, offset: offset, size: hdr.Size}
		}
	}
}

func entryDigest(name string) string {
	base := path.Base(name)
	for _, ext := range []string{".tar.gz", ".json"} {
		base = strings.TrimSuffix(base, ext)
	}
	if len(base) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(base); err != nil {
		return ""
	}
	return strings.ToLower(base)
}

// Extract copies the blob with this digest and size to dest. It reports false
// when no reference holds it, or when the stored bytes do not hash to digest.
func (r *References) Extract(digest string, size int64, dest string) (bool, error) {
	if r == nil {
		return false, nil
	}
	blob, ok := r.blobs[strings.ToLower(digest)]
	if !ok || (size > 0 && blob.size != size) {
		return false, nil
	}

	src, err := os.Open(blob.file)
	if err != nil {
		return false, err
	}
	defer src.Close()

	tmp := dest + ".ref"
	out, err := os.Create(tmp)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), io.NewSectionReader(src, blob.offset, blob.size))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return false, err
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != strings.ToLower(digest) {
		os.Remove(tmp)
		return false, nil
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, nil
}
