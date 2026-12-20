package sessionactor

import "testing"

// TestEndsAnotherPrompt: an agent's end ends the Processing turn unless it
// names a prompt and the turn records another one as the prompt it was
// last sent with; an end naming none (an agent before contracts 1.42.0),
// or a turn recording none (dispatched before migration 000131), cannot be
// joined and ends the turn as before.
func TestEndsAnotherPrompt(t *testing.T) {
	s := func(v string) *string { return &v }
	tests := []struct {
		name               string
		prompt, dispatched *string
		want               bool
	}{
		{name: "the turn's own prompt", prompt: s("m-2"), dispatched: s("m-2"), want: false},
		{name: "an earlier prompt", prompt: s("m-1"), dispatched: s("m-2"), want: true},
		{name: "an end naming no prompt", prompt: nil, dispatched: s("m-2"), want: false},
		{name: "an end naming the empty prompt", prompt: s(""), dispatched: s("m-2"), want: false},
		{name: "a turn recording no prompt", prompt: s("m-1"), dispatched: nil, want: false},
		{name: "a turn recording the empty prompt", prompt: s("m-1"), dispatched: s(""), want: false},
		{name: "neither", prompt: nil, dispatched: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := endsAnotherPrompt(tt.prompt, tt.dispatched); got != tt.want {
				t.Errorf("endsAnotherPrompt(%v, %v) = %v, want %v", tt.prompt, tt.dispatched, got, tt.want)
			}
		})
	}
}
