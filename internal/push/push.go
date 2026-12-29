// Package push uploads cached images to a registry with go-containerregistry.
//
// Manifests and indexes are pushed byte for byte from the cache, so the
// digest on the target equals the source digest. Blobs already on the target
// are skipped after a HEAD check, which makes a rerun of an interrupted push
// upload only what is missing.
package push

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/wjzhangq/dpull/internal/progress"
)

// Image is one cached platform image.
type Image struct {
	ManifestDigest    string
	ManifestMediaType string
}

// Source describes what to push from the cache.
type Source struct {
	// Images holds one image, or every image the index lists.
	Images []Image
	// Index is the raw image index of a multi-platform push; nil pushes
	// Images[0] on its own.
	Index          []byte
	IndexMediaType string
	// BlobPath returns the cached file holding a blob.
	BlobPath func(digest string) string
}

// Options configures the connection to the target registry.
type Options struct {
	// Transport carries proxy and TLS settings; nil uses http.DefaultTransport.
	Transport http.RoundTripper
	Auth      authn.Authenticator
	UserAgent string
	// PlainHTTP talks to the registry over http instead of https.
	PlainHTTP bool
	Jobs      int
	// Tracker receives per-layer upload progress; nil reports nothing.
	Tracker progress.Tracker
}

// Result is the outcome of a push.
type Result struct {
	Tag    name.Tag
	Digest string
	// Layer counts by how each layer reached the target.
	Pushed, Existing, Mounted int
	// Layers is the number of distinct layers the pushed images reference.
	Layers int
}

// ParseTarget parses the --push reference. A target without a tag takes
// sourceTag; a digest target is rejected because the pushed digest is fixed
// by the source.
func ParseTarget(target, sourceTag string, plainHTTP bool) (name.Tag, error) {
	if strings.Contains(target, "@") {
		return name.Tag{}, fmt.Errorf("push target %q: use a tag, not a digest (the digest is the source's)", target)
	}
	if !hasTag(target) {
		if sourceTag == "" {
			return name.Tag{}, fmt.Errorf("push target %q needs a tag: the source image is a digest reference", target)
		}
		target += ":" + sourceTag
	}
	var opts []name.Option
	if plainHTTP {
		opts = append(opts, name.Insecure)
	}
	tag, err := name.NewTag(target, opts...)
	if err != nil {
		return name.Tag{}, fmt.Errorf("parse push target: %w", err)
	}
	return tag, nil
}

// hasTag reports whether the last path component carries ":tag". A colon
// before the first slash is a registry port.
func hasTag(ref string) bool {
	last := ref
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		last = ref[i+1:]
	}
	return strings.Contains(last, ":")
}

// Push uploads src to tag and returns the digest the registry stored.
func Push(ctx context.Context, tag name.Tag, src *Source, opts Options) (*Result, error) {
	if len(src.Images) == 0 {
		return nil, fmt.Errorf("nothing to push")
	}
	tracker := opts.Tracker
	if tracker == nil {
		tracker = progress.NewTracker("none", 0)
	}

	images := make(map[v1.Hash]v1.Image, len(src.Images))
	layers := map[string]bool{}
	var order []v1.Image
	for _, img := range src.Images {
		ci, err := newCachedImage(img, src.BlobPath, tracker)
		if err != nil {
			return nil, err
		}
		for d := range ci.layers {
			layers[d] = true
		}
		v, err := ci.image()
		if err != nil {
			return nil, err
		}
		images[ci.digest] = v
		order = append(order, v)
	}

	inner := opts.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	obs := newObserver(inner, layers, tracker)
	ropts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithTransport(obs),
		remote.WithAuth(authOrAnonymous(opts.Auth)),
	}
	if opts.UserAgent != "" {
		ropts = append(ropts, remote.WithUserAgent(opts.UserAgent))
	}
	if opts.Jobs > 0 {
		ropts = append(ropts, remote.WithJobs(opts.Jobs))
	}

	var digest string
	if src.Index == nil {
		if err := remote.Write(tag, order[0], ropts...); err != nil {
			return nil, err
		}
		d, err := order[0].Digest()
		if err != nil {
			return nil, err
		}
		digest = d.String()
	} else {
		idx, err := newCachedIndex(src.Index, src.IndexMediaType, images)
		if err != nil {
			return nil, err
		}
		if err := remote.WriteIndex(tag, idx, ropts...); err != nil {
			return nil, err
		}
		digest = idx.digest.String()
	}

	res := &Result{Tag: tag, Digest: digest, Layers: len(layers)}
	res.Pushed, res.Existing, res.Mounted = obs.counts()
	return res, nil
}

func authOrAnonymous(a authn.Authenticator) authn.Authenticator {
	if a == nil {
		return authn.Anonymous
	}
	return a
}

func sha256Digest(data []byte) v1.Hash {
	return v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%x", sha256.Sum256(data))}
}
