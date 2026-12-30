package model

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/wjzhangq/dpull/internal/store"
)

func TestLoadOrCreateRecordsOutputAndFilters(t *testing.T) {
	st, err := store.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshot{
		Endpoint: Endpoint{Kind: KindHF, ID: "acme/tiny", Revision: "main", Host: HostHFMirror},
		Files:    []File{{Path: "config.json", Size: 2}},
		Output:   "tiny",
		Includes: []string{"*.json"},
		Excludes: []string{"*.bin"},
	}
	task, path, err := loadOrCreate(st, snap, false)
	if err != nil {
		t.Fatal(err)
	}
	wantOut, _ := filepath.Abs("tiny")
	saved, err := store.LoadTask(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []*store.TaskState{task, saved} {
		if got.Output != wantOut {
			t.Errorf("Output = %q, want %q", got.Output, wantOut)
		}
		if !reflect.DeepEqual(got.Includes, snap.Includes) || !reflect.DeepEqual(got.Excludes, snap.Excludes) {
			t.Errorf("filters = %v / %v", got.Includes, got.Excludes)
		}
		if !got.IsModel() {
			t.Errorf("Platform = %q, want model task", got.Platform)
		}
	}

	// A task written before these fields existed gets them on its next run.
	saved.Output, saved.Includes, saved.Excludes = "", nil, nil
	if err := saved.Save(path); err != nil {
		t.Fatal(err)
	}
	snap.Output = filepath.Join(t.TempDir(), "elsewhere")
	if _, _, err := loadOrCreate(st, snap, false); err != nil {
		t.Fatal(err)
	}
	resumed, err := store.LoadTask(path)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Output != snap.Output || len(resumed.Includes) != 1 || len(resumed.Excludes) != 1 {
		t.Errorf("resumed task = %q %v %v", resumed.Output, resumed.Includes, resumed.Excludes)
	}
}

func TestDisplayName(t *testing.T) {
	cases := map[string]string{
		"hf://Qwen/Qwen2.5-7B@main":   "Qwen/Qwen2.5-7B@main",
		"ms://Qwen/Qwen2.5-7B@master": "ms:Qwen/Qwen2.5-7B@master",
		"other":                       "other",
	}
	for in, want := range cases {
		if got := DisplayName(in); got != want {
			t.Errorf("DisplayName(%q) = %q, want %q", in, got, want)
		}
	}
}
