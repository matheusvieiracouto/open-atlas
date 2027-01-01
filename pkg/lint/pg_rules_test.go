package lint_test

import (
	"testing"

	"stratum/pkg/lint"
	"stratum/pkg/migdir"
)

func hasCode(rep *lint.Report, code string) bool {
	for _, fr := range rep.Files {
		for _, d := range fr.Diagnostics {
			if d.Code == code {
				return true
			}
		}
	}
	return false
}

func TestG5_PG101_IndexWithoutConcurrently(t *testing.T) {
	f := &migdir.File{
		Name:  "20260101000001_idx.sql",
		Bytes: []byte(`CREATE INDEX "idx_users_email" ON "users" ("email");`),
	}
	rep, err := lint.AnalyzeFiles([]*migdir.File{f}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(rep, "PG101") {
		t.Fatalf("expected PG101 diagnostic, got: %+v", rep.Files)
	}

	// DROP INDEX without CONCURRENTLY also triggers PG101.
	fDrop := &migdir.File{
		Name:  "20260101000001b_drop_idx.sql",
		Bytes: []byte(`DROP INDEX IF EXISTS "idx_users_email";`),
	}
	repDrop, err := lint.AnalyzeFiles([]*migdir.File{fDrop}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(repDrop, "PG101") {
		t.Fatalf("expected PG101 for DROP INDEX without CONCURRENTLY, got: %+v", repDrop.Files)
	}

	// With CONCURRENTLY + txmode none -> no PG101 and no PG105.
	fOK := &migdir.File{
		Name:  "20260101000002_idx_ok.sql",
		Bytes: []byte("-- atlas:txmode none\nCREATE INDEX CONCURRENTLY \"idx_users_email\" ON \"users\" (\"email\");\nDROP INDEX CONCURRENTLY IF EXISTS \"idx_old\";"),
	}
	repOK, err := lint.AnalyzeFiles([]*migdir.File{fOK}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repOK, "PG101") || hasCode(repOK, "PG105") {
		t.Fatalf("expected no PG101/PG105 for CONCURRENTLY with txmode none, got: %+v", repOK.Files)
	}

	// On a table created in the same file -> no PG101.
	fNew := &migdir.File{
		Name: "20260101000003_new_tbl.sql",
		Bytes: []byte(`
CREATE TABLE "orders" ("id" INT PRIMARY KEY, "user_id" INT);
CREATE INDEX "idx_orders_user" ON "orders" ("user_id");
`),
	}
	repNew, err := lint.AnalyzeFiles([]*migdir.File{fNew}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repNew, "PG101") {
		t.Fatalf("expected no PG101 for index on table created in same file, got: %+v", repNew.Files)
	}

	// SQLite dialect must NOT emit PG101.
	repSQLite, err := lint.AnalyzeFiles([]*migdir.File{f}, lint.Options{Dialect: "sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repSQLite, "PG101") || hasCode(repSQLite, "PG104") {
		t.Fatalf("expected no PG rules on sqlite dialect, got: %+v", repSQLite.Files)
	}
}

func TestG5_PG102_AddConstraintWithoutNotValid(t *testing.T) {
	f := &migdir.File{
		Name:  "20260101000001_fk.sql",
		Bytes: []byte(`ALTER TABLE "orders" ADD CONSTRAINT "fk_user" FOREIGN KEY ("user_id") REFERENCES "users" ("id");`),
	}
	rep, err := lint.AnalyzeFiles([]*migdir.File{f}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(rep, "PG102") {
		t.Fatalf("expected PG102 for ADD CONSTRAINT FOREIGN KEY without NOT VALID, got: %+v", rep.Files)
	}

	// CHECK constraint without NOT VALID also triggers PG102.
	fChk := &migdir.File{
		Name:  "20260101000001b_chk.sql",
		Bytes: []byte(`ALTER TABLE "orders" ADD CONSTRAINT "chk_total" CHECK ("total" >= 0);`),
	}
	repChk, err := lint.AnalyzeFiles([]*migdir.File{fChk}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(repChk, "PG102") {
		t.Fatalf("expected PG102 for ADD CONSTRAINT CHECK without NOT VALID, got: %+v", repChk.Files)
	}

	fOK := &migdir.File{
		Name: "20260101000002_fk_ok.sql",
		Bytes: []byte(`
ALTER TABLE "orders" ADD CONSTRAINT "fk_user" FOREIGN KEY ("user_id") REFERENCES "users" ("id") NOT VALID;
ALTER TABLE "orders" ADD CONSTRAINT "chk_total" CHECK ("total" >= 0) NOT VALID;
`),
	}
	repOK, err := lint.AnalyzeFiles([]*migdir.File{fOK}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repOK, "PG102") {
		t.Fatalf("expected no PG102 with NOT VALID, got: %+v", repOK.Files)
	}
}

func TestG5_PG103_AlterColumnTypeRewrite(t *testing.T) {
	f := &migdir.File{
		Name:  "20260101000001_type.sql",
		Bytes: []byte(`ALTER TABLE "users" ALTER COLUMN "age" SET DATA TYPE BIGINT;`),
	}
	rep, err := lint.AnalyzeFiles([]*migdir.File{f}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(rep, "PG103") {
		t.Fatalf("expected PG103 for ALTER COLUMN SET DATA TYPE, got: %+v", rep.Files)
	}

	// Suppressed with -- atlas:nolint PG103
	fSup := &migdir.File{
		Name:  "20260101000002_type_nolint.sql",
		Bytes: []byte("-- atlas:nolint PG103 PG104\nALTER TABLE \"users\" ALTER COLUMN \"age\" TYPE BIGINT;"),
	}
	repSup, err := lint.AnalyzeFiles([]*migdir.File{fSup}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repSup, "PG103") || hasCode(repSup, "PG104") {
		t.Fatalf("expected PG103/PG104 suppressed via atlas:nolint, got: %+v", repSup.Files)
	}
}

func TestG5_PG104_MissingLockTimeout(t *testing.T) {
	f := &migdir.File{
		Name:  "20260101000001_nolock.sql",
		Bytes: []byte(`ALTER TABLE "users" ADD COLUMN "bio" TEXT;`),
	}
	rep, err := lint.AnalyzeFiles([]*migdir.File{f}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(rep, "PG104") {
		t.Fatalf("expected PG104 when lock_timeout is missing, got: %+v", rep.Files)
	}

	fOK := &migdir.File{
		Name:  "20260101000002_withlock.sql",
		Bytes: []byte("SET LOCAL lock_timeout TO '2s';\nALTER TABLE \"users\" ADD COLUMN \"bio\" TEXT;"),
	}
	repOK, err := lint.AnalyzeFiles([]*migdir.File{fOK}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repOK, "PG104") {
		t.Fatalf("expected no PG104 when SET LOCAL lock_timeout is present, got: %+v", repOK.Files)
	}
}

func TestG5_PG105_NonTxWithoutTxModeNone(t *testing.T) {
	f := &migdir.File{
		Name: "20260101000001_mix.sql",
		Bytes: []byte(`
CREATE TABLE "t" ("id" INT PRIMARY KEY);
CREATE INDEX CONCURRENTLY "idx_t" ON "t" ("id");
`),
	}
	rep, err := lint.AnalyzeFiles([]*migdir.File{f}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(rep, "PG105") || rep.Passed {
		t.Fatalf("expected PG105 error and Passed=false when CONCURRENTLY lacks -- atlas:txmode none, got: %+v", rep)
	}

	// VACUUM without txmode none also fails PG105.
	fVac := &migdir.File{
		Name:  "20260101000002_vac.sql",
		Bytes: []byte(`VACUUM ANALYZE "users";`),
	}
	repVac, err := lint.AnalyzeFiles([]*migdir.File{fVac}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(repVac, "PG105") || repVac.Passed {
		t.Fatalf("expected PG105 error for VACUUM without txmode none, got: %+v", repVac)
	}
}

func TestG5_PG106_VolatileNotNullDefault(t *testing.T) {
	f := &migdir.File{
		Name:  "20260101000001_volatile.sql",
		Bytes: []byte(`ALTER TABLE "users" ADD COLUMN "token" UUID NOT NULL DEFAULT gen_random_uuid();`),
	}
	rep, err := lint.AnalyzeFiles([]*migdir.File{f}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(rep, "PG106") {
		t.Fatalf("expected PG106 for NOT NULL DEFAULT gen_random_uuid(), got: %+v", rep.Files)
	}

	// Non-volatile constant default (even if a comment mentions gen_random_uuid()) -> no PG106.
	fOK := &migdir.File{
		Name:  "20260101000002_const.sql",
		Bytes: []byte("-- avoids gen_random_uuid()\nALTER TABLE \"users\" ADD COLUMN \"active\" BOOLEAN NOT NULL DEFAULT true;"),
	}
	repOK, err := lint.AnalyzeFiles([]*migdir.File{fOK}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repOK, "PG106") {
		t.Fatalf("expected no PG106 for constant default, got: %+v", repOK.Files)
	}
}

func TestG5_PG_CodeReviewEdgeCases(t *testing.T) {
	// ALTA #1: identifier named "concurrently" must NOT trigger PG105, while REINDEX (VERBOSE) TABLE CONCURRENTLY MUST trigger PG105.
	fIdent := &migdir.File{
		Name:  "20260101000010_ident.sql",
		Bytes: []byte(`CREATE TABLE "concurrently" ("id" INT PRIMARY KEY);`),
	}
	repIdent, err := lint.AnalyzeFiles([]*migdir.File{fIdent}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repIdent, "PG105") {
		t.Fatalf("expected no PG105 for table named concurrently, got: %+v", repIdent.Files)
	}

	fReindex := &migdir.File{
		Name:  "20260101000011_reindex.sql",
		Bytes: []byte(`REINDEX (VERBOSE) TABLE CONCURRENTLY "users";`),
	}
	repReindex, err := lint.AnalyzeFiles([]*migdir.File{fReindex}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(repReindex, "PG105") || repReindex.Passed {
		t.Fatalf("expected PG105 for REINDEX (VERBOSE) TABLE CONCURRENTLY without txmode none, got: %+v", repReindex)
	}

	// ALTA #2: SET lock_timeout = '0' or TO DEFAULT must NOT suppress PG104.
	for _, sql := range []string{
		"SET lock_timeout = '0';\nALTER TABLE \"users\" ADD COLUMN \"a\" TEXT;",
		"SET lock_timeout TO DEFAULT;\nALTER TABLE \"users\" ADD COLUMN \"a\" TEXT;",
		"-- atlas:txmode none\nSET LOCAL lock_timeout = '2s';\nALTER TABLE \"users\" ADD COLUMN \"a\" TEXT;",
	} {
		fZero := &migdir.File{Name: "20260101000012_zero.sql", Bytes: []byte(sql)}
		repZero, err := lint.AnalyzeFiles([]*migdir.File{fZero}, lint.Options{Dialect: "postgres"})
		if err != nil {
			t.Fatal(err)
		}
		if !hasCode(repZero, "PG104") {
			t.Fatalf("expected PG104 for ineffective lock_timeout (%q), got: %+v", sql, repZero.Files)
		}
	}

	// MÉDIA #5: SELECT set_config('lock_timeout', '2s', false) suppresses PG104.
	fSetCfg := &migdir.File{
		Name:  "20260101000013_setcfg.sql",
		Bytes: []byte("SELECT set_config('lock_timeout', '2s', false);\nALTER TABLE \"users\" ADD COLUMN \"a\" TEXT;"),
	}
	repSetCfg, err := lint.AnalyzeFiles([]*migdir.File{fSetCfg}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repSetCfg, "PG104") {
		t.Fatalf("expected no PG104 after set_config('lock_timeout', '2s', false), got: %+v", repSetCfg.Files)
	}

	// MÉDIA #6: statement-level -- atlas:nolint PG104 on stmt 1 must NOT suppress PG104 on stmt 2.
	fNolintStmt := &migdir.File{
		Name: "20260101000014_nolint_stmt.sql",
		Bytes: []byte(`-- atlas:nolint PG104
ALTER TABLE "users" ADD COLUMN "a" TEXT;
ALTER TABLE "users" ADD COLUMN "b" TEXT;
`),
	}
	repNolint, err := lint.AnalyzeFiles([]*migdir.File{fNolintStmt}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(repNolint, "PG104") {
		t.Fatalf("expected PG104 on second statement when only first had nolint, got: %+v", repNolint.Files)
	}

	// MÉDIA #7: PG106 must NOT false-positive when volatile function is in CHECK clause after constant DEFAULT.
	fCheck := &migdir.File{
		Name:  "20260101000015_check.sql",
		Bytes: []byte(`ALTER TABLE "users" ADD COLUMN "score" INT NOT NULL DEFAULT 0 CHECK (random() > 0);`),
	}
	repCheck, err := lint.AnalyzeFiles([]*migdir.File{fCheck}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repCheck, "PG106") {
		t.Fatalf("expected no PG106 when volatile function is in CHECK rather than DEFAULT, got: %+v", repCheck.Files)
	}

	// BAIXA #9: index named "on" on table created in same file must NOT false-positive PG101.
	fIdxOn := &migdir.File{
		Name: "20260101000016_idx_on.sql",
		Bytes: []byte(`
CREATE TABLE "orders" ("id" INT PRIMARY KEY);
CREATE INDEX "on" ON "orders" ("id");
`),
	}
	repIdxOn, err := lint.AnalyzeFiles([]*migdir.File{fIdxOn}, lint.Options{Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(repIdxOn, "PG101") {
		t.Fatalf("expected no PG101 for index named 'on' on table created in same file, got: %+v", repIdxOn.Files)
	}
}
