package controlplane

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/platform"
)

// TestWarnBaseImageWithoutDigest pins the start-up warning for a base
// image reference that names no digest (technical plan §5.3, the owner's
// decision of 2026-12-16): exactly one warning, naming the reference, for
// a tag or the unset default, and none for a digest-pinned reference.
func TestWarnBaseImageWithoutDigest(t *testing.T) {
	pinned := "registry.example/narvi/sandbox@sha256:" + strings.Repeat("5e", 32)
	tests := []struct {
		name     string
		ref      string
		wantWarn bool
	}{
		{name: "the unset default, a placeholder tag", ref: platform.DefaultSandboxBaseImage, wantWarn: true},
		{name: "a tag", ref: "registry.example/narvi/sandbox:v1", wantWarn: true},
		{name: "a digest-pinned reference", ref: pinned, wantWarn: false},
		{name: "a tag and a digest", ref: "registry.example/narvi/sandbox:v1@sha256:" + strings.Repeat("5e", 32), wantWarn: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			warnBaseImageWithoutDigest(slog.New(slog.NewJSONHandler(&buf, nil)), tc.ref)

			var records []map[string]any
			for line := range strings.Lines(buf.String()) {
				var record map[string]any
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatalf("log line %q: %v", line, err)
				}
				records = append(records, record)
			}
			if !tc.wantWarn {
				if len(records) != 0 {
					t.Fatalf("logged %d records for a digest-pinned reference, want none: %s", len(records), buf.String())
				}
				return
			}
			if len(records) != 1 {
				t.Fatalf("logged %d records, want exactly one warning: %s", len(records), buf.String())
			}
			if records[0]["level"] != "WARN" || records[0]["image"] != tc.ref {
				t.Errorf("record = %v, want one WARN naming image %q", records[0], tc.ref)
			}
		})
	}
}
