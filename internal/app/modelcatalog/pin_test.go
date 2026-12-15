package modelcatalog_test

import (
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/piruntime"
)

// TestPiCatalog_SourceIsThePinnedPiAI: the catalogue names the pi-ai
// package and version the lockfile pins; a pi bump that does not
// regenerate it fails here as well as in CI's drift step.
func TestPiCatalog_SourceIsThePinnedPiAI(t *testing.T) {
	t.Parallel()

	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	src := modelcatalog.PiCatalog().Source
	if src.Package != piruntime.PiAIPackage {
		t.Errorf("source package = %q, want %q", src.Package, piruntime.PiAIPackage)
	}
	if src.Version != pin.PiAIVersion {
		t.Errorf("source version = %q, want the lockfile's pi-ai %q", src.Version, pin.PiAIVersion)
	}
	if _, err := time.Parse(time.RFC3339Nano, src.DataGeneratedAt); err != nil {
		t.Errorf("source dataGeneratedAt = %q: %v", src.DataGeneratedAt, err)
	}
}
