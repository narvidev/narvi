package imagebuild

import (
	"errors"
	"strings"
	"testing"
)

func TestReferenceDigest(t *testing.T) {
	sha256Hex := strings.Repeat("ab", 32)
	sha512Hex := strings.Repeat("cd", 64)
	tests := []struct {
		name    string
		ref     string
		want    string
		wantErr bool
	}{
		{name: "a digest-pinned reference names its digest", ref: "registry.example/narvi/sandbox@sha256:" + sha256Hex, want: "sha256:" + sha256Hex},
		{name: "a tag and a digest name the digest", ref: "registry.example:5000/narvi/sandbox:v1@sha256:" + sha256Hex, want: "sha256:" + sha256Hex},
		{name: "a sha512 digest", ref: "narvi/sandbox@sha512:" + sha512Hex, want: "sha512:" + sha512Hex},
		{name: "a tag names none", ref: "narvi/sandbox-agent:placeholder", want: ""},
		{name: "a registry port and a tag name none", ref: "registry.example:5000/narvi/sandbox:latest", want: ""},
		{name: "a bare name names none", ref: "narvi/sandbox", want: ""},
		{name: "a provider's image id names none", ref: "im-01J8ZK3", want: ""},
		{name: "no reference names none", ref: "", want: ""},
		{name: "a digest alone, with no image", ref: "@sha256:" + sha256Hex, wantErr: true},
		{name: "a short hash", ref: "narvi/sandbox@sha256:abc123", wantErr: true},
		{name: "an uppercase hash", ref: "narvi/sandbox@sha256:" + strings.ToUpper(sha256Hex), wantErr: true},
		{name: "an unregistered algorithm", ref: "narvi/sandbox@md5:" + strings.Repeat("ab", 16), wantErr: true},
		{name: "a sha256 hash under sha512", ref: "narvi/sandbox@sha512:" + sha256Hex, wantErr: true},
		{name: "nothing after the @", ref: "narvi/sandbox@", wantErr: true},
		{name: "two @", ref: "narvi@sandbox@sha256:" + sha256Hex, wantErr: true},
		{name: "trailing text after the digest", ref: "narvi/sandbox@sha256:" + sha256Hex + " ", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReferenceDigest(tc.ref)
			if tc.wantErr {
				if !errors.Is(err, ErrMalformedReferenceDigest) || got != "" {
					t.Fatalf("ReferenceDigest(%q) = (%q, %v), want (\"\", ErrMalformedReferenceDigest)", tc.ref, got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ReferenceDigest(%q) = (%q, %v), want (%q, nil)", tc.ref, got, err, tc.want)
			}
		})
	}
}
