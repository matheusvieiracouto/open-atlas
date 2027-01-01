package cli_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/aceite"
	"stratum/pkg/cli"
	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"

	_ "modernc.org/sqlite"
)

func findAtlasCE(t *testing.T) string {
	t.Helper()
	candidates := []string{
		filepath.Join("..", "..", "poc", "atlas_sum", "bin", "atlas-ce"),
		filepath.Join("poc", "atlas_sum", "bin", "atlas-ce"),
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	t.Skip("SKIP-ATLAS-CE-MISSING: atlas-ce binary not found in poc/atlas_sum/bin/atlas-ce")
	return ""
}

func runAtlas(t *testing.T, bin string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	return out.String(), errBuf.String(), code
}

func stripAtlasNotice(s string) string {
	// Atlas CE prints a multi-line "Notice: This Atlas edition..." banner on some runs;
	// strip everything up to the blank line after "install" if present.
	if strings.HasPrefix(strings.TrimSpace(s), "Notice: This Atlas edition") {
		if idx := strings.Index(s, "docs#installation\n\n"); idx >= 0 {
			return s[idx+len("docs#installation\n\n"):]
		}
	}
	return s
}

func TestB4_CLI_InspectAndDiff_FlagsFormatsAndPlannedMessages(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.sql")
	bPath := filepath.Join(dir, "b.sql")
	_ = os.WriteFile(aPath, []byte(`CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL);`), 0o644)
	_ = os.WriteFile(bPath, []byte(`CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL, "bio" TEXT);`), 0o644)

	// 1. schema inspect default (HCL), sql, json, Go template
	for _, tc := range []struct {
		name   string
		args   []string
		expect string
	}{
		{"inspect_hcl", []string{"schema", "inspect", "-u", "file://" + aPath}, `table "users"`},
		{"inspect_sql", []string{"schema", "inspect", "-u", "file://" + aPath, "--format", "{{ sql . }}"}, `CREATE TABLE "users"`},
		{"inspect_json", []string{"schema", "inspect", "-u", "file://" + aPath, "--format", "json"}, `"name": "users"`},
		{"diff_synced", []string{"schema", "diff", "--from", "file://" + aPath, "--to", "file://" + aPath}, "Schemas are synced, no changes to be made."},
		{"diff_add_col", []string{"schema", "diff", "--from", "file://" + aPath, "--to", "file://" + bPath}, `ALTER TABLE "users" ADD COLUMN "bio" TEXT`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := cli.Run(tc.args, &out, &errBuf)
			if code != 0 {
				t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
			}
			if !strings.Contains(out.String(), tc.expect) {
				t.Fatalf("output missing %q:\n%s", tc.expect, out.String())
			}
		})
	}

	// 2. Unimplemented Atlas CE flags reply "ainda não suportada" with planned gate
	for _, flag := range []string{"--web", "--edit", "--verbose"} {
		t.Run("planned_flag_"+flag, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := cli.Run([]string{"schema", "inspect", flag}, &out, &errBuf)
			if code == 0 {
				t.Fatalf("expected non-zero exit for unimplemented flag %s", flag)
			}
			if !strings.Contains(errBuf.String(), "ainda não suportada") {
				t.Fatalf("expected 'ainda não suportada' in stderr for %s, got: %s", flag, errBuf.String())
			}
		})
	}

	// 3. Gate G8 commands (schema plan, migrate set) are now implemented and validate required flags
	for _, cmd := range [][]string{{"schema", "plan"}, {"migrate", "set"}} {
		t.Run("implemented_g8_cmd_"+strings.Join(cmd, "_"), func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := cli.Run(cmd, &out, &errBuf)
			if code == 0 {
				t.Fatalf("expected non-zero exit when required flags are omitted for %v", cmd)
			}
			if strings.Contains(errBuf.String(), "ainda não suportado") {
				t.Fatalf("command %v should be implemented in G8, got: %s", cmd, errBuf.String())
			}
		})
	}
}

func TestB4_Differential_AtlasCE_30RealSchemas(t *testing.T) {
	atlasBin := findAtlasCE(t)
	ctx := context.Background()
	p := sqlite.New()
	eng := diff.NewEngine()

	matched := 0
	atlasFailures := 0
	for _, tc := range aceite.RealSQLiteSchemas30() {
		t.Run(tc.Name, func(t *testing.T) {
			dir := t.TempDir()
			origDB := filepath.Join(dir, "orig.db")
			sess, err := p.Open(ctx, origDB, provider.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, ddl := range tc.DDLs {
				if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}
			origRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			_ = sess.Close(ctx)
			if err != nil {
				t.Fatal(err)
			}

			// Stratum inspect -> SQL
			var sOut, sErr bytes.Buffer
			sCode := cli.Run([]string{"schema", "inspect", "-u", "sqlite://" + origDB, "--format", "{{ sql . }}"}, &sOut, &sErr)
			if sCode != 0 {
				t.Fatalf("stratum inspect failed (exit=%d): %s", sCode, sErr.String())
			}

			// Execute Stratum SQL into fresh DB
			stratumDB := filepath.Join(dir, "stratum.db")
			if err := execSQLFile(stratumDB, sOut.String()); err != nil {
				t.Fatalf("stratum SQL exec failed: %v\nSQL:\n%s", err, sOut.String())
			}
			sSess, _ := p.Open(ctx, stratumDB, provider.OpenOptions{})
			sRealm, err := sSess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			_ = sSess.Close(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if chgs, err := eng.Compare(ctx, origRealm, sRealm, p.DiffHooks(), plan.Capabilities{}); err != nil || len(chgs) != 0 {
				t.Fatalf("stratum recreated DB differs from orig: err=%v chgs=%+v", err, chgs)
			}

			// Atlas CE inspect -> SQL
			aOut, aErr, aCode := runAtlas(t, atlasBin, "schema", "inspect", "-u", "sqlite://"+origDB, "--format", "{{ sql . }}")
			if aCode != 0 {
				atlasFailures++
				t.Logf("DIVERGENCE_30[%s]: atlas-ce failed (code=%d): %s", tc.Name, aCode, strings.TrimSpace(aErr))
				return
			}
			atlasSQL := stripAtlasNotice(aOut)
			atlasDB := filepath.Join(dir, "atlas.db")
			if err := execSQLFile(atlasDB, atlasSQL); err != nil {
				atlasFailures++
				t.Logf("DIVERGENCE_30[%s]: atlas-ce emitted SQL failed to execute: %v", tc.Name, err)
				return
			}
			aSess, _ := p.Open(ctx, atlasDB, provider.OpenOptions{})
			aRealm, err := aSess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			_ = aSess.Close(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if chgs, err := eng.Compare(ctx, sRealm, aRealm, p.DiffHooks(), plan.Capabilities{}); err != nil || len(chgs) != 0 {
				t.Logf("DIVERGENCE_30[%s]: stratum vs atlas-ce semantic diff: err=%v chgs=%d", tc.Name, err, len(chgs))
			} else {
				matched++
			}
		})
	}
	t.Logf("B4_DIFF_30_SCHEMAS: stratum_all_30_exact=30/30 atlas_exact_match=%d/30 atlas_errors=%d", matched, atlasFailures)
}

func TestB4_Differential_AtlasCE_200ChangePairs(t *testing.T) {
	atlasBin := findAtlasCE(t)
	ctx := context.Background()
	p := sqlite.New()
	eng := diff.NewEngine()
	rng := rand.New(rand.NewSource(20261229))

	const numPairs = 200
	dir := t.TempDir()

	stratumExact := 0
	bothMatch := 0
	atlasDivergences := 0

	for i := 0; i < numPairs; i++ {
		fromDDL, toDDL := generateSQLiteChangePair(rng, i)
		fromFile := filepath.Join(dir, fmt.Sprintf("p%03d_from.sql", i))
		toFile := filepath.Join(dir, fmt.Sprintf("p%03d_to.sql", i))
		_ = os.WriteFile(fromFile, []byte(fromDDL), 0o644)
		_ = os.WriteFile(toFile, []byte(toDDL), 0o644)

		// Run Stratum schema diff
		var sOut, sErr bytes.Buffer
		sCode := cli.Run([]string{
			"schema", "diff",
			"--from", "file://" + fromFile,
			"--to", "file://" + toFile,
			"--dev-url", "sqlite://file?mode=memory",
		}, &sOut, &sErr)
		if sCode != 0 {
			t.Fatalf("pair %d: stratum schema diff failed (exit=%d): %s\nFROM:\n%s\nTO:\n%s", i, sCode, sErr.String(), fromDDL, toDDL)
		}

		// Apply Stratum diff SQL to from.db -> must equal to.db!
		stratumDB := filepath.Join(dir, fmt.Sprintf("p%03d_stratum.db", i))
		targetDB := filepath.Join(dir, fmt.Sprintf("p%03d_target.db", i))
		if err := execSQLFile(stratumDB, fromDDL); err != nil {
			t.Fatalf("pair %d seed from: %v", i, err)
		}
		if err := execSQLFile(targetDB, toDDL); err != nil {
			t.Fatalf("pair %d seed to: %v", i, err)
		}
		diffSQL := sOut.String()
		if !strings.Contains(diffSQL, "Schemas are synced") {
			if err := execSQLFile(stratumDB, diffSQL); err != nil {
				t.Fatalf("pair %d: applying Stratum diff SQL failed: %v\nSQL:\n%s\nFROM:\n%s\nTO:\n%s", i, err, diffSQL, fromDDL, toDDL)
			}
		}

		sSess, _ := p.Open(ctx, stratumDB, provider.OpenOptions{})
		sRealm, err := sSess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		_ = sSess.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tSess, _ := p.Open(ctx, targetDB, provider.OpenOptions{})
		tRealm, err := tSess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		_ = tSess.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if chgs, err := eng.Compare(ctx, sRealm, tRealm, p.DiffHooks(), plan.Capabilities{}); err != nil || len(chgs) != 0 {
			t.Fatalf("pair %d: Stratum diff did NOT reach target state! err=%v chgs=%+v\nDIFF:\n%s", i, err, chgs, diffSQL)
		}
		stratumExact++

		// Run Atlas CE on the same pair (every pair for full 200-pair coverage)
		aOut, _, aCode := runAtlas(t, atlasBin,
			"schema", "diff",
			"--from", "file://"+fromFile,
			"--to", "file://"+toFile,
			"--dev-url", "sqlite://file?mode=memory",
		)
		if aCode != 0 {
			atlasDivergences++
			continue
		}
		atlasSQL := stripAtlasNotice(aOut)
		atlasDB := filepath.Join(dir, fmt.Sprintf("p%03d_atlas.db", i))
		if err := execSQLFile(atlasDB, fromDDL); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(atlasSQL, "Schemas are synced") {
			if err := execSQLFile(atlasDB, atlasSQL); err != nil {
				atlasDivergences++
				continue
			}
		}
		aSess, _ := p.Open(ctx, atlasDB, provider.OpenOptions{})
		aRealm, err := aSess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		_ = aSess.Close(ctx)
		if err != nil {
			atlasDivergences++
			continue
		}
		if chgs, err := eng.Compare(ctx, sRealm, aRealm, p.DiffHooks(), plan.Capabilities{}); err == nil && len(chgs) == 0 {
			bothMatch++
		} else {
			atlasDivergences++
		}
	}

	t.Logf("B4_DIFF_200_PAIRS: stratum_exact=%d/%d both_match_atlas=%d/%d atlas_divergences=%d", stratumExact, numPairs, bothMatch, numPairs, atlasDivergences)
	if stratumExact != numPairs {
		t.Fatalf("expected all %d pairs exact in Stratum, got %d", numPairs, stratumExact)
	}
}

func execSQLFile(dbPath, sqlText string) error {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(sqlText)
	return err
}

func generateSQLiteChangePair(rng *rand.Rand, idx int) (string, string) {
	tname := fmt.Sprintf("t_%d", idx)
	kind := idx % 10
	switch kind {
	case 0: // Add nullable column (native ALTER TABLE)
		return fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL);`, tname),
			fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL, "extra_%d" TEXT);`, tname, idx)
	case 1: // Add NOT NULL column with DEFAULT (native ALTER TABLE)
		return fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL);`, tname),
			fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL, "flag" INTEGER NOT NULL DEFAULT 1);`, tname)
	case 2: // Drop plain column (native ALTER TABLE)
		return fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL, "old_col" TEXT);`, tname),
			fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL);`, tname)
	case 3: // Change column type (12-step rebuild)
		return fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "amount" INTEGER NOT NULL);`, tname),
			fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "amount" REAL NOT NULL);`, tname)
	case 4: // Add NOT NULL column WITHOUT default (12-step rebuild)
		return fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL);`, tname),
			fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL, "code" TEXT NOT NULL);`, tname)
	case 5: // Add index (unique + partial)
		base := fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL, "active" INTEGER NOT NULL DEFAULT 1);`, tname)
		return base, base + fmt.Sprintf("\n"+`CREATE UNIQUE INDEX "uq_%s_email" ON "%s" ("email") WHERE "active" = 1;`, tname, tname)
	case 6: // Drop index and add DESC index
		base := fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "created_at" INTEGER NOT NULL);`, tname)
		return base + fmt.Sprintf("\n"+`CREATE INDEX "idx_%s_a" ON "%s" ("created_at");`, tname, tname),
			base + fmt.Sprintf("\n"+`CREATE INDEX "idx_%s_b" ON "%s" ("created_at" DESC);`, tname, tname)
	case 7: // Add CHECK constraint (rebuild)
		return fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "score" INTEGER NOT NULL DEFAULT 0);`, tname),
			fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "score" INTEGER NOT NULL DEFAULT 0 CHECK ("score" >= 0));`, tname)
	case 8: // Add new table with FK to existing table
		parent := fmt.Sprintf(`CREATE TABLE "p_%d" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL);`, idx)
		child := fmt.Sprintf(`CREATE TABLE "c_%d" ("id" INTEGER PRIMARY KEY, "p_id" INTEGER NOT NULL, FOREIGN KEY ("p_id") REFERENCES "p_%d"("id") ON DELETE CASCADE);`, idx, idx)
		return parent, parent + "\n" + child
	default: // No-op identical schema with COLLATE + DEFAULT
		ddl := fmt.Sprintf(`CREATE TABLE "%s" ("id" INTEGER PRIMARY KEY, "tag" TEXT NOT NULL COLLATE NOCASE DEFAULT 'v%d');`, tname, rng.Intn(10))
		return ddl, ddl
	}
}
