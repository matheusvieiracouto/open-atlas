// Package devdb implements B5 safety validation for --dev-url in SQLite.
// It guarantees that --dev-url is always empty and strictly distinct from any
// target database by real file identity (resolving symlinks, hardlinks, relative
// paths, query parameters, and :memory:), and never wipes a database Stratum did not create.
package devdb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

var (
	ErrDevSameAsTarget = errors.New("stratum: --dev-url points to the same database file as target")
	ErrDevNotEmpty     = errors.New("stratum: --dev-url database is not empty; Stratum refuses to wipe a database it did not create")
	ErrInvalidDevURL   = errors.New("stratum: invalid --dev-url")
)

type sqliteIdentity struct {
	isMemory      bool
	canonicalPath string
	info          os.FileInfo
	exists        bool
}

// ExtractSQLiteFilePath normalizes a SQLite URL or path (sqlite://..., file:..., or plain path)
// into a filesystem path (or ":memory:" for in-memory databases).
func ExtractSQLiteFilePath(raw string) (path string, isMemory bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false, fmt.Errorf("%w: empty URL", ErrInvalidDevURL)
	}
	lower := strings.ToLower(s)
	if lower == ":memory:" || lower == "sqlite://:memory:" || lower == "sqlite://file::memory:" ||
		lower == "sqlite3://:memory:" || lower == "sqlite3://file::memory:" {
		return ":memory:", true, nil
	}
	isURI := false
	rest := s
	if strings.HasPrefix(lower, "sqlite3://") {
		isURI = true
		rest = s[len("sqlite3://"):]
		if rest == "" {
			return "", false, fmt.Errorf("%w: bare sqlite3:// URL without path", ErrInvalidDevURL)
		}
		if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
			rest = rest[len("localhost"):]
		}
		if strings.HasPrefix(strings.ToLower(rest), "file:") {
			rest = rest[len("file:"):]
		}
	} else if strings.HasPrefix(lower, "sqlite://") {
		isURI = true
		rest = s[len("sqlite://"):]
		if rest == "" {
			return "", false, fmt.Errorf("%w: bare sqlite:// URL without path", ErrInvalidDevURL)
		}
		if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
			rest = rest[len("localhost"):]
		}
		if strings.HasPrefix(strings.ToLower(rest), "file:") {
			rest = rest[len("file:"):]
		}
	} else if strings.HasPrefix(lower, "file://") {
		isURI = true
		rest = s[len("file://"):]
		if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
			rest = rest[len("localhost"):]
		}
	} else if strings.HasPrefix(lower, "file:") {
		isURI = true
		rest = s[len("file:"):]
		if strings.HasPrefix(rest, "//") {
			rest = rest[2:]
			if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
				rest = rest[len("localhost"):]
			}
		}
	}
	// Strip URL fragment (#...) ONLY for URIs, never plain filesystem paths
	if isURI {
		if idx := strings.IndexByte(rest, '#'); idx >= 0 {
			rest = rest[:idx]
		}
	}
	modeMemory := false
	if idx := strings.IndexByte(rest, '?'); idx >= 0 {
		q := strings.ReplaceAll(rest[idx+1:], ";", "&")
		rest = rest[:idx]
		if vals, qErr := url.ParseQuery(q); qErr == nil {
			if strings.EqualFold(vals.Get("mode"), "memory") {
				modeMemory = true
			}
		}
	}
	if isURI {
		unesc, uErr := url.PathUnescape(rest)
		if uErr != nil {
			return "", false, fmt.Errorf("%w: invalid percent-encoding in %q: %v", ErrInvalidDevURL, raw, uErr)
		}
		rest = unesc
	}
	if modeMemory {
		return ":memory:", true, nil
	}
	if strings.EqualFold(rest, ":memory:") {
		return ":memory:", true, nil
	}
	if rest == "" {
		return "", false, fmt.Errorf("%w: empty sqlite path in %q", ErrInvalidDevURL, raw)
	}
	return rest, false, nil
}

func resolveIdentity(raw string) (sqliteIdentity, error) {
	return resolveIdentityOpts(raw, false)
}

func resolveIdentityOpts(raw string, allowDanglingTarget bool) (sqliteIdentity, error) {
	p, isMem, err := ExtractSQLiteFilePath(raw)
	if err != nil {
		return sqliteIdentity{}, err
	}
	if isMem {
		return sqliteIdentity{isMemory: true, canonicalPath: ":memory:"}, nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return sqliteIdentity{}, fmt.Errorf("%w: cannot resolve path %q: %v", ErrInvalidDevURL, raw, err)
	}
	// Resolve symlinks (including chained dangling symlinks) with loop protection.
	for hops := 0; hops < 40; hops++ {
		lfi, lerr := os.Lstat(abs)
		if lerr != nil || (lfi.Mode()&os.ModeSymlink) == 0 {
			break
		}
		if _, serr := os.Stat(abs); serr == nil {
			break
		}
		if !allowDanglingTarget {
			return sqliteIdentity{}, fmt.Errorf("%w: %q is a dangling symlink", ErrInvalidDevURL, raw)
		}
		linkTarget, rErr := os.Readlink(abs)
		if rErr != nil {
			break
		}
		if !filepath.IsAbs(linkTarget) {
			linkTarget = filepath.Join(filepath.Dir(abs), linkTarget)
		}
		abs = filepath.Clean(linkTarget)
	}
	canon := abs
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		canon = eval
	} else if parentEval, pErr := filepath.EvalSymlinks(filepath.Dir(abs)); pErr == nil {
		canon = filepath.Join(parentEval, filepath.Base(abs))
	}
	fi, statErr := os.Stat(canon)
	return sqliteIdentity{
		isMemory:      false,
		canonicalPath: filepath.Clean(canon),
		info:          fi,
		exists:        statErr == nil,
	}, nil
}

func sameIdentity(a, b sqliteIdentity) bool {
	if a.isMemory || b.isMemory {
		return false
	}
	if a.canonicalPath == b.canonicalPath {
		return true
	}
	if a.exists && b.exists && os.SameFile(a.info, b.info) {
		return true
	}
	return false
}

// ValidateDevURL checks that devURL:
//  1. Does not resolve to the same physical file as any targetURL (handling symlinks,
//     hardlinks, relative paths, and query parameters).
//  2. Is empty (contains no user tables, views, indexes, or triggers).
//
// It never modifies or wipes devURL.
func ValidateDevURL(ctx context.Context, devURL string, targetURLs ...string) error {
	_, err := validateDevURLAndIdentity(ctx, devURL, targetURLs...)
	return err
}

func validateDevURLAndIdentity(ctx context.Context, devURL string, targetURLs ...string) (sqliteIdentity, error) {
	devID, err := resolveIdentity(devURL)
	if err != nil {
		return sqliteIdentity{}, err
	}
	for _, tURL := range targetURLs {
		if strings.TrimSpace(tURL) == "" {
			continue
		}

		tID, tErr := resolveIdentityOpts(tURL, true)
		if tErr != nil {
			continue
		}
		if sameIdentity(devID, tID) {
			return sqliteIdentity{}, fmt.Errorf("%w: dev=%q and target=%q resolve to the same file (%s)", ErrDevSameAsTarget, devURL, tURL, devID.canonicalPath)
		}
	}

	if devID.isMemory {
		return devID, nil
	}

	// If file does not exist yet, it is empty by definition.
	if !devID.exists {
		return devID, nil
	}

	// Open read-only / inspect without creating or wiping anything.
	p := sqlite.New()
	sess, err := p.Open(ctx, devID.canonicalPath, provider.OpenOptions{ReadOnly: true})
	if err != nil {
		return sqliteIdentity{}, fmt.Errorf("%w: cannot open dev database %q: %v", ErrInvalidDevURL, devURL, err)
	}
	defer sess.Close(ctx)

	empty, err := sess.Inspector().IsEmptyForDev(ctx)
	if err != nil {
		return sqliteIdentity{}, fmt.Errorf("%w: inspecting dev database %q: %v", ErrInvalidDevURL, devURL, err)
	}
	if !empty {
		return sqliteIdentity{}, fmt.Errorf("%w: %q already contains schema objects", ErrDevNotEmpty, devURL)
	}
	return devID, nil
}

// OpenValidatedDevSession validates devURL against targetURLs and opens a clean SQLite session.
// If devURL is empty, it opens an ephemeral :memory: SQLite session owned by Stratum.
// It NEVER wipes an existing user-supplied database.
func OpenValidatedDevSession(ctx context.Context, devURL string, targetURLs ...string) (provider.Session, func(), error) {
	p := sqlite.New()
	if strings.TrimSpace(devURL) == "" {
		sess, err := p.Open(ctx, ":memory:", provider.OpenOptions{})
		if err != nil {
			return nil, nil, err
		}
		return sess, func() { _ = sess.Close(context.Background()) }, nil
	}

	devID, err := validateDevURLAndIdentity(ctx, devURL, targetURLs...)
	if err != nil {
		return nil, nil, err
	}
	dsn := devID.canonicalPath
	if devID.isMemory {
		dsn = ":memory:"
	}
	// Atomically reserve non-existent dev files via O_CREATE|O_EXCL so Stratum only removes files it created.
	createdByStratum := false
	if !devID.isMemory && !devID.exists {
		if f, oErr := os.OpenFile(devID.canonicalPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); oErr == nil {
			_ = f.Close()
			createdByStratum = true
		} else if os.IsExist(oErr) {
			if vErr := ValidateDevURL(ctx, devURL, targetURLs...); vErr != nil {
				return nil, nil, vErr
			}
		}
	}
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		if createdByStratum {
			_ = os.Remove(devID.canonicalPath)
		}
		return nil, nil, err
	}
	cleanup := func() {
		_ = sess.Close(context.Background())
		if createdByStratum {
			_ = os.Remove(devID.canonicalPath)
			_ = os.Remove(devID.canonicalPath + "-wal")
			_ = os.Remove(devID.canonicalPath + "-shm")
			_ = os.Remove(devID.canonicalPath + "-journal")
		}
	}
	return sess, cleanup, nil
}

// EvalSQL validates devURL against targetURLs and evaluates sqlChunks inside a
// sandboxed, rolled-back SQLite transaction (engine-level authorizer blocking
// ATTACH/DETACH/VACUUM INTO/load_extension/COMMIT). Existing empty dev files end
// with zero objects; files created by Stratum are removed on return.
func EvalSQL(ctx context.Context, devURL string, sqlChunks []string, targetURLs ...string) (*schema.Realm, error) {
	stmts := make([]sqlite.LabeledStmt, 0, len(sqlChunks))
	for i, chunk := range sqlChunks {
		stmts = append(stmts, sqlite.LabeledStmt{Index: i + 1, SQL: chunk})
	}
	return EvalLabeledSQL(ctx, devURL, stmts, targetURLs...)
}

// EvalLabeledSQL validates devURL against targetURLs and evaluates labeled SQL statements
// inside a sandboxed, rolled-back SQLite transaction.
func EvalLabeledSQL(ctx context.Context, devURL string, stmts []sqlite.LabeledStmt, targetURLs ...string) (*schema.Realm, error) {
	if strings.TrimSpace(devURL) == "" {
		return sqlite.EvalSQLStatementsSandboxed(ctx, ":memory:", stmts)
	}
	devID, err := validateDevURLAndIdentity(ctx, devURL, targetURLs...)
	if err != nil {
		return nil, err
	}
	dsn := devID.canonicalPath
	if devID.isMemory {
		dsn = ":memory:"
	}
	createdByStratum := false
	if !devID.isMemory && !devID.exists {
		if f, oErr := os.OpenFile(devID.canonicalPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); oErr == nil {
			_ = f.Close()
			createdByStratum = true
		} else if os.IsExist(oErr) {
			if vErr := ValidateDevURL(ctx, devURL, targetURLs...); vErr != nil {
				return nil, vErr
			}
		}
	}
	defer func() {
		if createdByStratum {
			_ = os.Remove(devID.canonicalPath)
			_ = os.Remove(devID.canonicalPath + "-wal")
			_ = os.Remove(devID.canonicalPath + "-shm")
			_ = os.Remove(devID.canonicalPath + "-journal")
		}
	}()
	return sqlite.EvalSQLStatementsSandboxed(ctx, dsn, stmts)
}
