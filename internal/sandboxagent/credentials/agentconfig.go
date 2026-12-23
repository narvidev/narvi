// This file (agentconfig.go) is the sandbox agent's client of the control
// plane's agent configuration delivery route, POST
// /sessions/{sessionID}/agent-config (internal/adapters/inbound/httpapi/
// agentconfigdelivery.go), shaped as FetchOpenCodeConfig is.

package credentials

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// maxAgentConfigResponseSize bounds what is read of the route's answer:
// two documents of at most 256 KiB each (agentconfig.MaxDocumentBytes),
// with room to spare.
const maxAgentConfigResponseSize = 1 << 20

// AgentConfigDelivery is the route's answer: the global document and the
// session's environment's, each nil when there is none.
type AgentConfigDelivery struct {
	Global      json.RawMessage
	Environment json.RawMessage
}

// agentConfigDeliveryResponse is the route's wire shape.
type agentConfigDeliveryResponse struct {
	Global      json.RawMessage `json:"global,omitempty"`
	Environment json.RawMessage `json:"environment,omitempty"`
}

// FetchAgentConfig POSTs, with no body, to
// <baseURL>/sessions/<sessionID>/agent-config with the two headers every
// delivery call sends, and returns the documents of a 2xx answer. It makes
// one attempt: a non-2xx answer is a *DeliveryStatusError, so its caller's
// retry (cmd/sandbox-agent's fetchAgentConfig) retries a transport error or
// a 5xx and never a handshake refusal; the body is never put in an error.
func (c CPClient) FetchAgentConfig(ctx context.Context, sessionID, sandboxToken string, gen int) (AgentConfigDelivery, error) {
	path := fmt.Sprintf("%s/sessions/%s/agent-config", c.baseURL, url.PathEscape(sessionID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	if err != nil {
		return AgentConfigDelivery{}, fmt.Errorf("credentials: build agent-config request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+sandboxToken)
	req.Header.Set("X-Sandbox-Gen", strconv.Itoa(gen))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return AgentConfigDelivery{}, fmt.Errorf("credentials: agent-config request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentConfigResponseSize))
	if err != nil {
		return AgentConfigDelivery{}, fmt.Errorf("credentials: read agent-config response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return AgentConfigDelivery{}, &DeliveryStatusError{Endpoint: "agent-config", StatusCode: resp.StatusCode}
	}
	var parsed agentConfigDeliveryResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return AgentConfigDelivery{}, fmt.Errorf("credentials: decode agent-config response: %w", err)
	}
	return AgentConfigDelivery(parsed), nil
}
