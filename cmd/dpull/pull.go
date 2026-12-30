package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/spf13/cobra"
	"github.com/wjzhangq/dpull/internal/archive"
	"github.com/wjzhangq/dpull/internal/auth"
	"github.com/wjzhangq/dpull/internal/diskspace"
	"github.com/wjzhangq/dpull/internal/downloader"
	"github.com/wjzhangq/dpull/internal/progress"
	"github.com/wjzhangq/dpull/internal/ref"
	"github.com/wjzhangq/dpull/internal/registry"
	"github.com/wjzhangq/dpull/internal/store"
	"github.com/wjzhangq/dpull/pkg/version"
)

var (
	outputPath     string
	outputName     string
	continueFlag   bool
	force          bool
	checkIntegrity bool
	keepCache      bool
	outputFormat   string
	allPlatforms   bool
)

func init() {
	rootCmd.Flags().StringVarP(&outputPath, "output", "o", "", "output tar file (default: auto-generated)")
	rootCmd.Flags().StringVar(&outputName, "name", "", "rename the image stored in the tar, e.g. mynginx:1.27")
	rootCmd.Flags().BoolVarP(&continueFlag, "continue", "c", false, "continue interrupted download")
	rootCmd.Flags().BoolVar(&force, "force", false, "force re-download even if task exists")
	rootCmd.Flags().BoolVar(&checkIntegrity, "check-integrity", true, "verify sha256 after download")
	rootCmd.Flags().BoolVar(&keepCache, "keep-cache", false, "keep cached blobs after the output is written or pushed")
	rootCmd.Flags().StringVar(&outputFormat, "format", formatDocker, "output format: docker (docker load) or oci (OCI layout; a directory, or an oci-archive when -o ends in .tar)")
	rootCmd.Flags().BoolVar(&allPlatforms, "all-platforms", false, "pull every platform of a multi-platform image (implies --format oci)")
}

func runPull(cmd *cobra.Command, args []string) error {
	ctx := context.Background()
	canonical := args[0]

	// Parse image reference
	imageRef, err := ref.Parse(canonical)
	if err != nil {
		return fmt.Errorf("parse image reference: %w", err)
	}

	sel := selectPlatforms(platform, allPlatforms)
	targetPlatform := sel.key()
	format, err := effectiveFormat(outputFormat, sel, !pushOnly())
	if err != nil {
		return err
	}
	pushTag, err := parsePushTarget(imageRef.Tag)
	if err != nil {
		return err
	}

	// Initialize store
	st, err := store.NewStore(cacheDir)
	if err != nil {
		return fmt.Errorf("init store: %w", err)
	}

	// Task ID hashes canonical + platform key; a single platform keeps the
	// pre-multi-platform ID so older tasks resume.
	taskID := generateTaskID(canonical, targetPlatform)
	taskPath := st.TaskPath(taskID)

	// Load or create task state
	var taskState *store.TaskState
	if continueFlag && st.TaskExists(taskID) {
		taskState, err = store.LoadTask(taskPath)
		if err != nil {
			return fmt.Errorf("load task: %w", err)
		}
		st.ReconcileTask(taskState)
		fmt.Printf("Resuming task %s\n", taskID)
	} else if st.TaskExists(taskID) && !force {
		taskState, err = store.LoadTask(taskPath)
		if err != nil {
			return fmt.Errorf("load task: %w", err)
		}
		st.ReconcileTask(taskState)
		if taskReady(st, taskState, format) {
			fmt.Println("Download already complete")
			if err := taskState.Mutate(taskPath, func() { taskState.Push = pushSettings() }); err != nil {
				return fmt.Errorf("save task state: %w", err)
			}
			lowSpace, err := guardOutput(st, taskState, loadName(canonical), targetPlatform, format)
			if err != nil {
				return err
			}
			return deliver(ctx, taskState, taskPath, st, loadName(canonical), targetPlatform, format, pushTag, lowSpace)
		}
		fmt.Printf("Continuing existing task %s\n", taskID)
	} else {
		taskState = store.NewTaskState(taskID, canonical, targetPlatform)
	}

	// Setup registry client with proxy
	regClient := setupRegistryClient(imageRef)

	fmt.Printf("Fetching manifest for %s...\n", canonical)
	fetchRef, manifest, sources, err := prepareFetch(ctx, regClient, imageRef, sel.first())
	if err != nil {
		return err
	}
	if fetchRef.Registry != imageRef.Registry {
		taskState.Mirror.Endpoint = fetchRef.Registry
		taskState.Mirror.Path = fetchRef.Repo()
	}
	images, err := resolveImages(ctx, regClient, fetchRef, manifest, sel)
	if err != nil {
		return err
	}
	printImagesChoice(sel, images)

	// Update task state with manifest info
	if taskState.ManifestDigest == "" {
		taskState.ManifestDigest = manifest.Digest
		taskState.ConfigDigest = manifest.Config.Digest
		taskState.TotalSize = imagesTotalSize(images)
	} else if !imagesMatchTask(taskState, images) && !force {
		return fmt.Errorf("manifest digest changed since last run (use --force to restart)")
	}

	taskState.Images = make([]store.ImageState, len(images))
	for i, m := range images {
		if err := cacheManifest(st, m); err != nil {
			return err
		}
		requested := targetPlatform
		if sel.multi() {
			requested = ""
		}
		taskState.Images[i] = imageState(requested, m)
	}
	taskState.IndexDigest = ""
	if manifest.Index != nil {
		taskState.IndexDigest = manifest.Index.Digest
	}
	taskState.Format = format
	taskState.Push = pushSettings()

	// Initialize blob states if needed: the union of every image's layers.
	var blobs []store.BlobState
	for _, m := range images {
		for _, layer := range m.Layers {
			blobs = append(blobs, store.BlobState{
				Digest: layer.Digest,
				Size:   layer.Size,
				State:  "pending",
			})
		}
	}
	if len(taskState.Blobs) == 0 {
		taskState.Blobs = store.DedupBlobs(blobs)
	} else {
		for _, b := range blobs {
			if taskState.BlobIndex(b.Digest) < 0 {
				return fmt.Errorf("task layers do not match the manifest (use --force to restart)")
			}
		}
	}

	if err := taskState.Save(taskPath); err != nil {
		return fmt.Errorf("save task state: %w", err)
	}

	lowSpace, err := guardOutput(st, taskState, loadName(canonical), targetPlatform, format)
	if err != nil {
		return err
	}

	if err := downloadConfigs(ctx, regClient, fetchRef, st, images); err != nil {
		return err
	}

	// Setup progress tracker
	totalSize := imagesTotalSize(images)
	tracker := progress.NewTracker(progressMode, totalSize)
	for i, blob := range taskState.Blobs {
		tracker.AddBlob(blob.Digest, blob.Size, i+1, len(taskState.Blobs))
	}

	// Setup downloader with proxy-enabled client (no overall timeout: blob
	// bodies stream for minutes and Client.Timeout would truncate them)
	dl := downloader.New(
		downloader.WithHTTPClient(regClient.BlobHTTPClient()),
		downloader.WithJobs(jobs),
		downloader.WithConnections(conns),
		downloader.WithMinSplitSize(minSplit),
		downloader.WithMaxRetries(maxRetries),
	)

	// Download all layers. -j limits how many blobs run at once; each blob
	// still uses -x connections internally.
	fmt.Printf("\nDownloading %d layers (%d total)...\n", len(taskState.Blobs), totalSize)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := downloadLayers(ctx, cancel, dl, regClient, sources, st, taskState, taskPath, tracker); err != nil {
		tracker.Wait()
		return err
	}

	tracker.Wait()
	fmt.Println("\nAll layers downloaded successfully")

	return deliver(ctx, taskState, taskPath, st, loadName(canonical), targetPlatform, format, pushTag, lowSpace)
}

// deliver writes the output file unless the pull only pushes, pushes when
// --push is set, and then releases the cache unless --keep-cache is set. A
// failed push keeps the cache, so a rerun pushes without downloading again.
func deliver(ctx context.Context, taskState *store.TaskState, taskPath string, st *store.Store, imageName, targetPlatform, format string, pushTag name.Tag, lowSpace bool) error {
	if !pushOnly() {
		if err := writeOutput(taskState, taskPath, st, imageName, targetPlatform, format, lowSpace); err != nil {
			return err
		}
	}
	if pushRef != "" {
		if err := pushFromTask(ctx, st, taskState, pushTag); err != nil {
			return err
		}
	}
	releaseCache(st, taskState)
	return nil
}

// writeOutput writes the task's images in format.
func writeOutput(taskState *store.TaskState, taskPath string, st *store.Store, name, targetPlatform, format string, lowSpace bool) error {
	if taskState.Format != format {
		if err := taskState.Mutate(taskPath, func() { taskState.Format = format }); err != nil {
			return fmt.Errorf("save task state: %w", err)
		}
	}
	if format == formatOCI {
		return assembleOCIFromTask(taskState, st, name, targetPlatform)
	}
	return assembleTarFromTask(taskState, st, name, targetPlatform, lowSpace)
}

// outputTarget returns where the output goes and how it uses disk: a
// docker tar or oci-archive copies every blob, an OCI layout directory
// hard-links them from the cache, and a push-only pull writes nothing.
func outputTarget(name, targetPlatform, format string) (string, diskspace.Output) {
	if pushOnly() {
		return "", diskspace.OutputNone
	}
	if format != formatOCI {
		return tarOutputPath(name, targetPlatform), diskspace.OutputCopy
	}
	output := ociOutputPath(name, targetPlatform)
	if archive.IsOCIArchivePath(output) {
		return output, diskspace.OutputCopy
	}
	return output, diskspace.OutputLink
}

// guardOutput runs the disk guard for the output the pull will write.
// Low-space mode deletes layers as a docker tar is written; an oci-archive
// cannot do that, and neither can a pull that pushes the cached layers
// afterwards, so those fail early with a hint instead.
func guardOutput(st *store.Store, taskState *store.TaskState, name, targetPlatform, format string) (bool, error) {
	output, kind := outputTarget(name, targetPlatform, format)
	lowSpace, err := guardDisk(st, taskState, output, kind)
	if err != nil {
		return false, err
	}
	if lowSpace && pushRef != "" {
		return false, diskspace.WithHints(
			fmt.Errorf("not enough disk space for the cache and a full copy in %s, and --push needs the cached layers after it is written", output),
			"drop -o              push without writing a file",
			"--cache-dir DIR      cache on a disk with more room",
			"--no-space-check     skip this check")
	}
	if lowSpace && format == formatOCI {
		return false, diskspace.WithHints(
			fmt.Errorf("not enough disk space for the cache and a full copy in %s", output),
			"-o DIR               write an OCI layout directory, which hard-links cached blobs",
			"--cache-dir DIR      cache on a disk with more room",
			"--no-space-check     skip this check")
	}
	return lowSpace, nil
}

func ociOutputPath(name, targetPlatform string) string {
	if outputPath != "" {
		return outputPath
	}
	return archive.OCIOutputPath(name, targetPlatform)
}

func assembleOCIFromTask(taskState *store.TaskState, st *store.Store, name, targetPlatform string) error {
	output := ociOutputPath(name, targetPlatform)
	kind, transport := "OCI layout", "oci"
	if archive.IsOCIArchivePath(output) {
		kind, transport = "OCI archive", "oci-archive"
	}
	fmt.Printf("Writing %s: %s\n", kind, output)

	layout, err := ociLayoutFromTask(st, taskState, name)
	if err != nil {
		return err
	}
	if err := archive.WriteOCI(layout, output); err != nil {
		if diskspace.IsNoSpace(err) {
			return fmt.Errorf("disk full while writing %s (%w); free some space and run the same command again, cached layers are reused", output, err)
		}
		return fmt.Errorf("write %s: %w", kind, err)
	}

	fmt.Printf("\nSaved to: %s\n", output)
	fmt.Printf("Inspect with: skopeo inspect --raw %s:%s\n", transport, output)
	return nil
}

func releaseCache(st *store.Store, taskState *store.TaskState) {
	if keepCache {
		return
	}
	fmt.Println("Cleaning up cache...")
	if _, err := st.ReleaseTask(taskState.TaskID); err != nil {
		fmt.Fprintf(os.Stderr, "warn: clean up cache: %v\n", err)
	}
}

// downloadConfigs fetches every image config not yet cached.
func downloadConfigs(ctx context.Context, regClient *registry.Client, fetchRef *ref.Reference, st *store.Store, images []*registry.Manifest) error {
	dl := downloader.New(
		downloader.WithHTTPClient(regClient.BlobHTTPClient()),
		downloader.WithMaxRetries(maxRetries),
	)
	var missing []registry.Descriptor
	for _, m := range images {
		if !st.BlobExists(m.Config.Digest) {
			missing = append(missing, m.Config)
		}
	}
	if len(missing) == 1 {
		fmt.Printf("Downloading config (%d bytes)...\n", missing[0].Size)
	} else if len(missing) > 1 {
		fmt.Printf("Downloading %d configs...\n", len(missing))
	}
	for _, cfg := range missing {
		resolver := registry.NewBlobURLResolver(regClient, fetchRef, cfg.Digest)
		state := &store.BlobState{Digest: cfg.Digest, Size: cfg.Size, State: "pending"}
		if err := dl.DownloadBlob(ctx, resolver, st.BlobPath(cfg.Digest), cfg.Size, state, nil, nil); err != nil {
			return fmt.Errorf("download config: %w", err)
		}
	}
	return nil
}

func loadName(canonical string) string {
	if outputName != "" {
		return outputName
	}
	return canonical
}

func printPlatformChoice(requested string, manifest *registry.Manifest) {
	selected := requested
	if manifest.Platform != "" {
		selected = manifest.Platform
	}
	fmt.Printf("Platform:  %s\n", selected)
	if len(manifest.Available) == 0 {
		return
	}
	fmt.Printf("Available: %s\n", strings.Join(manifest.Available, ", "))
}

func downloadLayers(
	ctx context.Context,
	cancel context.CancelFunc,
	dl *downloader.Downloader,
	regClient *registry.Client,
	sources []*ref.Reference,
	st *store.Store,
	taskState *store.TaskState,
	taskPath string,
	tracker progress.Tracker,
) error {
	limit := jobs
	if limit < 1 {
		limit = 1
	}

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
		sem      = make(chan struct{}, limit)
	)
	setErr := func(err error) {
		errMu.Lock()
		defer errMu.Unlock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
	}

	for i, blob := range taskState.Blobs {
		layer := registry.Descriptor{Digest: blob.Digest, Size: blob.Size}
		wg.Add(1)
		go func(i int, layer registry.Descriptor) {
			defer wg.Done()

			select {
			case <-ctx.Done():
				return
			case sem <- struct{}{}:
				defer func() { <-sem }()
			}

			if err := downloadOneLayer(ctx, dl, regClient, sources, st, taskState, taskPath, tracker, layer, i, len(taskState.Blobs)); err != nil {
				setErr(err)
			}
		}(i, layer)
	}

	wg.Wait()
	return firstErr
}

func downloadOneLayer(
	ctx context.Context,
	dl *downloader.Downloader,
	regClient *registry.Client,
	sources []*ref.Reference,
	st *store.Store,
	taskState *store.TaskState,
	taskPath string,
	tracker progress.Tracker,
	layer registry.Descriptor,
	index, total int,
) error {
	blobState := &taskState.Blobs[index]
	if blobState.State == "complete" && blobState.Verified {
		tracker.CompleteBlob(layer.Digest)
		return nil
	}
	if len(sources) == 0 {
		return fmt.Errorf("download layer %d/%d: no registry", index+1, total)
	}

	var lastErr error
	for i, src := range sources {
		err := downloadLayerFrom(ctx, dl, regClient, src, st, taskState, taskPath, tracker, blobState, layer, index, total)
		if err == nil {
			return nil
		}
		lastErr = err
		if i == len(sources)-1 || !layerCanFailOver(err) {
			return err
		}
		fmt.Printf("Layer %d via %s failed: %v\nTrying %s\n", index+1, src.Registry, err, sources[i+1].Registry)
		if integrityFailed(err) {
			st.RemoveBlob(layer.Digest)
			_ = taskState.Mutate(taskPath, func() {
				blobState.State = "pending"
				blobState.Verified = false
				blobState.Bitfield = ""
				blobState.PieceSize = 0
				blobState.Pieces = 0
			})
		}
	}
	return lastErr
}

func layerCanFailOver(err error) bool {
	return registry.IsReachabilityError(err) || integrityFailed(err)
}

func integrityFailed(err error) bool {
	return err != nil && strings.Contains(err.Error(), "integrity check failed")
}

func downloadLayerFrom(
	ctx context.Context,
	dl *downloader.Downloader,
	regClient *registry.Client,
	fetchRef *ref.Reference,
	st *store.Store,
	taskState *store.TaskState,
	taskPath string,
	tracker progress.Tracker,
	blobState *store.BlobState,
	layer registry.Descriptor,
	index, total int,
) error {
	commit := func(fn func()) error {
		return taskState.Mutate(taskPath, fn)
	}
	onProgress := func(downloaded int64) {
		tracker.UpdateBlob(layer.Digest, downloaded)
	}

	layerPath := st.BlobPath(layer.Digest)
	urlResolver := registry.NewBlobURLResolver(regClient, fetchRef, layer.Digest)
	if err := dl.DownloadBlob(ctx, urlResolver, layerPath, layer.Size, blobState, commit, onProgress); err != nil {
		return fmt.Errorf("download layer %d/%d: %w", index+1, total, err)
	}

	if checkIntegrity && !blobState.Verified {
		verified, err := st.VerifyBlob(layer.Digest)
		if err != nil {
			return fmt.Errorf("verify layer %d: %w", index+1, err)
		}
		if !verified {
			return fmt.Errorf("layer %d integrity check failed", index+1)
		}
		if err := taskState.Mutate(taskPath, func() {
			blobState.Verified = true
		}); err != nil {
			return fmt.Errorf("save layer %d: %w", index+1, err)
		}
	}

	tracker.CompleteBlob(layer.Digest)
	return nil
}

func tarOutputPath(canonical, targetPlatform string) string {
	if outputPath != "" {
		return outputPath
	}
	return archive.GenerateOutputPath(canonical, targetPlatform)
}

func assembleTarFromTask(taskState *store.TaskState, st *store.Store, canonical, targetPlatform string, lowSpace bool) error {
	output := tarOutputPath(canonical, targetPlatform)

	fmt.Printf("Assembling tar: %s\n", output)

	// Build manifest from task state
	manifest := &registry.Manifest{
		Config: registry.Descriptor{
			Digest: taskState.ConfigDigest,
			Size:   0, // Not needed for tar assembly
		},
	}
	order := make([]string, 0, len(taskState.Blobs))
	if len(taskState.Images) > 0 {
		order = taskState.Images[0].Layers
	} else {
		for _, blob := range taskState.Blobs {
			order = append(order, blob.Digest)
		}
	}

	layerPaths := make([]string, len(order))
	for i, digest := range order {
		var size int64
		if j := taskState.BlobIndex(digest); j >= 0 {
			size = taskState.Blobs[j].Size
		}
		manifest.Layers = append(manifest.Layers, registry.Descriptor{Digest: digest, Size: size})
		layerPaths[i] = st.BlobPath(digest)
	}

	configPath := st.BlobPath(taskState.ConfigDigest)

	var afterLayer func(int) error
	stage := ""
	if lowSpace {
		var err error
		if afterLayer, err = releaseWritten(st, taskState, order); err != nil {
			return err
		}
		stage = store.StageAssembling
	}
	if taskState.Stage != stage {
		if err := taskState.Mutate(st.TaskPath(taskState.TaskID), func() { taskState.Stage = stage }); err != nil {
			return fmt.Errorf("save task state: %w", err)
		}
	}

	if err := archive.AssembleTarFunc(manifest, configPath, layerPaths, canonical, output, afterLayer); err != nil {
		os.Remove(output)
		if diskspace.IsNoSpace(err) {
			return fmt.Errorf("disk full while writing %s (%w); free some space and run the same command again, cached layers are reused", output, err)
		}
		return fmt.Errorf("assemble tar: %w", err)
	}

	fmt.Printf("\nSaved to: %s\n", output)
	fmt.Printf("Load with: docker load -i %s\n", output)
	return nil
}

// cacheManifest stores the raw manifest, and the index it came from, as
// blobs so later steps can reuse the exact bytes.
func cacheManifest(st *store.Store, manifest *registry.Manifest) error {
	if len(manifest.Raw) > 0 {
		if err := st.PutBlob(manifest.Digest, manifest.Raw); err != nil {
			return fmt.Errorf("cache manifest: %w", err)
		}
	}
	if idx := manifest.Index; idx != nil && len(idx.Raw) > 0 {
		if err := st.PutBlob(idx.Digest, idx.Raw); err != nil {
			return fmt.Errorf("cache index: %w", err)
		}
	}
	return nil
}

func imageState(requested string, manifest *registry.Manifest) store.ImageState {
	platform := requested
	if manifest.Platform != "" {
		platform = manifest.Platform
	}
	layers := make([]string, len(manifest.Layers))
	for i, layer := range manifest.Layers {
		layers[i] = layer.Digest
	}
	return store.ImageState{
		Platform:          platform,
		ManifestDigest:    manifest.Digest,
		ManifestMediaType: manifest.MediaType,
		ConfigDigest:      manifest.Config.Digest,
		ConfigSize:        manifest.Config.Size,
		Layers:            layers,
	}
}

func setupRegistryClient(r *ref.Reference) *registry.Client {
	opts := []registry.Option{
		registry.WithAuth(registryAuth(r.Registry)),
		registry.WithUserAgent("dpull/" + version.Version),
	}

	if proxy != "" {
		opts = append(opts, registry.WithProxy(proxy))
	}

	if plainHTTP {
		opts = append(opts, registry.WithPlainHTTP(true))
	}

	opts = append(opts, registry.WithTimeout(60*time.Second))

	return registry.NewClient(opts...)
}

// registryAuth returns the Docker config credential for host, or anonymous.
func registryAuth(host string) authn.Authenticator {
	kc, err := auth.LoadKeychain()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: load keychain: %v\n", err)
	}
	if kc == nil {
		return authn.Anonymous
	}
	if cred, ok := kc.Resolve(host); ok {
		return authn.FromConfig(authn.AuthConfig{
			Username: cred.Username,
			Password: cred.Password,
		})
	}
	if helper, ok := kc.UsesExternalHelper(host); ok {
		fmt.Fprintf(os.Stderr, "warn: registry %s uses credential helper %q (not supported, using anonymous)\n", host, helper)
	}
	return authn.Anonymous
}

func generateTaskID(canonical, platform string) string {
	h := sha256.New()
	h.Write([]byte(canonical))
	h.Write([]byte(platform))
	return hex.EncodeToString(h.Sum(nil))[:16]
}
