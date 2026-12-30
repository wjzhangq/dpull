package registry

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/wjzhangq/dpull/internal/ref"
)

var (
	acceptAll = []string{
		MediaTypeOCIIndex,
		MediaTypeDockerManifestList,
		MediaTypeOCIManifest,
		MediaTypeDockerManifest,
	}
	acceptManifest = []string{
		MediaTypeOCIManifest,
		MediaTypeDockerManifest,
	}
)

// GetManifest fetches the manifest for an image reference. When the reference
// names an index, the entry matching platform is selected and fetched, and
// Manifest.Index carries the index.
// ctx bounds the registry calls so a dead host can be abandoned quickly.
func (c *Client) GetManifest(ctx context.Context, r *ref.Reference, platform string) (*Manifest, error) {
	authedClient, err := c.authenticate(ctx, r.Registry, r.Repo())
	if err != nil {
		return nil, fmt.Errorf("authenticate: %w", err)
	}
	idx, manifest, err := authedClient.getIndex(ctx, r)
	if err != nil {
		return nil, err
	}
	if manifest != nil {
		return manifest, nil
	}
	return authedClient.getPlatformManifest(ctx, r, idx, platform)
}

// GetIndex fetches the tag or digest of r. Exactly one result is non-nil:
// the index when r names an image index or manifest list, otherwise the
// single-platform manifest.
func (c *Client) GetIndex(ctx context.Context, r *ref.Reference) (*Index, *Manifest, error) {
	authedClient, err := c.authenticate(ctx, r.Registry, r.Repo())
	if err != nil {
		return nil, nil, fmt.Errorf("authenticate: %w", err)
	}
	return authedClient.getIndex(ctx, r)
}

// GetPlatformManifest fetches the manifest of one platform listed in idx.
// The returned manifest's Raw bytes are checked against the index digest.
func (c *Client) GetPlatformManifest(ctx context.Context, r *ref.Reference, idx *Index, platform string) (*Manifest, error) {
	authedClient, err := c.authenticate(ctx, r.Registry, r.Repo())
	if err != nil {
		return nil, fmt.Errorf("authenticate: %w", err)
	}
	return authedClient.getPlatformManifest(ctx, r, idx, platform)
}

func (c *Client) getIndex(ctx context.Context, r *ref.Reference) (*Index, *Manifest, error) {
	reference := r.Tag
	if r.IsDigest() {
		reference = r.Digest
	}
	body, contentType, err := c.fetchManifest(ctx, r, reference, acceptAll, "fetch manifest")
	if err != nil {
		return nil, nil, err
	}
	digest := sha256Digest(body)
	if isIndex(contentType, body) {
		idx, err := parseIndex(body, contentType)
		if err != nil {
			return nil, nil, err
		}
		idx.Digest = digest
		return idx, nil, nil
	}
	manifest, err := parseManifest(body, contentType)
	if err != nil {
		return nil, nil, err
	}
	manifest.Digest = digest
	return nil, manifest, nil
}

// GetEntryManifest fetches the manifest of one entry of idx. Unlike
// GetPlatformManifest it can reach entries that share a platform string.
func (c *Client) GetEntryManifest(ctx context.Context, r *ref.Reference, idx *Index, entry IndexEntry) (*Manifest, error) {
	authedClient, err := c.authenticate(ctx, r.Registry, r.Repo())
	if err != nil {
		return nil, fmt.Errorf("authenticate: %w", err)
	}
	return authedClient.getEntryManifest(ctx, r, idx, entry)
}

func (c *Client) getPlatformManifest(ctx context.Context, r *ref.Reference, idx *Index, platform string) (*Manifest, error) {
	entry, err := idx.Select(platform)
	if err != nil {
		return nil, err
	}
	return c.getEntryManifest(ctx, r, idx, entry)
}

func (c *Client) getEntryManifest(ctx context.Context, r *ref.Reference, idx *Index, entry IndexEntry) (*Manifest, error) {
	body, contentType, err := c.fetchManifest(ctx, r, entry.Digest, acceptManifest, "fetch platform manifest")
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(entry.Digest, "sha256:") && sha256Digest(body) != entry.Digest {
		return nil, fmt.Errorf("platform manifest digest mismatch: want %s, got %s", entry.Digest, sha256Digest(body))
	}
	if contentType == "" {
		contentType = entry.MediaType
	}
	manifest, err := parseManifest(body, contentType)
	if err != nil {
		return nil, fmt.Errorf("parse platform manifest: %w", err)
	}
	manifest.Digest = entry.Digest
	manifest.Platform = entry.Platform
	manifest.Available = idx.Platforms()
	manifest.Index = idx
	return manifest, nil
}

// fetchManifest returns the body and the media type from Content-Type with
// any parameters (e.g. "; charset=utf-8") removed.
func (c *Client) fetchManifest(ctx context.Context, r *ref.Reference, reference string, accept []string, op string) ([]byte, string, error) {
	url := c.buildURL(r.Registry, fmt.Sprintf("/v2/%s/manifests/%s", r.Repo(), reference))
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, "", fmt.Errorf("create manifest request: %w", err)
	}
	req.Header.Set("Accept", strings.Join(accept, ", "))

	resp, err := c.do(req)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", op, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, "", &HTTPStatusError{Op: op, Code: resp.StatusCode, Body: string(body)}
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", fmt.Errorf("read manifest: %w", err)
	}
	return body, baseMediaType(resp.Header.Get("Content-Type")), nil
}

func baseMediaType(mediaType string) string {
	if i := strings.Index(mediaType, ";"); i >= 0 {
		mediaType = mediaType[:i]
	}
	return strings.TrimSpace(mediaType)
}

func sha256Digest(data []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

// parseManifest decodes a single-platform manifest and keeps its bytes.
// MediaType prefers the body, then Content-Type, then OCI.
func parseManifest(body []byte, contentType string) (*Manifest, error) {
	var manifest Manifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if manifest.MediaType == "" {
		manifest.MediaType = manifestMediaType(contentType)
	}
	manifest.Raw = body
	return &manifest, nil
}

func manifestMediaType(contentType string) string {
	switch contentType {
	case MediaTypeOCIManifest, MediaTypeDockerManifest:
		return contentType
	}
	return MediaTypeOCIManifest
}

// ParseIndex decodes a raw image index or manifest list, e.g. one read back
// from the cache, and sets Digest from its bytes.
func ParseIndex(body []byte) (*Index, error) {
	idx, err := parseIndex(body, "")
	if err != nil {
		return nil, err
	}
	idx.Digest = sha256Digest(body)
	return idx, nil
}

func parseIndex(body []byte, contentType string) (*Index, error) {
	var list ManifestList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("parse manifest list: %w", err)
	}
	mediaType := list.MediaType
	if mediaType == "" {
		mediaType = contentType
	}
	if mediaType != MediaTypeDockerManifestList {
		mediaType = MediaTypeOCIIndex
	}
	return &Index{
		MediaType: mediaType,
		Raw:       body,
		Manifests: runnableEntries(list),
	}, nil
}

func isIndex(mediaType string, body []byte) bool {
	mediaType = baseMediaType(mediaType)
	if mediaType == MediaTypeOCIIndex || mediaType == MediaTypeDockerManifestList {
		return true
	}
	return looksLikeIndex(body)
}

// looksLikeIndex reports an index whose Content-Type was missing or generic.
func looksLikeIndex(body []byte) bool {
	var list ManifestList
	if err := json.Unmarshal(body, &list); err != nil {
		return false
	}
	return len(list.Manifests) > 0 && len(list.Manifests[0].Digest) > 0 && list.Manifests[0].Platform != nil
}

// runnableEntries lists the index entries that are images. Attestation
// manifests (unknown/unknown) and entries without a platform are omitted.
func runnableEntries(list ManifestList) []IndexEntry {
	var out []IndexEntry
	for _, m := range list.Manifests {
		name := formatPlatform(m.Platform)
		if name == "" {
			continue
		}
		out = append(out, IndexEntry{
			Platform:  name,
			Digest:    m.Digest,
			MediaType: m.MediaType,
			Size:      m.Size,
		})
	}
	return out
}

// GetConfig fetches the image configuration blob
func (c *Client) GetConfig(r *ref.Reference, configDigest string) (*ImageConfig, error) {
	authedClient, err := c.authenticate(context.Background(), r.Registry, r.Repo())
	if err != nil {
		return nil, fmt.Errorf("authenticate: %w", err)
	}

	url := authedClient.buildURL(r.Registry, fmt.Sprintf("/v2/%s/blobs/%s", r.Repo(), configDigest))
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create config request: %w", err)
	}

	resp, err := authedClient.do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch config: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("fetch config: %d %s", resp.StatusCode, string(body))
	}

	var config ImageConfig
	if err := json.NewDecoder(resp.Body).Decode(&config); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	return &config, nil
}
