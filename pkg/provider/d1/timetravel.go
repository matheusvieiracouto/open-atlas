package d1

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// TimeTravelWarning explicitly documents Cloudflare D1's destructive in-place restore
	// semantics, retention windows, and rate limits (D1-06).
	TimeTravelWarning = "AVISO: Time Travel do Cloudflare D1 executa restore in-place DESTRUTIVO " +
		"(retenção: 7d Free / 30d Paid; limite: 10 restores em 10min). " +
		"Sempre valide o bookmark antes de executar restore."
)

// TimeTravelBookmark records a Cloudflare D1 Time Travel recovery point (D1-06).
type TimeTravelBookmark struct {
	DatabaseID string    `json:"database_id"`
	Bookmark   string    `json:"bookmark"`
	CapturedAt time.Time `json:"captured_at"`
	Source     string    `json:"source"` // "meta.bookmark" | "time_travel_endpoint"
	Warning    string    `json:"warning"`
}

// WriteAuditBookmark atomically writes the captured Time Travel bookmark to
// <baseDir>/.stratum/d1_bookmarks/<database_id>.json with 0700 dir / 0600 file permissions.
func WriteAuditBookmark(baseDir string, bm TimeTravelBookmark) (string, error) {
	if strings.TrimSpace(bm.DatabaseID) == "" {
		return "", fmt.Errorf("d1: bookmark database_id is empty")
	}
	if strings.TrimSpace(bm.Bookmark) == "" {
		return "", fmt.Errorf("d1: bookmark value is empty")
	}
	if bm.CapturedAt.IsZero() {
		bm.CapturedAt = time.Now().UTC()
	}
	if bm.Warning == "" {
		bm.Warning = TimeTravelWarning
	}
	safeID := sanitizeBookmarkFilename(bm.DatabaseID)
	dir := filepath.Join(filepath.Clean(baseDir), ".stratum", "d1_bookmarks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("d1: create bookmark audit dir: %w", err)
	}
	dest := filepath.Join(dir, safeID+".json")
	data, err := json.MarshalIndent(bm, "", "  ")
	if err != nil {
		return "", fmt.Errorf("d1: marshal bookmark: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".bm-*.tmp")
	if err != nil {
		return "", fmt.Errorf("d1: create temp bookmark file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("d1: chmod temp bookmark: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("d1: write temp bookmark: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("d1: sync temp bookmark: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("d1: close temp bookmark: %w", err)
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return "", fmt.Errorf("d1: rename bookmark audit file: %w", err)
	}
	cleanup = false
	return dest, nil
}

func sanitizeBookmarkFilename(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}
