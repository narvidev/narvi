package postgres_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestModelRouterParametersAreAppendOnly pins the model router's versions
// as append-only (technical plan §50.2, migrations/000211): no query
// updates, deletes or truncates model_router_parameters, and its one
// insert writes nothing for content already saved rather than overwriting
// it. A version a shadow record names must keep meaning what it meant.
func TestModelRouterParametersAreAppendOnly(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("queries", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("read the queries: %v (%d files)", err, len(files))
	}
	write := regexp.MustCompile(`(?is)\b(UPDATE|DELETE\s+FROM|TRUNCATE(\s+TABLE)?)\s+model_router_parameters\b`)
	insert := regexp.MustCompile(`(?is)INSERT\s+INTO\s+model_router_parameters\b[^;]*;`)
	inserts := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		text := string(raw)
		if loc := write.FindStringIndex(text); loc != nil {
			t.Errorf("%s writes model_router_parameters in place (%q): a version is never edited or deleted", f, text[loc[0]:loc[1]])
		}
		for _, stmt := range insert.FindAllString(text, -1) {
			inserts++
			if !strings.Contains(stmt, "ON CONFLICT (content_sha256) DO NOTHING") {
				t.Errorf("%s inserts into model_router_parameters without ON CONFLICT (content_sha256) DO NOTHING: %s", f, stmt)
			}
		}
	}
	if inserts != 1 {
		t.Fatalf("%d inserts into model_router_parameters, want the one", inserts)
	}
}
