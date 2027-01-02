package libsql

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"stratum/pkg/provider"
)

var errLockHeld = errors.New("libsql: remote lease lock is held by another owner")

const (
	LockTableName      = "stratum_schema_locks"
	defaultLeaseTTL    = 60 * time.Second
	lockPollInterval   = 100 * time.Millisecond
	createLockTableSQL = `CREATE TABLE IF NOT EXISTS stratum_schema_locks (
	lock_name TEXT NOT NULL PRIMARY KEY,
	owner_id TEXT NOT NULL,
	acquired_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
)`
)

func generateOwnerID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("owner-%d", time.Now().UnixNano())
	}
	return "stratum-" + hex.EncodeToString(b[:])
}

// Acquire takes a remote logical lease lock in stratum_schema_locks (LIB-04).
// Contract (pkg/provider/provider.go):
//   - timeout < 0 returns an error;
//   - timeout == 0 performs a single immediate non-blocking attempt;
//   - timeout > 0 polls until acquired, timeout expires, or ctx is canceled.
func (s *session) Acquire(ctx context.Context, name string, timeout time.Duration) (provider.UnlockFunc, error) {
	if timeout < 0 {
		return nil, fmt.Errorf("libsql: lock timeout must be >= 0 (got %s)", timeout)
	}
	if strings.TrimSpace(name) == "" {
		name = "stratum_default"
	}
	if err := s.beginWriteOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	if _, err := s.transport.Execute(ctx, createLockTableSQL); err != nil {
		return nil, fmt.Errorf("libsql: ensure lock table: %w", err)
	}

	leaseTTL := s.leaseTTL
	if leaseTTL <= 0 {
		leaseTTL = defaultLeaseTTL
	}
	ownerID := s.ownerID + "-" + generateOwnerID()
	deadline := time.Now().Add(timeout)

	for {
		nowMS := time.Now().UTC().UnixMilli()
		expMS := time.Now().UTC().Add(leaseTTL).UnixMilli()

		acquired, err := s.tryAcquireLease(ctx, name, ownerID, nowMS, expMS)
		if err != nil {
			return nil, err
		}
		if acquired {
			renewInterval := leaseTTL / 3
			if renewInterval < 50*time.Millisecond {
				renewInterval = 50 * time.Millisecond
			}
			hbCtx, hbCancel := context.WithCancel(ctx)
			var hbWg sync.WaitGroup
			hbWg.Add(1)
			go func() {
				defer hbWg.Done()
				ticker := time.NewTicker(renewInterval)
				defer ticker.Stop()
				for {
					select {
					case <-hbCtx.Done():
						return
					case <-s.closeCh:
						return
					case <-ticker.C:
						if err := s.beginOp(); err != nil {
							return
						}
						newExpMS := time.Now().UTC().Add(leaseTTL).UnixMilli()
						rCtx, rCancel := context.WithTimeout(hbCtx, renewInterval)
						_, _ = s.transport.Execute(rCtx,
							`UPDATE stratum_schema_locks SET expires_at = ? WHERE lock_name = ? AND owner_id = ?`,
							newExpMS, name, ownerID,
						)
						rCancel()
						s.endOp()
					}
				}
			}()

			var unlockOnce sync.Once
			var unlockErr error
			unlock := func(uCtx context.Context) error {
				unlockOnce.Do(func() {
					hbCancel()
					hbWg.Wait()
					if err := s.beginOp(); err != nil {
						unlockErr = err
						return
					}
					defer s.endOp()
					relCtx, cancel := context.WithTimeout(context.WithoutCancel(uCtx), 5*time.Second)
					defer cancel()
					_, unlockErr = s.transport.Execute(relCtx,
						`DELETE FROM stratum_schema_locks WHERE lock_name = ? AND owner_id = ?`,
						name, ownerID,
					)
				})
				return unlockErr
			}
			return unlock, nil
		}

		if timeout == 0 || time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: %q", errLockHeld, name)
		}
		timer := time.NewTimer(lockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *session) tryAcquireLease(ctx context.Context, name, ownerID string, nowMS, expMS int64) (bool, error) {
	// Atomic conditional takeover packed into a single Hrana batch (1 RTT instead of 6-7):
	// 0) BEGIN IMMEDIATE
	// 1) Delete expired lease for lock_name (expires_at <= nowMS)
	// 2) INSERT OR IGNORE our lease row
	// 3) Verify our owner_id owns the lock row
	// 4) COMMIT
	stBegin, err := buildStmt("BEGIN IMMEDIATE")
	if err != nil {
		return false, fmt.Errorf("libsql: build begin lock stmt: %w", err)
	}
	stDel, err := buildStmt(`DELETE FROM stratum_schema_locks WHERE lock_name = ? AND expires_at <= ?`, name, nowMS)
	if err != nil {
		return false, fmt.Errorf("libsql: build prune lease stmt: %w", err)
	}
	stIns, err := buildStmt(`INSERT OR IGNORE INTO stratum_schema_locks (lock_name, owner_id, acquired_at, expires_at) VALUES (?, ?, ?, ?)`, name, ownerID, nowMS, expMS)
	if err != nil {
		return false, fmt.Errorf("libsql: build insert lease stmt: %w", err)
	}
	stSel, err := buildStmt(`SELECT owner_id FROM stratum_schema_locks WHERE lock_name = ?`, name)
	if err != nil {
		return false, fmt.Errorf("libsql: build verify lease stmt: %w", err)
	}
	stCommit, err := buildStmt("COMMIT")
	if err != nil {
		return false, fmt.Errorf("libsql: build commit lock stmt: %w", err)
	}

	br, err := s.transport.ExecuteBatch(ctx, []Stmt{stBegin, stDel, stIns, stSel, stCommit})
	if err != nil {
		if errors.Is(err, provider.ErrAmbiguousStep) {
			// Best-effort cleanup of any lease we may have committed before the network dropped.
			clCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_, _ = s.transport.Execute(clCtx, `DELETE FROM stratum_schema_locks WHERE lock_name = ? AND owner_id = ?`, name, ownerID)
		}
		return false, fmt.Errorf("libsql: acquire lock batch: %w", err)
	}
	if br == nil || len(br.StepResults) <= 3 || br.StepResults[3] == nil {
		return false, nil
	}
	res := br.StepResults[3]
	if len(res.Rows) == 0 || len(res.Rows[0]) == 0 {
		return false, nil
	}
	v, err := res.Rows[0][0].GoValue()
	if err != nil {
		return false, err
	}
	gotOwner, _ := v.(string)
	return gotOwner == ownerID, nil
}

// ProbeActiveLock implements provider.Locker.ProbeActiveLock using a non-blocking
// lease acquisition on a probe-keyed lock name.
func (s *session) ProbeActiveLock(ctx context.Context, key int64) (bool, provider.UnlockFunc, error) {
	lockName := fmt.Sprintf("probe_%d", key)
	unlock, err := s.Acquire(ctx, lockName, 0)
	if err != nil {
		if errors.Is(err, errLockHeld) {
			return false, nil, nil
		}
		return false, nil, err
	}
	return true, unlock, nil
}
