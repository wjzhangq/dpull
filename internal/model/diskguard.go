package model

import (
	"fmt"
	"io"

	"github.com/wjzhangq/dpull/internal/diskspace"
	"github.com/wjzhangq/dpull/internal/store"
)

// guardDisk runs before any file is downloaded. It evicts old cache files
// to keep the cache within opt.CacheMaxSize, then checks free space. Files
// are hard-linked from the cache into the output, so an output on the
// cache's disk costs nothing extra; on another disk it needs a full copy.
func guardDisk(st *store.Store, task *store.TaskState, output string, opt PullOptions, out io.Writer) error {
	var downloaded int64
	for _, b := range task.Blobs {
		if b.Digest != "link" {
			downloaded += b.BytesDownloaded()
		}
	}
	remaining := task.TotalSize - downloaded
	if remaining < 0 {
		remaining = 0
	}

	freed, err := diskspace.FitCache(st, opt.CacheMaxSize, remaining, task.BlobDigests())
	if freed > 0 {
		fmt.Fprintf(out, "Evicted %s of least recently used cache to stay within --cache-max-size (%s)\n",
			diskspace.Size(freed), diskspace.Size(opt.CacheMaxSize))
	}
	if err != nil {
		return diskspace.WithHints(err, "raise --cache-max-size")
	}

	if opt.NoSpaceCheck {
		return nil
	}
	plan, err := diskPlan(task.TotalSize, downloaded, opt.CacheDir, output)
	if err != nil {
		fmt.Fprintf(out, "warn: skip disk space check: %v\n", err)
		return nil
	}
	if err := plan.Err(); err != nil {
		return diskspace.WithHints(err,
			"--cache-dir DIR      cache on a disk with more room",
			"-o DIR               write the files to another disk",
			"--no-space-check     skip this check")
	}
	return nil
}

func diskPlan(total, downloaded int64, cacheDir, output string) (diskspace.Plan, error) {
	cacheFree, err := diskspace.Free(cacheDir)
	if err != nil {
		return diskspace.Plan{}, err
	}
	outFree, err := diskspace.Free(output)
	if err != nil {
		return diskspace.Plan{}, err
	}
	same, err := diskspace.SameDevice(cacheDir, output)
	if err != nil {
		return diskspace.Plan{}, err
	}
	req := diskspace.Request{Total: total, Downloaded: downloaded, Output: diskspace.OutputLink, KeepCache: true}
	return diskspace.Compute(req, diskspace.Disk{Path: cacheDir, Free: cacheFree}, diskspace.Disk{Path: output, Free: outFree}, same), nil
}
