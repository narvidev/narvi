package piruntime

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ProviderOpenAICodex is pi-ai's provider for the models a linked ChatGPT
// account serves (technical plan §29), which runs on the session's openai
// OAuth credential: the ChatGPT link.
const ProviderOpenAICodex = "openai-codex"

// ChatGPTToken is a linked ChatGPT account's access token as the control
// plane delivers it (§29.6). It has no field for a refresh token: the
// control plane is the one refresher (§29.5), and no refresh token ever
// reaches a sandbox.
type ChatGPTToken struct {
	// Access is the access token. pi sends it as the bearer and reads the
	// account id from its chatgpt_account_id claim.
	Access string
	// Expires is the token's expiry, in epoch milliseconds.
	Expires int64
}

// Credentials are what one pi process is given to reach its providers,
// fetched before every turn.
type Credentials struct {
	// APIKeys reach pi through its environment (Env), at most one per
	// provider.
	APIKeys []APIKey
	// ChatGPT, set when the session's openai credential is the ChatGPT
	// link, reaches pi through its auth file (AuthFile).
	ChatGPT *ChatGPTToken
}

// ErrAuthFile is wrapped by every refusal of AuthFile.
var ErrAuthFile = errors.New("piruntime: invalid auth file")

// oauthEntry is pi-ai's OAuth entry in auth.json, as pi 1.10.0 reads it:
// type "oauth", the access and refresh tokens as strings, the expiry as a
// number of epoch milliseconds.
type oauthEntry struct {
	Type    string `json:"type"`
	Access  string `json:"access"`
	Refresh string `json:"refresh"`
	Expires int64  `json:"expires"`
}

// AuthFile is what a slot's auth.json holds when pi starts: {} with no
// token, and with one only pi-ai's OAuth entry for openai-codex, its access
// token, an empty refresh token and its expiry. An API key is never
// written there: it reaches pi through Env.
//
// pi never refreshes the token. It resolves the entry before every model
// request, and once fewer than five minutes of the token remain it
// tries to refresh it with the refresh token it holds, which is empty and
// cannot be honoured, and the request fails. The control plane serves a
// token with days of validity left (§29.5), and a changed token starts a
// new pi process on the same session.
func AuthFile(token *ChatGPTToken) ([]byte, error) {
	if token == nil {
		return []byte("{}"), nil
	}
	if token.Access == "" || token.Expires <= 0 {
		return nil, fmt.Errorf("%w: the ChatGPT link's access token is empty or has no expiry", ErrAuthFile)
	}
	return json.Marshal(map[string]oauthEntry{
		ProviderOpenAICodex: {Type: "oauth", Access: token.Access, Refresh: "", Expires: token.Expires},
	})
}
