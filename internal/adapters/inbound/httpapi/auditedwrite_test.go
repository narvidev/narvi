package httpapi

import (
	"strings"
	"testing"
)

func TestAuditURL(t *testing.T) {
	const unparsed = "https://" + auditURLUnparsed
	tests := []struct {
		name, raw, want string
	}{
		{"a plain URL", "https://k8s.example.test:6443/base", "https://k8s.example.test:6443/base"},
		{"an IPv6 host", "https://[::1]:6443/base", "https://[::1]:6443/base"},
		{"an upper-case scheme", "HTTPS://k8s.example.test/base", "https://k8s.example.test/base"},
		{"user information", "https://admin:s3cret@k8s.example.test:6443/", "https://k8s.example.test:6443/"},
		{"a user alone", "https://deploy@k8s.example.test", "https://k8s.example.test"},
		{"an at sign in the password", "https://admin:p@ss@k8s.example.test/x", "https://k8s.example.test/x"},
		{"a query and a fragment", "https://k8s.example.test/x?token=s3cret#part", "https://k8s.example.test/x"},
		{"scheme-relative", "//deploy:s3cret@k8s.example.test/x", "//k8s.example.test/x"},
		{"a preview endpoint template", "pr-{pr}", "pr-{pr}"},
		{"empty", "", ""},

		// A '/', '?' or '#' in the password ends the host for url.Parse:
		// after letters, the port it reads is not a number and the URL is
		// rejected; after digits or nothing, the user name and those digits
		// read as a host and port, the rest of the password past them.
		{"a slash in the password", "https://admin:s3/cret@k8s.example.test:6443/base", unparsed},
		{"a slash after digits in the password", "https://admin:12/s3cret@k8s.example.test:6443/base", unparsed},
		{"a password opening with a slash", "https://admin:/s3cret@k8s.example.test:6443/base", unparsed},
		{"a question mark in the password", "https://admin:s3?cret@k8s.example.test:6443/base", unparsed},
		{"a question mark after digits in the password", "https://admin:12?s3cret@k8s.example.test:6443/base", unparsed},
		{"a password opening with a question mark", "https://admin:?s3cret@k8s.example.test:6443/base", unparsed},
		{"a hash in the password", "https://admin:s3#cret@k8s.example.test:6443/base", unparsed},
		{"a hash after digits in the password", "https://admin:12#s3cret@k8s.example.test:6443/base", unparsed},
		{"a password opening with a hash", "https://admin:#s3cret@k8s.example.test:6443/base", unparsed},
		{"a slash in the password of a scheme-relative URL", "//admin:12/s3cret@k8s.example.test/x", auditURLUnparsed},

		// Over-masked: an '@' past the authority is read as possible user
		// information.
		{"an at sign in the path", "https://k8s.example.test/@team/x", unparsed},
		{"an escaped at sign in the path", "https://k8s.example.test/a%40b", unparsed},
		{"an at sign in the query", "https://k8s.example.test/x?owner=a@b", unparsed},

		{"braces in the host", "https://deploy:s3cret@{{prNumber}}.preview.example.test/app?key=s3cret", unparsed},
		{"no authority after the scheme", "deploy:s3cret@k8s.example.test:6443/x?k=v", auditURLUnparsed},
		{"a path with no authority", "admin:/s3cret", auditURLUnparsed},
		{"no scheme before ://", "://admin:s3/cret@k8s.example.test", auditURLUnparsed},
		{"a scheme that is no scheme", "ht tp://admin:s3/cret@k8s.example.test", auditURLUnparsed},
		{"a scheme opening with a digit", "1https://admin:s3/cret@k8s.example.test", auditURLUnparsed},
		{"an upper-case scheme kept by the marker", "HTTPS://admin:s3/cret@k8s.example.test", unparsed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := auditURL(tt.raw)
			if got != tt.want {
				t.Errorf("auditURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
			for _, part := range []string{"admin", "deploy", "s3", "cret", "12"} {
				if strings.Contains(got, part) {
					t.Errorf("auditURL(%q) = %q holds %q, a piece of the user information", tt.raw, got, part)
				}
			}
		})
	}
}
