// Package diskspace checks free disk space before a download and caps the
// blob cache at a configured size.
package diskspace

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/docker/go-units"
)

// Free returns the bytes available to this user on the file system holding
// path. A path that does not exist yet is measured at its nearest existing
// parent, so an output directory can be checked before it is created.
func Free(path string) (int64, error) {
	dir, err := existingAncestor(path)
	if err != nil {
		return 0, err
	}
	return free(dir)
}

// SameDevice reports whether a and b live on the same file system, where a
// rename or hard link between them costs no space. Paths that do not exist
// yet are compared at their nearest existing parents.
func SameDevice(a, b string) (bool, error) {
	da, err := existingAncestor(a)
	if err != nil {
		return false, err
	}
	db, err := existingAncestor(b)
	if err != nil {
		return false, err
	}
	return sameDevice(da, db)
}

// IsNoSpace reports a write that failed because the disk is full (ENOSPC,
// or ERROR_DISK_FULL on Windows).
func IsNoSpace(err error) bool {
	return err != nil && isNoSpace(err)
}

func existingAncestor(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(abs); err == nil {
			return abs, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", fmt.Errorf("no existing parent of %s", path)
		}
		abs = parent
	}
}

// Size formats bytes in the 1024-based units that ParseSize reads.
func Size(n int64) string {
	return units.BytesSize(float64(n))
}
