//go:build !windows

package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

type osFileLock struct {
	f *os.File
}

// acquireOSLock acquires an exclusive OS flock on lockPath.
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
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open lockfile %q: %w", lockPath, err)
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &osFileLock{f: f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, fmt.Errorf("sqlite: flock %q: %w", lockPath, err)
		}
		if timeout == 0 || time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("sqlite: lock timeout after %v on %q", timeout, lockPath)
		}
		timer := time.NewTimer(15 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = f.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// Release unlocks the OS flock WITHOUT unlinking the lockfile (unlinking breaks mutual exclusion).
func (l *osFileLock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	err1 := syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	err2 := l.f.Close()
	l.f = nil
	if err1 != nil {
		return err1
	}
	return err2
}
