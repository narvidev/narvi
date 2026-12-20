package requeststore

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// nonceBytes is AES-GCM's standard nonce length.
const nonceBytes = 12

// The associated data's labels: a chunk's ciphertext never opens as a
// step's layout, nor the other way round.
const (
	chunkLabel  = "narvi request store: chunk v1"
	layoutLabel = "narvi request store: layout v1"
)

// ErrUnreadable is returned when a sealed value does not open: another
// key, or bytes that were changed.
var ErrUnreadable = errors.New("requeststore: a sealed value does not open")

// Sealer encrypts the request store's rows (technical plan §52.4):
// AES-256-GCM under the key derived from NARVI_TRACE_KEY
// (decisiontrace.Keyer.StoreKey), a random nonce per row, and associated
// data binding each ciphertext to its row (the turn, the segment's digest
// and the chunk's place; or the session, the turn and the step), so a
// ciphertext moved to another row does not open. A segment is named by an
// HMAC of its sha256 under the trace key, never by the sha256 itself: a
// plain hash of a short block would let a guess be confirmed.
type Sealer struct {
	keyer  *decisiontrace.Keyer
	aead   cipher.AEAD
	random io.Reader
}

// NewSealer builds a Sealer from the deployment's trace keyer, drawing
// nonces from random (crypto/rand.Reader in production).
func NewSealer(keyer *decisiontrace.Keyer, random io.Reader) (*Sealer, error) {
	if keyer == nil {
		return nil, errors.New("requeststore: no trace key")
	}
	block, err := aes.NewCipher(keyer.StoreKey())
	if err != nil {
		return nil, fmt.Errorf("requeststore: new cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("requeststore: new gcm: %w", err)
	}
	return &Sealer{keyer: keyer, aead: aead, random: random}, nil
}

// KeyID names the key the rows are sealed under.
func (s *Sealer) KeyID() string { return s.keyer.ID() }

// Digest is the name a segment is stored under: the HMAC of its hex
// sha256.
func (s *Sealer) Digest(sha256Hex string) string { return s.keyer.Mac(sha256Hex) }

func (s *Sealer) seal(plaintext, ad []byte) (nonce, ciphertext []byte, err error) {
	nonce = make([]byte, nonceBytes)
	if _, err := io.ReadFull(s.random, nonce); err != nil {
		return nil, nil, fmt.Errorf("requeststore: read a nonce: %w", err)
	}
	return nonce, s.aead.Seal(nil, nonce, plaintext, ad), nil
}

func (s *Sealer) open(nonce, ciphertext, ad []byte) ([]byte, error) {
	if len(nonce) != nonceBytes {
		return nil, ErrUnreadable
	}
	plaintext, err := s.aead.Open(nil, nonce, ciphertext, ad)
	if err != nil {
		return nil, ErrUnreadable
	}
	return plaintext, nil
}

// chunkAD binds a chunk to its turn, its segment and its place.
func chunkAD(turnID [16]byte, digest string, chunk, chunks int32) []byte {
	ad := make([]byte, 0, len(chunkLabel)+1+16+len(digest)+8)
	ad = append(ad, chunkLabel...)
	ad = append(ad, 0)
	ad = append(ad, turnID[:]...)
	ad = append(ad, digest...)
	ad = binary.BigEndian.AppendUint32(ad, uint32(chunk))
	return binary.BigEndian.AppendUint32(ad, uint32(chunks))
}

// layoutAD binds a step's layout to its session, its turn and its step.
func layoutAD(sessionID, turnID [16]byte, stepID string) []byte {
	ad := make([]byte, 0, len(layoutLabel)+1+32+4+len(stepID))
	ad = append(ad, layoutLabel...)
	ad = append(ad, 0)
	ad = append(ad, sessionID[:]...)
	ad = append(ad, turnID[:]...)
	ad = binary.BigEndian.AppendUint32(ad, uint32(len(stepID)))
	return append(ad, stepID...)
}

// SealChunk encrypts one chunk of a segment of turnID's requests.
func (s *Sealer) SealChunk(turnID [16]byte, digest string, chunk, chunks int32, data []byte) (nonce, ciphertext []byte, err error) {
	return s.seal(data, chunkAD(turnID, digest, chunk, chunks))
}

// OpenChunk decrypts what SealChunk sealed for the same row.
func (s *Sealer) OpenChunk(turnID [16]byte, digest string, chunk, chunks int32, nonce, ciphertext []byte) ([]byte, error) {
	return s.open(nonce, ciphertext, chunkAD(turnID, digest, chunk, chunks))
}

// sealedLayout is a layout's sealed form.
type sealedLayout struct {
	V      int          `json:"v"`
	SHA256 string       `json:"sha256"`
	Bytes  int64        `json:"bytes"`
	Parts  []sealedPart `json:"parts"`
}

type sealedPart struct {
	SHA256 string `json:"h"`
	Bytes  int64  `json:"n"`
	Kind   string `json:"k"`
	Ref    string `json:"r,omitempty"`
}

// SealLayout encrypts a step's layout: its parts' sha256s and labels, the
// only place they are kept.
func (s *Sealer) SealLayout(sessionID, turnID [16]byte, stepID string, l decisiontrace.RequestLayout) (nonce, ciphertext []byte, err error) {
	sl := sealedLayout{V: 1, SHA256: l.SHA256, Bytes: l.Bytes, Parts: make([]sealedPart, len(l.Parts))}
	for i, p := range l.Parts {
		sl.Parts[i] = sealedPart{SHA256: p.SHA256, Bytes: p.Bytes, Kind: p.Kind, Ref: p.Ref}
	}
	plaintext, err := json.Marshal(sl)
	if err != nil {
		return nil, nil, fmt.Errorf("requeststore: encode a layout: %w", err)
	}
	return s.seal(plaintext, layoutAD(sessionID, turnID, stepID))
}

// OpenLayout decrypts and validates what SealLayout sealed for the same
// row.
func (s *Sealer) OpenLayout(sessionID, turnID [16]byte, stepID string, nonce, ciphertext []byte) (decisiontrace.RequestLayout, error) {
	plaintext, err := s.open(nonce, ciphertext, layoutAD(sessionID, turnID, stepID))
	if err != nil {
		return decisiontrace.RequestLayout{}, err
	}
	var sl sealedLayout
	if err := json.Unmarshal(plaintext, &sl); err != nil || sl.V != 1 {
		return decisiontrace.RequestLayout{}, ErrUnreadable
	}
	l := decisiontrace.RequestLayout{SHA256: sl.SHA256, Bytes: sl.Bytes, Parts: make([]decisiontrace.RequestPart, len(sl.Parts))}
	for i, p := range sl.Parts {
		l.Parts[i] = decisiontrace.RequestPart{SHA256: p.SHA256, Bytes: p.Bytes, Kind: p.Kind, Ref: p.Ref}
	}
	if err := l.Validate(); err != nil {
		return decisiontrace.RequestLayout{}, ErrUnreadable
	}
	return l, nil
}
