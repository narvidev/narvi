package modelrelay

import (
	"encoding/json"
	"slices"
	"strings"
)

// The error types of the provider's protocol the relay answers with.
const (
	AnthropicInvalidRequest = "invalid_request_error"
	AnthropicAuthentication = "authentication_error"
	AnthropicBilling        = "billing_error"
	AnthropicPermission     = "permission_error"
	AnthropicNotFound       = "not_found_error"
	AnthropicTooLarge       = "request_too_large"
	AnthropicRateLimit      = "rate_limit_error"
	AnthropicTimeout        = "timeout_error"
	AnthropicAPIError       = "api_error"
	AnthropicOverloaded     = "overloaded_error"
)

// anthropicErrorTypes are the types the provider documents.
var anthropicErrorTypes = []string{
	AnthropicInvalidRequest, AnthropicAuthentication, AnthropicBilling, AnthropicPermission, AnthropicNotFound,
	AnthropicTooLarge, AnthropicRateLimit, AnthropicTimeout, AnthropicAPIError, AnthropicOverloaded, "conflict_error",
}

// anthropicErrorBody is the provider's error object.
type anthropicErrorBody struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// AnthropicError is an error's body in the provider's own shape.
func AnthropicError(kind, message string) []byte {
	b := anthropicErrorBody{Type: "error"}
	b.Error.Type, b.Error.Message = kind, message
	raw, _ := json.Marshal(b) // two strings: it cannot fail
	return raw
}

// AnthropicErrorEvent is the same error as the event that ends a stream.
func AnthropicErrorEvent(kind, message string) []byte {
	return slices.Concat([]byte("event: error\ndata: "), AnthropicError(kind, message), []byte("\n\n"))
}

// anthropicReadable are the parts of the provider's refusals that pi acts on:
// it shortens its context on the first, and stops asking for strict tools on
// the others (pi-ai's utils/overflow.js and api/strict-tool-limits.js).
var anthropicReadable = []string{
	"prompt is too long",
	"The compiled grammar is too large",
	"Too many strict tools (",
	"Schemas contains too many parameters with union types (",
}

// ReadableRefusal is the part of message, the provider's own on a request it
// refused, that the engine's client acts on, "" when it holds none. It is
// one of a closed list, never the provider's text: the rest can quote the
// request, or speak of the deployment's account.
func ReadableRefusal(message string) string {
	for _, part := range anthropicReadable {
		if strings.Contains(message, part) {
			return part
		}
	}
	return ""
}

// ReadAnthropicError reads an error's body: its type, "" for one the
// provider does not document, and its message.
func ReadAnthropicError(body []byte) (kind, message string) {
	var b anthropicErrorBody
	if json.Unmarshal(body, &b) != nil || b.Type != "error" || !slices.Contains(anthropicErrorTypes, b.Error.Type) {
		return "", ""
	}
	return b.Error.Type, b.Error.Message
}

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
		failure = AnthropicAPIError
	case 529:
		failure = AnthropicOverloaded
	default:
		return false
	}
	kind, _ := ReadAnthropicError(body)
	return kind == failure
}
