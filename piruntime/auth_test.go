package piruntime

import (
	"errors"
	"testing"
)

// TestAuthFile: with no token the auth file is {}; with the ChatGPT link's
// token it is pi-ai's OAuth entry for openai-codex alone, holding the
// access token, an empty refresh token and the expiry; a token without
// its access token or its expiry is refused.
func TestAuthFile(t *testing.T) {
	tests := []struct {
		name  string
		token *ChatGPTToken
		want  string
	}{
		{name: "no token", want: `{}`},
		{
			name:  "the link's token",
			token: &ChatGPTToken{Access: "header.payload.signature", Expires: 1767225600000},
			want:  `{"openai-codex":{"type":"oauth","access":"header.payload.signature","refresh":"","expires":1767225600000}}`,
		},
		{name: "no access token", token: &ChatGPTToken{Expires: 1767225600000}},
		{name: "no expiry", token: &ChatGPTToken{Access: "header.payload.signature"}},
		{name: "a negative expiry", token: &ChatGPTToken{Access: "header.payload.signature", Expires: -1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AuthFile(tc.token)
			if tc.want == "" {
				if !errors.Is(err, ErrAuthFile) {
					t.Errorf("AuthFile = %q, %v; want ErrAuthFile", got, err)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Errorf("AuthFile = %s, %v; want %s", got, err, tc.want)
			}
		})
	}
}
