package modelrelay

import "encoding/json"

// AnthropicUnbilled reports whether an answer that is an HTTP error, with no
// event stream, is one the provider bills nothing for: it created no
// message. body is the answer's body.
//
// The statuses that refuse the request itself say so alone. A failure on the
// provider's side does only when the provider itself reports it, in its own
// words: the same status from a proxy in between says nothing of what
// happened behind it. A time-out is never one of them, since the request was
// being worked on, nor is any status not listed: those cost the reservation.
func AnthropicUnbilled(status int, body []byte) bool {
	var failure string
	switch status {
	case 400, 401, 402, 403, 404, 413, 429:
		return true
	case 500:
		failure = "api_error"
	case 529:
		failure = "overloaded_error"
	default:
		return false
	}
	var answer struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &answer) == nil && answer.Type == "error" && answer.Error.Type == failure
}
