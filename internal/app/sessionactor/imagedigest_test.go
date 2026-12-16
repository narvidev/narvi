package sessionactor

import (
	"strings"
	"testing"
)

// TestBootImageDigest pins what a gen is told its image's digest is
// (technical plan §5.3): the digest the reference handed to the provider
// names, and none for a restore, a reference that names no digest, or a
// malformed one -- never a guessed digest.
func TestBootImageDigest(t *testing.T) {
	digest := "sha256:" + strings.Repeat("5e", 32)
	pinned := "registry.example/narvi/sandbox@" + digest
	tests := []struct {
		name    string
		restore bool
		image   string
		want    string // "" means none
		wantErr bool
	}{
		{name: "a spawn from a digest-pinned reference", image: pinned, want: digest},
		{name: "a spawn from a tag and a digest", image: "registry.example/narvi/sandbox:v1@" + digest, want: digest},
		{name: "a spawn from a tag", image: "registry.example/narvi/sandbox:v1"},
		{name: "a spawn from the placeholder", image: defaultBaseImage},
		{name: "a spawn from a provider's own image id", image: "im-01J8ZK3"},
		{name: "a restore states none, whatever the reference", restore: true, image: pinned},
		{name: "a malformed digest states none", image: "registry.example/narvi/sandbox@sha256:5e5e", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := bootImageDigest(tc.restore, tc.image)
			if (err != nil) != tc.wantErr {
				t.Fatalf("bootImageDigest error = %v, wantErr %v", err, tc.wantErr)
			}
			switch {
			case tc.want == "" && got != nil:
				t.Errorf("bootImageDigest(%v, %q) = %q, want none", tc.restore, tc.image, *got)
			case tc.want != "" && (got == nil || *got != tc.want):
				t.Errorf("bootImageDigest(%v, %q) = %v, want %q", tc.restore, tc.image, got, tc.want)
			}
		})
	}
}
