//go:build windows

package sqlite

import (
	"fmt"
	"syscall"
	"unsafe"
)

func availableDiskSpace(dir string) (uint64, error) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceEx := kernel32.NewProc("GetDiskFreeSpaceExW")
	ptr, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, fmt.Errorf("sqlite: utf16 path %q: %w", dir, err)
	}
	var freeBytesAvailable uint64
	r1, _, callErr := getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		0,
		0,
	)
	if r1 == 0 {
		return 0, fmt.Errorf("sqlite: GetDiskFreeSpaceExW %q: %w", dir, callErr)
	}
	return freeBytesAvailable, nil
}
