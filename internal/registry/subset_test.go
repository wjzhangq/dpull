package registry

import (
	"bytes"
	"encoding/json"
	"testing"
)

const subsetSource = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
	`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:amd","size":10,"platform":{"architecture":"amd64","os":"linux"},"annotations":{"k":"v"}},` +
	`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:arm","size":11,"platform":{"architecture":"arm64","os":"linux","variant":"v8"}},` +
	`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:att","size":12,"platform":{"architecture":"unknown","os":"unknown"}}]}`

func TestSubsetKeepsBytesWhenNothingDropped(t *testing.T) {
	raw := []byte(`{"schemaVersion":2,"manifests":[{"digest":"sha256:a"},{"digest":"sha256:b"}]}`)
	idx := &Index{Raw: raw, MediaType: MediaTypeOCIIndex}
	got, err := idx.Subset([]string{"sha256:b", "sha256:a"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("index bytes changed:\n%s", got)
	}
}

func TestSubsetCopiesKeptEntriesVerbatim(t *testing.T) {
	idx, err := ParseIndex([]byte(subsetSource))
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Manifests) != 2 {
		t.Fatalf("runnable entries = %d", len(idx.Manifests))
	}
	got, err := idx.Subset([]string{"sha256:amd", "sha256:arm"})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		SchemaVersion int               `json:"schemaVersion"`
		MediaType     string            `json:"mediaType"`
		Manifests     []json.RawMessage `json:"manifests"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.SchemaVersion != 2 || doc.MediaType != MediaTypeOCIIndex || len(doc.Manifests) != 2 {
		t.Fatalf("subset = %s", got)
	}
	want := `{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:amd","size":10,"platform":{"architecture":"amd64","os":"linux"},"annotations":{"k":"v"}}`
	if string(doc.Manifests[0]) != want {
		t.Fatalf("entry rewritten: %s", doc.Manifests[0])
	}
}

func TestSubsetAddsMissingMediaType(t *testing.T) {
	raw := []byte(`{"schemaVersion":2,"manifests":[{"digest":"sha256:a"},{"digest":"sha256:b"}]}`)
	idx := &Index{Raw: raw, MediaType: MediaTypeDockerManifestList}
	got, err := idx.Subset([]string{"sha256:a"})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.MediaType != MediaTypeDockerManifestList {
		t.Fatalf("mediaType = %q", doc.MediaType)
	}
	if _, err := idx.Subset([]string{"sha256:zzz"}); err == nil {
		t.Fatal("empty subset accepted")
	}
}
