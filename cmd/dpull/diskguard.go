package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/wjzhangq/dpull/internal/diskspace"
	"github.com/wjzhangq/dpull/internal/store"
)

var (
	noSpaceCheck bool
	cacheMaxSize string
)

func init() {
	rootCmd.Flags().BoolVar(&noSpaceCheck, "no-space-check", false, "skip the free disk space check before downloading")
}

// taskBytes sums what the space check needs from a task: its total size,
// the bytes already in the cache, and its largest blob.
func taskBytes(task *store.TaskState) (total, downloaded, largest int64) {
	for _, b := range task.Blobs {
		downloaded += b.BytesDownloaded()
		if b.Size > largest {
			largest = b.Size
		}
	}
	return task.TotalSize, downloaded, largest
}

// diskPlan measures the cache disk and the disk holding output (a file or
// directory that may not exist yet) and computes what the pull needs.
func diskPlan(total, downloaded, largest int64, output string, kind diskspace.Output) (diskspace.Plan, error) {
	cacheFree, err := diskspace.Free(cacheDir)
	if err != nil {
		return diskspace.Plan{}, err
	}
	cache := diskspace.Disk{Path: cacheDir, Free: cacheFree}
	var out diskspace.Disk
	same := true
	if kind != diskspace.OutputNone {
		outDir, err := filepath.Abs(filepath.Dir(output))
		if err != nil {
			return diskspace.Plan{}, err
		}
		if same, err = diskspace.SameDevice(cacheDir, outDir); err != nil {
			return diskspace.Plan{}, err
		}
		out.Path = outDir
		if out.Free, err = diskspace.Free(outDir); err != nil {
			return diskspace.Plan{}, err
		}
	}
	req := diskspace.Request{
		Total:      total,
		Downloaded: downloaded,
		Largest:    largest,
		Output:     kind,
		KeepCache:  keepCache,
	}
	return diskspace.Compute(req, cache, out, same), nil
}

// guardDisk runs before any blob is downloaded. It evicts old cache files
// to keep the cache within cache.max_size, then checks free space for the
// download plus the artifact. It reports whether the tar must be written
// in low-space mode.
func guardDisk(st *store.Store, task *store.TaskState, output string, kind diskspace.Output) (bool, error) {
	total, downloaded, largest := taskBytes(task)
	remaining := total - downloaded
	if remaining < 0 {
		remaining = 0
	}

	maxSize, err := diskspace.ParseSize(cacheMaxSize)
	if err != nil {
		return false, fmt.Errorf("cache.max_size: %w", err)
	}
	freed, err := diskspace.FitCache(st, maxSize, remaining, task.BlobDigests())
	if freed > 0 {
		fmt.Printf("Evicted %s of least recently used cache to stay within cache.max_size (%s)\n",
			diskspace.Size(freed), diskspace.Size(maxSize))
	}
	if err != nil {
		return false, diskspace.WithHints(err,
			"dpull rm TASK_ID   to drop cached tasks you no longer need",
			"raise cache.max_size or pass --cache-max-size")
	}

	if noSpaceCheck {
		return false, nil
	}
	plan, err := diskPlan(total, downloaded, largest, output, kind)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: skip disk space check: %v\n", err)
		return false, nil
	}
	if err := plan.Err(); err != nil {
		hints := []string{
			"--cache-dir DIR      cache on a disk with more room",
			"-o PATH              write the output to another disk",
			"dpull rm TASK_ID     free space held by other cached tasks",
		}
		if keepCache {
			hints = append(hints, "--keep-cache=false   delete blobs as the tar is written")
		}
		hints = append(hints, "--no-space-check     skip this check")
		return false, diskspace.WithHints(err, hints...)
	}
	if plan.LowSpace {
		fmt.Fprintf(os.Stderr, "warn: low disk space on %s (%s available): each layer is deleted from the cache once it is in the tar\n",
			cacheDir, diskspace.Size(plan.Disks[0].Free))
	}
	return plan.LowSpace, nil
}

// releaseWritten returns the afterLayer hook for low-space mode. It deletes
// the cached blob of layer i once the tar holds its last use, unless
// another task also references it, and marks it pending in the task so a
// failed run downloads it again.
func releaseWritten(st *store.Store, task *store.TaskState, order []string) (func(int) error, error) {
	shared, err := sharedDigests(st, task.TaskID)
	if err != nil {
		return nil, err
	}
	last := make(map[string]int, len(order))
	for i, d := range order {
		last[d] = i
	}
	taskPath := st.TaskPath(task.TaskID)
	return func(i int) error {
		d := order[i]
		if last[d] != i || shared[d] {
			return nil
		}
		if err := st.RemoveBlob(d); err != nil {
			return err
		}
		j := task.BlobIndex(d)
		if j < 0 {
			return nil
		}
		return task.Mutate(taskPath, func() {
			b := &task.Blobs[j]
			b.State = "pending"
			b.Verified = false
			b.Bitfield = ""
			b.PieceSize = 0
			b.Pieces = 0
		})
	}, nil
}

// sharedDigests lists the blobs any task other than taskID references.
func sharedDigests(st *store.Store, taskID string) (map[string]bool, error) {
	tasks, err := st.ListTasks()
	if err != nil {
		return nil, err
	}
	shared := map[string]bool{}
	for _, t := range tasks {
		if t.TaskID == taskID {
			continue
		}
		for _, d := range t.BlobDigests() {
			shared[d] = true
		}
	}
	return shared, nil
}
