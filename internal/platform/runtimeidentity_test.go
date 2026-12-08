package platform_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// TestImageRuntimeIdentity: the image fingerprint and the cache lineage
// key take this value, so a change to any runtime the image carries, to
// pi's Node or to any of pi's pinned files must change it.
func TestImageRuntimeIdentity(t *testing.T) {
	base := piruntime.Pinned{Runtime: "pi", PiVersion: "1.8.0", PiAIVersion: "1.8.0", NodeVersion: "24.23.0", Digest: strings.Repeat("a", 64)}
	const want = "opencode@1.17.15;pi@1.8.0;node@24.23.0;pin@" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if got := platform.ImageRuntimeIdentity("1.17.15", base); got != want {
		t.Fatalf("ImageRuntimeIdentity() = %q, want %q", got, want)
	}
	tests := []struct {
		name     string
		openCode string
		edit     func(p *piruntime.Pinned)
	}{
		{"opencode version", "1.17.16", func(*piruntime.Pinned) {}},
		{"pi version", "1.17.15", func(p *piruntime.Pinned) { p.PiVersion = "1.8.1" }},
		{"node version", "1.17.15", func(p *piruntime.Pinned) { p.NodeVersion = "24.23.1" }},
		{"pin digest", "1.17.15", func(p *piruntime.Pinned) { p.Digest = strings.Repeat("b", 64) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := base
			tt.edit(&p)
			if got := platform.ImageRuntimeIdentity(tt.openCode, p); got == want {
				t.Errorf("ImageRuntimeIdentity() = %q unchanged after a change to the %s", got, tt.name)
			}
		})
	}
}

// TestLoad_ImageRuntimeIdentity: Load composes the identity from the
// OpenCode version and the embedded pin, and NARVI_OPENCODE_RUNTIME_VERSION
// moves only its OpenCode part.
func TestLoad_ImageRuntimeIdentity(t *testing.T) {
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, override, wantOpenCode string
	}{
		{"default", "", platform.DefaultOpenCodeRuntimeVersion()},
		{"overridden", "1.18.0", "1.18.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			if tt.override != "" {
				t.Setenv("NARVI_OPENCODE_RUNTIME_VERSION", tt.override)
			}
			cfg, err := platform.Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if want := platform.ImageRuntimeIdentity(tt.wantOpenCode, pin); cfg.ImageRuntimeIdentity != want {
				t.Errorf("Load().ImageRuntimeIdentity = %q, want %q", cfg.ImageRuntimeIdentity, want)
			}
		})
	}
}

// TestDefaultOpenCodeRuntimeVersion_IsTheOneCIInstalls: CI installs OpenCode
// by its own literal; it must be the version the control plane fingerprints
// images with.
func TestDefaultOpenCodeRuntimeVersion_IsTheOneCIInstalls(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	installs := regexp.MustCompile(`opencode-ai@([^\s"']+)`).FindAllStringSubmatch(string(raw), -1)
	if len(installs) == 0 {
		t.Fatal("ci.yml installs no opencode-ai@<version>")
	}
	for _, m := range installs {
		if m[1] != platform.DefaultOpenCodeRuntimeVersion() {
			t.Errorf("ci.yml installs opencode-ai@%s, the control plane fingerprints images with %s", m[1], platform.DefaultOpenCodeRuntimeVersion())
		}
	}
}
