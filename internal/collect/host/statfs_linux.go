//go:build linux

package host

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// sysStatfs returns the space and inode figures of the filesystem
// containing path.
func sysStatfs(path string) (fsStats, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return fsStats{}, err
	}
	bs := float64(st.Frsize)
	if bs == 0 {
		bs = float64(st.Bsize)
	}
	return fsStats{
		Size:      float64(st.Blocks) * bs,
		Free:      float64(st.Bfree) * bs,
		Avail:     float64(st.Bavail) * bs,
		Files:     float64(st.Files),
		FilesFree: float64(st.Ffree),
		ReadOnly:  st.Flags&unix.ST_RDONLY != 0,
	}, nil
}

// sysDevOf returns the "major:minor" device id of the filesystem
// holding path, in mountinfo's format.
func sysDevOf(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", err
	}
	dev := uint64(st.Dev) //nolint:unconvert // Dev is uint32 on some arches
	return fmt.Sprintf("%d:%d", unix.Major(dev), unix.Minor(dev)), nil
}
