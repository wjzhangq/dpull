package push

import "testing"

func TestParseTarget(t *testing.T) {
	cases := []struct {
		target, sourceTag, want string
		wantErr                 bool
	}{
		{"harbor.local/proj/nginx:1.27", "latest", "harbor.local/proj/nginx:1.27", false},
		{"harbor.local/proj/nginx", "1.27", "harbor.local/proj/nginx:1.27", false},
		{"harbor.local:8443/proj/nginx", "1.27", "harbor.local:8443/proj/nginx:1.27", false},
		{"harbor.local:8443/proj/nginx:v2", "1.27", "harbor.local:8443/proj/nginx:v2", false},
		{"harbor.local/proj/nginx", "", "", true},
		{"harbor.local/proj/nginx@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "1.27", "", true},
	}
	for _, c := range cases {
		got, err := ParseTarget(c.target, c.sourceTag, false)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseTarget(%q, %q) = %s, want error", c.target, c.sourceTag, got)
			}
			continue
		}
		if err != nil || got.String() != c.want {
			t.Errorf("ParseTarget(%q, %q) = %s, %v; want %s", c.target, c.sourceTag, got, err, c.want)
		}
	}
}

func TestParseTargetPlainHTTP(t *testing.T) {
	tag, err := ParseTarget("harbor.local/proj/nginx:1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if s := tag.Scheme(); s != "http" {
		t.Fatalf("scheme %s, want http", s)
	}
}
