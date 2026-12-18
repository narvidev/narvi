package modelrouter

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
)

// VersionPrefix opens every version's name.
const VersionPrefix = "rp-"

// versionPattern is a version's name: VersionPrefix and 12 lowercase
// hexadecimal characters.
var versionPattern = regexp.MustCompile(`^rp-[0-9a-f]{12}$`)

// IsVersion reports whether s is a version's name.
func IsVersion(s string) bool { return versionPattern.MatchString(s) }

// Canonical is p's canonical JSON (§50.2): every object's keys sorted, no
// space, each number in Go's shortest form, an absent levels or
// thresholds map written as an empty object. Two Parameters equal in
// value have the same canonical JSON, however their request was written.
func Canonical(p Parameters) ([]byte, error) {
	if p.Levels == nil {
		p.Levels = map[Level]LevelPick{}
	}
	if p.Thresholds == nil {
		p.Thresholds = map[Level]float64{}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("modelrouter: marshal parameters: %w", err)
	}
	// A struct marshals its fields in declaration order; decoding into
	// generic values and marshalling again sorts every object's keys.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, fmt.Errorf("modelrouter: decode parameters: %w", err)
	}
	out, err := json.Marshal(generic)
	if err != nil {
		return nil, fmt.Errorf("modelrouter: marshal canonical parameters: %w", err)
	}
	return out, nil
}

// Version returns p's name, VersionPrefix and the first 12 hexadecimal
// characters of the SHA-256 of its canonical JSON, and that whole digest.
// The name is the policy version a bench run's stamp carries, so a run
// made elsewhere is matched to a version by its content.
func Version(p Parameters) (version, sha string, err error) {
	canonical, err := Canonical(p)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(canonical)
	sha = hex.EncodeToString(sum[:])
	return VersionPrefix + sha[:12], sha, nil
}
