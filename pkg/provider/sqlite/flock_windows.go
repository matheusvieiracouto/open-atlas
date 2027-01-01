//go:build windows

package sqlite

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
)

type osFileLock struct {
	f *os.File
}

// acquireOSLock acquires an exclusive Windows LockFileEx on lockPath.
// Contract for timeout (G1.3 Item 5):
// - timeout < 0: error
// - timeout == 0: immediate non-blocking single attempt (never waits forever)
// - timeout > 0: poll until deadline or ctx cancellation.
func acquireOSLock(ctx context.Context, lockPath string, timeout time.Duration) (*osFileLock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if timeout < 0 {
		return nil, fmt.Errorf("sqlite: invalid negative lock timeout %v", timeout)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open lockfile %q: %w", lockPath, err)
	}
	deadline := time.Now().Add(timeout)
	var ol syscall.Overlapped
	for {
		r1, _, _ := procLockFileEx.Call(
			f.Fd(),
			uintptr(lockfileExclusiveLock|lockfileFailImmediately),
			0,
			1,
			0,
			uintptr(unsafe.Pointer(&ol)),
		)
		if r1 != 0 {
			return &osFileLock{f: f}, nil
		}
		if timeout == 0 || time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("sqlite: lock timeout after %v on %q", timeout, lockPath)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func (l *osFileLock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	var ol syscall.Overlapped
	r1, _, err := procUnlockFileEx.Call(l.f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	errClose := l.f.Close()
	l.f = nil
	if r1 == 0 {
		return err
	}
	return errClose
}
