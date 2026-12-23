package platform

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStorableText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain text is unchanged", "diff --git a/x b/x\n+caf\u00e9 \U0001F389\n", "diff --git a/x b/x\n+caf\u00e9 \U0001F389\n"},
		{"a replacement character already there is kept", "a\uFFFDb", "a\uFFFDb"},
		{"a Latin-1 byte", "+caf\xe9 cr\xe8me\n", "+caf\uFFFD cr\uFFFDme\n"},
		{"a run of invalid bytes becomes one mark", "a\xff\xfe\xfdb", "a\uFFFDb"},
		{"a sequence cut short at the end", "caf\xc3", "caf\uFFFD"},
		{"an encoded surrogate", "a\xed\xa0\x80b", "a\uFFFDb"},
		{"a NUL", "a\x00b", "a\uFFFDb"},
		{"other control characters are kept", "a\x01\x1f\x7f\tb\r\n", "a\x01\x1f\x7f\tb\r\n"},
		{"a NUL between two halves joins nothing", "\xc3\x00\xa9", "\uFFFD"},
		{"a run of NULs becomes one mark", "a\x00\x00b", "a\uFFFDb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := StorableText([]byte(tt.in))
			if got != tt.want {
				t.Errorf("StorableText(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !utf8.ValidString(got) || strings.ContainsRune(got, 0) {
				t.Errorf("StorableText(%q) = %q, which Postgres refuses", tt.in, got)
			}
		})
	}
}

func TestStorableJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		doc  string
		want string // the decoded string
	}{
		{"no escape", `"plain é"`, "plain \u00e9"},
		{"one NUL", `"a\u0000b"`, "a\uFFFDb"},
		{"several, side by side", `"\u0000\u0000a\u0000"`, "\uFFFD\uFFFDa\uFFFD"},
		{"an escaped backslash before the letters is text", `"a\\u0000b"`, `a\u0000b`},
		{"an escaped backslash, then a NUL", `"a\\\u0000b"`, "a\\\uFFFDb"},
		{"other escapes around it are kept", `"\"\n\u0000\u00e9\/"`, "\"\n\uFFFD\u00e9/"},
		{"another escape starting with 000", `"\u0001\u0000\u000a"`, "\x01\uFFFD\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := []byte(tt.doc)
			var got string
			if err := json.Unmarshal(StorableJSON(doc), &got); err != nil {
				t.Fatalf("StorableJSON(%s) is no longer a JSON document: %v", tt.doc, err)
			}
			if got != tt.want {
				t.Errorf("StorableJSON(%s) decodes to %q, want %q", tt.doc, got, tt.want)
			}
			if !bytes.Equal(doc, []byte(tt.doc)) {
				t.Errorf("StorableJSON wrote to its input: %s, was %s", doc, tt.doc)
			}
		})
	}

	// A document without the escape is not even copied: bytes sent for their
	// exactness, in base64, stay the ones received.
	if doc := []byte(`{"data":"AAAA/+u0000=="}`); &StorableJSON(doc)[0] != &doc[0] {
		t.Error("StorableJSON copied a document that holds no NUL")
	}
	// Not a document: a trailing backslash must not be read past.
	if got := StorableJSON([]byte(`\u0000\`)); string(got) != `\ufffd\` {
		t.Errorf("StorableJSON of a cut document = %q, want %q", got, `\ufffd\`)
	}
}

func TestDecodeStorableJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		doc     string
		want    string
		wantErr bool
	}{
		{"a NUL is marked", `{"a":"x\u0000y"}`, "x\uFFFDy", false},
		{"what follows the value is not read", `{"a":"x"} not JSON`, "x", false},
		{"not JSON", `{"a":`, "", true},
		{"nothing", ``, "", true},
		{"another type", `{"a":1}`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got struct{ A string }
			err := DecodeStorableJSON(strings.NewReader(tt.doc), &got)
			if (err != nil) != tt.wantErr || got.A != tt.want {
				t.Errorf("DecodeStorableJSON(%s) = %q, %v, want %q, error %v", tt.doc, got.A, err, tt.want, tt.wantErr)
			}
		})
	}
}

// TestJSONDecodingReplacesInvalidUTF8 pins what StorableJSON rests on: the
// decoder itself turns invalid UTF-8 and lone surrogates into U+FFFD, so a
// NUL is the only character a decoded string can hold that Postgres refuses.
func TestJSONDecodingReplacesInvalidUTF8(t *testing.T) {
	t.Parallel()

	for _, doc := range []string{"\"caf\xe9\"", `"\ud800"`} {
		var got string
		if err := json.Unmarshal([]byte(doc), &got); err != nil {
			t.Fatalf("decode %q: %v", doc, err)
		}
		if !utf8.ValidString(got) || !strings.ContainsRune(got, utf8.RuneError) {
			t.Errorf("decode %q = %q, want valid UTF-8 with U+FFFD", doc, got)
		}
	}
}

// TestJSONEncodingNeverHalvesACharacter pins why a sandbox's frame never
// holds half a surrogate pair, which jsonb refuses and StorableJSON leaves:
// the agent's encoder writes no surrogate escape at all.
func TestJSONEncodingNeverHalvesACharacter(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"\U0001F389", "\xed\xa0\xbd", "\U0001F389"[:2]} {
		doc, err := json.Marshal(text)
		if err != nil {
			t.Fatalf("encode %q: %v", text, err)
		}
		if strings.Contains(strings.ToLower(string(doc)), `\ud`) {
			t.Errorf("encode %q = %s, which holds a surrogate escape", text, doc)
		}
	}
}
