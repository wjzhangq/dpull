package diskspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	mb = int64(1) << 20
	gb = int64(1) << 30
)

func TestMargin(t *testing.T) {
	cases := []struct{ n, want int64 }{
		{0, 0},
		{1, 512 * mb},
		{10 * gb, 512 * mb},
		{20 * gb, gb},
	}
	for _, c := range cases {
		if got := Margin(c.n); got != c.want {
			t.Errorf("Margin(%d) = %d, want %d", c.n, got, c.want)
		}
	}
}

func TestArtifactBytes(t *testing.T) {
	cases := []struct {
		out  Output
		same bool
		want int64
	}{
		{OutputCopy, true, 100},
		{OutputCopy, false, 100},
		{OutputLink, true, 0},
		{OutputLink, false, 100},
		{OutputNone, true, 0},
		{OutputNone, false, 0},
	}
	for _, c := range cases {
		if got := ArtifactBytes(c.out, 100, c.same); got != c.want {
			t.Errorf("ArtifactBytes(%v, same=%v) = %d, want %d", c.out, c.same, got, c.want)
		}
	}
}

func TestComputeSameDiskTar(t *testing.T) {
	req := Request{Total: 4 * gb, Downloaded: gb, Largest: gb, Output: OutputCopy}
	plan := Compute(req, Disk{"/c", 100 * gb}, Disk{"/o", 100 * gb}, true)
	want := 3*gb + 4*gb + 512*mb
	if len(plan.Disks) != 1 || plan.Disks[0].Need != want || plan.LowSpace {
		t.Fatalf("plan = %+v, want one disk needing %d", plan, want)
	}
	if plan.Err() != nil {
		t.Fatalf("Err = %v", plan.Err())
	}
}

func TestComputeCrossDiskChecksEach(t *testing.T) {
	req := Request{Total: 4 * gb, Downloaded: gb, Output: OutputCopy}
	plan := Compute(req, Disk{"/c", 100 * gb}, Disk{"/o", 4 * gb}, false)
	if len(plan.Disks) != 2 {
		t.Fatalf("disks = %+v", plan.Disks)
	}
	if got := plan.Disks[0].Need; got != 3*gb+512*mb {
		t.Errorf("cache need = %d", got)
	}
	if got := plan.Disks[1].Need; got != 4*gb+512*mb {
		t.Errorf("output need = %d", got)
	}
	var short *ShortError
	if err := plan.Err(); !errors.As(err, &short) || short.Path != "/o" {
		t.Fatalf("Err = %v, want output disk short", err)
	}
	if !strings.Contains(plan.Err().Error(), "need 4.5GiB, 4GiB available") {
		t.Errorf("message = %q", plan.Err())
	}
}

func TestComputeOCIDirSameDiskCostsNoArtifact(t *testing.T) {
	req := Request{Total: 4 * gb, Output: OutputLink}
	plan := Compute(req, Disk{"/c", 5 * gb}, Disk{"/o", 5 * gb}, true)
	if len(plan.Disks) != 1 || plan.Disks[0].Need != 4*gb+512*mb || plan.Err() != nil {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestComputeOCIDirOtherDiskNeedsCopy(t *testing.T) {
	req := Request{Total: 4 * gb, Output: OutputLink}
	plan := Compute(req, Disk{"/c", 5 * gb}, Disk{"/o", 3 * gb}, false)
	if len(plan.Disks) != 2 || plan.Disks[1].Need != 4*gb+512*mb || plan.Err() == nil {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestComputePushOnly(t *testing.T) {
	req := Request{Total: 4 * gb, Output: OutputNone}
	for _, same := range []bool{true, false} {
		plan := Compute(req, Disk{"/c", 5 * gb}, Disk{}, same)
		if len(plan.Disks) != 1 || plan.Disks[0].Need != 4*gb+512*mb || plan.LowSpace {
			t.Fatalf("same=%v plan = %+v", same, plan)
		}
	}
}

func TestComputeNothingLeftToDownload(t *testing.T) {
	req := Request{Total: 4 * gb, Downloaded: 4 * gb, Output: OutputNone}
	plan := Compute(req, Disk{"/c", 0}, Disk{}, true)
	if plan.Disks[0].Need != 0 || plan.Err() != nil {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestComputeLowSpaceMode(t *testing.T) {
	req := Request{Total: 4 * gb, Largest: gb, Output: OutputCopy}
	// Full need is 8.5 GiB; deleting as the tar is written needs 5.5 GiB.
	plan := Compute(req, Disk{"/c", 6 * gb}, Disk{"/o", 6 * gb}, true)
	if !plan.LowSpace || plan.Disks[0].Need != 5*gb+512*mb || plan.Err() != nil {
		t.Fatalf("plan = %+v", plan)
	}

	req.KeepCache = true
	plan = Compute(req, Disk{"/c", 6 * gb}, Disk{"/o", 6 * gb}, true)
	if plan.LowSpace || plan.Err() == nil {
		t.Fatalf("keep-cache plan = %+v, want short", plan)
	}

	req.KeepCache = false
	plan = Compute(req, Disk{"/c", 5 * gb}, Disk{"/o", 5 * gb}, true)
	if plan.LowSpace || plan.Err() == nil {
		t.Fatalf("too-small plan = %+v, want short", plan)
	}
}

func TestComputeLowSpaceNeedsTarOnSameDisk(t *testing.T) {
	req := Request{Total: 4 * gb, Largest: gb, Output: OutputLink}
	plan := Compute(req, Disk{"/c", 5 * gb}, Disk{"/o", 5 * gb}, false)
	if plan.LowSpace {
		t.Fatalf("plan = %+v, low-space mode only applies to a tar", plan)
	}
}

func TestParseSize(t *testing.T) {
	cases := map[string]int64{"": 0, "0": 0, "100G": 100 * gb, "512MiB": 512 * mb, "1k": 1024}
	for in, want := range cases {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := ParseSize("lots"); err == nil {
		t.Error("ParseSize(lots) succeeded")
	}
}

type fakeCache struct {
	used      int64
	evictable int64
	asked     int64
	protect   []string
}

func (f *fakeCache) CacheUsage() (int64, error) { return f.used, nil }

func (f *fakeCache) Evict(need int64, protect []string) (int64, error) {
	f.asked, f.protect = need, protect
	freed := need
	if freed > f.evictable {
		freed = f.evictable
	}
	f.used -= freed
	return freed, nil
}

func TestFitCacheUnderLimit(t *testing.T) {
	c := &fakeCache{used: 2 * gb, evictable: 2 * gb}
	if freed, err := FitCache(c, 10*gb, 3*gb, nil); freed != 0 || err != nil || c.asked != 0 {
		t.Fatalf("freed=%d err=%v asked=%d", freed, err, c.asked)
	}
}

func TestFitCacheNoLimit(t *testing.T) {
	c := &fakeCache{used: 20 * gb}
	if _, err := FitCache(c, 0, 3*gb, nil); err != nil || c.asked != 0 {
		t.Fatalf("err=%v asked=%d", err, c.asked)
	}
}

func TestFitCacheEvictsOverflow(t *testing.T) {
	c := &fakeCache{used: 8 * gb, evictable: 5 * gb}
	freed, err := FitCache(c, 10*gb, 3*gb, []string{"sha256:a"})
	if err != nil || freed != gb || c.asked != gb || len(c.protect) != 1 {
		t.Fatalf("freed=%d err=%v asked=%d protect=%v", freed, err, c.asked, c.protect)
	}
}

func TestFitCacheStillOver(t *testing.T) {
	c := &fakeCache{used: 8 * gb, evictable: 512 * mb}
	_, err := FitCache(c, 10*gb, 3*gb, nil)
	if err == nil || !strings.Contains(err.Error(), "cache.max_size is 10GiB") {
		t.Fatalf("err = %v", err)
	}
}

func TestFreeAndSameDeviceOnMissingPath(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "a", "b", "out.tar")
	n, err := Free(missing)
	if err != nil || n <= 0 {
		t.Fatalf("Free = %d, %v", n, err)
	}
	same, err := SameDevice(dir, missing)
	if err != nil || !same {
		t.Fatalf("SameDevice = %v, %v", same, err)
	}
}

func TestIsNoSpace(t *testing.T) {
	err := &os.PathError{Op: "write", Path: "x", Err: errNoSpace}
	if !IsNoSpace(err) {
		t.Fatal("ENOSPC not detected")
	}
	if IsNoSpace(errors.New("boom")) || IsNoSpace(nil) {
		t.Fatal("false positive")
	}
}
