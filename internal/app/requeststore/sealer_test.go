package requeststore

import (
	"bytes"
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

func testSealer(t *testing.T, key string) *Sealer {
	t.Helper()
	k, err := decisiontrace.NewKeyer([]byte(strings.Repeat(key, decisiontrace.KeyBytes)))
	if err != nil {
		t.Fatalf("NewKeyer: %v", err)
	}
	s, err := NewSealer(k, rand.Reader)
	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}
	return s
}

func TestSealer_ChunkOpensOnlyOnItsRow(t *testing.T) {
	s := testSealer(t, "a")
	other := testSealer(t, "b")
	turn := [16]byte{1}
	digest := s.Digest(strings.Repeat("c", 64))
	data := []byte(`{"type":"text","text":"a planted secret"}`)
	nonce, ct, err := s.SealChunk(turn, digest, 0, 2, data)
	if err != nil {
		t.Fatalf("SealChunk: %v", err)
	}
	if bytes.Contains(ct, []byte("planted")) {
		t.Fatal("the ciphertext holds the plaintext")
	}
	got, err := s.OpenChunk(turn, digest, 0, 2, nonce, ct)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("OpenChunk on its own row = %q, %v", got, err)
	}
	tests := []struct {
		name string
		open func() ([]byte, error)
	}{
		{"another turn", func() ([]byte, error) { return s.OpenChunk([16]byte{2}, digest, 0, 2, nonce, ct) }},
		{"another segment", func() ([]byte, error) {
			return s.OpenChunk(turn, s.Digest(strings.Repeat("d", 64)), 0, 2, nonce, ct)
		}},
		{"another place", func() ([]byte, error) { return s.OpenChunk(turn, digest, 1, 2, nonce, ct) }},
		{"another count", func() ([]byte, error) { return s.OpenChunk(turn, digest, 0, 3, nonce, ct) }},
		{"another key", func() ([]byte, error) { return other.OpenChunk(turn, digest, 0, 2, nonce, ct) }},
		{"a changed byte", func() ([]byte, error) {
			bad := append([]byte(nil), ct...)
			bad[0] ^= 1
			return s.OpenChunk(turn, digest, 0, 2, nonce, bad)
		}},
		{"a short nonce", func() ([]byte, error) { return s.OpenChunk(turn, digest, 0, 2, nonce[:8], ct) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := tt.open(); !errors.Is(err, ErrUnreadable) || got != nil {
				t.Fatalf("open = %q, %v; want nil, ErrUnreadable", got, err)
			}
		})
	}
}

func TestSealer_FreshNoncePerRow(t *testing.T) {
	s := testSealer(t, "a")
	n1, c1, _ := s.SealChunk([16]byte{1}, s.Digest(strings.Repeat("c", 64)), 0, 1, []byte("same"))
	n2, c2, _ := s.SealChunk([16]byte{1}, s.Digest(strings.Repeat("c", 64)), 0, 1, []byte("same"))
	if bytes.Equal(n1, n2) || bytes.Equal(c1, c2) {
		t.Fatal("two seals of the same bytes share a nonce or a ciphertext")
	}
}

func TestSealer_DigestIsKeyed(t *testing.T) {
	a, b := testSealer(t, "a"), testSealer(t, "b")
	sha := strings.Repeat("e", 64)
	if a.Digest(sha) == sha || a.Digest(sha) == b.Digest(sha) || a.Digest(sha) != testSealer(t, "a").Digest(sha) {
		t.Fatal("a segment's name is not an HMAC of its sha256 under the trace key")
	}
}

func TestSealer_LayoutRoundTripAndBinding(t *testing.T) {
	s := testSealer(t, "a")
	body := []byte(`{"system":"rules","messages":[]}`)
	layout, _, err := decisiontrace.Cut(body, []decisiontrace.RequestSpan{{Kind: "runtime_prompt", Ref: "rules", Start: 11, End: 16}})
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	session, turn := [16]byte{9}, [16]byte{8}
	nonce, ct, err := s.SealLayout(session, turn, "m1.main.1.s", layout)
	if err != nil {
		t.Fatalf("SealLayout: %v", err)
	}
	got, err := s.OpenLayout(session, turn, "m1.main.1.s", nonce, ct)
	if err != nil || got.SHA256 != layout.SHA256 || len(got.Parts) != len(layout.Parts) {
		t.Fatalf("OpenLayout = %+v, %v", got, err)
	}
	for i := range got.Parts {
		if got.Parts[i] != layout.Parts[i] {
			t.Errorf("part %d = %+v, want %+v", i, got.Parts[i], layout.Parts[i])
		}
	}
	for _, tt := range []struct {
		name          string
		session, turn [16]byte
		step          string
	}{
		{"another step", session, turn, "m1.main.2.s"},
		{"another turn", session, [16]byte{7}, "m1.main.1.s"},
		{"another session", [16]byte{6}, turn, "m1.main.1.s"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.OpenLayout(tt.session, tt.turn, tt.step, nonce, ct); !errors.Is(err, ErrUnreadable) {
				t.Fatalf("OpenLayout = %v, want ErrUnreadable", err)
			}
		})
	}
	// A chunk's ciphertext never opens as a layout.
	cn, cc, _ := s.SealChunk(turn, s.Digest(layout.SHA256), 0, 1, ct)
	if _, err := s.OpenLayout(session, turn, "m1.main.1.s", cn, cc); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("a chunk opened as a layout: %v", err)
	}
}

func TestNewSealer_RefusesNoKey(t *testing.T) {
	if _, err := NewSealer(nil, rand.Reader); err == nil {
		t.Fatal("a sealer was built with no trace key")
	}
}
