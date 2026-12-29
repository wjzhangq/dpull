package registry

import (
	"strings"
	"testing"
)

func testIndex() *Index {
	return &Index{Manifests: runnableEntries(ManifestList{Manifests: []ManifestDescriptor{
		{Digest: "sha256:amd", Platform: &Platform{OS: "linux", Architecture: "amd64"}},
		{Digest: "sha256:armv6", Platform: &Platform{OS: "linux", Architecture: "arm", Variant: "v6"}},
		{Digest: "sha256:armv7", Platform: &Platform{OS: "linux", Architecture: "arm", Variant: "v7"}},
		{Digest: "sha256:arm64", Platform: &Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}},
		{Digest: "sha256:att", Platform: &Platform{OS: "unknown", Architecture: "unknown"}},
	}})}
}

func TestSelectListsOptions(t *testing.T) {
	idx := testIndex()
	entry, err := idx.Select("linux/arm64")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Digest != "sha256:arm64" || entry.Platform != "linux/arm64/v8" {
		t.Fatalf("selected %+v", entry)
	}
	want := "linux/amd64,linux/arm/v6,linux/arm/v7,linux/arm64/v8"
	if got := strings.Join(idx.Platforms(), ","); got != want {
		t.Fatalf("platforms = %s", got)
	}
}

func TestSelectVariant(t *testing.T) {
	idx := testIndex()
	cases := map[string]string{
		"linux/arm/v7":    "sha256:armv7",
		"linux/arm/v6":    "sha256:armv6",
		"linux/arm/7":     "sha256:armv7",
		"linux/arm":       "sha256:armv7",
		"linux/arm64/v8":  "sha256:arm64",
		"linux/aarch64":   "sha256:arm64",
		"linux/x86_64":    "sha256:amd",
		"LINUX/AMD64":     "sha256:amd",
		"linux/arm64/v8 ": "sha256:arm64",
	}
	for platform, want := range cases {
		entry, err := idx.Select(platform)
		if err != nil {
			t.Fatalf("%s: %v", platform, err)
		}
		if entry.Digest != want {
			t.Fatalf("%s selected %s, want %s", platform, entry.Digest, want)
		}
	}
}

func TestSelectArmFallsBackWithoutVariant(t *testing.T) {
	idx := &Index{Manifests: []IndexEntry{{Platform: "linux/arm/v6", Digest: "sha256:v6"}}}
	entry, err := idx.Select("linux/arm")
	if err != nil || entry.Digest != "sha256:v6" {
		t.Fatalf("linux/arm = %+v, %v", entry, err)
	}
	if _, err := idx.Select("linux/arm/v7"); err == nil {
		t.Fatal("an explicit variant must not fall back")
	}
}

func TestSelectMissingIncludesChoices(t *testing.T) {
	idx := &Index{Manifests: []IndexEntry{{Platform: "linux/amd64", Digest: "sha256:amd"}}}
	_, err := idx.Select("darwin/arm64")
	if err == nil {
		t.Fatal("expected an error")
	}
	msg := err.Error()
	for _, part := range []string{"darwin/arm64", "linux/amd64", "--platform"} {
		if !strings.Contains(msg, part) {
			t.Fatalf("error %q does not mention %s", msg, part)
		}
	}
}
