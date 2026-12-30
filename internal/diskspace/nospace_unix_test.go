//go:build !windows

package diskspace

import "syscall"

var errNoSpace error = syscall.ENOSPC
