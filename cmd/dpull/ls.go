package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/wjzhangq/dpull/internal/store"
	"github.com/wjzhangq/dpull/internal/taskcli"
)

var lsCmd = &cobra.Command{
	Use:   "ls [TASK_ID]",
	Short: "List download tasks, or every layer of one task",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runLs,
}

var taskColumns = []taskcli.TaskColumn{
	taskcli.IDColumn,
	{Header: "IMAGE", Width: 40, MaxWidth: 40, Value: func(t *store.TaskState) string { return t.Canonical }},
	{Header: "PLATFORM", Width: 16, MaxWidth: 16, Value: func(t *store.TaskState) string {
		if len(t.Images) > 1 {
			return fmt.Sprintf("%d platforms", len(t.Images))
		}
		return platformSummary(t)
	}},
	{Header: "FORMAT", Width: 6, Value: taskFormat},
	taskcli.SizeColumn,
	taskcli.DoneColumn("LAYERS"),
	taskcli.ProgressColumn,
	taskcli.UpdatedColumn,
}

var layerColumns = []taskcli.BlobColumn{
	taskcli.BlobIndexColumn,
	{Header: "DIGEST", Width: 71, Value: func(b taskcli.Blob) string { return b.Digest }},
	taskcli.BlobSizeColumn,
	taskcli.BlobStatusColumn,
}

func runLs(cmd *cobra.Command, args []string) error {
	st, err := store.NewStore(cacheDir)
	if err != nil {
		return fmt.Errorf("init store: %w", err)
	}

	if len(args) == 1 {
		task, err := lookupTask(st, args[0])
		if err != nil {
			return err
		}
		printTaskLayers(task)
		return nil
	}

	tasks, err := st.ListTasks()
	if err != nil {
		return fmt.Errorf("list tasks: %w", err)
	}
	taskcli.PrintTasks(os.Stdout, tasks, taskColumns)
	return nil
}

func printTaskLayers(task *store.TaskState) {
	fmt.Printf("Task:     %s\n", task.TaskID)
	fmt.Printf("Image:    %s\n", task.Canonical)
	fmt.Printf("Platform: %s\n", platformSummary(task))
	fmt.Printf("Format:   %s\n", taskFormat(task))
	if task.Mirror.Endpoint != "" {
		fmt.Printf("Mirror:   %s\n", task.Mirror.Endpoint)
	}
	fmt.Printf("Progress: %.1f%%\n", task.Progress()*100)
	fmt.Printf("Layers:   %d\n\n", len(task.Blobs))
	taskcli.PrintBlobs(os.Stdout, task, "No layers recorded yet.", layerColumns)
}

func lookupTask(st *store.Store, key string) (*store.TaskState, error) {
	return taskcli.Lookup(st, key, func(t *store.TaskState, key string) bool {
		return t.Canonical == key
	})
}
