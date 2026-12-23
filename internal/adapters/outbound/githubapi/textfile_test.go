package githubapi_test

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
)

// blobID is the id git hash-object gives content, whatever the API says of
// the path: for a symlink it answers the link's own.
func blobID(content string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("blob %d\x00", len(content))+content)))
}

// TestGetTextFile answers as the contents API was seen to on 2026-12-23: a
// file inline in base64, one over 1 MiB with no content and the encoding
// "none", a directory as an object in the object media type, and a 404.
func TestGetTextFile(t *testing.T) {
	inline := func(content string) string {
		encoded := base64.StdEncoding.EncodeToString([]byte(content))
		var lines strings.Builder
		for len(encoded) > 60 {
			lines.WriteString(encoded[:60] + `\n`)
			encoded = encoded[60:]
		}
		return fmt.Sprintf(`{"type":"file","encoding":"base64","sha":"blob","content":"%s\n"}`, lines.String()+encoded)
	}
	large := strings.Repeat("0123456789abcde\n", 1<<16) // 1 MiB, inline still
	for _, tc := range []struct {
		name      string
		status    int
		object    string
		raw       string
		rawStatus int
		want      githubapi.TextFile
		wantFound bool
		wantErr   string
	}{
		{name: "a file", object: inline("caf\xe9\x00\n"), want: githubapi.TextFile{Content: "caf\xe9\x00\n", Whole: true, BlobSHA: blobID("caf\xe9\x00\n")}, wantFound: true},
		{name: "an empty file", object: `{"type":"file","encoding":"base64","sha":"blob","content":""}`, want: githubapi.TextFile{Whole: true, BlobSHA: "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"}, wantFound: true},
		{name: "the largest file answered inline", object: inline(large), want: githubapi.TextFile{Content: large, Whole: true, BlobSHA: blobID(large)}, wantFound: true},
		{name: "a larger one", object: `{"type":"file","encoding":"none","sha":"blob","content":""}`, raw: `0123\u0000456789`, want: githubapi.TextFile{Content: `0123\u0000`, BlobSHA: "blob"}, wantFound: true},
		{name: "a larger one whose head cannot be read", object: `{"type":"file","encoding":"none","sha":"blob","content":""}`, rawStatus: 500, wantErr: "head of a large file"},
		{name: "a directory", object: `{"type":"dir","entries":[]}`},
		{name: "a symlink out of the repository", object: `{"type":"symlink","target":"/etc/passwd","sha":"blob"}`},
		{name: "nothing there", status: 404, object: `{"message":"Not Found"}`},
		{name: "no such commit", status: 404, object: `{"message":"No commit found for the ref c0/mmit"}`, wantErr: "No commit found"},
		{name: "too many calls", status: 403, object: `{"message":"API rate limit exceeded for installation"}`, wantErr: "rate limit"},
		{name: "no access", status: 403, object: `{"message":"Forbidden"}`, wantErr: "read file"},
		{name: "an encoding never seen", object: `{"type":"file","encoding":"utf-16","sha":"blob","content":"x"}`, wantErr: "utf-16"},
		{name: "not base64", object: `{"type":"file","encoding":"base64","sha":"blob","content":"%%"}`, wantErr: "decode"},
		{name: "not JSON", object: `<html>`, wantErr: "decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != "/repos/acme/widgets/contents/docs/A%20B.md" || r.URL.Query().Get("ref") != "c0/mmit" || r.Header.Get("Authorization") != "Bearer tok" {
					t.Errorf("asked %s as %q", r.URL, r.Header.Get("Authorization"))
				}
				status, body := tc.status, tc.object
				switch accept := r.Header.Get("Accept"); accept {
				case "application/vnd.github.object+json":
				case "application/vnd.github.raw+json":
					status, body = tc.rawStatus, tc.raw
				default:
					t.Errorf("Accept = %q", accept)
				}
				if status != 0 {
					w.WriteHeader(status)
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()

			got, found, err := githubapi.New(server.Client(), server.URL).GetTextFile(context.Background(), "acme", "widgets", "docs/A B.md", "c0/mmit", "tok", 10)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || found {
					t.Fatalf("found %v, error %v; want one about %q", found, err, tc.wantErr)
				}
				var apiErr *githubapi.APIError
				if (tc.status != 0) != errors.As(err, &apiErr) && tc.rawStatus == 0 {
					t.Errorf("error %v, wrapping the API's %v", err, apiErr)
				}
				return
			}
			if err != nil || found != tc.wantFound || got != tc.want {
				t.Errorf("read %.60q whole %v blob %q, found %v (%v); want %.60q, %v", got.Content, got.Whole, got.BlobSHA, found, err, tc.want.Content, tc.wantFound)
			}
		})
	}
}
