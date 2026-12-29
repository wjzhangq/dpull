package archive

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func writeRefTar(t *testing.T, entries map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ref.tar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	for name, data := range entries {
		if err := writeTarEntry(tw, name, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestReferencesExtract(t *testing.T) {
	layer := []byte("layer bytes")
	oci := []byte("oci blob")
	cfg := []byte(`{"config":true}`)
	bad := []byte("not what the name says")
	badHex := digestOf([]byte("something else"))

	ref := writeRefTar(t, map[string][]byte{
		"manifest.json":                 []byte("[]"),
		digestOf(layer) + ".tar.gz":     layer,
		"blobs/sha256/" + digestOf(oci): oci,
		digestOf(cfg) + ".json":         cfg,
		badHex + ".tar.gz":              bad,
	})
	refs, err := OpenReferences([]string{ref})
	if err != nil {
		t.Fatal(err)
	}
	if refs.Len() != 4 {
		t.Fatalf("Len = %d, want 4", refs.Len())
	}

	dir := t.TempDir()
	for name, data := range map[string][]byte{"layer": layer, "oci": oci, "cfg": cfg} {
		dest := filepath.Join(dir, name)
		ok, err := refs.Extract("sha256:"+digestOf(data), int64(len(data)), dest)
		if err != nil || !ok {
			t.Fatalf("%s: Extract = %v, %v", name, ok, err)
		}
		got, err := os.ReadFile(dest)
		if err != nil || string(got) != string(data) {
			t.Fatalf("%s: got %q, %v", name, got, err)
		}
	}

	dest := filepath.Join(dir, "bad")
	if ok, err := refs.Extract("sha256:"+badHex, int64(len(bad)), dest); ok || err != nil {
		t.Fatalf("mismatched hash: Extract = %v, %v", ok, err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("mismatched hash left a file: %v", err)
	}
	if ok, _ := refs.Extract("sha256:"+digestOf(layer), int64(len(layer))+1, dest); ok {
		t.Fatal("size mismatch should not match")
	}
	if ok, _ := refs.Extract("sha256:"+digestOf([]byte("missing")), 0, dest); ok {
		t.Fatal("missing digest should not match")
	}

	var none *References
	if ok, err := none.Extract("sha256:"+digestOf(layer), 0, dest); ok || err != nil {
		t.Fatalf("nil References: Extract = %v, %v", ok, err)
	}
}
