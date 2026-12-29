package archive

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/wjzhangq/dpull/internal/registry"
)

func TestNormalizeRepoTag(t *testing.T) {
	tests := []struct {
		name      string
		canonical string
		want      string
	}{
		{
			name:      "docker hub official image",
			canonical: "docker.io/library/nginx:1.27",
			want:      "nginx:1.27",
		},
		{
			name:      "docker hub user image",
			canonical: "docker.io/lmsysorg/sglang:v1",
			want:      "lmsysorg/sglang:v1",
		},
		{
			name:      "ghcr unchanged",
			canonical: "ghcr.io/foo/bar:v1",
			want:      "ghcr.io/foo/bar:v1",
		},
		{
			name:      "digest only returns empty",
			canonical: "docker.io/library/nginx@sha256:abcdef",
			want:      "",
		},
		{
			name:      "tag and digest strips digest",
			canonical: "docker.io/library/nginx:1.27@sha256:abcdef",
			want:      "nginx:1.27",
		},
		{
			name:      "no registry assumes docker.io",
			canonical: "nginx:1.27",
			want:      "nginx:1.27",
		},
		{
			name:      "custom registry with port",
			canonical: "registry.example.com:5000/myapp:v2",
			want:      "registry.example.com:5000/myapp:v2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeRepoTag(tt.canonical)
			if got != tt.want {
				t.Errorf("normalizeRepoTag(%q) = %q, want %q", tt.canonical, got, tt.want)
			}
		})
	}
}

func TestStripAlgo(t *testing.T) {
	tests := []struct {
		digest string
		want   string
	}{
		{"sha256:abcdef123456", "abcdef123456"},
		{"sha512:xyz", "xyz"},
		{"nocolon", "nocolon"},
	}

	for _, tt := range tests {
		got := stripAlgo(tt.digest)
		if got != tt.want {
			t.Errorf("stripAlgo(%q) = %q, want %q", tt.digest, got, tt.want)
		}
	}
}

func TestGenerateOutputPath(t *testing.T) {
	tests := []struct {
		name      string
		canonical string
		platform  string
		want      string
	}{
		{
			name:      "docker hub official",
			canonical: "docker.io/library/nginx:1.27",
			platform:  "linux/amd64",
			want:      "nginx_1.27.tar",
		},
		{
			name:      "arm64 platform suffix",
			canonical: "docker.io/library/nginx:1.27",
			platform:  "linux/arm64",
			want:      "nginx_1.27_arm64.tar",
		},
		{
			name:      "digest only",
			canonical: "nginx@sha256:abcdef",
			platform:  "",
			want:      "nginx.tar",
		},
		{
			name:      "nested namespace",
			canonical: "ghcr.io/org/team/app:v2.1",
			platform:  "linux/amd64",
			want:      "app_v2.1.tar",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GenerateOutputPath(tt.canonical, tt.platform)
			if got != tt.want {
				t.Errorf("GenerateOutputPath(%q, %q) = %q, want %q",
					tt.canonical, tt.platform, got, tt.want)
			}
		})
	}
}

func TestAssembleTarFuncCallsAfterLayerInOrder(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cfg := write("config", "{}")
	paths := []string{write("a", "layer a"), write("b", "layer b")}
	manifest := &registry.Manifest{
		Config: registry.Descriptor{Digest: "sha256:cfg"},
		Layers: []registry.Descriptor{{Digest: "sha256:a"}, {Digest: "sha256:b"}},
	}
	var seen []int
	out := filepath.Join(dir, "out.tar")
	err := AssembleTarFunc(manifest, cfg, paths, "example.com/x:1", out, func(i int) error {
		seen = append(seen, i)
		// The tar has copied the layer, so its source can go.
		return os.Remove(paths[i])
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != 0 || seen[1] != 1 {
		t.Fatalf("afterLayer calls = %v", seen)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
	if len(names) != 4 {
		t.Fatalf("tar entries = %v", names)
	}
}
