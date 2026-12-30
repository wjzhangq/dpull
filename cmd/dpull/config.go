package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/wjzhangq/dpull/internal/diskspace"
)

// configKeys pairs every config file key with the flag it sets. The
// environment variable is DPULL_ plus the key upper-cased with "." as "_",
// e.g. DPULL_DOWNLOAD_JOBS.
var configKeys = []struct{ key, flag string }{
	{"cache_dir", "cache-dir"},
	{"cache.max_size", "cache-max-size"},
	{"cache.keep_after_success", "keep-cache"},
	{"network.proxy", "proxy"},
	{"download.jobs", "jobs"},
	{"download.connections", "connections"},
	{"download.min_split_size", "min-split-size"},
	{"download.max_retries", "max-retries"},
	{"ui.progress", "progress"},
	{"platform", "platform"},
	{"mirror.endpoint", "mirror"},
	{"mirror.path_template", "mirror-path"},
	{"mirror.auto", "auto-mirror"},
}

// configTemplate holds every key in configKeys at its default value.
const configTemplate = `# dpull configuration file
# Precedence: command-line flag > DPULL_* environment variable > this file > default.
# Environment variable names: DPULL_ + key in upper case with "." as "_",
# e.g. DPULL_DOWNLOAD_JOBS=5 or DPULL_MIRROR_ENDPOINT=docker.1ms.run.

cache_dir: ~/.dpull/cache      # --cache-dir
cache:
  max_size: ""                 # --cache-max-size, e.g. "100G"; empty or "0" means no limit
  keep_after_success: false    # --keep-cache

network:
  proxy: ""                    # --proxy, e.g. http://127.0.0.1:7890; empty uses HTTP_PROXY/HTTPS_PROXY

download:
  jobs: 3                      # -j, blobs downloaded at once
  connections: 8               # -x, connections per blob
  min_split_size: 20M          # --min-split-size, bytes or a size such as 20M
  max_retries: 10              # --max-retries, retries per piece

ui:
  progress: bar                # --progress: bar, plain, json, none

platform: ""                   # --platform, e.g. linux/arm64; empty means this host

mirror:
  endpoint: ""                 # -m, built-in name (1ms, daocloud, ...) or host[/prefix]
  path_template: ""            # --mirror-path; empty uses the endpoint as-is
  auto: true                   # --auto-mirror, try built-in mirrors when docker.io is unreachable
`

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage configuration",
}

var configInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Create a default configuration file",
	RunE:  runConfigInit,
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Display current configuration",
	RunE:  runConfigShow,
}

func init() {
	configCmd.AddCommand(configInitCmd)
	configCmd.AddCommand(configShowCmd)
}

func runConfigInit(cmd *cobra.Command, args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("get home dir: %w", err)
	}

	configDir := filepath.Join(home, ".dpull")
	configPath := filepath.Join(configDir, "config.yaml")

	// Check if config already exists
	if _, err := os.Stat(configPath); err == nil {
		return fmt.Errorf("config file already exists: %s (remove it first if you want to recreate)", configPath)
	}

	// Create directory
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}

	if err := os.WriteFile(configPath, []byte(configTemplate), 0644); err != nil {
		return fmt.Errorf("write config: %w", err)
	}

	fmt.Printf("Created config file: %s\n", configPath)
	fmt.Println("\nEdit this file to customize your settings.")
	return nil
}

func runConfigShow(cmd *cobra.Command, args []string) error {
	fmt.Println("Current configuration:")
	fmt.Println()

	if configFileUsed != "" {
		fmt.Printf("Config file: %s\n", configFileUsed)
	} else {
		fmt.Println("Config file: (none, using defaults)")
	}
	fmt.Println()

	fmt.Printf("Cache directory:  %s\n", cacheDir)
	fmt.Printf("Cache max size:   %s\n", orNone(cacheMaxSize, "(no limit)"))
	fmt.Printf("Keep cache:       %t\n", keepCache)
	fmt.Printf("Proxy:            %s\n", orNone(proxy, "(none)"))
	fmt.Printf("Jobs:             %d\n", jobs)
	fmt.Printf("Connections:      %d\n", conns)
	fmt.Printf("Min split size:   %d bytes\n", minSplit)
	fmt.Printf("Max retries:      %d\n", maxRetries)
	fmt.Printf("Progress mode:    %s\n", progressMode)
	fmt.Printf("Platform:         %s\n", orNone(platform, "(auto-detect)"))
	fmt.Printf("Mirror endpoint:  %s\n", orNone(mirrorHost, "(none)"))
	fmt.Printf("Mirror path:      %s\n", orNone(mirrorPath, "(none)"))
	fmt.Printf("Auto mirror:      %t\n", autoMirror)

	return nil
}

func orNone(v, none string) string {
	if v == "" {
		return none
	}
	return v
}

// findConfigFile returns explicit when set, else ./dpull.yaml, else
// ~/.dpull/config.yaml (the file config init writes). Empty when none exists.
func findConfigFile(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", fmt.Errorf("read config: %w", err)
		}
		return explicit, nil
	}
	candidates := []string{"dpull.yaml"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".dpull", "config.yaml"))
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", nil
}

// loadConfig sets each flag in configKeys that was not given on the command
// line from its DPULL_* environment variable or, failing that, from the
// config file at path. Flags set this way keep Changed false, so code that
// asks whether the user passed a flag (resume) sees only the command line.
func loadConfig(lookup func(name string) *pflag.Flag, path string) error {
	v := viper.New()
	v.SetEnvPrefix("DPULL")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	if path != "" {
		v.SetConfigFile(path)
		v.SetConfigType("yaml")
		if err := v.ReadInConfig(); err != nil {
			return fmt.Errorf("read config %s: %w", path, err)
		}
	}

	for _, k := range configKeys {
		f := lookup(k.flag)
		if f == nil || f.Changed || !v.IsSet(k.key) {
			continue
		}
		val := v.GetString(k.key)
		switch k.key {
		case "cache_dir":
			val = expandHome(val)
		case "download.min_split_size":
			n, err := diskspace.ParseSize(val)
			if err != nil {
				return fmt.Errorf("config %s: %w", k.key, err)
			}
			val = strconv.FormatInt(n, 10)
		}
		if err := f.Value.Set(val); err != nil {
			return fmt.Errorf("config %s: invalid value %q: %w", k.key, val, err)
		}
	}
	return nil
}

func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~"))
}
