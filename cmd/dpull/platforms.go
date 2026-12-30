package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"strings"

	"github.com/wjzhangq/dpull/internal/archive"
	"github.com/wjzhangq/dpull/internal/ref"
	"github.com/wjzhangq/dpull/internal/registry"
	"github.com/wjzhangq/dpull/internal/store"
)

// allPlatformsKey is the task platform of an --all-platforms pull, and the
// platform name prepareFetch uses to take the first runnable index entry.
const allPlatformsKey = "all"

const (
	formatDocker = "docker"
	formatOCI    = "oci"
)

// platformSelection is what --platform and --all-platforms ask for.
type platformSelection struct {
	all  bool
	list []string // sorted and deduplicated; exactly one for a single-platform pull
}

// selectPlatforms parses a comma-separated --platform. An empty flag means
// the host platform. A single platform is kept as written, so its task ID
// matches the one older builds computed.
func selectPlatforms(flag string, all bool) platformSelection {
	if all {
		return platformSelection{all: true}
	}
	seen := map[string]bool{}
	var list []string
	for _, p := range strings.Split(flag, ",") {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		list = append(list, p)
	}
	if len(list) == 0 {
		list = []string{fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)}
	}
	sort.Strings(list)
	return platformSelection{list: list}
}

func (s platformSelection) multi() bool {
	return s.all || len(s.list) > 1
}

// key is the task's Platform and the input of its task ID.
func (s platformSelection) key() string {
	if s.all {
		return allPlatformsKey
	}
	return strings.Join(s.list, ",")
}

// first is the platform prepareFetch resolves.
func (s platformSelection) first() string {
	if s.all {
		return allPlatformsKey
	}
	return s.list[0]
}

// effectiveFormat validates --format. A multi-platform pull cannot be a
// docker-archive, so it switches to oci, with a notice when announce is set.
func effectiveFormat(format string, sel platformSelection, announce bool) (string, error) {
	switch format {
	case formatDocker, formatOCI:
	case "":
		format = formatDocker
	default:
		return "", fmt.Errorf("unknown --format %q (use docker or oci)", format)
	}
	if format == formatDocker && sel.multi() {
		if announce {
			fmt.Println("Note: docker-archive holds a single platform; switching to --format oci for a multi-platform pull")
		}
		format = formatOCI
	}
	return format, nil
}

// fetchImageManifest is GetManifest, except that allPlatformsKey selects the
// first runnable entry of an index instead of the host platform.
func fetchImageManifest(ctx context.Context, client *registry.Client, r *ref.Reference, platformName string) (*registry.Manifest, error) {
	if platformName != allPlatformsKey {
		return client.GetManifest(ctx, r, platformName)
	}
	idx, manifest, err := client.GetIndex(ctx, r)
	if err != nil {
		return nil, err
	}
	if manifest != nil {
		return manifest, nil
	}
	if len(idx.Manifests) == 0 {
		return nil, fmt.Errorf("image index lists no runnable platform")
	}
	return client.GetEntryManifest(ctx, r, idx, idx.Manifests[0])
}

// resolveImages returns the manifest of every selected platform, first
// being the one prepareFetch already fetched. Platforms that resolve to the
// same manifest are listed once.
func resolveImages(ctx context.Context, client *registry.Client, fetchRef *ref.Reference, first *registry.Manifest, sel platformSelection) ([]*registry.Manifest, error) {
	if !sel.multi() {
		return []*registry.Manifest{first}, nil
	}
	idx := first.Index
	if idx == nil {
		if sel.all {
			fmt.Println("Note: the image has a single platform; --all-platforms pulls just that one")
			return []*registry.Manifest{first}, nil
		}
		return nil, fmt.Errorf("the image has a single platform, so it cannot provide %s", sel.key())
	}

	var entries []registry.IndexEntry
	if sel.all {
		entries = idx.Manifests
	} else {
		for _, p := range sel.list {
			entry, err := idx.Select(p)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		}
	}

	var out []*registry.Manifest
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry.Digest] {
			continue
		}
		seen[entry.Digest] = true
		if entry.Digest == first.Digest {
			out = append(out, first)
			continue
		}
		m, err := client.GetEntryManifest(ctx, fetchRef, idx, entry)
		if err != nil {
			return nil, fmt.Errorf("fetch %s manifest: %w", entry.Platform, err)
		}
		out = append(out, m)
	}
	return out, nil
}

func printImagesChoice(sel platformSelection, images []*registry.Manifest) {
	if len(images) == 1 {
		printPlatformChoice(sel.first(), images[0])
		return
	}
	names := make([]string, len(images))
	for i, m := range images {
		names[i] = m.Platform
	}
	fmt.Printf("Platforms: %s\n", strings.Join(names, ", "))
	if avail := images[0].Available; len(avail) > 0 {
		fmt.Printf("Available: %s\n", strings.Join(avail, ", "))
	}
}

// imagesTotalSize counts each config and layer once.
func imagesTotalSize(images []*registry.Manifest) int64 {
	seen := map[string]bool{}
	var total int64
	add := func(d registry.Descriptor) {
		if !seen[d.Digest] {
			seen[d.Digest] = true
			total += d.Size
		}
	}
	for _, m := range images {
		add(m.Config)
		for _, l := range m.Layers {
			add(l)
		}
	}
	return total
}

// imagesMatchTask reports whether a resumed task recorded the same manifests.
func imagesMatchTask(t *store.TaskState, images []*registry.Manifest) bool {
	if t.ManifestDigest != images[0].Digest {
		return false
	}
	if len(t.Images) <= 1 && len(images) == 1 {
		return true
	}
	if len(t.Images) != len(images) {
		return false
	}
	for i, img := range t.Images {
		if img.ManifestDigest != images[i].Digest {
			return false
		}
	}
	return true
}

// taskReady reports whether every blob the output and the push need is
// cached, so they can run without contacting the source registry.
func taskReady(st *store.Store, t *store.TaskState, format string) bool {
	needManifests := format == formatOCI || pushRef != ""
	if !t.Done() || len(t.Images) == 0 {
		return false
	}
	for _, img := range t.Images {
		if !st.BlobExists(img.ConfigDigest) {
			return false
		}
		if needManifests && !st.BlobExists(img.ManifestDigest) {
			return false
		}
	}
	if needManifests && len(t.Images) > 1 && !st.BlobExists(t.IndexDigest) {
		return false
	}
	return true
}

// taskIndex returns the image index of a multi-platform task, listing only
// the task's images. It is the source index byte for byte when the task
// holds every entry, so the index digest is kept.
func taskIndex(st *store.Store, t *store.TaskState) (raw []byte, mediaType string, err error) {
	src, err := st.ReadBlob(t.IndexDigest)
	if err != nil {
		return nil, "", fmt.Errorf("read cached index: %w", err)
	}
	idx, err := registry.ParseIndex(src)
	if err != nil {
		return nil, "", err
	}
	digests := make([]string, len(t.Images))
	for i, img := range t.Images {
		digests[i] = img.ManifestDigest
	}
	raw, err = idx.Subset(digests)
	if err != nil {
		return nil, "", err
	}
	return raw, idx.MediaType, nil
}

// ociLayoutFromTask describes the task's images as an OCI layout.
func ociLayoutFromTask(st *store.Store, t *store.TaskState, name string) (*archive.OCILayout, error) {
	layout := &archive.OCILayout{Name: name, BlobPath: st.BlobPath}
	for _, img := range t.Images {
		blobs := append([]string{img.ConfigDigest}, img.Layers...)
		layout.Images = append(layout.Images, archive.OCIImage{
			ManifestDigest:    img.ManifestDigest,
			ManifestMediaType: img.ManifestMediaType,
			Blobs:             blobs,
		})
	}
	if len(t.Images) == 1 {
		layout.Images[0].Platform = configPlatform(st, t.Images[0].ConfigDigest)
		return layout, nil
	}
	raw, mediaType, err := taskIndex(st, t)
	if err != nil {
		return nil, err
	}
	if digest := fmt.Sprintf("sha256:%x", sha256.Sum256(raw)); digest != t.IndexDigest {
		fmt.Printf("Image index rewritten to list the %d selected platforms (source index %s)\n", len(t.Images), t.IndexDigest)
	}
	layout.Index = raw
	layout.IndexMediaType = mediaType
	return layout, nil
}

// configPlatform reads the platform from a cached image config; nil when it
// cannot be read.
func configPlatform(st *store.Store, configDigest string) *registry.Platform {
	data, err := st.ReadBlob(configDigest)
	if err != nil {
		return nil
	}
	var p registry.Platform
	if err := json.Unmarshal(data, &p); err != nil || p.OS == "" || p.Architecture == "" {
		return nil
	}
	return &p
}

func platformSummary(t *store.TaskState) string {
	if len(t.Images) > 1 {
		names := make([]string, len(t.Images))
		for i, img := range t.Images {
			names[i] = img.Platform
		}
		return strings.Join(names, ",")
	}
	if len(t.Images) == 1 && t.Images[0].Platform != "" {
		return t.Images[0].Platform
	}
	return t.Platform
}

func taskFormat(t *store.TaskState) string {
	if t.Format == "" {
		return formatDocker
	}
	return t.Format
}
