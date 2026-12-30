package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"github.com/wjzhangq/dpull/internal/model"
	"github.com/wjzhangq/dpull/internal/store"
	"github.com/wjzhangq/dpull/internal/taskcli"
)

var rmAll bool

var lsCmd = &cobra.Command{
	Use:   "ls [TASK_ID|MODEL]",
	Short: "List download tasks, or every file of one task",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		st, err := store.NewStore(cacheDir)
		if err != nil {
			return fmt.Errorf("init store: %w", err)
		}
		if len(args) == 1 {
			task, err := lookupModelTask(st, args[0])
			if err != nil {
				return err
			}
			printTaskFiles(cmd.OutOrStdout(), task)
			return nil
		}
		tasks, err := modelTasks(st)
		if err != nil {
			return err
		}
		taskcli.PrintTasks(cmd.OutOrStdout(), tasks, taskColumns)
		return nil
	},
}

var rmCmd = &cobra.Command{
	Use:   "rm TASK_ID... | --all",
	Short: "Remove tasks and the cached files no other task uses",
	Long: `Remove one or more download tasks and the cached files only they use.

Files another task shares stay in the cache. Files already placed in an
output directory are not touched.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		st, err := store.NewStore(cacheDir)
		if err != nil {
			return fmt.Errorf("init store: %w", err)
		}
		return taskcli.Remove(st, taskcli.RemoveOptions{
			IDs:    args,
			All:    rmAll,
			Keep:   (*store.TaskState).IsModel,
			Name:   taskName,
			Stdout: cmd.OutOrStdout(),
			Stderr: cmd.ErrOrStderr(),
		})
	},
}

func init() {
	rmCmd.Flags().BoolVar(&rmAll, "all", false, "remove all tasks")
}

var taskColumns = []taskcli.TaskColumn{
	taskcli.IDColumn,
	{Header: "MODEL", Width: 40, MaxWidth: 48, Value: taskName},
	taskcli.SizeColumn,
	taskcli.CountColumn("FILES"),
	taskcli.ProgressColumn,
	{Header: "OUTPUT", Width: 24, MaxWidth: 48, Value: func(t *store.TaskState) string { return taskcli.OrDash(t.Output) }},
	taskcli.UpdatedColumn,
}

var fileColumns = []taskcli.BlobColumn{
	taskcli.BlobIndexColumn,
	{Header: "FILE", Width: 40, Value: func(b taskcli.Blob) string { return b.Path }},
	taskcli.BlobSizeColumn,
	taskcli.BlobStatusColumn,
}

func taskName(t *store.TaskState) string {
	return model.DisplayName(t.Canonical)
}

func printTaskFiles(w io.Writer, task *store.TaskState) {
	done, total := taskcli.Counts(task)
	fmt.Fprintf(w, "Task:     %s\n", task.TaskID)
	fmt.Fprintf(w, "Model:    %s\n", taskName(task))
	if task.Mirror.Endpoint != "" {
		fmt.Fprintf(w, "Source:   %s\n", task.Mirror.Endpoint)
	}
	fmt.Fprintf(w, "Output:   %s\n", taskcli.OrDash(task.Output))
	fmt.Fprintf(w, "Include:  %s\n", taskcli.OrDash(strings.Join(task.Includes, " ")))
	fmt.Fprintf(w, "Exclude:  %s\n", taskcli.OrDash(strings.Join(task.Excludes, " ")))
	fmt.Fprintf(w, "Progress: %s\n", taskcli.Percent(task))
	fmt.Fprintf(w, "Files:    %d/%d\n\n", done, total)
	taskcli.PrintBlobs(w, task, "No files recorded yet.", fileColumns)
}

func modelTasks(st *store.Store) ([]*store.TaskState, error) {
	all, err := st.ListTasks()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	var tasks []*store.TaskState
	for _, t := range all {
		if t.IsModel() {
			tasks = append(tasks, t)
		}
	}
	return tasks, nil
}

// lookupModelTask accepts a task ID, the canonical name, org/name@rev as ls
// prints it, or org/name without the revision.
func lookupModelTask(st *store.Store, key string) (*store.TaskState, error) {
	task, err := taskcli.Lookup(st, key, func(t *store.TaskState, key string) bool {
		if !t.IsModel() {
			return false
		}
		name := taskName(t)
		id, _, _ := strings.Cut(name, "@")
		return key == t.Canonical || key == name || key == id
	})
	if err != nil {
		return nil, err
	}
	if !task.IsModel() {
		return nil, fmt.Errorf("task %s is not a model task", task.TaskID)
	}
	return task, nil
}
