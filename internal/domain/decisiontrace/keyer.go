package decisiontrace

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// KeyBytes is the length of the deployment's trace key (NARVI_TRACE_KEY,
// technical plan §52.3).
const KeyBytes = 32

// The HKDF info strings: one key per purpose, so a later key derived from
// the same secret (the stored request's encryption, §52.4) never equals
// this one.
const (
	hmacKeyInfo = "narvi decision trace: content hmac v1"
	keyIDInfo   = "narvi decision trace: key id v1"
)

// Keyer keys the digests of a manifest with an HMAC derived from the
// deployment's trace key, so a short secret a call carried cannot be found
// again from what is stored by hashing guesses. Its id names the key a
// stored value was keyed with, so values keyed under two keys are never
// compared.
type Keyer struct {
	mac []byte
	id  string
}

// NewKeyer derives a Keyer from the raw trace key, which must be KeyBytes
// long.
func NewKeyer(raw []byte) (*Keyer, error) {
	if len(raw) != KeyBytes {
		return nil, fmt.Errorf("decisiontrace: the trace key must be %d bytes, got %d", KeyBytes, len(raw))
	}
	mac, err := hkdf.Key(sha256.New, raw, nil, hmacKeyInfo, 32)
	if err != nil {
		return nil, fmt.Errorf("decisiontrace: derive the hmac key: %w", err)
	}
	idKey, err := hkdf.Key(sha256.New, raw, nil, keyIDInfo, 8)
	if err != nil {
		return nil, fmt.Errorf("decisiontrace: derive the key id: %w", err)
	}
	return &Keyer{mac: mac, id: hex.EncodeToString(idKey)}, nil
}

// ID is the key's id: 16 hex characters derived from the key, which reveal
// nothing of it.
func (k *Keyer) ID() string { return k.id }

// Mac returns the HMAC-SHA256, in hex, of a hex sha256 digest's bytes. A
// digest that is not hex is keyed as its text.
func (k *Keyer) Mac(digest string) string {
	b, err := hex.DecodeString(digest)
	if err != nil {
		b = []byte(digest)
	}
	h := hmac.New(sha256.New, k.mac)
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
