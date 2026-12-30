package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/wjzhangq/dpull/internal/store"
	"github.com/wjzhangq/dpull/internal/taskcli"
)

var (
	rmAll bool
)

var rmCmd = &cobra.Command{
	Use:   "rm TASK_ID [TASK_ID...]",
	Short: "Remove task(s) and their cached blobs",
	Long: `Remove one or more download tasks and their associated cached blobs.

This frees up disk space by deleting incomplete downloads.`,
	RunE: runRm,
}

func init() {
	rmCmd.Flags().BoolVar(&rmAll, "all", false, "remove all tasks")
}

func runRm(cmd *cobra.Command, args []string) error {
	st, err := store.NewStore(cacheDir)
	if err != nil {
		return fmt.Errorf("init store: %w", err)
	}
	return taskcli.Remove(st, taskcli.RemoveOptions{
		IDs:    args,
		All:    rmAll,
		Stdout: cmd.OutOrStdout(),
		Stderr: cmd.ErrOrStderr(),
	})
}
