package migdir

import (
	"testing"
)

func TestAtlasPos_MIG14(t *testing.T) {
	t.Run("sql_and_hcl_canonical_formats", func(t *testing.T) {
		src := []byte(`-- atlas:pos users[type=table] models/user.go:12
CREATE TABLE users (id INTEGER PRIMARY KEY);
-- atlas:pos public.orders[type=table] src/entities/order.ts:45-60
-- atlas:pos idx_users_email models/user.go:18:4
# atlas:pos users_view[type=view] schema/views.hcl:9
// atlas:pos win_tbl C:\repo\models\item.go:33
`)
		positions, err := ParseAtlasPos(src)
		if err != nil {
			t.Fatalf("ParseAtlasPos failed: %v", err)
		}
		if len(positions) != 5 {
			t.Fatalf("expected 5 atlas:pos directives, got %d: %+v", len(positions), positions)
		}

		if positions[0].Target != "users" || positions[0].Kind != "table" || positions[0].File != "models/user.go" || positions[0].Line != 12 {
			t.Fatalf("unexpected pos[0]: %+v", positions[0])
		}
		if positions[1].Target != "public.orders" || positions[1].Kind != "table" || positions[1].File != "src/entities/order.ts" || positions[1].Line != 45 || positions[1].EndLine != 60 {
			t.Fatalf("unexpected pos[1]: %+v", positions[1])
		}
		if positions[2].Target != "idx_users_email" || positions[2].Kind != "" || positions[2].File != "models/user.go" || positions[2].Line != 18 || positions[2].Column != 4 {
			t.Fatalf("unexpected pos[2]: %+v", positions[2])
		}
		if positions[3].Target != "users_view" || positions[3].Kind != "view" || positions[3].File != "schema/views.hcl" || positions[3].Line != 9 {
			t.Fatalf("unexpected pos[3]: %+v", positions[3])
		}
		if positions[4].Target != "win_tbl" || positions[4].File != `C:\repo\models\item.go` || positions[4].Line != 33 {
			t.Fatalf("unexpected pos[4]: %+v", positions[4])
		}

		// File method wrapper
		f := &File{Name: "001_init.sql", Bytes: src}
		fPos, err := f.PosDirectives()
		if err != nil || len(fPos) != 5 {
			t.Fatalf("File.PosDirectives failed: len=%d err=%v", len(fPos), err)
		}
	})

	t.Run("malformed_directives_rejected", func(t *testing.T) {
		badCases := []string{
			"-- atlas:pos",
			"-- atlas:pos users",
			"-- atlas:pos users models/user.go",
			"-- atlas:pos users models/user.go:abc",
			"-- atlas:pos users models/user.go:20-10",
			"-- atlas:pos users[type=] models/user.go:10",
			"-- atlas:pos users[bad=x] models/user.go:10",
		}
		for _, tc := range badCases {
			if _, err := ParseAtlasPos([]byte(tc)); err == nil {
				t.Errorf("expected error for malformed directive %q, got nil", tc)
			}
		}
	})
}

func TestAtlasPos_MIG14_ValidateDirIntegration(t *testing.T) {
	// Quoted path with spaces and normal comment starting with atlas:pos-info
	positions, err := ParseAtlasPos([]byte(`-- atlas:pos-info ignored normal comment
-- atlas:pos users[type=table,schema=public] "models/my user.go:42"
`))
	if err != nil {
		t.Fatalf("ParseAtlasPos quoted/comment failed: %v", err)
	}
	if len(positions) != 1 || positions[0].File != "models/my user.go" || positions[0].Line != 42 || positions[0].Kind != "table" {
		t.Fatalf("unexpected parsed pos: %+v", positions)
	}

	// ValidateDir must reject malformed -- atlas:pos in migration file
	tmp := t.TempDir()
	dir, err := Open("file://" + tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000001_bad_pos.sql", []byte("-- atlas:pos broken_without_file\nCREATE TABLE t (id INT);\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateDir(dir, "sqlite"); err == nil {
		t.Fatal("expected ValidateDir to fail on malformed -- atlas:pos directive")
	}
}
