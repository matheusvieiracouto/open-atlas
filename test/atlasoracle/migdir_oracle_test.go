package atlasoracle

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	atlasmig "ariga.io/atlas/sql/migrate"
	"stratum/pkg/cli"
	"stratum/pkg/migdir"
)

func TestAtlasOracle_AtlasSum_BitForBitParity(t *testing.T) {
	tmp := t.TempDir()
	files := map[string]string{
		"20260101000001_init.sql":    "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n",
		"20260101000002_ignored.sql": "-- atlas:sum ignore\nCREATE TABLE scratch (id INT);\n",
		"20260101000003_posts.sql":   "CREATE TABLE posts (\n  id INTEGER PRIMARY KEY,\n  user_id INTEGER NOT NULL REFERENCES users(id)\n);\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	// Compute via Atlas CE
	adir, err := atlasmig.NewLocalDir(tmp)
	if err != nil {
		t.Fatalf("atlas NewLocalDir: %v", err)
	}
	ahf, err := adir.Checksum()
	if err != nil {
		t.Fatalf("atlas Checksum: %v", err)
	}
	atlasBytes, err := ahf.MarshalText()
	if err != nil {
		t.Fatalf("atlas MarshalText: %v", err)
	}

	// Compute via Stratum migdir
	sdir, err := migdir.Open(tmp)
	if err != nil {
		t.Fatalf("stratum Open: %v", err)
	}
	sfiles, err := sdir.Files()
	if err != nil {
		t.Fatalf("stratum Files: %v", err)
	}
	shf, err := migdir.NewHashFile(sfiles)
	if err != nil {
		t.Fatalf("stratum NewHashFile: %v", err)
	}
	stratumBytes, err := shf.MarshalText()
	if err != nil {
		t.Fatalf("stratum MarshalText: %v", err)
	}

	if !bytes.Equal(atlasBytes, stratumBytes) {
		t.Fatalf("atlas.sum mismatch!\nAtlas CE:\n%s\nStratum:\n%s", string(atlasBytes), string(stratumBytes))
	}
}

func TestAtlasOracle_MigrateDiffDir_ValidInAtlasCE(t *testing.T) {
	tmp := t.TempDir()
	migPath := filepath.Join(tmp, "migrations")
	schemaPath := filepath.Join(tmp, "schema.hcl")
	if err := os.WriteFile(schemaPath, []byte(`
schema "main" {}
table "accounts" {
  schema = schema.main
  column "id" {
    type = integer
    null = false
  }
  column "name" {
    type = text
    null = false
  }
  primary_key { columns = [column.id] }
}
`), 0o644); err != nil {
		t.Fatalf("write schema: %v", err)
	}

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "diff", "create_accounts", "--dir", "file://" + migPath, "--to", "file://" + schemaPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("stratum migrate diff failed (%d): %s", code, errBuf.String())
	}

	adir, err := atlasmig.NewLocalDir(migPath)
	if err != nil {
		t.Fatalf("atlas NewLocalDir: %v", err)
	}
	if err := atlasmig.Validate(adir); err != nil {
		t.Fatalf("Atlas CE rejected Stratum migration directory: %v", err)
	}
}
