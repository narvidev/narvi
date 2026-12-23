package modelrelay

import "testing"

// TestAnthropicError holds the relay's own errors to the shape its reader,
// and pi, know: what is written reads back, whatever the message holds.
func TestAnthropicError(t *testing.T) {
	t.Parallel()

	const message = "a \"quoted\"\nline"
	want := `{"type":"error","error":{"type":"billing_error","message":"a \"quoted\"\nline"}}`
	if got := string(AnthropicError(AnthropicBilling, message)); got != want {
		t.Errorf("AnthropicError = %s, want %s", got, want)
	}
	if got := string(AnthropicErrorEvent(AnthropicBilling, message)); got != "event: error\ndata: "+want+"\n\n" {
		t.Errorf("AnthropicErrorEvent = %q, want one event", got)
	}
	if kind, got := ReadAnthropicError([]byte(want)); kind != AnthropicBilling || got != message {
		t.Errorf("read back %q, %q", kind, got)
	}
	for _, body := range []string{
		``, `<html>`, `null`, `[]`, `{"type":"message","error":{"type":"api_error","message":"x"}}`, `{"type":"error"}`,
		`{"type":"error","error":{"type":"SECRET","message":"x"}}`, `{"type":"error","error":"api_error"}`,
	} {
		if kind, got := ReadAnthropicError([]byte(body)); kind != "" || got != "" {
			t.Errorf("ReadAnthropicError(%s) = %q, %q; want nothing", body, kind, got)
		}
	}
}

// TestReadableRefusal: what pi acts on is said again from the relay's own
// list, with nothing of the text around it.
func TestReadableRefusal(t *testing.T) {
	t.Parallel()

	for message, want := range map[string]string{
		"prompt is too long: 213462 tokens > 200000 maximum":                          "prompt is too long",
		"The compiled grammar is too large, which SECRET":                             "The compiled grammar is too large",
		"Too many strict tools (21). SECRET":                                          "Too many strict tools (",
		"Schemas contains too many parameters with union types (17 of SECRET)":        "Schemas contains too many parameters with union types (",
		"messages.1.content.0: tool_use_id toolu_timeout has no matching block":       "",
		"Your credit balance is too low to access the API of the organization SECRET": "",
		"": "",
	} {
		if got := ReadableRefusal(message); got != want {
			t.Errorf("ReadableRefusal(%q) = %q, want %q", message, got, want)
		}
	}
}
