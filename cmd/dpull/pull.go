package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/spf13/cobra"
	"github.com/wjzhangq/dpull/internal/archive"
	"github.com/wjzhangq/dpull/internal/auth"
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
	localCache     bool
	refFiles       []string
	// localBase pins the part-file prefix; resume restores it from the task.
	localBase string
)

func init() {
	rootCmd.Flags().StringVarP(&outputPath, "output", "o", "", "output tar file (default: auto-generated)")
	rootCmd.Flags().StringVar(&outputName, "name", "", "rename the image stored in the tar, e.g. mynginx:1.27")
	rootCmd.Flags().BoolVarP(&continueFlag, "continue", "c", false, "continue interrupted download")
	rootCmd.Flags().BoolVar(&force, "force", false, "force re-download even if task exists")
	rootCmd.Flags().BoolVar(&checkIntegrity, "check-integrity", true, "verify sha256 after download")
	rootCmd.Flags().BoolVar(&keepCache, "keep-cache", false, "keep cached blobs after successful tar creation")
	rootCmd.Flags().BoolVar(&localCache, "local-cache", true, "cache beside the output as NAME.part0 (config), NAME.part1.. (layers); false uses --cache-dir")
	rootCmd.Flags().StringArrayVar(&refFiles, "ref", nil, "existing image tar to copy matching layers from (repeatable)")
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

	if localCache && localBase == "" {
		output := outputPath
		if output == "" {
			output = archive.GenerateOutputPath(loadName(canonical), targetPlatform)
		}
		abs, err := filepath.Abs(strings.TrimSuffix(output, ".tar"))
		if err != nil {
			return fmt.Errorf("resolve local cache path: %w", err)
		}
		localBase = abs
	}

	// Generate task ID (hash of canonical + platform). A local cache is a
	// separate task per directory, so pulls in two directories do not share
	// part files.
	idKey := targetPlatform
	if localBase != "" {
		idKey += "\x00" + localBase
	}
	taskID := generateTaskID(canonical, idKey)
	taskPath := st.TaskPath(taskID)

	// Load or create task state
	var taskState *store.TaskState
	if continueFlag && st.TaskExists(taskID) {
		taskState, err = store.LoadTask(taskPath)
		if err != nil {
			return fmt.Errorf("load task: %w", err)
		}
		resetMissingLayers(st, taskState)
		fmt.Printf("Resuming task %s\n", taskID)
	} else if st.TaskExists(taskID) && !force {
		taskState, err = store.LoadTask(taskPath)
		if err != nil {
			return fmt.Errorf("load task: %w", err)
		}
		resetMissingLayers(st, taskState)
		// Check if already complete
		if taskState.Progress() >= 1.0 && configReady(st, taskState, taskState.ConfigPath(st), taskState.ConfigDigest) {
			fmt.Println("Download already complete, assembling tar...")
			return assembleTarFromTask(taskState, st, loadName(canonical), targetPlatform)
		}
		fmt.Printf("Continuing existing task %s\n", taskID)
	} else {
		taskState = store.NewTaskState(taskID, canonical, targetPlatform)
		taskState.LocalBase = localBase
	}
	if taskState.LocalBase != "" {
		fmt.Printf("Cache: %s.part*\n", taskState.LocalBase)
	}

	refs, err := archive.OpenReferences(refFiles)
	if err != nil {
		return err
	}
	if len(refFiles) > 0 {
		fmt.Printf("Reference: %d blobs in %s\n", refs.Len(), strings.Join(refFiles, ", "))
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

	// Initialize blob states if needed
	if len(taskState.Blobs) == 0 {
		taskState.Blobs = make([]store.BlobState, len(manifest.Layers))
		for i, layer := range manifest.Layers {
			taskState.Blobs[i] = store.BlobState{
				Digest: layer.Digest,
				Size:   layer.Size,
				State:  "pending",
			}
		}
	} else if len(taskState.Blobs) != len(manifest.Layers) {
		return fmt.Errorf("task has %d blobs but manifest has %d layers", len(taskState.Blobs), len(manifest.Layers))
	}

	if err := taskState.Save(taskPath); err != nil {
		return fmt.Errorf("save task state: %w", err)
	}

	partSuffix := ".part"
	if taskState.LocalBase != "" {
		partSuffix = ""
	}

	// Download config blob
	configPath := taskState.ConfigPath(st)
	if !configReady(st, taskState, configPath, manifest.Config.Digest) {
		if ok, err := refs.Extract(manifest.Config.Digest, manifest.Config.Size, configPath); err != nil {
			return fmt.Errorf("copy config from reference: %w", err)
		} else if ok {
			fmt.Println("Config copied from reference")
		}
	}
	if !configReady(st, taskState, configPath, manifest.Config.Digest) {
		fmt.Printf("Downloading config (%d bytes)...\n", manifest.Config.Size)
		configResolver := registry.NewBlobURLResolver(regClient, fetchRef, manifest.Config.Digest)
		dl := downloader.New(
			downloader.WithHTTPClient(regClient.BlobHTTPClient()),
			downloader.WithMaxRetries(maxRetries),
			downloader.WithPartSuffix(partSuffix),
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

	if err := copyLayersFromReference(refs, st, taskState, taskPath, manifest); err != nil {
		return err
	}

	// Setup progress tracker
	tracker := progress.NewTracker(progressMode, manifest.TotalSize())
	for i, layer := range manifest.Layers {
		tracker.AddBlob(layer.Digest, layer.Size, i+1, len(manifest.Layers))
	}

	// Setup downloader with proxy-enabled client (no overall timeout: blob
	// bodies stream for minutes and Client.Timeout would truncate them)
	dl := downloader.New(
		downloader.WithHTTPClient(regClient.BlobHTTPClient()),
		downloader.WithJobs(jobs),
		downloader.WithConnections(conns),
		downloader.WithMinSplitSize(minSplit),
		downloader.WithMaxRetries(maxRetries),
		downloader.WithPartSuffix(partSuffix),
	)

	// Download all layers. -j limits how many blobs run at once; each blob
	// still uses -x connections internally.
	fmt.Printf("\nDownloading %d layers (%d total)...\n", len(manifest.Layers), manifest.TotalSize())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := downloadLayers(ctx, cancel, dl, regClient, sources, st, taskState, taskPath, tracker, manifest); err != nil {
		tracker.Wait()
		return err
	}

	tracker.Wait()
	fmt.Println("\nAll layers downloaded successfully")

	// Assemble docker-archive tar
	return assembleTarFromTask(taskState, st, loadName(canonical), targetPlatform)
}

// configReady reports whether the config blob is on disk. In the shared cache
// a file without .part is complete. A local part file is written in place, so
// it is hashed instead.
func configReady(st *store.Store, taskState *store.TaskState, path, digest string) bool {
	if taskState.LocalBase == "" {
		return st.BlobExists(digest)
	}
	ok, err := store.VerifyFile(path, digest)
	return err == nil && ok
}

// copyLayersFromReference fills layers that a reference tar already holds.
// It runs before the progress bars start so its messages are not interleaved.
func copyLayersFromReference(refs *archive.References, st *store.Store, taskState *store.TaskState, taskPath string, manifest *registry.Manifest) error {
	if refs.Len() == 0 {
		return nil
	}
	copied := 0
	for i, layer := range manifest.Layers {
		blobState := &taskState.Blobs[i]
		if blobState.State == "complete" && blobState.Verified {
			continue
		}
		ok, err := refs.Extract(layer.Digest, layer.Size, taskState.LayerPath(st, i))
		if err != nil {
			return fmt.Errorf("copy layer %d from reference: %w", i+1, err)
		}
		if !ok {
			continue
		}
		if err := taskState.Mutate(taskPath, func() {
			blobState.State = "complete"
			blobState.Verified = true
			blobState.Bitfield = ""
			blobState.PieceSize = 0
			blobState.Pieces = 0
		}); err != nil {
			return fmt.Errorf("save layer %d: %w", i+1, err)
		}
		copied++
		fmt.Printf("Layer %d/%d copied from reference (%d bytes)\n", i+1, len(manifest.Layers), layer.Size)
	}
	fmt.Printf("Reused %d of %d layers from reference\n", copied, len(manifest.Layers))
	return nil
}

// resetMissingLayers marks a finished layer pending again when its file is
// gone or truncated, so it is fetched instead of failing at assembly.
func resetMissingLayers(st *store.Store, taskState *store.TaskState) {
	for i := range taskState.Blobs {
		blob := &taskState.Blobs[i]
		if blob.State != "complete" {
			continue
		}
		info, err := os.Stat(taskState.LayerPath(st, i))
		if err == nil && info.Size() == blob.Size {
			continue
		}
		blob.State = "pending"
		blob.Verified = false
		blob.Bitfield = ""
		blob.PieceSize = 0
		blob.Pieces = 0
	}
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
	manifest *registry.Manifest,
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

	for i, layer := range manifest.Layers {
		wg.Add(1)
		go func(i int, layer registry.Descriptor) {
			defer wg.Done()

			select {
			case <-ctx.Done():
				return
			case sem <- struct{}{}:
				defer func() { <-sem }()
			}

			if err := downloadOneLayer(ctx, dl, regClient, sources, st, taskState, taskPath, tracker, layer, i, len(manifest.Layers)); err != nil {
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
			removeLayerFile(st, taskState, index)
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

	layerPath := taskState.LayerPath(st, index)
	urlResolver := registry.NewBlobURLResolver(regClient, fetchRef, layer.Digest)
	if err := dl.DownloadBlob(ctx, urlResolver, layerPath, layer.Size, blobState, commit, onProgress); err != nil {
		return fmt.Errorf("download layer %d/%d: %w", index+1, total, err)
	}

	if checkIntegrity && !blobState.Verified {
		verified, err := store.VerifyFile(layerPath, layer.Digest)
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

func assembleTarFromTask(taskState *store.TaskState, st *store.Store, canonical, targetPlatform string) error {
	// Determine output path
	output := outputPath
	if output == "" {
		output = archive.GenerateOutputPath(canonical, targetPlatform)
	}

	fmt.Printf("Assembling tar: %s\n", output)

	// Build manifest from task state
	manifest := &registry.Manifest{
		Config: registry.Descriptor{
			Digest: taskState.ConfigDigest,
			Size:   0, // Not needed for tar assembly
		},
		Layers: make([]registry.Descriptor, len(taskState.Blobs)),
	}

	layerPaths := make([]string, len(taskState.Blobs))
	for i, blob := range taskState.Blobs {
		manifest.Layers[i] = registry.Descriptor{
			Digest: blob.Digest,
			Size:   blob.Size,
		}
		layerPaths[i] = taskState.LayerPath(st, i)
	}

	configPath := taskState.ConfigPath(st)

	if err := archive.AssembleTar(manifest, configPath, layerPaths, canonical, output); err != nil {
		return fmt.Errorf("assemble tar: %w", err)
	}

	fmt.Printf("\nSaved to: %s\n", output)
	fmt.Printf("Load with: docker load -i %s\n", output)

	// Cleanup if requested
	if !keepCache {
		fmt.Println("Cleaning up cache...")
		st.RemoveTask(taskState.TaskID)
		if err := taskState.RemoveBlobs(st); err != nil {
			fmt.Fprintf(os.Stderr, "warn: %v\n", err)
		}
	}

	return nil
}

func removeLayerFile(st *store.Store, taskState *store.TaskState, index int) {
	if taskState.LocalBase == "" {
		st.RemoveBlob(taskState.Blobs[index].Digest)
		return
	}
	os.Remove(taskState.LayerPath(st, index))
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
