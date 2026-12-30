package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/wjzhangq/dpull/internal/progress"
	"github.com/wjzhangq/dpull/internal/push"
	"github.com/wjzhangq/dpull/internal/registry"
	"github.com/wjzhangq/dpull/internal/store"
	"github.com/wjzhangq/dpull/pkg/version"
)

var (
	pushRef       string
	pushInsecure  bool
	pushPlainHTTP bool
	// resumeWritesFile is set when resume restores the push of a task whose
	// run also wrote a file, so an empty -o does not turn it push-only.
	resumeWritesFile bool
)

func init() {
	rootCmd.Flags().StringVar(&pushRef, "push", "", "push the image to a registry after download, e.g. harbor.local/proj/nginx:1.27 (no file is written unless -o is set)")
	rootCmd.Flags().BoolVar(&pushInsecure, "push-insecure", false, "skip TLS certificate verification for the --push registry (self-signed certificates)")
	rootCmd.Flags().BoolVar(&pushPlainHTTP, "push-plain-http", false, "use HTTP instead of HTTPS for the --push registry")
}

// pushOnly reports a pull that only pushes: no output file is written, so
// the pull needs no disk space for an artifact.
func pushOnly() bool {
	return pushRef != "" && outputPath == "" && !resumeWritesFile
}

// pushSettings is what the task records of this run's push, nil when the
// run does not push.
func pushSettings() *store.PushInfo {
	if pushRef == "" {
		return nil
	}
	return &store.PushInfo{
		Ref:       pushRef,
		Insecure:  pushInsecure,
		PlainHTTP: pushPlainHTTP,
		NoOutput:  pushOnly(),
	}
}

// restorePush sets the push flags from the task unless --push was given.
func restorePush(p *store.PushInfo) {
	if p == nil || p.Ref == "" || rootCmd.Flags().Changed("push") {
		return
	}
	pushRef, pushInsecure, pushPlainHTTP = p.Ref, p.Insecure, p.PlainHTTP
	resumeWritesFile = !p.NoOutput
}

// parsePushTarget validates the push flags before anything is downloaded.
func parsePushTarget(sourceTag string) (name.Tag, error) {
	if pushRef == "" {
		if pushInsecure || pushPlainHTTP {
			return name.Tag{}, fmt.Errorf("--push-insecure and --push-plain-http need --push")
		}
		return name.Tag{}, nil
	}
	return push.ParseTarget(pushRef, sourceTag, pushPlainHTTP)
}

// pushFromTask pushes the task's cached images to tag and prints the
// digest the target registry stored.
func pushFromTask(ctx context.Context, st *store.Store, t *store.TaskState, tag name.Tag) error {
	src := &push.Source{BlobPath: st.BlobPath}
	for _, img := range t.Images {
		src.Images = append(src.Images, push.Image{
			ManifestDigest:    img.ManifestDigest,
			ManifestMediaType: img.ManifestMediaType,
		})
	}
	sourceDigest := t.Images[0].ManifestDigest
	if len(t.Images) > 1 {
		raw, mediaType, err := taskIndex(st, t)
		if err != nil {
			return err
		}
		src.Index, src.IndexMediaType = raw, mediaType
		sourceDigest = t.IndexDigest
	}

	client := registry.NewClient(registry.WithProxy(proxy), registry.WithInsecure(pushInsecure))
	opts := push.Options{
		Transport: client.HTTPClient().Transport,
		Auth:      registryAuth(tag.RegistryStr()),
		UserAgent: "dpull/" + version.Version,
		PlainHTTP: pushPlainHTTP,
		Jobs:      jobs,
	}

	layers := taskLayers(t)
	var total int64
	for _, l := range layers {
		total += l.Size
	}
	tracker := progress.NewTracker(progressMode, total)
	for i, l := range layers {
		tracker.AddBlob(l.Digest, l.Size, i+1, len(layers))
	}
	opts.Tracker = tracker

	fmt.Printf("\nPushing %d layers to %s...\n", len(layers), tag.String())
	res, err := push.Push(ctx, tag, src, opts)
	tracker.Wait()
	if err != nil {
		return fmt.Errorf("push %s: %w%s", tag.String(), err, pushHint(err))
	}

	fmt.Printf("\nPushed: %s@%s\n", res.Tag.String(), res.Digest)
	fmt.Printf("Layers: %d uploaded, %d already on target", res.Pushed, res.Existing)
	if res.Mounted > 0 {
		fmt.Printf(", %d mounted", res.Mounted)
	}
	fmt.Println()
	switch {
	case res.Digest == sourceDigest:
		fmt.Println("Digest matches the source image")
	case len(t.Images) > 1:
		fmt.Printf("Source index: %s\n", sourceDigest)
		fmt.Printf("The pushed index lists only the %d pulled platform images (attestation and unselected entries are left out), so its digest differs from the source index; each platform manifest digest is unchanged\n", len(t.Images))
	default:
		fmt.Printf("Source manifest: %s\n", sourceDigest)
	}
	return nil
}

// taskLayers lists the layers of every image once, in first-seen order.
func taskLayers(t *store.TaskState) []store.BlobState {
	seen := map[string]bool{}
	var out []store.BlobState
	for _, img := range t.Images {
		for _, d := range img.Layers {
			if seen[d] {
				continue
			}
			seen[d] = true
			b := store.BlobState{Digest: d}
			if i := t.BlobIndex(d); i >= 0 {
				b.Size = t.Blobs[i].Size
			}
			out = append(out, b)
		}
	}
	return out
}

// pushHint suggests a flag for the TLS and HTTP errors a private registry
// typically raises.
func pushHint(err error) string {
	msg := err.Error()
	switch {
	case !pushInsecure && (strings.Contains(msg, "x509:") || strings.Contains(msg, "tls: failed to verify certificate")):
		return " (for a self-signed certificate, add --push-insecure)"
	case !pushPlainHTTP && strings.Contains(msg, "server gave HTTP response to HTTPS client"):
		return " (for a registry without TLS, add --push-plain-http)"
	}
	return ""
}
