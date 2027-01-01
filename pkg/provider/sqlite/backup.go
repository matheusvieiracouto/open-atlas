package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	moderncsqlite "modernc.org/sqlite"

	"stratum/pkg/provider"
)

// DefaultBackupSpaceMultiplier enforces >= 3.5x free disk space before VACUUM INTO (SQL-07, REQ-BAK-001).
const DefaultBackupSpaceMultiplier = 3.5

// BackupOptions configures SQLite VACUUM INTO backup behavior.
type BackupOptions struct {
	// SpaceMultiplier overrides the default 3.5x free-space safety multiplier when > 0.
	SpaceMultiplier float64
	// NoBackup skips creating a backup (explicit opt-out via --no-backup).
	NoBackup bool
}

// BackupVacuumInto creates a consistent local SQLite backup at destPath by:
//  1. Verifying destPath does not target the source DB (-wal/-shm) and does not already exist.
//  2. Verifying available disk space is >= SpaceMultiplier (default 3.5x) of DB + WAL size.
//  3. Acquiring exclusive session lock + BEGIN IMMEDIATE on Conn1 (migConn) to freeze concurrent writers.
//  4. Executing parameterized `VACUUM INTO ?` on Conn2 (auxConn — internal provider queries only, no AuthAttach)
//     into a unique temporary file in destDir, verifying via PRAGMA quick_check, and linking atomically to destPath
//     so a pre-existing destPath is never overwritten or deleted on error.
func BackupVacuumInto(ctx context.Context, sess provider.Session, destPath string, opts BackupOptions) (outPath string, retErr error) {
	if opts.NoBackup {
		return "", nil
	}
	s, ok := sess.(*session)
	if !ok {
		return "", fmt.Errorf("sqlite: BackupVacuumInto requires a local sqlite session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.migConn == nil || s.auxConn == nil {
		return "", provider.ErrSessionClosed
	}
	if s.isMemory {
		return "", fmt.Errorf("sqlite: VACUUM INTO backup is not supported for in-memory databases")
	}
	if strings.TrimSpace(destPath) == "" {
		return "", fmt.Errorf("sqlite: backup destination path is required")
	}

	// Calculate source DB footprint (main file + optional WAL) and reject self-targeting paths.
	dbPath, decErr := decodeSQLiteFileURIPath(s.filePath)
	if decErr != nil {
		return "", fmt.Errorf("sqlite: decode source database URI %q: %w", s.filePath, decErr)
	}
	absDB, err := filepath.Abs(dbPath)
	if err != nil {
		return "", fmt.Errorf("sqlite: resolve source database path %q: %w", dbPath, err)
	}
	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return "", fmt.Errorf("sqlite: resolve backup destination path %q: %w", destPath, err)
	}
	if realDB, rErr := filepath.EvalSymlinks(absDB); rErr == nil {
		absDB = realDB
	}
	// Reject symlinks (including dangling symlinks) at absDest immediately.
	var destExists bool
	if fi, lErr := os.Lstat(absDest); lErr == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("sqlite: backup destination %q is a symlink (refusing to follow/overwrite)", destPath)
		}
		destExists = true
	}
	// Resolve symlinks on destination parent directory to prevent symlinked parent targeting active DB.
	resolvedDest := absDest
	if realDestDir, rErr := filepath.EvalSymlinks(filepath.Dir(absDest)); rErr == nil {
		resolvedDest = filepath.Join(realDestDir, filepath.Base(absDest))
	}
	for _, forbidden := range []string{absDB, absDB + "-wal", absDB + "-shm"} {
		if filepath.Clean(absDest) == filepath.Clean(forbidden) || filepath.Clean(resolvedDest) == filepath.Clean(forbidden) {
			return "", fmt.Errorf("sqlite: backup destination %q must not target the active database file", destPath)
		}
	}
	if destExists {
		return "", fmt.Errorf("sqlite: backup destination %q already exists (refusing to overwrite)", destPath)
	}

	st, err := os.Stat(absDB)
	if err != nil {
		return "", fmt.Errorf("sqlite: stat source database %q: %w", absDB, err)
	}
	totalSize := st.Size()
	if walSt, wErr := os.Stat(absDB + "-wal"); wErr == nil {
		totalSize += walSt.Size()
	}

	mult := opts.SpaceMultiplier
	if mult <= 0 {
		mult = DefaultBackupSpaceMultiplier
	}
	destDir := filepath.Dir(absDest)
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", fmt.Errorf("sqlite: create backup directory %q: %w", destDir, err)
	}
	freeBytes, err := availableDiskSpace(destDir)
	if err != nil {
		return "", err
	}
	requiredFloat := float64(totalSize) * mult
	if totalSize > 0 && (math.IsInf(requiredFloat, 0) || math.IsNaN(requiredFloat) || float64(freeBytes) < requiredFloat) {
		return "", fmt.Errorf("sqlite: insufficient disk space for VACUUM INTO backup (need >= %.1fx = %.0f bytes, available %d bytes); free disk space or pass --no-backup", mult, requiredFloat, freeBytes)
	}

	// Create an atomic 0700 private temporary directory in destDir so VACUUM INTO creates a fresh
	// file without any TOCTOU symlink-race window between reservation and VACUUM INTO.
	tmpSubDir, err := os.MkdirTemp(destDir, ".stratum-vacuum-*")
	if err != nil {
		return "", fmt.Errorf("sqlite: allocate temporary backup directory in %q: %w", destDir, err)
	}
	_ = os.Chmod(tmpSubDir, 0o700)
	tmpPath := filepath.Join(tmpSubDir, "backup.db")
	defer func() {
		if tmpSubDir != "" {
			_ = os.RemoveAll(tmpSubDir)
		}
	}()

	// Step 1: Conn1 acquires BEGIN IMMEDIATE to freeze concurrent writers during snapshot.
	if _, err := s.migConn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return "", fmt.Errorf("sqlite: acquire BEGIN IMMEDIATE on Conn1 for backup: %w", err)
	}
	txActive := true
	releaseTx := func() error {
		if !txActive {
			return nil
		}
		txActive = false
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, rbErr := s.migConn.ExecContext(cleanCtx, "ROLLBACK"); rbErr != nil {
			return fmt.Errorf("sqlite: rollback Conn1 after backup: %w", rbErr)
		}
		return nil
	}
	defer func() {
		if rbErr := releaseTx(); rbErr != nil {
			retErr = errors.Join(retErr, rbErr)
		}
	}()

	// Step 2: Conn2 executes parameterized VACUUM INTO ? (never string-interpolated).
	if _, err := s.auxConn.ExecContext(ctx, "VACUUM INTO ?", tmpPath); err != nil {
		return "", fmt.Errorf("sqlite: Conn2 VACUUM INTO failed: %w", err)
	}
	// Release BEGIN IMMEDIATE immediately after VACUUM INTO finishes so concurrent writers
	// are not blocked while we run PRAGMA quick_check on the isolated tmpPath file.
	if err := releaseTx(); err != nil {
		return "", err
	}

	// Step 3: Verify backup integrity via PRAGMA quick_check before publishing to destPath.
	if err := verifySQLiteBackupFile(ctx, tmpPath); err != nil {
		return "", err
	}

	// Step 4: Restrict backup permissions to 0600 and publish atomically without overwriting destPath.
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return "", fmt.Errorf("sqlite: set backup permissions: %w", err)
	}
	if err := os.Link(tmpPath, absDest); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("sqlite: backup destination %q already exists (refusing to overwrite)", destPath)
		}
		// Fallback on filesystems without hardlinks (e.g. FAT/certain mounts): atomic O_CREATE|O_EXCL copy.
		dstFile, openErr := os.OpenFile(absDest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if openErr != nil {
			if errors.Is(openErr, os.ErrExist) {
				return "", fmt.Errorf("sqlite: backup destination %q already exists (refusing to overwrite)", destPath)
			}
			return "", fmt.Errorf("sqlite: publish backup to %q: %w", destPath, openErr)
		}
		srcFile, srcErr := os.Open(tmpPath)
		if srcErr != nil {
			_ = dstFile.Close()
			_ = os.Remove(absDest)
			return "", fmt.Errorf("sqlite: open temp backup: %w", srcErr)
		}
		_, cpErr := io.Copy(dstFile, srcFile)
		_ = srcFile.Close()
		syncErr := dstFile.Sync()
		closeErr := dstFile.Close()
		if cpErr != nil || syncErr != nil || closeErr != nil {
			_ = os.Remove(absDest)
			if cpErr != nil {
				return "", fmt.Errorf("sqlite: copy backup to %q: %w", destPath, cpErr)
			}
			if syncErr != nil {
				return "", fmt.Errorf("sqlite: sync backup to %q: %w", destPath, syncErr)
			}
			return "", fmt.Errorf("sqlite: close backup %q: %w", destPath, closeErr)
		}
		_ = os.Remove(tmpPath)
		tmpPath = ""
		return destPath, nil
	}
	_ = os.Remove(tmpPath)
	tmpPath = ""
	return destPath, nil
}

func verifySQLiteBackupFile(ctx context.Context, backupPath string) error {
	u := &url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(backupPath),
		RawQuery: "mode=ro",
	}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return fmt.Errorf("sqlite: open backup for verification: %w", err)
	}
	defer func() { _ = db.Close() }()

	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&res); err != nil {
		return fmt.Errorf("sqlite: backup PRAGMA quick_check failed: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(res), "ok") {
		return fmt.Errorf("sqlite: backup integrity check failed: %s", res)
	}
	return nil
}

type onlineRestorer interface {
	NewRestore(srcUri string) (*moderncsqlite.Backup, error)
}

// RestoreResult summarizes a completed SQLite Online Backup API restore (SQL-11).
type RestoreResult struct {
	SourcePath  string `json:"source"`
	TargetPath  string `json:"target"`
	PagesCopied int    `json:"pages_copied"`
}

// RestoreOnlineBackup restores a local SQLite database from srcPath using SQLite's
// Online Backup API (NewRestore), which safely replaces database pages even in WAL mode
// with active readers (superior to file-swap, REQ-BAK-002 / SQL-11).
func RestoreOnlineBackup(ctx context.Context, sess provider.Session, srcPath string) (*RestoreResult, error) {
	s, ok := sess.(*session)
	if !ok {
		return nil, fmt.Errorf("sqlite: RestoreOnlineBackup requires a local sqlite session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.migConn == nil {
		return nil, provider.ErrSessionClosed
	}
	if s.isMemory {
		return nil, fmt.Errorf("sqlite: Online Backup API restore is not supported for in-memory databases")
	}
	if s.readOnly {
		return nil, fmt.Errorf("sqlite: cannot restore into a read-only database session")
	}
	if strings.TrimSpace(srcPath) == "" {
		return nil, fmt.Errorf("sqlite: backup source path is required")
	}

	absSrc, err := filepath.Abs(srcPath)
	if err != nil {
		return nil, fmt.Errorf("sqlite: resolve backup source path %q: %w", srcPath, err)
	}
	st, err := os.Stat(absSrc)
	if err != nil {
		return nil, fmt.Errorf("sqlite: stat backup source %q: %w", srcPath, err)
	}
	if st.IsDir() {
		return nil, fmt.Errorf("sqlite: backup source %q is a directory, expected SQLite file", srcPath)
	}

	dbPath, decErr := decodeSQLiteFileURIPath(s.filePath)
	if decErr != nil {
		return nil, fmt.Errorf("sqlite: decode target database URI %q: %w", s.filePath, decErr)
	}
	absDB, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("sqlite: resolve target database path %q: %w", dbPath, err)
	}
	realSrc := absSrc
	if r, rErr := filepath.EvalSymlinks(absSrc); rErr == nil {
		realSrc = r
	}
	realDB := absDB
	if r, rErr := filepath.EvalSymlinks(absDB); rErr == nil {
		realDB = r
	}
	for _, forbidden := range []string{realDB, realDB + "-wal", realDB + "-shm"} {
		if filepath.Clean(realSrc) == filepath.Clean(forbidden) {
			return nil, fmt.Errorf("sqlite: backup source %q must not be the active target database file", srcPath)
		}
		if fSt, fErr := os.Stat(forbidden); fErr == nil && os.SameFile(st, fSt) {
			return nil, fmt.Errorf("sqlite: backup source %q must not be the active target database file (hardlink/same file)", srcPath)
		}
	}

	// Validate source backup integrity BEFORE touching target pages.
	if err := verifySQLiteBackupFile(ctx, absSrc); err != nil {
		return nil, fmt.Errorf("sqlite: backup source validation failed: %w", err)
	}

	srcURI := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(absSrc),
		RawQuery: "mode=ro",
	}).String()

	var pagesCopied int
	err = s.migConn.Raw(func(driverConn any) error {
		restorer, ok := driverConn.(onlineRestorer)
		if !ok {
			return fmt.Errorf("sqlite: driver does not implement Online Backup API NewRestore")
		}
		b, err := restorer.NewRestore(srcURI)
		if err != nil {
			return fmt.Errorf("sqlite: NewRestore(%q): %w", srcPath, err)
		}
		finished := false
		defer func() {
			if !finished {
				_ = b.Finish()
			}
		}()
		for {
			if cErr := ctx.Err(); cErr != nil {
				finished = true
				return errors.Join(fmt.Errorf("sqlite: restore canceled: %w", cErr), b.Finish())
			}
			more, stepErr := b.Step(512)
			if stepErr != nil {
				finished = true
				return errors.Join(fmt.Errorf("sqlite: restore step failed: %w", stepErr), b.Finish())
			}
			if !more {
				pagesCopied = b.PageCount()
				break
			}
		}
		finished = true
		if fErr := b.Finish(); fErr != nil {
			return fmt.Errorf("sqlite: restore finish failed: %w", fErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	var postCheck string
	if err := s.migConn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&postCheck); err != nil {
		return nil, fmt.Errorf("sqlite: post-restore PRAGMA integrity_check failed: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(postCheck), "ok") {
		return nil, fmt.Errorf("sqlite: post-restore integrity check failed: %s", postCheck)
	}

	return &RestoreResult{
		SourcePath:  absSrc,
		TargetPath:  absDB,
		PagesCopied: pagesCopied,
	}, nil
}
