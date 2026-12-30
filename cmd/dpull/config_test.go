package main

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

// cloneConfigFlags returns a fresh flag set holding every flag in configKeys
// with the type and default rootCmd gives it.
func cloneConfigFlags(t *testing.T) *pflag.FlagSet {
	t.Helper()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	for _, k := range configKeys {
		f := rootCmd.Flags().Lookup(k.flag)
		if f == nil {
			f = rootCmd.PersistentFlags().Lookup(k.flag)
		}
		if f == nil {
			t.Fatalf("config key %s names flag --%s, which dpull does not have", k.key, k.flag)
		}
		switch f.Value.Type() {
		case "string":
			fs.String(f.Name, f.DefValue, "")
		case "int":
			fs.Int(f.Name, 0, "")
		case "int64":
			fs.Int64(f.Name, 0, "")
		case "bool":
			fs.Bool(f.Name, false, "")
		default:
			t.Fatalf("flag --%s has unsupported type %s", f.Name, f.Value.Type())
		}
		c := fs.Lookup(f.Name)
		if err := c.Value.Set(f.DefValue); err != nil {
			t.Fatal(err)
		}
		c.DefValue = f.DefValue
	}
	return fs
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dpull.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const precedenceConfig = `
platform: linux/arm64
mirror:
  endpoint: file.mirror.example
  path_template: /file/{repo}
download:
  min_split_size: 4M
  max_retries: 4
`

func TestConfigPrecedence(t *testing.T) {
	cases := []struct {
		key, flag, env string
		def, file      string
		envVal, cli    string
		fileWant       string
	}{
		{"platform", "platform", "DPULL_PLATFORM", "", "linux/arm64", "linux/arm/v7", "linux/amd64", "linux/arm64"},
		{"mirror.endpoint", "mirror", "DPULL_MIRROR_ENDPOINT", "", "file.mirror.example", "env.mirror.example", "cli.mirror.example", "file.mirror.example"},
		{"mirror.path_template", "mirror-path", "DPULL_MIRROR_PATH_TEMPLATE", "", "/file/{repo}", "/env/{repo}", "/cli/{repo}", "/file/{repo}"},
		{"download.min_split_size", "min-split-size", "DPULL_DOWNLOAD_MIN_SPLIT_SIZE", "20971520", "4M", "8M", "1024", "4194304"},
		{"download.max_retries", "max-retries", "DPULL_DOWNLOAD_MAX_RETRIES", "10", "4", "6", "2", "4"},
	}
	for _, c := range cases {
		t.Run(c.key, func(t *testing.T) {
			path := writeConfig(t, precedenceConfig)
			envWant := c.envVal
			if c.key == "download.min_split_size" {
				envWant = "8388608"
			}
			steps := []struct {
				name           string
				path, env, cli string
				want           string
			}{
				{"default", "", "", "", c.def},
				{"file", path, "", "", c.fileWant},
				{"env over file", path, c.envVal, "", envWant},
				{"flag over env and file", path, c.envVal, c.cli, c.cli},
			}
			for _, s := range steps {
				t.Run(s.name, func(t *testing.T) {
					if s.env != "" {
						t.Setenv(c.env, s.env)
					}
					fs := cloneConfigFlags(t)
					if s.cli != "" {
						if err := fs.Parse([]string{"--" + c.flag + "=" + s.cli}); err != nil {
							t.Fatal(err)
						}
					}
					if err := loadConfig(fs.Lookup, s.path); err != nil {
						t.Fatal(err)
					}
					if got := fs.Lookup(c.flag).Value.String(); got != s.want {
						t.Fatalf("--%s = %q, want %q", c.flag, got, s.want)
					}
				})
			}
		})
	}
}

// Resume rejects a --platform that differs from the task's, so a platform
// from the config file must not look like one passed on the command line.
func TestConfigDoesNotMarkFlagsChanged(t *testing.T) {
	fs := cloneConfigFlags(t)
	if err := loadConfig(fs.Lookup, writeConfig(t, precedenceConfig)); err != nil {
		t.Fatal(err)
	}
	if fs.Lookup("platform").Value.String() != "linux/arm64" {
		t.Fatal("config platform not applied")
	}
	if fs.Changed("platform") || fs.Changed("mirror") {
		t.Fatal("config values marked flags as changed")
	}
}

func TestConfigInvalidValue(t *testing.T) {
	fs := cloneConfigFlags(t)
	err := loadConfig(fs.Lookup, writeConfig(t, "download:\n  max_retries: many\n"))
	if err == nil {
		t.Fatal("want an error for a non-numeric max_retries")
	}
}

func TestConfigTemplateKeys(t *testing.T) {
	v := viper.New()
	v.SetConfigFile(writeConfig(t, configTemplate))
	if err := v.ReadInConfig(); err != nil {
		t.Fatal(err)
	}
	var got, want []string
	got = v.AllKeys()
	for _, k := range configKeys {
		want = append(want, k.key)
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("template keys %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("template keys %v, want %v", got, want)
		}
	}
}

// Loading the generated template must leave every setting at its default.
func TestConfigTemplateDefaults(t *testing.T) {
	fs := cloneConfigFlags(t)
	if err := loadConfig(fs.Lookup, writeConfig(t, configTemplate)); err != nil {
		t.Fatal(err)
	}
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Value.String() != f.DefValue {
			t.Errorf("template sets --%s to %q, default is %q", f.Name, f.Value.String(), f.DefValue)
		}
	})
}

func TestFindConfigFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())

	if p, err := findConfigFile(""); err != nil || p != "" {
		t.Fatalf("no config: got %q, %v", p, err)
	}

	homeCfg := filepath.Join(home, ".dpull", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(homeCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeCfg, []byte("platform: linux/arm64\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, _ := findConfigFile(""); p != homeCfg {
		t.Fatalf("got %q, want %q (the file config init writes)", p, homeCfg)
	}

	if err := os.WriteFile("dpull.yaml", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if p, _ := findConfigFile(""); p != "dpull.yaml" {
		t.Fatalf("got %q, want ./dpull.yaml first", p)
	}

	if _, err := findConfigFile(filepath.Join(home, "missing.yaml")); err == nil {
		t.Fatal("want an error for a missing --config file")
	}
}
