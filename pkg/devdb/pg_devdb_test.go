package devdb_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"stratum/pkg/devdb"
)

func TestValidatePGDevURL_RedactsCredentialsOnInvalidScheme(t *testing.T) {
	u := &url.URL{
		Scheme: "postgrs",
		User:   url.UserPassword("admin", "SUPERSECRET"),
		Host:   "localhost:5432",
		Path:   "/dev",
	}
	_, err := devdb.ValidatePGDevURL(context.Background(), u.String())
	if err == nil {
		t.Fatal("expected error for invalid PostgreSQL dev URL scheme")
	}
	if strings.Contains(err.Error(), "SUPERSECRET") || strings.Contains(err.Error(), "admin:") {
		t.Fatalf("credentials leaked in ValidatePGDevURL error: %v", err)
	}
}
