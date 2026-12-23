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
		{"a NUL is removed", "a\x00b", "ab"},
		{"other control characters are kept", "a\x01\x1f\x7f\tb\r\n", "a\x01\x1f\x7f\tb\r\n"},
		{"a NUL between two halves joins nothing", "\xc3\x00\xa9", "\uFFFD\uFFFD"},
		{"only NULs", "\x00\x00", ""},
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

func TestDropJSONNULs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		doc  string
		want string // the decoded string
	}{
		{"no escape", `"plain é"`, "plain \u00e9"},
		{"one NUL", `"a\u0000b"`, "ab"},
		{"several, side by side", `"\u0000\u0000a\u0000"`, "a"},
		{"an escaped backslash before the letters is text", `"a\\u0000b"`, `a\u0000b`},
		{"an escaped backslash, then a NUL", `"a\\\u0000b"`, `a\b`},
		{"other escapes around it are kept", `"\"\n\u0000\u00e9\/"`, "\"\n\u00e9/"},
		{"another escape starting with 000", `"\u0001\u0000\u000a"`, "\x01\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := []byte(tt.doc)
			var got string
			if err := json.Unmarshal(DropJSONNULs(doc), &got); err != nil {
				t.Fatalf("DropJSONNULs(%s) is no longer a JSON document: %v", tt.doc, err)
			}
			if got != tt.want {
				t.Errorf("DropJSONNULs(%s) decodes to %q, want %q", tt.doc, got, tt.want)
			}
			if !bytes.Equal(doc, []byte(tt.doc)) {
				t.Errorf("DropJSONNULs wrote to its input: %s, was %s", doc, tt.doc)
			}
		})
	}

	// Not a document: a trailing backslash must not be read past.
	if got := DropJSONNULs([]byte(`\u0000\`)); string(got) != `\` {
		t.Errorf("DropJSONNULs of a cut document = %q, want %q", got, `\`)
	}
}

// TestJSONDecodingReplacesInvalidUTF8 pins what DropJSONNULs rests on: the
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
