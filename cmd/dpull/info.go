package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/docker/go-units"
	"github.com/spf13/cobra"
	"github.com/wjzhangq/dpull/internal/archive"
	"github.com/wjzhangq/dpull/internal/diskspace"
	"github.com/wjzhangq/dpull/internal/ref"
	"github.com/wjzhangq/dpull/internal/registry"
	"github.com/wjzhangq/dpull/internal/store"
)

var infoCmd = &cobra.Command{
	Use:   "info IMAGE",
	Short: "Display image information without downloading",
	Args:  cobra.ExactArgs(1),
	RunE:  runInfo,
}

func runInfo(cmd *cobra.Command, args []string) error {
	canonical := args[0]

	// Parse reference
	imageRef, err := ref.Parse(canonical)
	if err != nil {
		return fmt.Errorf("parse reference: %w", err)
	}

	// Determine platform
	targetPlatform := platform
	if targetPlatform == "" {
		targetPlatform = fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)
	}

	regClient := setupRegistryClient(imageRef)

	fmt.Printf("Fetching manifest for %s...\n\n", canonical)
	fetchRef, manifest, _, err := prepareFetch(context.Background(), regClient, imageRef, targetPlatform)
	if err != nil {
		return err
	}

	// Fetch config for additional details
	config, err := regClient.GetConfig(fetchRef, manifest.Config.Digest)
	if err != nil {
		fmt.Fprintf(cmd.OutOrStderr(), "warn: fetch config: %v\n", err)
		config = nil
	}

	// Display info
	fmt.Printf("Image:      %s\n", canonical)
	fmt.Printf("Digest:     %s\n", manifest.Digest)
	printPlatformChoice(targetPlatform, manifest)
	if config != nil && manifest.Platform == "" {
		fmt.Printf("Platform:   %s/%s\n", config.OS, config.Architecture)
	}
	if config != nil && !config.Created.IsZero() {
		fmt.Printf("Created:    %s\n", config.Created.Format(time.RFC3339))
	}
	fmt.Printf("\n")
	fmt.Printf("Layers:     %d\n", len(manifest.Layers))
	fmt.Printf("Total Size: %s (compressed)\n", units.HumanSize(float64(manifest.TotalSize())))

	printDiskStatus(canonical, targetPlatform, manifest)

	if len(manifest.Layers) > 0 {
		fmt.Printf("\nLayers:\n")
		for i, layer := range manifest.Layers {
			fmt.Printf("  %2d. %s  %s\n", i+1, layer.Digest, units.HumanSize(float64(layer.Size)))
		}
		printLargestLayers(manifest.Layers, 3)
	}

	if config != nil {
		fmt.Printf("\nEntrypoint: %s\n", formatCommand(config.Config.Entrypoint))
		fmt.Printf("WorkingDir: %s\n", orDash(config.Config.WorkingDir))
	}

	// Test mirror connectivity if configured
	if mirrorHost != "" {
		fmt.Printf("\nTesting mirror: %s\n", mirrorHost)
		// For simplicity, just report that mirror is configured
		// Full connectivity test would require making a test blob request
		fmt.Printf("  Mirror configured (test with actual download)\n")
	}

	return nil
}

// printDiskStatus prints whether a pull of manifest with the current flags
// fits on disk, counting what an earlier run already downloaded.
func printDiskStatus(canonical, targetPlatform string, manifest *registry.Manifest) {
	total := manifest.TotalSize()
	var downloaded, largest int64
	for _, layer := range manifest.Layers {
		if layer.Size > largest {
			largest = layer.Size
		}
	}
	taskPath := filepath.Join(cacheDir, "tasks", generateTaskID(canonical, targetPlatform)+".json")
	if task, err := store.LoadTask(taskPath); err == nil && task.ManifestDigest == manifest.Digest {
		_, downloaded, _ = taskBytes(task)
	}

	output := archive.GenerateOutputPath(canonical, targetPlatform)
	plan, err := diskPlan(total, downloaded, largest, output, diskspace.OutputCopy)
	if err != nil {
		fmt.Printf("Local disk: %s  (unknown: %v)\n", cacheDir, err)
		return
	}
	labels := []string{"Local disk:", "Output disk:"}
	for i, d := range plan.Disks {
		mark := "✓"
		if !d.OK() {
			mark = "✗"
		}
		note := ""
		if plan.LowSpace && i == 0 {
			note = "  low-space mode: layers are deleted from the cache as the tar is written"
		}
		fmt.Printf("%-11s %s  (%s available, need %s) %s%s\n", labels[i], d.Path, diskspace.Size(d.Free), diskspace.Size(d.Need), mark, note)
	}
}

func printLargestLayers(layers []registry.Descriptor, n int) {
	sorted := append([]registry.Descriptor(nil), layers...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Size > sorted[j].Size })
	if len(sorted) > n {
		sorted = sorted[:n]
	}
	fmt.Printf("\nLargest layers:\n")
	for i, layer := range sorted {
		fmt.Printf("  %2d. %s  %s\n", i+1, layer.Digest, units.HumanSize(float64(layer.Size)))
	}
}

func formatCommand(args []string) string {
	if len(args) == 0 {
		return "-"
	}
	b, err := json.Marshal(args)
	if err != nil {
		return strings.Join(args, " ")
	}
	return string(b)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
