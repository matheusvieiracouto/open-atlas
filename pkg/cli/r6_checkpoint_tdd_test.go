package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestR6_CLI_PostCheckpointStatusAndForwardApply(t *testing.T) {
	tmp := t.TempDir()
	migDir := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Pre-checkpoint files v1 and v2, plus checkpoint v3.
	if err := os.WriteFile(filepath.Join(migDir, "20270101000001_v1.sql"), []byte("CREATE TABLE t1 (id INTEGER PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "20270101000002_v2.sql"), []byte("CREATE TABLE t2 (id INTEGER PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	cpSQL := "-- atlas:checkpoint\nCREATE TABLE t1 (id INTEGER PRIMARY KEY);\nCREATE TABLE t2 (id INTEGER PRIMARY KEY);\n"
	if err := os.WriteFile(filepath.Join(migDir, "20270101000003_cp.sql"), []byte(cpSQL), 0o644); err != nil {
		t.Fatalf("write cp: %v", err)
	}

	var out, errOut bytes.Buffer
	if code := Run([]string{"migrate", "hash", "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("hash failed (%d): %s %s", code, out.String(), errOut.String())
	}

	dbPath := filepath.Join(tmp, "fresh.db")
	dsn := "sqlite://" + dbPath

	// 1. Fresh DB applies only checkpoint v3.
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"migrate", "apply", "--url", dsn, "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("apply checkpoint failed (%d): %s %s", code, out.String(), errOut.String())
	}

	// 2. migrate status must report Status=OK and 0 pending (pre-checkpoint v1/v2 superseded).
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"migrate", "status", "--url", dsn, "--dir", "file://" + migDir, "--format", "json"}, &out, &errOut); code != 0 {
		t.Fatalf("status failed (%d): %s %s", code, out.String(), errOut.String())
	}
	var st struct {
		Status  string   `json:"Status"`
		Pending []string `json:"Pending"`
	}
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("parse status json: %v\nraw: %s", err, out.String())
	}
	if st.Status != "OK" || len(st.Pending) != 0 {
		t.Fatalf("expected Status=OK and Pending=[], got Status=%q Pending=%v", st.Status, st.Pending)
	}

	// 3. Adding v4 after checkpoint must apply cleanly under default linear exec-order.
	if err := os.WriteFile(filepath.Join(migDir, "20270101000004_v4.sql"), []byte("CREATE TABLE t4 (id INTEGER PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatalf("write v4: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"migrate", "hash", "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("rehash failed (%d): %s %s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"migrate", "apply", "--url", dsn, "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("apply v4 after checkpoint failed (%d): %s %s", code, out.String(), errOut.String())
	}
}
