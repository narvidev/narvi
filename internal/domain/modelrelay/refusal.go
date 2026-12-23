package modelrelay

// Reason says why a request is refused before anything is spent. Its values
// are stable: a host and an operator's record read them.
type Reason string

// The refusals of AdmitAnthropic.
const (
	// ReasonMalformed is a body that is not the JSON the field needs, or a
	// field the call cannot do without that is missing.
	ReasonMalformed Reason = "malformed"
	// ReasonUnknownField is a field the relay has no rule for.
	ReasonUnknownField Reason = "unknown_field"
	// ReasonDuplicateField is a field given twice: two readers could each
	// keep a different one.
	ReasonDuplicateField Reason = "duplicate_field"
	// ReasonNotAllowed is a value of a field the relay knows and does not
	// forward: a tool the provider runs, a document or an image it would
	// fetch, a cache kept an hour, a feature outside the list.
	ReasonNotAllowed Reason = "not_allowed"
	// ReasonModelNotAllowed is a model the attempt's bundle does not name.
	ReasonModelNotAllowed Reason = "model_not_allowed"
	// ReasonModelUnpriced is a model whose cost could not be known.
	ReasonModelUnpriced Reason = "model_unpriced"
	// ReasonNotStreaming is a request for an answer in one piece.
	ReasonNotStreaming Reason = "not_streaming"
)

// Refusal is a request the relay does not forward. Field is the path of the
// field at fault ("messages[2].content[0].type"), "" for the body itself. It
// never carries a value: a request holds the pull request's content.
type Refusal struct {
	Reason Reason
	Field  string
}

func (r *Refusal) Error() string {
	if r.Field == "" {
		return "model relay: " + string(r.Reason)
	}
	return "model relay: " + string(r.Reason) + ": " + r.Field
}

// maxNamedKey bounds a field name a refusal repeats.
const maxNamedKey = 64

// named is key as a refusal may repeat it: a plain name as it is, anything
// else, which could be content put where a name goes, as "(unnamed)".
func named(key string) string {
	if key == "" || len(key) > maxNamedKey {
		return "(unnamed)"
	}
	for _, c := range []byte(key) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return "(unnamed)"
		}
	}
	return key
}
