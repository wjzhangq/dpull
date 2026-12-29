package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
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
)

func init() {
	rootCmd.Flags().StringVarP(&outputPath, "output", "o", "", "output tar file (default: auto-generated)")
	rootCmd.Flags().StringVar(&outputName, "name", "", "rename the image stored in the tar, e.g. mynginx:1.27")
	rootCmd.Flags().BoolVarP(&continueFlag, "continue", "c", false, "continue interrupted download")
	rootCmd.Flags().BoolVar(&force, "force", false, "force re-download even if task exists")
	rootCmd.Flags().BoolVar(&checkIntegrity, "check-integrity", true, "verify sha256 after download")
	rootCmd.Flags().BoolVar(&keepCache, "keep-cache", false, "keep cached blobs after successful tar creation")
}

func runPull(cmd *cobra.Command, args []string) error {
	ctx := context.Background()
	canonical := args[0]

	// Parse image reference
	imageRef, err := ref.Parse(canonical)
	if err != nil {
		return fmt.Errorf("parse image reference: %w", err)
	}

	// Determine platform
	targetPlatform := platform
	if targetPlatform == "" {
		targetPlatform = fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)
	}

	// Initialize store
	st, err := store.NewStore(cacheDir)
	if err != nil {
		return fmt.Errorf("init store: %w", err)
	}

	// Generate task ID (hash of canonical + platform)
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
		// Check if already complete
		if taskState.Done() && st.BlobExists(taskState.ConfigDigest) {
			fmt.Println("Download already complete, assembling tar...")
			lowSpace, err := guardDisk(st, taskState, tarOutputPath(loadName(canonical), targetPlatform), diskspace.OutputCopy)
			if err != nil {
				return err
			}
			return assembleTarFromTask(taskState, st, loadName(canonical), targetPlatform, lowSpace)
		}
		fmt.Printf("Continuing existing task %s\n", taskID)
	} else {
		taskState = store.NewTaskState(taskID, canonical, targetPlatform)
	}

	// Setup registry client with proxy
	regClient := setupRegistryClient(imageRef)

	fmt.Printf("Fetching manifest for %s...\n", canonical)
	fetchRef, manifest, sources, err := prepareFetch(ctx, regClient, imageRef, targetPlatform)
	if err != nil {
		return err
	}
	if fetchRef.Registry != imageRef.Registry {
		taskState.Mirror.Endpoint = fetchRef.Registry
		taskState.Mirror.Path = fetchRef.Repo()
	}
	printPlatformChoice(targetPlatform, manifest)

	// Update task state with manifest info
	if taskState.ManifestDigest == "" {
		taskState.ManifestDigest = manifest.Digest
		taskState.ConfigDigest = manifest.Config.Digest
		taskState.TotalSize = manifest.TotalSize()
	} else if taskState.ManifestDigest != manifest.Digest && !force {
		return fmt.Errorf("manifest digest changed since last run (use --force to restart)")
	}

	if err := cacheManifest(st, manifest); err != nil {
		return err
	}
	taskState.Images = []store.ImageState{imageState(targetPlatform, manifest)}
	taskState.IndexDigest = ""
	if manifest.Index != nil {
		taskState.IndexDigest = manifest.Index.Digest
	}

	// Initialize blob states if needed
	if len(taskState.Blobs) == 0 {
		blobs := make([]store.BlobState, len(manifest.Layers))
		for i, layer := range manifest.Layers {
			blobs[i] = store.BlobState{
				Digest: layer.Digest,
				Size:   layer.Size,
				State:  "pending",
			}
		}
		taskState.Blobs = store.DedupBlobs(blobs)
	} else {
		for _, layer := range manifest.Layers {
			if taskState.BlobIndex(layer.Digest) < 0 {
				return fmt.Errorf("task layers do not match the manifest (use --force to restart)")
			}
		}
	}

	if err := taskState.Save(taskPath); err != nil {
		return fmt.Errorf("save task state: %w", err)
	}

	lowSpace, err := guardDisk(st, taskState, tarOutputPath(loadName(canonical), targetPlatform), diskspace.OutputCopy)
	if err != nil {
		return err
	}

	// Download config blob
	configPath := st.BlobPath(manifest.Config.Digest)
	if !st.BlobExists(manifest.Config.Digest) {
		fmt.Printf("Downloading config (%d bytes)...\n", manifest.Config.Size)
		configResolver := registry.NewBlobURLResolver(regClient, fetchRef, manifest.Config.Digest)
		dl := downloader.New(
			downloader.WithHTTPClient(regClient.BlobHTTPClient()),
			downloader.WithMaxRetries(maxRetries),
		)
		configState := &store.BlobState{
			Digest: manifest.Config.Digest,
			Size:   manifest.Config.Size,
			State:  "pending",
		}
		if err := dl.DownloadBlob(ctx, configResolver, configPath, manifest.Config.Size, configState, nil, nil); err != nil {
			return fmt.Errorf("download config: %w", err)
		}
	}

	// Setup progress tracker
	tracker := progress.NewTracker(progressMode, manifest.TotalSize())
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
	fmt.Printf("\nDownloading %d layers (%d total)...\n", len(taskState.Blobs), manifest.TotalSize())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := downloadLayers(ctx, cancel, dl, regClient, sources, st, taskState, taskPath, tracker); err != nil {
		tracker.Wait()
		return err
	}

	tracker.Wait()
	fmt.Println("\nAll layers downloaded successfully")

	// Assemble docker-archive tar
	return assembleTarFromTask(taskState, st, loadName(canonical), targetPlatform, lowSpace)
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

	// Cleanup if requested
	if !keepCache {
		fmt.Println("Cleaning up cache...")
		if _, err := st.ReleaseTask(taskState.TaskID); err != nil {
			fmt.Fprintf(os.Stderr, "warn: clean up cache: %v\n", err)
		}
	}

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
	// Load Docker credentials
	kc, err := auth.LoadKeychain()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: load keychain: %v\n", err)
	}

	var authenticator authn.Authenticator = authn.Anonymous
	if kc != nil {
		if cred, ok := kc.Resolve(r.Registry); ok {
			authenticator = authn.FromConfig(authn.AuthConfig{
				Username: cred.Username,
				Password: cred.Password,
			})
		} else if helper, ok := kc.UsesExternalHelper(r.Registry); ok {
			fmt.Fprintf(os.Stderr, "warn: registry %s uses credential helper %q (not supported, using anonymous)\n", r.Registry, helper)
		}
	}

	opts := []registry.Option{
		registry.WithAuth(authenticator),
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

func generateTaskID(canonical, platform string) string {
	h := sha256.New()
	h.Write([]byte(canonical))
	h.Write([]byte(platform))
	return hex.EncodeToString(h.Sum(nil))[:16]
}
