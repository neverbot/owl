//go:build !linux

package host

import "errors"

// errStatfsUnsupported is returned by the non-Linux statfs stubs.
var errStatfsUnsupported = errors.New("statfs: only supported on Linux")

// sysStatfs is unsupported outside Linux.
func sysStatfs(string) (fsStats, error) { return fsStats{}, errStatfsUnsupported }

// sysDevOf is unsupported outside Linux.
func sysDevOf(string) (string, error) { return "", errStatfsUnsupported }
