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
