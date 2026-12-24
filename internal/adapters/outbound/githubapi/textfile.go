package githubapi

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// contentsResponseLimit bounds one answer of the contents API: a file of at
// most 1 MiB, the largest it returns inline, in base64 with its line breaks,
// and its few other fields.
const contentsResponseLimit = 2 << 20

// TextFile is a repository's file as GetTextFile read it.
type TextFile struct {
	// Content is the file's bytes as they are, in whatever encoding: all of
	// them when Whole, else its first ones, at least the maxBytes asked for.
	Content string
	Whole   bool
	// BlobSHA is Content's git blob id when Whole. For the head of a larger
	// file it is the one the API answers, which for a symlink is the link's,
	// not that of the file it leads to.
	BlobSHA string
}

// GetTextFile reads the file at path in owner/repo at ref. found is false,
// with no error, when there is no file there: nothing at that path, or a
// directory, a submodule or a symlink that leads to no file of the
// repository. A symlink to one reads as the file it leads to.
//
// A commit the repository does not have is an error, though the API answers
// it 404 as it does a path with nothing there: "no file" and "not read" must
// not look alike.
//
// The contents API answers a file over 1 MiB without its content
// (encoding "none"). Its first maxBytes are then read apart, and the file is
// not Whole.
func (a *Adapter) GetTextFile(ctx context.Context, owner, repo, path, ref, token string, maxBytes int) (file TextFile, found bool, err error) {
	read := func(accept string, limit int64) ([]byte, error) {
		return a.doGetAs(ctx, fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s",
			a.apiBaseURL, url.PathEscape(owner), url.PathEscape(repo), escapePathSegments(path), url.QueryEscape(ref)), token, accept, limit)
	}
	// The object form answers a directory as one object, where the default
	// one answers a list.
	body, err := read("application/vnd.github.object+json", contentsResponseLimit)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && !strings.HasPrefix(apiErr.Message, "No commit found") {
			return TextFile{}, false, nil
		}
		return TextFile{}, false, fmt.Errorf("githubapi: read file: %w", err)
	}
	var object struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		SHA      string `json:"sha"`
	}
	if err := json.Unmarshal(body, &object); err != nil {
		return TextFile{}, false, fmt.Errorf("githubapi: decode the file read: %w", err)
	}
	if object.Type != "file" {
		return TextFile{}, false, nil
	}
	switch object.Encoding {
	case "base64":
		content, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(object.Content, "\n", ""))
		if err != nil {
			return TextFile{}, false, fmt.Errorf("githubapi: decode the file read: %w", err)
		}
		return TextFile{Content: string(content), Whole: true, BlobSHA: gitBlobID(content)}, true, nil
	case "none":
		head, err := read("application/vnd.github.raw+json", int64(maxBytes))
		if err != nil {
			return TextFile{}, false, fmt.Errorf("githubapi: read the head of a large file: %w", err)
		}
		return TextFile{Content: string(head), BlobSHA: object.SHA}, true, nil
	default:
		return TextFile{}, false, fmt.Errorf("githubapi: read file: an encoding this adapter does not know: %q", object.Encoding)
	}
}

// gitBlobID is the id git gives content as a blob.
func gitBlobID(content []byte) string {
	sum := sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(content), content))
	return hex.EncodeToString(sum[:])
}
