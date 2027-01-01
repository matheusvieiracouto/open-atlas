//go:build !windows

package sqlite

import (
	"fmt"
	"os"
	"syscall"
)

func fileIdentity(abs string) (string, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("sqlite: stat %q for file identity: %w", abs, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("sqlite: unavailable Unix Stat_t for %q", abs)
	}
	return fmt.Sprintf("file:%s:dev:%d:ino:%d", abs, st.Dev, st.Ino), nil
}

// fileLockKey derives a path-independent lockfile name from (dev, ino) so
// hardlinks and symlinks in different directories always share the same lockfile (G1.3 Item 5).
func fileLockKey(abs string) (string, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("sqlite: stat %q for lock key: %w", abs, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("sqlite: unavailable Unix Stat_t for lock key %q", abs)
	}
	return fmt.Sprintf("stratum-sqlite-dev-%d-ino-%d.lock", st.Dev, st.Ino), nil
}

// fileLinkCount returns the number of hard links (st_nlink) to the file (Parte A6).
func fileLinkCount(abs string) (uint64, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return 0, fmt.Errorf("sqlite: stat %q for link count: %w", abs, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("sqlite: unavailable Unix Stat_t for link count %q", abs)
	}
	return uint64(st.Nlink), nil
}
