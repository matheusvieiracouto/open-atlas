package lint

import (
	"testing"

	"stratum/pkg/migdir"
)

func TestReview1_Lint_TruncateIsDestructiveAndDollarQuoteNoFalsePositive(t *testing.T) {
	files := []*migdir.File{
		{
			Name:    "20260101000001_trunc.sql",
			Version: "20260101000001",
			Bytes:   []byte("TRUNCATE TABLE users;\nTRUNCATE orders;\n"),
		},
	}
	res, err := AnalyzeFiles(files, Options{Dialect: "postgres", DestructiveError: true})
	if err != nil {
		t.Fatal(err)
	}
	var ds102 int
	for _, d := range res.Files[0].Diagnostics {
		if d.Code == "DS102" && d.Severity == "error" {
			ds102++
		}
	}
	if ds102 != 2 {
		t.Fatalf("expected 2 DS102 diagnostics for TRUNCATE statements, got %d (%+v)", ds102, res.Files[0].Diagnostics)
	}

	// Dollar-quoted function body and E'...' string must not trigger false positives.
	safeFiles := []*migdir.File{
		{
			Name:    "20260101000002_fn.sql",
			Version: "20260101000002",
			Bytes: []byte(`
CREATE FUNCTION demo() RETURNS void AS $$
BEGIN
  PERFORM 'DROP TABLE fake_inside_fn';
END;
$$ LANGUAGE plpgsql;
SELECT E'it\'s DROP TABLE not_a_drop';
`),
		},
	}
	resSafe, err := AnalyzeFiles(safeFiles, Options{Dialect: "postgres", DestructiveError: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resSafe.Files[0].Diagnostics {
		if d.Code == "DS102" {
			t.Fatalf("unexpected DS102 false positive in dollar-quoted/escaped SQL: %+v", d)
		}
	}
}

func TestReview4_Lint_IfNotExistsBlockCommentDD101AndLockTimeout(t *testing.T) {
	// 1. CREATE TABLE IF NOT EXISTS must NOT suppress DD102 on subsequent UNIQUE INDEX.
	f1 := &migdir.File{
		Name:  "001_ine.sql",
		Bytes: []byte("CREATE TABLE IF NOT EXISTS users (id INT, email TEXT);\nCREATE UNIQUE INDEX idx_email ON users(email);\n"),
	}
	res1, err := AnalyzeFiles([]*migdir.File{f1}, Options{Dialect: "sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	foundDD102 := false
	for _, d := range res1.Files[0].Diagnostics {
		if d.Code == "DD102" {
			foundDD102 = true
		}
	}
	if !foundDD102 {
		t.Fatalf("expected DD102 when table uses IF NOT EXISTS, got %+v", res1.Files[0].Diagnostics)
	}

	// 2. File-level -- atlas:nolint after /* ... */ block header must apply.
	f2 := &migdir.File{
		Name:  "002_hdr.sql",
		Bytes: []byte("/* License header */\n-- atlas:nolint DS102\n\nDROP TABLE legacy;\n"),
	}
	res2, err := AnalyzeFiles([]*migdir.File{f2}, Options{Dialect: "sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res2.Files[0].Diagnostics {
		if d.Code == "DS102" {
			t.Fatalf("expected DS102 suppressed by file-level nolint after block comment, got %+v", res2.Files[0].Diagnostics)
		}
	}

	// 3. ADD COLUMN NOT NULL DEFAULT NULL must still emit DD101.
	f3 := &migdir.File{
		Name:  "003_defnull.sql",
		Bytes: []byte("ALTER TABLE users ADD COLUMN bio TEXT NOT NULL DEFAULT NULL;\n"),
	}
	res3, err := AnalyzeFiles([]*migdir.File{f3}, Options{Dialect: "sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	foundDD101 := false
	for _, d := range res3.Files[0].Diagnostics {
		if d.Code == "DD101" {
			foundDD101 = true
		}
	}
	if !foundDD101 {
		t.Fatalf("expected DD101 for NOT NULL DEFAULT NULL, got %+v", res3.Files[0].Diagnostics)
	}

	// 4. Negative lock_timeout ('-5s') must not suppress PG104, and resetting to 0 must re-enable PG104.
	f4 := &migdir.File{
		Name:  "004_lt.sql",
		Bytes: []byte("SET lock_timeout = '-5s';\nALTER TABLE users ADD COLUMN a TEXT;\nSET lock_timeout = '2s';\nSET lock_timeout = 0;\nALTER TABLE users ADD COLUMN b TEXT;\n"),
	}
	res4, err := AnalyzeFiles([]*migdir.File{f4}, Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	pg104Count := 0
	for _, d := range res4.Files[0].Diagnostics {
		if d.Code == "PG104" {
			pg104Count++
		}
	}
	if pg104Count < 2 {
		t.Fatalf("expected >= 2 PG104 warnings (negative timeout + reset to 0), got %d: %+v", pg104Count, res4.Files[0].Diagnostics)
	}
}

func TestImprovement_Lint_PGErrorPromotesPGWarnings(t *testing.T) {
	f := &migdir.File{
		Name:  "001_idx.sql",
		Bytes: []byte("CREATE INDEX idx_u_email ON users(email);\n"),
	}
	rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "postgres", PGError: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || rep.ErrorCount == 0 {
		t.Fatalf("expected PGError=true to promote PG101/PG104 warnings to errors, got %+v", rep)
	}
}

func TestRound1_Lint_DefaultNullCastAndParens(t *testing.T) {
	f := &migdir.File{
		Name: "001_defnull_cast.sql",
		Bytes: []byte(
			"ALTER TABLE users ADD COLUMN a TEXT NOT NULL DEFAULT NULL::text;\n" +
				"ALTER TABLE users ADD COLUMN b TEXT NOT NULL DEFAULT (NULL);\n",
		),
	}
	rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	dd101 := 0
	for _, d := range rep.Files[0].Diagnostics {
		if d.Code == "DD101" {
			dd101++
		}
	}
	if dd101 != 2 {
		t.Fatalf("expected 2 DD101 diagnostics for DEFAULT NULL::text and DEFAULT (NULL), got %d: %+v", dd101, rep.Files[0].Diagnostics)
	}
}
