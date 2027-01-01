package sqlcheck

import "testing"

func TestR4_ValidateCollationNamePostgres(t *testing.T) {
	valid := []string{"en-US", "en_US.UTF-8", "C.UTF-8", "und-x-icu", "POSIX", "NOCASE"}
	for _, c := range valid {
		if err := ValidateCollationName(c); err != nil {
			t.Errorf("ValidateCollationName(%q) unexpected error: %v", c, err)
		}
	}
	invalid := []string{"NOCASE; DROP TABLE t", "en-US -- comment", "en US", "1bad", "'quoted'"}
	for _, c := range invalid {
		if err := ValidateCollationName(c); err == nil {
			t.Errorf("ValidateCollationName(%q) expected error, got nil", c)
		}
	}
}

func TestR4_DialectAliasesPGAndSQLite3(t *testing.T) {
	if _, err := ValidateDefault("sqlite3", "CURRENT_TIMESTAMP"); err != nil {
		t.Errorf("ValidateDefault(sqlite3, CURRENT_TIMESTAMP) unexpected error: %v", err)
	}
	if _, err := ValidateDefault("sqlite3", "now()"); err == nil {
		t.Errorf("ValidateDefault(sqlite3, now()) expected error for SQLite dialect alias sqlite3")
	}
	if err := ValidateTypeForDialect("pg", "integer"); err != nil {
		t.Errorf("ValidateTypeForDialect(pg, integer) unexpected error: %v", err)
	}
}
