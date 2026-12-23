package influence

import (
	"encoding/json"
	"errors"
	"sort"
)

// value is one JSON value of a request, by the bytes it was read from. Only
// what an arm changes is written anew: every other value keeps its bytes, so
// what an arm did not remove is what the step sent.
type value struct {
	start, end int
	parent     *value
	// keys are an object's, as decoded; quoted are the bytes of each. items
	// are an object's values or an array's elements.
	keys   []string
	quoted [][]byte
	items  []*value
}

// readTree reads body whole.
func readTree(body []byte) (*value, error) {
	if !json.Valid(body) {
		return nil, errors.New("influence: the request is not JSON")
	}
	r := treeReader{body: body}
	return r.value(nil), nil
}

// treeReader reads a document json.Valid has passed, so it checks nothing.
type treeReader struct {
	body []byte
	at   int
}

func (r *treeReader) space() {
	for r.at < len(r.body) {
		switch r.body[r.at] {
		case ' ', '\t', '\n', '\r', ',', ':':
			r.at++
		default:
			return
		}
	}
}

func (r *treeReader) value(parent *value) *value {
	r.space()
	v := &value{start: r.at, parent: parent}
	switch r.body[r.at] {
	case '{', '[':
		object := r.body[r.at] == '{'
		r.at++
		for r.space(); r.body[r.at] != '}' && r.body[r.at] != ']'; r.space() {
			if object {
				from := r.at
				r.skipString()
				var key string
				_ = json.Unmarshal(r.body[from:r.at], &key)
				v.keys, v.quoted = append(v.keys, key), append(v.quoted, r.body[from:r.at])
			}
			v.items = append(v.items, r.value(v))
		}
		r.at++
	case '"':
		r.skipString()
	default:
		for r.at < len(r.body) {
			switch r.body[r.at] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				v.end = r.at
				return v
			}
			r.at++
		}
	}
	v.end = r.at
	return v
}

func (r *treeReader) skipString() {
	for r.at++; r.body[r.at] != '"'; r.at++ {
		if r.body[r.at] == '\\' {
			r.at++
		}
	}
	r.at++
}

// member is an object's value for key, nil when it has none.
func (v *value) member(key string) *value {
	if v == nil {
		return nil
	}
	for i, k := range v.keys {
		if k == key {
			return v.items[i]
		}
	}
	return nil
}

// text is a string value, decoded; "" for any other.
func (v *value) text(body []byte) string {
	var s string
	if v == nil || json.Unmarshal(body[v.start:v.end], &s) != nil {
		return ""
	}
	return s
}

// find is the smallest value holding the bytes [start, end).
func (v *value) find(start, end int) *value {
	if start < v.start || end > v.end {
		return nil
	}
	for {
		i := sort.Search(len(v.items), func(i int) bool { return v.items[i].end > start })
		if i == len(v.items) || start < v.items[i].start || end > v.items[i].end {
			return v
		}
		v = v.items[i]
	}
}

// cut is bytes [start, end) of a request replaced by with.
type cut struct {
	start, end int
	with       string
}

// edits is what one arm changes: values left out of the object or array that
// holds them, and cuts, each of a whole value or inside a string.
type edits struct {
	dropped map[*value]bool
	cuts    []cut
	// opened holds every value with an edit under it.
	opened map[*value]bool
}

func newEdits() *edits { return &edits{dropped: map[*value]bool{}, opened: map[*value]bool{}} }

func (e *edits) drop(v *value) {
	e.dropped[v] = true
	e.open(v.parent)
}

func (e *edits) cut(v *value, c cut) {
	e.cuts = append(e.cuts, c)
	e.open(v)
}

func (e *edits) open(v *value) {
	for ; v != nil; v = v.parent {
		e.opened[v] = true
	}
}

// write is the one serialiser of every arm: v with e applied.
func (e *edits) write(body []byte, v *value) []byte {
	sort.Slice(e.cuts, func(i, j int) bool { return e.cuts[i].start < e.cuts[j].start })
	return e.append(make([]byte, 0, v.end-v.start), body, v)
}

func (e *edits) append(out, body []byte, v *value) []byte {
	switch {
	case !e.opened[v]:
		return append(out, body[v.start:v.end]...)
	case v.items == nil || e.cutWhole(v):
		at := v.start
		for _, c := range e.cuts {
			if c.start >= v.start && c.end <= v.end {
				out = append(append(out, body[at:c.start]...), c.with...)
				at = c.end
			}
		}
		return append(out, body[at:v.end]...)
	}
	opening, closing := body[v.start], body[v.end-1]
	out = append(out, opening)
	first := true
	for i, item := range v.items {
		if e.dropped[item] {
			continue
		}
		if !first {
			out = append(out, ',')
		}
		first = false
		if v.keys != nil {
			out = append(append(out, v.quoted[i]...), ':')
		}
		out = e.append(out, body, item)
	}
	return append(out, closing)
}

// cutWhole reports whether v is replaced itself, not something under it.
func (e *edits) cutWhole(v *value) bool {
	for _, c := range e.cuts {
		if c.start == v.start && c.end == v.end {
			return true
		}
	}
	return false
}
