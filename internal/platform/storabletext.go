package platform

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// StorableText returns b as text Postgres can store: valid UTF-8 with no
// NUL. A text column refuses any other byte sequence (SQLSTATE 22021) and
// takes the whole transaction with it, so one Latin-1 file in a pull
// request's diff used to leave that pull request with no review at all.
//
// Each run of invalid bytes becomes one U+FFFD, which a reader sees where
// the text could not be read; NULs are removed. The original encoding is
// never guessed. The conversion runs first, so removing a NUL cannot join
// two halves of a sequence into a character the source does not have. The
// result can be longer than b (one byte becomes three): a caller with a
// size limit applies it to the result.
func StorableText(b []byte) string {
	if utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 {
		return string(b)
	}
	return strings.ReplaceAll(strings.ToValidUTF8(string(b), "\uFFFD"), "\x00", "")
}

// DropJSONNULs returns the JSON document doc without the \u0000 escapes its
// strings carry. A NUL is the one character JSON can deliver that Postgres
// cannot store, in a text column (22021) or a jsonb one (22P05); invalid
// UTF-8 cannot get through, since encoding/json decodes it to U+FFFD. Run
// on a code host's document before it is decoded, this covers every string
// in it: a title, a body, a comment, a path, a branch name, a label.
//
// An escaped backslash followed by the letters u0000 is not an escape and
// is kept. doc itself is never written to, and is returned as is when it
// holds no such escape.
func DropJSONNULs(doc []byte) []byte {
	nul := []byte(`\u0000`)
	if !bytes.Contains(doc, nul) {
		return doc
	}
	out := make([]byte, 0, len(doc))
	for i := 0; i < len(doc); {
		switch {
		case doc[i] != '\\' || i+1 == len(doc):
			out = append(out, doc[i])
			i++
		case bytes.HasPrefix(doc[i:], nul):
			i += len(nul)
		default:
			// An escape is two bytes at least: copying both keeps an
			// escaped backslash from reading as the start of the next one.
			out = append(out, doc[i], doc[i+1])
			i += 2
		}
	}
	return out
}
