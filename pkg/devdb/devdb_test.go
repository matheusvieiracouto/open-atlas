package devdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func TestB5_DevURLSafetyGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// Create a non-empty target DB
	targetPath := filepath.Join(dir, "prod.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, targetPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close(ctx)

	// 1. Direct same path -> rejected
	if err := ValidateDevURL(ctx, "sqlite://"+targetPath, "sqlite://"+targetPath); !errors.Is(err, ErrDevSameAsTarget) {
		t.Fatalf("expected ErrDevSameAsTarget for same path, got %v", err)
	}

	// 2. Relative path pointing to same file -> rejected
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, targetPath)
	if err == nil {
		if err := ValidateDevURL(ctx, "sqlite://"+rel, "sqlite://"+targetPath); !errors.Is(err, ErrDevSameAsTarget) {
			t.Fatalf("expected ErrDevSameAsTarget for relative path %q, got %v", rel, err)
		}
	}

	// 3. Query params differing -> still rejected
	if err := ValidateDevURL(ctx, "sqlite://"+targetPath+"?_fk=1&cache=shared", "sqlite://"+targetPath); !errors.Is(err, ErrDevSameAsTarget) {
		t.Fatalf("expected ErrDevSameAsTarget with query params, got %v", err)
	}

	// 4. Symlink pointing to target -> rejected
	symPath := filepath.Join(dir, "sym_prod.db")
	if err := os.Symlink(targetPath, symPath); err == nil {
		if err := ValidateDevURL(ctx, "sqlite://"+symPath, "sqlite://"+targetPath); !errors.Is(err, ErrDevSameAsTarget) {
			t.Fatalf("expected ErrDevSameAsTarget for symlink, got %v", err)
		}
	}

	// 5. Hardlink pointing to target -> rejected
	hardPath := filepath.Join(dir, "hard_prod.db")
	if err := os.Link(targetPath, hardPath); err == nil {
		if err := ValidateDevURL(ctx, "sqlite://"+hardPath, "sqlite://"+targetPath); !errors.Is(err, ErrDevSameAsTarget) {
			t.Fatalf("expected ErrDevSameAsTarget for hardlink, got %v", err)
		}
	}

	// 6. Separate NON-EMPTY DB -> rejected AND untouched (never wiped)
	otherNonEmpty := filepath.Join(dir, "other_nonempty.db")
	s2, err := p.Open(ctx, otherNonEmpty, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Executor().ExecNonTx(ctx, `CREATE TABLE important_data (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	_ = s2.Close(ctx)

	if err := ValidateDevURL(ctx, "sqlite://"+otherNonEmpty, "sqlite://"+targetPath); !errors.Is(err, ErrDevNotEmpty) {
		t.Fatalf("expected ErrDevNotEmpty for non-empty separate DB, got %v", err)
	}
	// Verify important_data was NOT wiped!
	s2Check, err := p.Open(ctx, otherNonEmpty, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s2Check.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	_ = s2Check.Close(ctx)
	if err != nil || len(r2.Schemas[0].Tables) != 1 || r2.Schemas[0].Tables[0].Name != "important_data" {
		t.Fatalf("B5 FAIL: non-empty dev DB was modified or wiped! tables=%+v err=%v", r2.Schemas[0].Tables, err)
	}

	// 7. Separate EMPTY DB -> accepted
	emptyDev := filepath.Join(dir, "empty_dev.db")
	s3, err := p.Open(ctx, emptyDev, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = s3.Close(ctx)
	if err := ValidateDevURL(ctx, "sqlite://"+emptyDev, "sqlite://"+targetPath); err != nil {
		t.Fatalf("expected empty separate DB to be accepted, got %v", err)
	}

	// 8. :memory: -> accepted
	if err := ValidateDevURL(ctx, "sqlite://file?mode=memory", "sqlite://"+targetPath); err != nil {
		t.Fatalf("expected :memory: dev-url to be accepted, got %v", err)
	}
	if err := ValidateDevURL(ctx, "sqlite://:memory:", "sqlite://"+targetPath); err != nil {
		t.Fatalf("expected sqlite://:memory: dev-url to be accepted, got %v", err)
	}
}
