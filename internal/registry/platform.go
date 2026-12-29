package registry

import (
	"fmt"
	"runtime"
	"strings"
)

// Index is an OCI image index or Docker manifest list, kept with its
// original bytes so it can be written out or pushed without changing Digest.
type Index struct {
	Digest    string
	MediaType string
	Raw       []byte
	Manifests []IndexEntry // runnable images only, in index order
}

// IndexEntry is one runnable image in an index.
type IndexEntry struct {
	Platform  string // os/arch[/variant]
	Digest    string
	MediaType string
	Size      int64
}

// Platforms lists the runnable platforms in index order.
func (idx *Index) Platforms() []string {
	out := make([]string, 0, len(idx.Manifests))
	for _, m := range idx.Manifests {
		out = append(out, m.Platform)
	}
	return out
}

// Select returns the entry for platform ("os/arch" or "os/arch/variant";
// empty means the host). arm64 without a variant matches v8 and arm without
// a variant matches v7. When platform names no variant and the default one
// is absent, the first entry with the same os/arch is used.
func (idx *Index) Select(platform string) (IndexEntry, error) {
	wantOS, wantArch, wantVariant, explicit := parsePlatform(platform)
	fallback := -1
	for i, m := range idx.Manifests {
		os, arch, variant, _ := parsePlatform(m.Platform)
		if os != wantOS || arch != wantArch {
			continue
		}
		if variant == wantVariant {
			return m, nil
		}
		if fallback < 0 && !explicit {
			fallback = i
		}
	}
	if fallback >= 0 {
		return idx.Manifests[fallback], nil
	}
	want := wantOS + "/" + wantArch
	if explicit {
		want += "/" + wantVariant
	}
	choices := "(none)"
	if len(idx.Manifests) > 0 {
		choices = strings.Join(idx.Platforms(), ", ")
	}
	return IndexEntry{}, fmt.Errorf("platform %s is not in this image\navailable: %s\nselect one with --platform", want, choices)
}

// formatPlatform renders a platform as os/arch[/variant]. Empty when the
// entry is an attestation manifest rather than a runnable image.
func formatPlatform(p *Platform) string {
	if p == nil || p.OS == "" || p.Architecture == "" {
		return ""
	}
	if p.OS == "unknown" || p.Architecture == "unknown" {
		return ""
	}
	name := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		name += "/" + p.Variant
	}
	return name
}

// parsePlatform splits "os/arch[/variant]" and normalizes it: arch aliases
// map to Go names and the default variant of arm64 (v8) and arm (v7) is
// filled in. explicit reports whether platform named a variant. An empty or
// malformed platform means the host.
func parsePlatform(platform string) (os, arch, variant string, explicit bool) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(platform)), "/")
	switch {
	case len(parts) == 2 && parts[0] != "" && parts[1] != "":
		os, arch = parts[0], parts[1]
	case len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "":
		os, arch, variant = parts[0], parts[1], parts[2]
		explicit = true
	default:
		os, arch = runtime.GOOS, runtime.GOARCH
	}
	switch arch {
	case "x86_64", "x86-64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	case "armhf":
		arch, variant = "arm", "v7"
	case "armel":
		arch, variant = "arm", "v6"
	}
	switch arch {
	case "arm64":
		if variant == "" || variant == "8" {
			variant = "v8"
		}
	case "arm":
		if variant == "" {
			variant = "v7"
		} else if !strings.HasPrefix(variant, "v") {
			variant = "v" + variant
		}
	}
	return os, arch, variant, explicit
}
