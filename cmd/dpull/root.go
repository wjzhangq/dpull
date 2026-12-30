package main

import (
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/wjzhangq/dpull/pkg/version"
)

var (
	cfgFile        string
	configFileUsed string
	cacheDir       string
	proxy          string
	jobs           int
	conns          int
	minSplit       int64
	maxRetries     int
	progressMode   string
	platform       string
	mirrorHost     string
	mirrorPath     string
	autoMirror     bool
	plainHTTP      bool
)

var rootCmd = &cobra.Command{
	Use:   "dpull [flags] IMAGE",
	Short: "Docker image downloader with multi-connection resume support",
	Long: `dpull downloads Docker images with byte-level resume capability.

Supports multi-connection downloads, mirror rewriting, and proxy configuration.
Downloaded images can be loaded with 'docker load -i <file>'.

Examples:
  # Basic pull
  dpull nginx:1.27

  # With proxy
  dpull --proxy http://127.0.0.1:7890 nginx:1.27

  # Pull through a named mirror. docker.io is tried first unless -m is set.
  dpull -m 1ms nginx:1.27

  # Rename the image stored in the tar
  dpull -m docker.1ms.run --name mynginx:1.27 nginx:1.27

  # Every platform as an OCI layout directory (skopeo, crane, ctr)
  dpull --format oci --all-platforms nginx:1.27

  # Two platforms in one oci-archive tar
  dpull --platform linux/amd64,linux/arm64 -o nginx.tar nginx:1.27

  # Push to a private Harbor instead of writing a tar (digest unchanged)
  dpull --push harbor.local/proj/nginx:1.27 --push-insecure nginx:1.27

  # Multi-connection download
  dpull -x 16 -j 5 docker.io/lmsysorg/sglang:v0.5.15`,
	Version: version.String(),
	RunE:    runPull,
	Args:    cobra.ExactArgs(1),
}

func init() {
	// Config file
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default: ./dpull.yaml or ~/.dpull/config.yaml)")

	// Cache directory
	home, _ := os.UserHomeDir()
	defaultCache := filepath.Join(home, ".dpull", "cache")
	rootCmd.PersistentFlags().StringVar(&cacheDir, "cache-dir", defaultCache, "cache directory for blobs and state")

	// Network flags
	rootCmd.PersistentFlags().StringVar(&proxy, "proxy", "", "HTTP proxy URL (overrides HTTP_PROXY env)")
	rootCmd.PersistentFlags().IntVarP(&jobs, "jobs", "j", 3, "max concurrent blob downloads")
	rootCmd.PersistentFlags().IntVarP(&conns, "connections", "x", 8, "connections per blob")
	rootCmd.PersistentFlags().Int64Var(&minSplit, "min-split-size", 20*1024*1024, "minimum size to enable splitting (bytes)")
	rootCmd.PersistentFlags().IntVar(&maxRetries, "max-retries", 10, "max retries per piece")

	// Progress display
	rootCmd.PersistentFlags().StringVar(&progressMode, "progress", "bar", "progress mode: bar, plain, json, none")

	// Platform selection
	rootCmd.PersistentFlags().StringVar(&platform, "platform", "", "target platform, e.g. linux/arm64; several comma-separated (implies --format oci)")

	// Mirror configuration. The address is a registry host, optionally with a
	// path prefix. The image repository is appended, so -m docker.1ms.run
	// fetches docker.1ms.run/library/nginx. --mirror-path is only for a layout
	// that cannot be written as a prefix.
	rootCmd.PersistentFlags().StringVarP(&mirrorHost, "mirror", "m", "", "mirror to use (1ms, xuanyuan, daocloud, hubfast, dockerproxy, or a host)")
	rootCmd.PersistentFlags().StringVar(&mirrorPath, "mirror-path", "", "advanced path template; leave empty to use the mirror address as-is")
	rootCmd.PersistentFlags().BoolVar(&autoMirror, "auto-mirror", true, "if docker.io is unreachable, try the built-in mirrors")

	// Plain HTTP (for local testing)
	rootCmd.PersistentFlags().BoolVar(&plainHTTP, "plain-http", false, "use HTTP instead of HTTPS (insecure, for testing)")

	rootCmd.PersistentFlags().StringVar(&cacheMaxSize, "cache-max-size", "", "evict least recently used cache to stay under this size, e.g. 100G (default: no limit)")

	// Add subcommands
	rootCmd.AddCommand(mirrorsCmd)
	rootCmd.AddCommand(infoCmd)
	rootCmd.AddCommand(lsCmd)
	rootCmd.AddCommand(resumeCmd)
	rootCmd.AddCommand(rmCmd)
	rootCmd.AddCommand(configCmd)
	rootCmd.AddCommand(versionCmd)

	// Set PersistentPreRunE after rootCmd is fully initialized
	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		return initConfig(cmd)
	}
}

// initConfig applies the config file and DPULL_* environment variables to
// every flag the command line left unset.
func initConfig(cmd *cobra.Command) error {
	path, err := findConfigFile(cfgFile)
	if err != nil {
		return err
	}
	lookup := func(name string) *pflag.Flag {
		if f := cmd.Flags().Lookup(name); f != nil {
			return f
		}
		// Root-only flags such as --keep-cache still apply when a
		// subcommand like resume runs the pull.
		return rootCmd.Flags().Lookup(name)
	}
	if err := loadConfig(lookup, path); err != nil {
		return err
	}
	configFileUsed = path
	return nil
}
