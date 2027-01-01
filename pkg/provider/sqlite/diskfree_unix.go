//go:build !windows

package sqlite

import (
	"fmt"
	"syscall"
)

func availableDiskSpace(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("sqlite: statfs %q: %w", dir, err)
	}
	if st.Bsize <= 0 {
		return 0, fmt.Errorf("sqlite: invalid filesystem block size %d for %q", st.Bsize, dir)
	}
	return st.Bavail * uint64(st.Bsize), nil
}
