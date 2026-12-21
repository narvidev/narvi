package httpapi

import "testing"

func TestAuditURL(t *testing.T) {
	tests := []struct {
		name, raw, want string
	}{
		{"a plain URL", "https://k8s.example.test:6443/base", "https://k8s.example.test:6443/base"},
		{"user information", "https://admin:s3cret@k8s.example.test:6443/", "https://k8s.example.test:6443/"},
		{"a user alone", "https://deploy@k8s.example.test", "https://k8s.example.test"},
		{"an at sign in the password", "https://admin:p@ss@k8s.example.test/x", "https://k8s.example.test/x"},
		{"a query and a fragment", "https://k8s.example.test/x?token=s3cret#part", "https://k8s.example.test/x"},
		{"an at sign in the path is kept", "https://k8s.example.test/@team/x", "https://k8s.example.test/@team/x"},
		{"a template", "https://deploy:s3cret@{{prNumber}}.preview.example.test/app?key=s3cret", "https://{{prNumber}}.preview.example.test/app"},
		{"no scheme", "deploy:s3cret@k8s.example.test:6443/x?k=v", "k8s.example.test:6443/x"},
		{"scheme-relative", "//deploy:s3cret@k8s.example.test/x", "//k8s.example.test/x"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := auditURL(tt.raw); got != tt.want {
				t.Errorf("auditURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}
