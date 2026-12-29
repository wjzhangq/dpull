package main

import (
	"fmt"
	"runtime"
	"testing"
)

func TestSelectPlatformsKeepsSinglePlatformTaskID(t *testing.T) {
	canonical := "nginx:1.27"
	for _, flag := range []string{"linux/amd64", "linux/arm/v7"} {
		sel := selectPlatforms(flag, false)
		if sel.multi() {
			t.Fatalf("%s: multi", flag)
		}
		if got, want := generateTaskID(canonical, sel.key()), generateTaskID(canonical, flag); got != want {
			t.Fatalf("%s: task id %s, older builds used %s", flag, got, want)
		}
	}
	host := fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)
	if sel := selectPlatforms("", false); sel.key() != host || sel.first() != host {
		t.Fatalf("empty flag = %+v, want host %s", sel, host)
	}
}

func TestSelectPlatformsSortsAndDedups(t *testing.T) {
	a := selectPlatforms("linux/arm64, linux/amd64,linux/arm64", false)
	b := selectPlatforms("linux/amd64,linux/arm64", false)
	if !a.multi() || a.key() != "linux/amd64,linux/arm64" || a.first() != "linux/amd64" {
		t.Fatalf("selection = %+v", a)
	}
	if generateTaskID("x", a.key()) != generateTaskID("x", b.key()) {
		t.Fatal("platform order changed the task id")
	}
	all := selectPlatforms("linux/amd64", true)
	if !all.multi() || all.key() != allPlatformsKey || all.first() != allPlatformsKey {
		t.Fatalf("all = %+v", all)
	}
}

func TestEffectiveFormat(t *testing.T) {
	single := selectPlatforms("linux/amd64", false)
	multi := selectPlatforms("linux/amd64,linux/arm64", false)
	cases := []struct {
		format string
		sel    platformSelection
		want   string
	}{
		{"docker", single, "docker"},
		{"", single, "docker"},
		{"oci", single, "oci"},
		{"docker", multi, "oci"},
		{"docker", selectPlatforms("", true), "oci"},
	}
	for _, c := range cases {
		got, err := effectiveFormat(c.format, c.sel, false)
		if err != nil || got != c.want {
			t.Errorf("effectiveFormat(%q, %s) = %q, %v; want %q", c.format, c.sel.key(), got, err, c.want)
		}
	}
	if _, err := effectiveFormat("tarball", single, false); err == nil {
		t.Error("unknown format accepted")
	}
}
