// This file is "package boot" (white-box) so it can stand in for the
// image build's linker stamp by setting stampedAgentVersion directly.
package boot

import (
	"reflect"
	"strings"
	"testing"
)

// fingerprintSessionConfig is a valid SESSION_CONFIG document in mode,
// with extra appended to its fields (`,"imageDigest":"..."`, or "").
func fingerprintSessionConfig(mode, extra string) string {
	return `{"bootMode":"` + mode + `","controlPlaneWsUrl":"wss://cp.example.com/sessions/s/ws?type=sandbox",` +
		`"correlationId":null,"gen":2,"repos":[{"name":"repo1","url":"https://example.com/repo1.git","branch":null}],` +
		`"sandboxId":"5b1c1e2e-6b1a-4b1a-9b1a-6b1a4b1a9b1a","sandboxToken":"tok","sessionId":"sess-1"` + extra + `}`
}

// TestLoad_FingerprintIsTheBinarysAndWhatSessionConfigStates pins where
// the boot fingerprint's two values come from (technical plan §5.3): the
// version is the commit the image build stamped into the binary, "dev"
// without the stamp, and the digest is the one SESSION_CONFIG states,
// "unknown" without one. Neither is read from the
// environment: NARVI_AGENT_VERSION and NARVI_IMAGE_DIGEST, set here in
// every case, change nothing.
func TestLoad_FingerprintIsTheBinarysAndWhatSessionConfigStates(t *testing.T) {
	const commit = "3f9c2a1b7d4e6f8091a2b3c4d5e6f708192a3b4c"
	digest := "sha256:" + strings.Repeat("5e", 32)
	tests := []struct {
		name          string
		stamp         string
		mode          string
		sessionConfig string
		wantVersion   string
		wantDigest    string
	}{
		{name: "an unstamped binary with no SESSION_CONFIG", mode: "fresh", wantVersion: "dev", wantDigest: "unknown"},
		{name: "a stamped binary booted from a digest-pinned reference", stamp: commit, mode: "fresh",
			sessionConfig: fingerprintSessionConfig("fresh", `,"imageDigest":"`+digest+`"`), wantVersion: commit, wantDigest: digest},
		{name: "a repo image booted from a digest-pinned reference", stamp: commit, mode: "repo_image",
			sessionConfig: fingerprintSessionConfig("repo_image", `,"imageDigest":"`+digest+`"`), wantVersion: commit, wantDigest: digest},
		{name: "a reference that names no digest states none", stamp: commit, mode: "fresh",
			sessionConfig: fingerprintSessionConfig("fresh", ""), wantVersion: commit, wantDigest: "unknown"},
		{name: "a restore states none", stamp: commit, mode: "snapshot_restore",
			sessionConfig: fingerprintSessionConfig("snapshot_restore", ""), wantVersion: commit, wantDigest: "unknown"},
		{name: "an unstamped binary booted from a digest-pinned reference", mode: "fresh",
			sessionConfig: fingerprintSessionConfig("fresh", `,"imageDigest":"`+digest+`"`), wantVersion: "dev", wantDigest: digest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			saved := stampedAgentVersion
			stampedAgentVersion = tc.stamp
			t.Cleanup(func() { stampedAgentVersion = saved })
			t.Setenv("NARVI_BOOT_MODE", tc.mode)
			t.Setenv("NARVI_SESSION_CONFIG", tc.sessionConfig)
			t.Setenv("NARVI_SANDBOX_ID", "")
			t.Setenv("NARVI_AGENT_VERSION", "9.9.9")
			t.Setenv("NARVI_IMAGE_DIGEST", "sha256:"+strings.Repeat("99", 32))

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.AgentVersion != tc.wantVersion {
				t.Errorf("AgentVersion = %q, want %q", cfg.AgentVersion, tc.wantVersion)
			}
			if AgentVersion() != tc.wantVersion {
				t.Errorf("AgentVersion() = %q, want %q", AgentVersion(), tc.wantVersion)
			}
			if cfg.ImageDigest != tc.wantDigest {
				t.Errorf("ImageDigest = %q, want %q", cfg.ImageDigest, tc.wantDigest)
			}
		})
	}
}

// TestAgentVersionLinkerSymbol_NamesTheStampedVariable pins the symbol
// the image build's -X flag sets to this package's path: a symbol the
// linker cannot find is silently ignored, which would leave every image
// reporting "dev". The variable's own name is checked by
// cmd/sandbox-agent's build of the binary with that flag.
func TestAgentVersionLinkerSymbol_NamesTheStampedVariable(t *testing.T) {
	want := reflect.TypeFor[Config]().PkgPath() + ".stampedAgentVersion"
	if AgentVersionLinkerSymbol != want {
		t.Fatalf("AgentVersionLinkerSymbol = %q, want %q", AgentVersionLinkerSymbol, want)
	}
}
