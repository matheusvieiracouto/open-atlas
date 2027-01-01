//go:build windows

package sqlite

import (
	"fmt"
	"syscall"
)

func fileIdentity(abs string) (string, error) {
	vol, idx, err := windowsFileID(abs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("file:%s:vol:%d:idx:%d", abs, vol, idx), nil
}

// fileLockKey derives a path-independent lockfile name from (volumeSerial, fileIndex)
// so hardlinks and symlinks in different directories share the same lockfile (G1.3 Item 5).
func fileLockKey(abs string) (string, error) {
	vol, idx, err := windowsFileID(abs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("stratum-sqlite-vol-%d-idx-%d.lock", vol, idx), nil
}

func windowsFileID(abs string) (uint32, uint64, error) {
	p, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		return 0, 0, fmt.Errorf("sqlite: invalid UTF-16 path %q: %w", abs, err)
	}
	h, err := syscall.CreateFile(
		p,
		0, // metadata only
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return 0, 0, fmt.Errorf("sqlite: open %q for file identity: %w", abs, err)
	}
	defer syscall.CloseHandle(h)

	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		return 0, 0, fmt.Errorf("sqlite: GetFileInformationByHandle %q: %w", abs, err)
	}
	fileIndex := (uint64(fi.FileIndexHigh) << 32) | uint64(fi.FileIndexLow)
	return fi.VolumeSerialNumber, fileIndex, nil
}

// fileLinkCount returns the number of hard links (NumberOfLinks) to the file (Parte A6).
func fileLinkCount(abs string) (uint64, error) {
	p, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		return 0, fmt.Errorf("sqlite: invalid UTF-16 path %q: %w", abs, err)
	}
	h, err := syscall.CreateFile(
		p,
		0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return 0, fmt.Errorf("sqlite: open %q for link count: %w", abs, err)
	}
	defer syscall.CloseHandle(h)

	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		return 0, fmt.Errorf("sqlite: GetFileInformationByHandle %q: %w", abs, err)
	}
	return uint64(fi.NumberOfLinks), nil
}
