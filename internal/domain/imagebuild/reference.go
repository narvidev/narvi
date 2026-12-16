package imagebuild

import (
	"errors"
	"regexp"
	"strings"
)

// imageDigestPattern is a digest as an image reference names one after its
// "@": the algorithm, a colon and the lowercase hex of the hash, for the two
// algorithms the OCI image specification registers. It is also the pattern
// of SESSION_CONFIG's imageDigest (contracts/session-config), so a digest
// this package returns is always one the contract accepts;
// TestImageDigestPattern_IsSessionConfigs holds the two equal.
var imageDigestPattern = regexp.MustCompile(`^(sha256:[a-f0-9]{64}|sha512:[a-f0-9]{128})$`)

// ErrMalformedReferenceDigest is a reference with an "@" that is not
// followed by a digest imageDigestPattern accepts, or with nothing before
// it: such a reference tries to pin an image and pins none.
var ErrMalformedReferenceDigest = errors.New("imagebuild: the image reference's \"@\" is not followed by a sha256 or sha512 digest, or names no image before it")

// ReferenceDigest returns the digest an image reference names
// ("name@sha256:..." or "name:tag@sha256:..."), and "" for a reference
// that names none: a tag, a bare name, or a provider's own image id
// (technical plan §5.3). It never derives a digest from anything but the
// reference itself: a tag names no digest, whatever image it points at
// today.
func ReferenceDigest(ref string) (string, error) {
	at := strings.LastIndexByte(ref, '@')
	if at < 0 {
		return "", nil
	}
	name, digest := ref[:at], ref[at+1:]
	if name == "" || strings.ContainsRune(name, '@') || !imageDigestPattern.MatchString(digest) {
		return "", ErrMalformedReferenceDigest
	}
	return digest, nil
}
